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
	Name, Type      string
	Command         string
	Args            []string
	Env             map[string]string
	URL             string
	Headers         map[string]string
	Auth            string
	BearerTokenFile string
	OAuth           *OAuthSpec
	Placement       hooks.Placement
	Source          hooks.Source
	StartupTimeout  time.Duration
	CallTimeout     time.Duration
}

// OAuthSpec is the pre-registered client an http server's OAuth authorization uses: the
// authorization code flow with PKCE for Auth oauth, the client credentials grant for Auth
// client_credentials (which needs ClientSecretFile). Scopes, when set, replace the scopes the
// server's metadata suggests; Resource, when set, must be the resource the server's protected
// resource metadata names, so a token is never obtained for another one. CallbackPort is the
// loopback port `legion harness mcp login` waits on, 0 for any free port.
type OAuthSpec struct {
	ClientID         string
	ClientSecretFile string
	Scopes           []string
	Resource         string
	CallbackPort     int
}
