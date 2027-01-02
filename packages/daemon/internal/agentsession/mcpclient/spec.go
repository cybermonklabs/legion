// Package mcpclient is the harness's MCP client, on the official Go SDK: it connects to the MCP
// servers a session's extensions name, beside the executor or with the driver, lists their tools
// and calls them with the session's identity in each call's _meta, and keeps the OAuth tokens of
// the servers that need one in the harness database, where every driver reads and refreshes them.
//
// Call never sends a call twice, and no Outcome status permits a caller to send it again: a call
// that may have reached its server is may_have_run, and an error covers a call that never left this
// process, an HTTP 4xx answer, a JSON-RPC error answer, and a result that says isError, after which
// the tool did run. A server that negotiates a protocol older than MinProtocol is unavailable.
package mcpclient

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpspec"
)

// The transports a server is reached by.
const (
	TypeStdio = mcpspec.TypeStdio
	TypeHTTP  = mcpspec.TypeHTTP
)

// The ways an http server is authorized. AuthNone sends only the spec's own headers.
const (
	AuthNone              = ""
	AuthBearerFile        = "bearer_file"
	AuthOAuth             = "oauth"
	AuthClientCredentials = "client_credentials"
	AuthSession           = "session"
)

// SourceClient is the Source kind of a server an ACP client supplied in session/new (FromACP),
// beside hooks' deployment, definition and bundle kinds.
const SourceClient = "client"

// The timeouts a spec gets when it names none: Codex's own defaults of 30 seconds to start and
// initialize a server and 300 seconds for one call (codex-rs/codex-mcp/src/rmcp_client.rs:127-128).
const (
	DefaultStartupTimeout = 30 * time.Second
	DefaultCallTimeout    = 300 * time.Second
)

type ServerSpec = mcpspec.ServerSpec
type OAuthSpec = mcpspec.OAuthSpec

func startupTimeout(s ServerSpec) time.Duration {
	if s.StartupTimeout > 0 {
		return s.StartupTimeout
	}
	return DefaultStartupTimeout
}

func callTimeout(s ServerSpec) time.Duration {
	if s.CallTimeout > 0 {
		return s.CallTimeout
	}
	return DefaultCallTimeout
}

// RefusedError names every part of a servers object the harness refuses, each "<server>: <what>".
type RefusedError struct {
	Parts []string
}

func (e *RefusedError) Error() string {
	return "the harness refuses these MCP server parts: " + strings.Join(e.Parts, "; ")
}

// serverObject is one server of an .mcp.json mcpServers object, with the harness's own fields.
type serverObject struct {
	Type              string            `json:"type"`
	Command           string            `json:"command"`
	Args              []string          `json:"args"`
	Env               map[string]string `json:"env"`
	URL               string            `json:"url"`
	Headers           map[string]string `json:"headers"`
	Auth              string            `json:"auth"`
	BearerTokenFile   string            `json:"bearerTokenFile"`
	OAuth             *oauthObject      `json:"oauth"`
	Placement         string            `json:"legionPlacement"`
	StartupTimeoutSec *float64          `json:"startupTimeoutSec"`
	CallTimeoutSec    *float64          `json:"callTimeoutSec"`
}

type oauthObject struct {
	ClientID         string   `json:"clientId"`
	ClientSecretFile string   `json:"clientSecretFile"`
	Scopes           []string `json:"scopes"`
	Resource         string   `json:"resource"`
	CallbackPort     int      `json:"callbackPort"`
}

// ParseServers reads an .mcp.json mcpServers object, server name to server object, into specs
// sorted by name, each with src as its Source. Beside Claude Code's fields (type, command, args,
// env, url, headers, and oauth's clientId and callbackPort) a server object may hold the
// harness's own: legionPlacement, auth, bearerTokenFile, oauth's clientSecretFile, scopes and
// resource, startupTimeoutSec and callTimeoutSec. An oauth object with no auth means auth oauth.
// Use auth "none" for a server without OAuth or another built-in credential source.
// The whole object is refused, naming every refused part, for an unknown field, a server that is
// not exactly one of stdio and http, an http server placed beside the executor, auth on a stdio
// server, or an auth without the fields it needs. Strings are kept as they are written: a caller
// substitutes its own placeholders first.
func ParseServers(src hooks.Source, raw json.RawMessage) ([]ServerSpec, error) {
	var byName map[string]json.RawMessage
	if err := json.Unmarshal(raw, &byName); err != nil {
		return nil, &RefusedError{Parts: []string{"mcpServers: " + err.Error()}}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	slices.Sort(names)
	var specs []ServerSpec
	var refused []string
	for _, name := range names {
		s, parts := parseServer(src, name, byName[name])
		for _, p := range parts {
			refused = append(refused, name+": "+p)
		}
		if len(parts) == 0 {
			specs = append(specs, s)
		}
	}
	if len(refused) > 0 {
		return nil, &RefusedError{Parts: refused}
	}
	return specs, nil
}

func parseServer(src hooks.Source, name string, raw json.RawMessage) (ServerSpec, []string) {
	if name == "" {
		return ServerSpec{}, []string{"a server has no name"}
	}
	var o serverObject
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return ServerSpec{}, []string{err.Error()}
	}
	s := ServerSpec{
		Name: name, Type: o.Type, Command: o.Command, Args: o.Args, Env: o.Env, URL: o.URL, Headers: o.Headers,
		Auth: o.Auth, BearerTokenFile: o.BearerTokenFile, Placement: hooks.Placement(o.Placement), Source: src,
	}
	var refused []string
	if o.Auth == "none" {
		s.Auth = AuthNone
		if o.OAuth != nil {
			refused = append(refused, "auth none cannot be combined with oauth")
		}
	}
	if o.OAuth != nil {
		s.OAuth = &OAuthSpec{ClientID: o.OAuth.ClientID, ClientSecretFile: o.OAuth.ClientSecretFile, Scopes: o.OAuth.Scopes,
			Resource: o.OAuth.Resource, CallbackPort: o.OAuth.CallbackPort}
		if o.Auth == AuthNone {
			s.Auth = AuthOAuth
		}
	}
	if s.Type == "" {
		switch {
		case s.Command != "":
			s.Type = TypeStdio
		case s.URL != "":
			s.Type = TypeHTTP
		}
	}
	for _, t := range []struct {
		field string
		sec   *float64
		into  *time.Duration
	}{{"startupTimeoutSec", o.StartupTimeoutSec, &s.StartupTimeout}, {"callTimeoutSec", o.CallTimeoutSec, &s.CallTimeout}} {
		if t.sec == nil {
			continue
		}
		if *t.sec <= 0 {
			refused = append(refused, fmt.Sprintf("%s %v is not a positive number of seconds", t.field, *t.sec))
			continue
		}
		*t.into = time.Duration(*t.sec * float64(time.Second))
	}
	refused = append(refused, serverProblems(s)...)
	if len(refused) == 0 {
		s.Placement = placement(s)
	}
	return s, refused
}

