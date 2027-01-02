// Package mcpspec holds the shared wire and storage shape of an MCP server configuration.
package mcpspec

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

const (
	TypeStdio = "stdio"
	TypeHTTP  = "http"
)

// ServerSpec is one MCP server of a session's extensions. Type is TypeStdio for a server started
// from Command, TypeHTTP for one at URL. A stdio server gets exactly Env as its environment.
// Auth applies to an http server only.
type ServerSpec struct {
	Name            string            `json:"name"`
	Type            string            `json:"type"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	URL             string            `json:"url,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Auth            string            `json:"auth,omitempty"`
	BearerTokenFile string            `json:"bearer_token_file,omitempty"`
	OAuth           *OAuthSpec        `json:"oauth,omitempty"`
	Placement       hooks.Placement   `json:"placement,omitempty"`
	Source          hooks.Source      `json:"source,omitzero"`
	StartupTimeout  time.Duration     `json:"startup_timeout,omitempty"`
	CallTimeout     time.Duration     `json:"call_timeout,omitempty"`
}

// OAuthSpec is the pre-registered client an http server's OAuth authorization uses: the
// authorization code flow with PKCE for Auth oauth, the client credentials grant for Auth
// client_credentials (which needs ClientSecretFile). Scopes, when set, replace the scopes the
// server's metadata suggests; Resource, when set, must be the resource the server's protected
// resource metadata names, so a token is never obtained for another one. CallbackPort is the
// loopback port `legion harness mcp login` waits on, 0 for any free port.
type OAuthSpec struct {
	ClientID         string   `json:"client_id"`
	ClientSecretFile string   `json:"client_secret_file,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	Resource         string   `json:"resource,omitempty"`
	CallbackPort     int      `json:"callback_port,omitempty"`
}
