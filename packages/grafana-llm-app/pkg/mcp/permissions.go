package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	mcpgrafana "github.com/grafana/mcp-grafana/v2"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Without on-behalf-of auth (anywhere outside Grafana Cloud), tools call
// Grafana with the plugin's service account token, so every signed-in user
// would get the service account's permissions. The permission gate restores
// the signed-in user's own permissions: tools/list only returns the tools the
// user may use, and tools/call is refused when the user lacks one of the RBAC
// actions the tool declares with mcpgrafana.RequiresPermissions.
//
// Actions are checked without scopes (a user who may write some dashboards may
// use the dashboard write tool), and the call itself still runs as the service
// account. Actions in the group/resource:verb form (they contain a "/") are
// only meaningful for on-behalf-of tokens and are ignored.

const permissionCacheTTL = time.Minute

// argumentActions lists actions a tool declares only for an optional argument.
// The tool is listed, and may be called without the argument, when the user
// holds its other actions; passing the argument also needs these actions.
var argumentActions = map[string]map[string][]string{
	// The optional version argument uses Grafana's legacy versions API, which
	// needs dashboards:write; reading the current dashboard doesn't.
	"get_dashboard_by_uid": {"version": {"dashboards:write"}},
}

// userPermissionsFetcher returns the set of RBAC actions held by the user with
// the given login, for the given action prefixes.
type userPermissionsFetcher func(ctx context.Context, login string, prefixes []string) (map[string]bool, error)

type cachedPermissions struct {
	actions map[string]bool
	expires time.Time
}

type permissionGate struct {
	// required maps tool name to the user actions it needs. Tools missing from
	// the map didn't declare their permissions and are refused.
	required map[string][]string
	// argRequired maps tool name and argument to the extra actions needed when
	// the argument is passed (see argumentActions).
	argRequired map[string]map[string][]string
	// prefixes are the action prefixes to fetch to cover all required actions.
	prefixes []string
	fetch    userPermissionsFetcher
	now      func() time.Time

	mu    sync.Mutex
	cache map[string]cachedPermissions
}

func newPermissionGate(tools []mcpgrafana.Tool, fetch userPermissionsFetcher) *permissionGate {
	g := &permissionGate{
		required:    make(map[string][]string, len(tools)),
		argRequired: map[string]map[string][]string{},
		fetch:       fetch,
		now:         time.Now,
		cache:       map[string]cachedPermissions{},
	}
	prefixes := map[string]bool{}
	for _, t := range tools {
		perms, ok := mcpgrafana.ToolRequiredPermissions(t.Tool)
		if !ok {
			continue
		}
		name := t.Tool.Name
		var argOnly []string
		for arg, acts := range argumentActions[name] {
			if g.argRequired[name] == nil {
				g.argRequired[name] = map[string][]string{}
			}
			g.argRequired[name][arg] = acts
			argOnly = append(argOnly, acts...)
			for _, a := range acts {
				prefixes[actionPrefix(a)] = true
			}
		}
		actions := make([]string, 0, len(perms))
		for _, p := range perms {
			if strings.Contains(p, "/") || slices.Contains(argOnly, p) {
				continue
			}
			actions = append(actions, p)
			prefixes[actionPrefix(p)] = true
		}
		g.required[name] = actions
	}
	for p := range prefixes {
		g.prefixes = append(g.prefixes, p)
	}
	sort.Strings(g.prefixes)
	return g
}

// actionPrefix returns the part of an action before its first "." or ":",
// e.g. "alert" for "alert.rules:read" and "dashboards" for "dashboards:write".
func actionPrefix(action string) string {
	if i := strings.IndexAny(action, ".:"); i > 0 {
		return action[:i]
	}
	return action
}

// enforced reports whether the gate applies to this request. With on-behalf-of
// auth Grafana already checks the user's own permissions.
func (g *permissionGate) enforced(ctx context.Context) bool {
	cfg := mcpgrafana.GrafanaConfigFromContext(ctx)
	return cfg.AccessToken == "" || cfg.IDToken == ""
}

// userActions returns the signed-in user's actions, cached per login.
func (g *permissionGate) userActions(ctx context.Context) (string, map[string]bool, error) {
	user := backend.UserFromContext(ctx)
	if user == nil || user.Login == "" {
		return "", nil, fmt.Errorf("no signed-in user in request")
	}
	g.mu.Lock()
	c, ok := g.cache[user.Login]
	g.mu.Unlock()
	if ok && g.now().Before(c.expires) {
		return user.Login, c.actions, nil
	}
	actions, err := g.fetch(ctx, user.Login, g.prefixes)
	if err != nil {
		return user.Login, nil, err
	}
	g.mu.Lock()
	g.cache[user.Login] = cachedPermissions{actions: actions, expires: g.now().Add(permissionCacheTTL)}
	g.mu.Unlock()
	return user.Login, actions, nil
}

