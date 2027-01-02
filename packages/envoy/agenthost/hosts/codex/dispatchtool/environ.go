package dispatchtool

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentsession"
)

const defaultPath = "/usr/local/bin:/usr/bin:/bin"

var credentialPaths = map[string]bool{
	"AGENT_SECRETS_DEVICE_LOGIN_FILE":         true,
	"AGENT_SECRETS_KEY_DIR":                   true,
	"AGENT_SECRETS_MACHINE_TOKEN_FILE":        true,
	"AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE": true,
	"AGENT_SECRETS_SIGNIN_DIR":                false,
	"CIPHER_TOKEN_FILE":                       true,
	"DISPATCH_BROKER_DPOP_KEY_FILE":           false,
	"DISPATCH_BROKER_TOKEN_FILE":              false,
	"DISPATCH_STATE_DIR":                      false,
	"DISPATCH_TOKEN_FILE":                     false,
	"ENVOY_TOKEN_FILE":                        false,
	"HOME":                                    false,
	"NODE_EXTRA_CA_CERTS":                     false,
	"SSL_CERT_DIR":                            false,
	"SSL_CERT_FILE":                           false,
	"XDG_STATE_HOME":                          false,
}

var sessionVariables = append(agentsession.SessionVariables(""),
	agentsession.SocketVar, agentsession.SocketKindVar, "CLAUDE_SESSION_ID")

type environment struct {
	names  []string
	values map[string]string
}

func parseEnviron(environ []string) environment {
	env := environment{values: map[string]string{}}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		env.set(name, value)
	}
	return env
}

func (e *environment) set(name, value string) {
	if _, ok := e.values[name]; !ok {
		e.names = append(e.names, name)
	}
	e.values[name] = value
}

func (e *environment) unset(name string) {
	if _, ok := e.values[name]; ok {
		delete(e.values, name)
		e.names = slices.DeleteFunc(e.names, func(other string) bool { return other == name })
	}
}

func (e environment) get(name string) string { return e.values[name] }

func (e environment) list() []string {
	list := make([]string, 0, len(e.names))
	for _, name := range e.names {
		list = append(list, name+"="+e.values[name])
	}
	return list
}

func (r Runner) childEnviron(thread string) []string {
	own := parseEnviron(r.Environ)
	env := parseEnviron(r.Environ)
	for name, trims := range credentialPaths {
		value, ok := own.values[name]
		if !ok {
			continue
		}
		path := value
		if trims {
			path = strings.TrimSpace(value)
		}
		if path == "" {
			continue
		}
		if absolute, err := filepath.Abs(path); err == nil {
			env.set(name, absolute)
		}
	}
	for _, name := range sessionVariables {
		env.unset(name)
	}
	env.set("PATH", absolutePath(own.get("PATH")))
	env.set("CODEX_HOME", r.codexHome(own))
	env.set(agentsession.CodexThreadVar, thread)
	env.set("DISPATCH_HOST", "codex")
	if r.ConfigFile != "" {
		env.set("ENVOY_CONFIG_FILE", r.ConfigFile)
	}
	return env.list()
}

func absolutePath(path string) string {
	var entries []string
	for _, entry := range filepath.SplitList(path) {
		if filepath.IsAbs(entry) {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return defaultPath
	}
	return strings.Join(entries, string(os.PathListSeparator))
}

func (r Runner) codexHome(own environment) string {
	if r.Home != "" {
		return r.Home
	}
	if home := own.get("CODEX_HOME"); home != "" {
		return home
	}
	return filepath.Join(homeDir(own), ".codex")
}

func homeDir(own environment) string {
	if home := own.get("HOME"); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return home
}
