package mcp

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/go-openapi/strfmt"
	"github.com/grafana/grafana-openapi-client-go/client"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/grafana/grafana-plugin-sdk-go/config"
	"github.com/grafana/incident-go"
	mcpgrafana "github.com/grafana/mcp-grafana/v2"
)

// extractGrafanaInfoFromHTTPRequest uses credentials selected at HTTP ingress.
// Cloud requests have a complete OBO pair. Self-managed Grafana uses the plugin service account.
func extractGrafanaInfoFromHTTPRequest(ctx context.Context, accessToken, grafanaIDToken string) context.Context {
	cfg := config.GrafanaConfigFromContext(ctx)
	if cfg == nil {
		return ctx
	}
	url, err := cfg.AppURL()
	if err != nil {
		return ctx
	}

	gCfg := mcpgrafana.GrafanaConfigFromContext(ctx)
	gCfg.URL = url
	if accessToken != "" && grafanaIDToken != "" {
		gCfg.APIKey = ""
		return mcpgrafana.MustWithOnBehalfOfAuth(mcpgrafana.WithGrafanaConfig(ctx, gCfg), accessToken, grafanaIDToken)
	}

	gCfg.APIKey, _ = cfg.PluginAppClientSecret()
	return mcpgrafana.WithGrafanaConfig(ctx, gCfg)
}

// extractGrafanaClientFromHTTPRequest extracts Grafana configuration from settings
// and creates a Grafana API client in the context. It configures the client with the
// appropriate authentication method based on available tokens.
func extractGrafanaClientFromHTTPRequest(ctx context.Context) context.Context {
	t := client.DefaultTransportConfig()

	cfg := config.GrafanaConfigFromContext(ctx)
	if cfg == nil {
		return ctx
	}
	urlS, err := cfg.AppURL()
	if err != nil {
		return ctx
	}
	url, err := url.Parse(urlS)
	if err != nil {
		return ctx
	}
	if url.Host != "" {
		t.Host = url.Host
	}
	// The Grafana client will always prefer HTTPS even if the URL is HTTP,
	// so we need to limit the schemes to HTTP if the URL is HTTP.
	if url.Scheme == "http" {
		t.Schemes = []string{"http"}
	}

	gCfg := mcpgrafana.GrafanaConfigFromContext(ctx)

	// If we have an access token, set it in the HTTP headers.
	if len(gCfg.AccessToken) > 0 {
		log.DefaultLogger.Info("Setting access token in grafana client", "len_access_token", len(gCfg.AccessToken))
		t.HTTPHeaders = map[string]string{
			accessTokenHeader:                        gCfg.AccessToken,
			backend.GrafanaUserSignInTokenHeaderName: gCfg.IDToken,
		}
	} else {
		t.APIKey = gCfg.APIKey
	}

	c := client.NewHTTPClientWithConfig(strfmt.Default, t)
	return mcpgrafana.WithGrafanaClient(ctx, &mcpgrafana.GrafanaClient{GrafanaHTTPAPI: c})
}

// extractIncidentClientFromHTTPRequest creates an Incident client and adds it to the context.
// Note: The incident client does not support access tokens, so it uses API key authentication only.
func extractIncidentClientFromHTTPRequest(ctx context.Context) context.Context {
	cfg := config.GrafanaConfigFromContext(ctx)
	if cfg == nil {
		return ctx
	}
	grafanaURL, err := cfg.AppURL()
	if err != nil {
		return ctx
	}
	apiKey, _ := cfg.PluginAppClientSecret()
	incidentUrl := fmt.Sprintf("%s/api/plugins/grafana-irm-app/resources/api/", strings.TrimSuffix(grafanaURL, "/"))
	// TODO: incident client does not support access tokens. For this reason,
	// we will not be enabling Incident tools in Grafana Cloud yet.
	client := incident.NewClient(incidentUrl, apiKey)
	return mcpgrafana.WithIncidentClient(ctx, client)
}
