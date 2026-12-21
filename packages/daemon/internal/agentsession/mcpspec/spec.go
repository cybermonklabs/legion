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

// ServerSpec is one MCP server of a session's extensions. An HTTP server can carry credentials in
// Headers. A stdio server is started from Command and gets only Env in its environment.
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

// OAuthSpec names a pre-registered client. CallbackPort is 0 when the login can bind any free port.
type OAuthSpec struct {
	ClientID         string
	ClientSecretFile string
	Scopes           []string
	Resource         string
	CallbackPort     int
}