// serverProblems is every reason the harness cannot run s as it stands.
func serverProblems(s ServerSpec) []string {
	var p []string
	switch s.Type {
	case TypeStdio:
		if s.Command == "" {
			p = append(p, "a stdio server needs command")
		}
		if s.URL != "" || len(s.Headers) > 0 {
			p = append(p, "a stdio server takes no url or headers")
		}
		if s.Auth != AuthNone || s.BearerTokenFile != "" || s.OAuth != nil {
			p = append(p, "a stdio server takes no auth: it reads its credentials from its env")
		}
		switch s.Placement {
		case "", hooks.PlacementExecutor, hooks.PlacementDriver:
		default:
			p = append(p, fmt.Sprintf("legionPlacement %q is neither executor nor driver", s.Placement))
		}
	case TypeHTTP:
		if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			p = append(p, fmt.Sprintf("url %q is not an http or https URL", s.URL))
		}
		if s.Command != "" || len(s.Args) > 0 || len(s.Env) > 0 {
			p = append(p, "an http server takes no command, args or env")
		}
		if s.Placement != "" && s.Placement != hooks.PlacementDriver {
			p = append(p, fmt.Sprintf("legionPlacement %q: an http server runs with the driver", s.Placement))
		}
		p = append(p, authProblems(s)...)
	case "":
		p = append(p, "neither command nor url")
	default:
		p = append(p, fmt.Sprintf("type %q is neither stdio nor http", s.Type))
	}
	return p
}

func authProblems(s ServerSpec) []string {
	var p []string
	spelled := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.Headers)) {
		canonical := http.CanonicalHeaderKey(name)
		if other, twice := spelled[canonical]; twice {
			p = append(p, fmt.Sprintf("headers %s and %s name one header", other, name))
		}
		spelled[canonical] = name
		if transportHeader(canonical) {
			p = append(p, fmt.Sprintf("header %s is one the MCP transport sets", name))
		}
		if canonical == "Authorization" && s.Auth != AuthNone {
			p = append(p, fmt.Sprintf("auth %s sets the Authorization header, which headers also set", s.Auth))
		}
	}
	if s.BearerTokenFile != "" && s.Auth != AuthBearerFile {
		p = append(p, "bearerTokenFile needs auth bearer_file")
	}
	if s.OAuth != nil && s.Auth != AuthOAuth && s.Auth != AuthClientCredentials {
		p = append(p, "oauth needs auth oauth or client_credentials")
	}
	switch s.Auth {
	case AuthNone, AuthSession:
	case AuthBearerFile:
		if s.BearerTokenFile == "" {
			p = append(p, "auth bearer_file needs bearerTokenFile")
		}
	case AuthOAuth:
		if s.OAuth == nil || s.OAuth.ClientID == "" {
			p = append(p, "auth oauth needs oauth.clientId")
		}
	case AuthClientCredentials:
		if s.OAuth == nil || s.OAuth.ClientID == "" || s.OAuth.ClientSecretFile == "" {
			p = append(p, "auth client_credentials needs oauth.clientId and oauth.clientSecretFile")
		}
	default:
		p = append(p, fmt.Sprintf("auth %q is none of bearer_file, oauth, client_credentials and session", s.Auth))
	}
	if s.OAuth != nil && (s.OAuth.CallbackPort < 0 || s.OAuth.CallbackPort > 65535) {
		p = append(p, fmt.Sprintf("oauth.callbackPort %d is no port", s.OAuth.CallbackPort))
	}
	return p
}

// transportHeader reports whether the Streamable HTTP transport sets the header named canonical
// itself, so a spec's value would replace it or be replaced.
func transportHeader(canonical string) bool {
	switch canonical {
	case "Accept", "Content-Length", "Content-Type", "Host", "Last-Event-Id", "Transfer-Encoding":
		return true
	}
	return strings.HasPrefix(canonical, "Mcp-")
}

// placement is where s runs: an http server always with the driver, a stdio server beside the
// executor unless it says driver.
func placement(s ServerSpec) hooks.Placement {
	if s.Type == TypeHTTP || s.Placement == hooks.PlacementDriver {
		return hooks.PlacementDriver
	}
	return hooks.PlacementExecutor
}
