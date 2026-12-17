package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	mcpgrafana "github.com/grafana/mcp-grafana/v2"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gatedTools are the tools used by the permission gate tests.
func gatedTools() []mcpgrafana.Tool {
	tool := func(name string, opts ...mcpgrafana.ToolOption) mcpgrafana.Tool {
		t := &mcpsdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}
		for _, o := range opts {
			o(t)
		}
		return mcpgrafana.Tool{Tool: t}
	}
	return []mcpgrafana.Tool{
		tool("read_dashboards", mcpgrafana.RequiresPermissions("dashboards:read")),
		tool("write_dashboards", mcpgrafana.RequiresPermissions("dashboards:read", "dashboards:write")),
		// The group/resource:verb action is only checked for on-behalf-of tokens.
		tool("read_dashboards_apis", mcpgrafana.RequiresPermissions("dashboards:read", "dashboard.grafana.app/dashboards:get")),
		tool("no_permissions", mcpgrafana.RequiresPermissions()),
		// dashboards:write is only needed for the optional version argument.
		tool("get_dashboard_by_uid", mcpgrafana.RequiresPermissions("dashboards:read", "dashboards:write")),
		tool("undeclared"),
	}
}

type fakeFetcher struct {
	actions map[string]map[string]bool // login -> actions
	err     error
	calls   atomic.Int32
}

func (f *fakeFetcher) fetch(_ context.Context, login string, _ []string) (map[string]bool, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return f.actions[login], nil
}

// newGatedHandler returns an MCP HTTP handler serving gatedTools behind the gate.
func newGatedHandler(t *testing.T, gate *permissionGate) http.Handler {
	t.Helper()
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil)
	for _, tool := range gatedTools() {
		name := tool.Tool.Name
		srv.AddTool(tool.Tool, func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "ran " + name}}}, nil
		})
	}
	srv.AddReceivingMiddleware(gate.middleware())
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, DisableLocalhostProtection: true,
	})
}

// requestCtx returns a context for a request by the given user (none if empty),
// using service account auth, or on-behalf-of auth when obo is set.
func requestCtx(login string, obo bool) context.Context {
	cfg := mcpgrafana.GrafanaConfig{URL: "http://grafana.test", APIKey: "sa-token"}
	if obo {
		cfg = mcpgrafana.GrafanaConfig{URL: "http://grafana.test", AccessToken: "access", IDToken: "id"}
	}
	ctx := mcpgrafana.WithGrafanaConfig(context.Background(), cfg)
	if login != "" {
		ctx = backend.WithUser(ctx, &backend.User{Login: login})
	}
	return ctx
}

func rpc(t *testing.T, h http.Handler, ctx context.Context, msg string) json.RawMessage {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/grafana", strings.NewReader(msg))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), rec.Body.String())
	require.Empty(t, resp.Error, rec.Body.String())
	return resp.Result
}

func listTools(t *testing.T, h http.Handler, ctx context.Context) []string {
	t.Helper()
	var res struct {
		Tools []struct{ Name string } `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(rpc(t, h, ctx, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), &res))
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

type callResult struct {
	IsError bool
	Text    string
}

func callTool(t *testing.T, h http.Handler, ctx context.Context, name string) callResult {
	t.Helper()
	return callToolArgs(t, h, ctx, name, `{}`)
}

func callToolArgs(t *testing.T, h http.Handler, ctx context.Context, name, args string) callResult {
	t.Helper()
	var res struct {
		IsError bool                    `json:"isError"`
		Content []struct{ Text string } `json:"content"`
	}
	require.NoError(t, json.Unmarshal(rpc(t, h, ctx, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`), &res))
	require.Len(t, res.Content, 1)
	return callResult{IsError: res.IsError, Text: res.Content[0].Text}
}

func TestNewPermissionGate(t *testing.T) {
	g := newPermissionGate(gatedTools(), nil)
	assert.Equal(t, []string{"dashboards:read"}, g.required["read_dashboards_apis"], "group/resource:verb actions are dropped")
	assert.Empty(t, g.required["no_permissions"])
	assert.NotContains(t, g.required, "undeclared")
	assert.Equal(t, []string{"dashboards:read"}, g.required["get_dashboard_by_uid"], "argument-only actions are dropped")
	assert.Equal(t, map[string][]string{"version": {"dashboards:write"}}, g.argRequired["get_dashboard_by_uid"])
	assert.Equal(t, []string{"dashboards"}, g.prefixes)
	assert.Equal(t, "alert", actionPrefix("alert.rules:read"))
	assert.Equal(t, "grafana-irm-app", actionPrefix("grafana-irm-app.alert-groups:read"))
}