// missing returns the actions the tool needs that the user lacks, and whether
// the tool declared its permissions at all. args are the call arguments, or
// nil when listing tools.
func (g *permissionGate) missing(tool string, args json.RawMessage, actions map[string]bool) ([]string, bool) {
	required, ok := g.required[tool]
	if !ok {
		return nil, false
	}
	required = slices.Clone(required)
	if byArg := g.argRequired[tool]; len(byArg) > 0 && args != nil {
		var passed map[string]json.RawMessage
		parsed := json.Unmarshal(args, &passed) == nil
		for arg, acts := range byArg {
			// Arguments that can't be read are assumed passed (fail closed).
			if v, ok := passed[arg]; !parsed || (ok && string(v) != "null") {
				required = append(required, acts...)
			}
		}
	}
	var missing []string
	for _, a := range required {
		if !actions[a] && !slices.Contains(missing, a) {
			missing = append(missing, a)
		}
	}
	return missing, true
}

func (g *permissionGate) middleware() mcpsdk.Middleware {
	return func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			if !g.enforced(ctx) {
				return next(ctx, method, req)
			}
			switch method {
			case "tools/list":
				return g.filterToolsList(ctx, next, method, req)
			case "tools/call":
				params, ok := req.GetParams().(*mcpsdk.CallToolParamsRaw)
				if !ok || params == nil {
					return next(ctx, method, req)
				}
				if denied := g.checkCall(ctx, params.Name, params.Arguments); denied != nil {
					return denied, nil
				}
			}
			return next(ctx, method, req)
		}
	}
}

func (g *permissionGate) filterToolsList(ctx context.Context, next mcpsdk.MethodHandler, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
	res, err := next(ctx, method, req)
	if err != nil {
		return res, err
	}
	list, ok := res.(*mcpsdk.ListToolsResult)
	if !ok {
		return res, nil
	}
	login, actions, err := g.userActions(ctx)
	if err != nil {
		log.DefaultLogger.Warn("MCP permission check failed, listing no tools", "user", login, "err", err)
		// An empty list, not nil: the spec requires an array.
		list.Tools = []*mcpsdk.Tool{}
		return list, nil
	}
	list.Tools = slices.DeleteFunc(list.Tools, func(t *mcpsdk.Tool) bool {
		missing, declared := g.missing(t.Name, nil, actions)
		return !declared || len(missing) > 0
	})
	return list, nil
}

// checkCall returns an error result when the user may not call the tool, or
// nil when the call may proceed.
func (g *permissionGate) checkCall(ctx context.Context, tool string, args json.RawMessage) *mcpsdk.CallToolResult {
	login, actions, err := g.userActions(ctx)
	if err != nil {
		log.DefaultLogger.Warn("MCP permission check failed", "tool", tool, "user", login, "err", err)
		return toolError("Could not check your Grafana permissions for this tool, so it was not run.")
	}
	missing, declared := g.missing(tool, args, actions)
	if !declared {
		return toolError(fmt.Sprintf("Tool %q does not declare the Grafana permissions it needs, so it was not run.", tool))
	}
	if len(missing) > 0 {
		log.DefaultLogger.Info("MCP tool call denied", "tool", tool, "user", login, "missing", missing)
		return toolError(fmt.Sprintf("You don't have the Grafana permissions this tool needs: %s.", strings.Join(missing, ", ")))
	}
	return nil
}

func toolError(text string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}
}

// grafanaUserPermissions fetches a user's RBAC actions from Grafana with the
// Grafana URL and service account token from the request context. The service
// account needs users:read and users.permissions:read.
func grafanaUserPermissions(client *http.Client) userPermissionsFetcher {
	return func(ctx context.Context, login string, prefixes []string) (map[string]bool, error) {
		cfg := mcpgrafana.GrafanaConfigFromContext(ctx)
		if cfg.URL == "" || cfg.APIKey == "" {
			return nil, fmt.Errorf("no Grafana URL or service account token in context")
		}
		base := strings.TrimSuffix(cfg.URL, "/")
		get := func(path string, out any) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
			if cfg.OrgID > 0 {
				req.Header.Set("X-Grafana-Org-Id", strconv.FormatInt(cfg.OrgID, 10))
			}
			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("GET %s: status %d", path, resp.StatusCode)
			}
			return json.NewDecoder(resp.Body).Decode(out)
		}

		var user struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		}
		if err := get("/api/users/lookup?loginOrEmail="+url.QueryEscape(login), &user); err != nil {
			return nil, fmt.Errorf("look up user: %w", err)
		}
		// The lookup matches emails before logins when the string contains "@",
		// so a login equal to another user's email would resolve to that user.
		if !strings.EqualFold(user.Login, login) {
			return nil, fmt.Errorf("look up user: got login %q for %q", user.Login, login)
		}
		id := strconv.FormatInt(user.ID, 10)

		// The search API needs an action filter; fetch each prefix concurrently.
		// namespacedId limits the result to this user; it's keyed by user ID.
		var (
			mu       sync.Mutex
			wg       sync.WaitGroup
			firstErr error
		)
		actions := map[string]bool{}
		for _, p := range prefixes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var byUser map[string]map[string][]string
				err := get("/api/access-control/users/permissions/search?namespacedId=user:"+id+"&actionPrefix="+url.QueryEscape(p), &byUser)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("search permissions: %w", err)
					}
					return
				}
				for action := range byUser[id] {
					actions[action] = true
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
		return actions, nil
	}
}
