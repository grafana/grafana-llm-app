package mcp

import (
	"fmt"
	"net/http"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/grafana/mcp-grafana/v2/resources"
	"github.com/grafana/mcp-grafana/v2/tools"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Toolset identifies an MCP tool family that can be enabled or disabled
type Toolset string

const (
	ToolsetSearch        Toolset = "search"
	ToolsetDatasource    Toolset = "datasource"
	ToolsetIncident      Toolset = "incident"
	ToolsetPrometheus    Toolset = "prometheus"
	ToolsetLoki          Toolset = "loki"
	ToolsetElasticsearch Toolset = "elasticsearch"
	ToolsetQuickwit      Toolset = "quickwit"
	ToolsetInfluxDB      Toolset = "influxdb"
	ToolsetAlerting      Toolset = "alerting"
	ToolsetDashboard     Toolset = "dashboard"
	ToolsetFolder        Toolset = "folder"
	ToolsetOnCall        Toolset = "oncall"
	ToolsetAsserts       Toolset = "asserts"
	ToolsetAdmin         Toolset = "admin"
	ToolsetPyroscope     Toolset = "pyroscope"
	ToolsetNavigation    Toolset = "navigation"
	ToolsetTempo         Toolset = "tempo"
	ToolsetAnnotations   Toolset = "annotations"
	ToolsetRendering     Toolset = "rendering"
	ToolsetSnapshot      Toolset = "snapshot"
	ToolsetCloudWatch    Toolset = "cloudwatch"
	ToolsetCloudLogging  Toolset = "cloudlogging"
	ToolsetExamples      Toolset = "examples"
	// ToolsetSQL enables the SQL datasource tools, which cover ClickHouse,
	// Snowflake, Athena and BigQuery.
	ToolsetSQL           Toolset = "sql"
	ToolsetRunPanelQuery Toolset = "runpanelquery"
	ToolsetGraphite      Toolset = "graphite"
	ToolsetPlugin        Toolset = "plugin"
	ToolsetAPI           Toolset = "api"
	ToolsetConfig        Toolset = "config"
	ToolsetProvisioning  Toolset = "provisioning"
	ToolsetAgento11y     Toolset = "agento11y"
	ToolsetAssistant     Toolset = "assistant"
	ToolsetDocs          Toolset = "docs"
	ToolsetUser          Toolset = "user"

	// ToolsetClickHouse is an alias for ToolsetSQL, kept because the setting
	// used to be called "clickhouse".
	//
	// Deprecated: use ToolsetSQL.
	ToolsetClickHouse = ToolsetSQL
)

// AllToolsets returns every toolset this package can register.
func AllToolsets() []Toolset {
	return []Toolset{
		ToolsetSearch, ToolsetDatasource, ToolsetIncident, ToolsetPrometheus,
		ToolsetLoki, ToolsetElasticsearch, ToolsetQuickwit, ToolsetInfluxDB,
		ToolsetAlerting, ToolsetDashboard, ToolsetFolder, ToolsetOnCall,
		ToolsetAsserts, ToolsetAdmin, ToolsetPyroscope, ToolsetNavigation,
		ToolsetTempo, ToolsetAnnotations, ToolsetRendering, ToolsetSnapshot,
		ToolsetCloudWatch, ToolsetCloudLogging, ToolsetExamples, ToolsetSQL,
		ToolsetRunPanelQuery, ToolsetGraphite, ToolsetPlugin, ToolsetAPI,
		ToolsetConfig, ToolsetProvisioning, ToolsetAgento11y, ToolsetAssistant,
		ToolsetDocs, ToolsetUser,
	}
}

// defaultDisabledToolsets are the toolsets that stay off when their setting is
// unset. They either grant wide privileges (the plugin install and arbitrary
// HTTP request tools), need datasources most stacks do not run (InfluxDB,
// Quickwit, Cloud Logging, Graphite), or only matter to interactive Grafana
// Apps (Run Panel Query, Agent O11y, Assistant). Turning them on is one
// setting away.
var defaultDisabledToolsets = map[Toolset]bool{
	ToolsetQuickwit:      true,
	ToolsetInfluxDB:      true,
	ToolsetCloudLogging:  true,
	ToolsetRunPanelQuery: true,
	ToolsetGraphite:      true,
	ToolsetPlugin:        true,
	ToolsetAPI:           true,
	ToolsetAgento11y:     true,
	ToolsetAssistant:     true,
}

// IsDefaultEnabled reports whether a toolset is registered when it has no
// explicit setting. The settings layer uses it to decide the value it passes
// to Settings.IsToolsetEnabled.
func IsDefaultEnabled(toolset Toolset) bool {
	return !defaultDisabledToolsets[toolset]
}

// Settings contains configuration required by the MCP servers.
type Settings struct {
	// AccessToken is a Grafana Cloud access policy token that is exchanged with
	// one that can be used to authenticate with Grafana, if we're using on-behalf-of
	// auth.
	AccessToken string

	// ServiceAccountToken is the token provided by Grafana to the plugin,
	// and is used to authenticate with Grafana if we're not using on-behalf-of
	// auth.
	ServiceAccountToken string

	// Tenant is the Grafana Cloud tenant ID.
	Tenant string

	// IsGrafanaCloud indicates whether this is running in Grafana Cloud environment.
	IsGrafanaCloud bool

	// If nil, all toolsets are enabled.
	IsToolsetEnabled func(toolset Toolset) bool
}

func (s Settings) isToolsetEnabled(toolset Toolset) bool {
	if s.IsToolsetEnabled == nil {
		return true
	}
	return s.IsToolsetEnabled(toolset)
}

// policy selects the mcp-grafana tool categories for the enabled toolsets. The
// plugin has no read-only mode, so write tools are always registered.
func (s Settings) policy() tools.Policy {
	// render_grafana_app is the MCP Apps viewer that mcp-grafana adds on its
	// own when rendering and a query toolset are both enabled. Keep it off so
	// the plugin exposes the same tools as before.
	p := tools.Policy{Deny: []string{"render_grafana_app"}}
	for _, ts := range AllToolsets() {
		if !s.isToolsetEnabled(ts) {
			continue
		}
		// Incident and asserts toolsets require Grafana Cloud.
		if !s.IsGrafanaCloud && (ts == ToolsetIncident || ts == ToolsetAsserts) {
			continue
		}
		p.Categories = append(p.Categories, string(ts))
	}
	return p
}

// MCP represents the complete MCP (Model Context Protocol) infrastructure for Grafana.
// It manages both the core MCP server and the Grafana Live server for handling
// real-time communication with MCP clients.
type MCP struct {
	// Server is the core MCP server that handles tool registration and execution.
	Server *mcpsdk.Server
	// LiveServer handles Grafana Live connections for MCP communication.
	LiveServer *GrafanaLiveServer
	// HTTPServer is the MCP Streamable HTTP server for handling MCP requests over HTTP
	// via plugin resource endpoints.
	HTTPServer http.Handler
	// Settings contains the configuration for the MCP servers.
	Settings Settings

	// accessTokenClient is the client for exchanging access policy tokens.
	// This is stored here because it may be shared by different Transports in the future.
	accessTokenClient *accessTokenClient
}

// New creates a new MCP instance with the provided settings and plugin version.
// It initializes the MCP server with all Grafana tools and sets up the Live server
// for handling real-time MCP communication.
func New(settings Settings, pluginVersion string) (*MCP, error) {
	log.DefaultLogger.Debug("Initializing MCP server")
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "grafana-llm-app", Version: pluginVersion}, nil)
	tools.Resolve(settings.policy()).Register(srv)
	if settings.isToolsetEnabled(ToolsetDatasource) {
		resources.Register(srv, resources.Datasources)
	}

	acc, err := newAccessTokenClient(settings.AccessToken, settings.Tenant, settings.IsGrafanaCloud)
	if err != nil {
		return nil, fmt.Errorf("failed to create access token client: %w", err)
	}

	// handler serves MCP requests statelessly with plain JSON responses. Both
	// transports go through it: plugin resource requests (HTTPServer) and
	// Grafana Live messages (LiveServer).
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		Logger:       NewSlogLogger(),
		// Requests arrive via Grafana's plugin resource and Live APIs, never
		// from a network listener, so DNS rebinding protection does not apply.
		DisableLocalhostProtection: true,
	})
	m := &MCP{
		Server:            srv,
		LiveServer:        NewGrafanaLiveServer(handler, acc, WithIsGrafanaCloud(settings.IsGrafanaCloud)),
		Settings:          settings,
		accessTokenClient: acc,
	}
	// The SDK derives tool handler contexts from the HTTP request's context,
	// so Grafana info and clients are added to the request context up front.
	m.HTTPServer = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grafanaIDToken := r.Header.Get(backend.GrafanaUserSignInTokenHeaderName)
		if settings.IsGrafanaCloud && grafanaIDToken == "" {
			http.Error(w, "Grafana user credentials required", http.StatusUnauthorized)
			return
		}
		accessToken, err := m.accessTokenClient.getAccessToken(r.Context())
		if err != nil {
			http.Error(w, "Grafana user credentials unavailable", http.StatusServiceUnavailable)
			return
		}

		// The SDK rejects requests without the Accept header the spec requires,
		// but mcp-go accepted them, so keep existing clients working.
		if r.Header.Get("Accept") == "" {
			r.Header.Set("Accept", "application/json, text/event-stream")
		}
		ctx := extractGrafanaInfoFromHTTPRequest(r.Context(), accessToken, grafanaIDToken)
		ctx = extractGrafanaClientFromHTTPRequest(ctx)
		ctx = extractIncidentClientFromHTTPRequest(ctx)
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
	return m, nil
}

// Close shuts down the MCP instance, closing the Live server and cleaning up resources.
func (m *MCP) Close() {
	m.LiveServer.Close()
}