func TestPermissionGateFiltersToolsList(t *testing.T) {
	f := &fakeFetcher{actions: map[string]map[string]bool{
		"viewer": {"dashboards:read": true},
		"editor": {"dashboards:read": true, "dashboards:write": true},
	}}
	h := newGatedHandler(t, newPermissionGate(gatedTools(), f.fetch))

	assert.ElementsMatch(t, []string{"read_dashboards", "read_dashboards_apis", "no_permissions", "get_dashboard_by_uid"}, listTools(t, h, requestCtx("viewer", false)))
	assert.ElementsMatch(t, []string{"read_dashboards", "write_dashboards", "read_dashboards_apis", "no_permissions", "get_dashboard_by_uid"}, listTools(t, h, requestCtx("editor", false)))
	assert.ElementsMatch(t, []string{"no_permissions"}, listTools(t, h, requestCtx("nobody", false)), "a user without actions only gets tools that need none")
}

func TestPermissionGateChecksCalls(t *testing.T) {
	f := &fakeFetcher{actions: map[string]map[string]bool{"viewer": {"dashboards:read": true}}}
	h := newGatedHandler(t, newPermissionGate(gatedTools(), f.fetch))
	ctx := requestCtx("viewer", false)

	assert.Equal(t, callResult{Text: "ran read_dashboards"}, callTool(t, h, ctx, "read_dashboards"))
	assert.Equal(t, callResult{Text: "ran read_dashboards_apis"}, callTool(t, h, ctx, "read_dashboards_apis"))
	assert.Equal(t, callResult{Text: "ran no_permissions"}, callTool(t, h, ctx, "no_permissions"))

	res := callTool(t, h, ctx, "write_dashboards")
	assert.True(t, res.IsError)
	assert.Contains(t, res.Text, "dashboards:write")

	assert.Equal(t, callResult{Text: "ran get_dashboard_by_uid"}, callToolArgs(t, h, ctx, "get_dashboard_by_uid", `{"uid":"a"}`))
	assert.Equal(t, callResult{Text: "ran get_dashboard_by_uid"}, callToolArgs(t, h, ctx, "get_dashboard_by_uid", `{"uid":"a","version":null}`))
	res = callToolArgs(t, h, ctx, "get_dashboard_by_uid", `{"uid":"a","version":3}`)
	assert.True(t, res.IsError, "a saved version needs dashboards:write")
	assert.Contains(t, res.Text, "dashboards:write")

	res = callTool(t, h, ctx, "undeclared")
	assert.True(t, res.IsError)
	assert.Contains(t, res.Text, "does not declare")
}

func TestPermissionGateFailsClosed(t *testing.T) {
	t.Run("no user", func(t *testing.T) {
		f := &fakeFetcher{}
		h := newGatedHandler(t, newPermissionGate(gatedTools(), f.fetch))
		assert.Empty(t, listTools(t, h, requestCtx("", false)))
		assert.True(t, callTool(t, h, requestCtx("", false), "no_permissions").IsError)
		assert.Zero(t, f.calls.Load())
	})
	t.Run("permission lookup fails", func(t *testing.T) {
		f := &fakeFetcher{err: errors.New("boom")}
		h := newGatedHandler(t, newPermissionGate(gatedTools(), f.fetch))
		assert.Empty(t, listTools(t, h, requestCtx("viewer", false)))
		// MCP clients validate the result: tools must be an array, never null.
		var list map[string]any
		require.NoError(t, json.Unmarshal(rpc(t, h, requestCtx("viewer", false), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), &list))
		assert.Equal(t, []any{}, list["tools"])
		res := callTool(t, h, requestCtx("viewer", false), "read_dashboards")
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, "Could not check")
	})
}

func TestPermissionGateSkipsOnBehalfOfAuth(t *testing.T) {
	f := &fakeFetcher{}
	h := newGatedHandler(t, newPermissionGate(gatedTools(), f.fetch))
	ctx := requestCtx("viewer", true)

	assert.Len(t, listTools(t, h, ctx), len(gatedTools()))
	assert.Equal(t, callResult{Text: "ran write_dashboards"}, callTool(t, h, ctx, "write_dashboards"))
	assert.Zero(t, f.calls.Load(), "Grafana checks on-behalf-of requests itself")
}

func TestPermissionGateCachesPerUser(t *testing.T) {
	f := &fakeFetcher{actions: map[string]map[string]bool{"viewer": {"dashboards:read": true}}}
	g := newPermissionGate(gatedTools(), f.fetch)
	now := time.Unix(0, 0)
	g.now = func() time.Time { return now }
	h := newGatedHandler(t, g)

	callTool(t, h, requestCtx("viewer", false), "read_dashboards")
	listTools(t, h, requestCtx("viewer", false))
	assert.EqualValues(t, 1, f.calls.Load())

	callTool(t, h, requestCtx("other", false), "read_dashboards")
	assert.EqualValues(t, 2, f.calls.Load(), "each user is fetched separately")

	now = now.Add(permissionCacheTTL + time.Second)
	callTool(t, h, requestCtx("viewer", false), "read_dashboards")
	assert.EqualValues(t, 3, f.calls.Load(), "expired entries are fetched again")
}

func TestGrafanaUserPermissions(t *testing.T) {
	var searches atomic.Int32
	grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sa-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/users/lookup":
			switch r.URL.Query().Get("loginOrEmail") {
			case "viewer@example.com":
				_, _ = w.Write([]byte(`{"id":7,"login":"Viewer@example.com"}`))
			case "admin@example.com":
				// Another user's email: Grafana matches emails before logins.
				_, _ = w.Write([]byte(`{"id":1,"login":"admin"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api/access-control/users/permissions/search":
			searches.Add(1)
			assert.Equal(t, "user:7", r.URL.Query().Get("namespacedId"))
			assert.Empty(t, r.URL.Query().Get("userId"))
			// Grafana may return other users too: only user 7's actions count.
			switch r.URL.Query().Get("actionPrefix") {
			case "dashboards":
				_, _ = w.Write([]byte(`{"7":{"dashboards:read":["dashboards:*"]},"1":{"dashboards:write":["dashboards:*"]}}`))
			case "folders":
				_, _ = w.Write([]byte(`{"7":{"folders:read":["folders:*"]}}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer grafana.Close()

	fetch := grafanaUserPermissions(grafana.Client())
	ctx := mcpgrafana.WithGrafanaConfig(context.Background(), mcpgrafana.GrafanaConfig{URL: grafana.URL + "/", APIKey: "sa-token"})
	actions, err := fetch(ctx, "viewer@example.com", []string{"dashboards", "folders", "alert"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"dashboards:read": true, "folders:read": true}, actions)
	assert.EqualValues(t, 3, searches.Load())

	_, err = fetch(mcpgrafana.WithGrafanaConfig(context.Background(), mcpgrafana.GrafanaConfig{URL: grafana.URL, APIKey: "wrong"}), "viewer@example.com", []string{"dashboards"})
	assert.Error(t, err)
	_, err = fetch(context.Background(), "viewer@example.com", []string{"dashboards"})
	assert.Error(t, err, "no Grafana config in context")
	_, err = fetch(ctx, "admin@example.com", []string{"dashboards"})
	assert.ErrorContains(t, err, "got login", "a login matching another user's email is refused")
	assert.EqualValues(t, 3, searches.Load())
}

func TestLiveServerPassesUserToTools(t *testing.T) {
	m, err := New(Settings{IsToolsetEnabled: func(Toolset) bool { return false }}, "test")
	require.NoError(t, err)
	t.Cleanup(m.Close)
	mcpsdk.AddTool(m.Server, &mcpsdk.Tool{Name: "whoami"}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		login := ""
		if u := backend.UserFromContext(ctx); u != nil {
			login = u.Login
		}
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: login}}}, nil, nil
	})
	rec := packetRecorder{packets: make(chan *backend.StreamPacket, 10)}
	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = m.LiveServer.HandleStream(streamCtx, &backend.RunStreamRequest{Path: "mcp/2/subscribe"}, backend.NewStreamSender(rec))
	}()

	msg := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`
	require.Eventually(t, func() bool {
		err = m.LiveServer.HandleMessage(grafanaCtx(), &backend.PublishStreamRequest{
			Path: "mcp/2/publish", Data: json.RawMessage(msg),
			PluginContext: backend.PluginContext{User: &backend.User{Login: "alice"}},
		})
		return err != ErrStreamNotFound
	}, time.Second, 10*time.Millisecond)
	require.NoError(t, err)
	assert.Contains(t, string((<-rec.packets).Data), `"text":"alice"`)
}
