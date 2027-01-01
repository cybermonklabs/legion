package tmux

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const legionPrefix = "LEGION_"

var tmuxServerVariables = []string{"TMUX", "TMUX_PANE"}

var gitIdentityNames = runtime.GitIdentity{}.Env()

func resolveLeakCheck(environ []string) (string, error) {
	return leakguard.New(leakguard.Options{Env: environ}).Resolve()
}

func readProviderKeyNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("tmux runtime: read the provider-env directory: %w", err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !runtime.IsEnvName(name) {
			return nil, fmt.Errorf("tmux runtime: provider-env entry %q is not named for an environment variable", name)
		}
		names = append(names, name)
	}
	return names, nil
}

func everyPaneCarries(environ []string, account paneuser.Account, dispatchConfigured, broker bool) map[string]bool {
	carries := map[string]bool{}
	for name := range PaneUserEnvironment(environ, account) {
		carries[name] = true
	}
	for _, name := range slices.Concat(VariablesTheRuntimeSets, EmptiedGHVariables) {
		carries[name] = true
	}
	if !dispatchConfigured {
		delete(carries, "DISPATCH_URL")
		delete(carries, "DISPATCH_TOKEN_FILE")
	}
	if broker {
		for _, name := range paneBrokerNames {
			carries[name] = true
		}
	}
	return carries
}

func CheckOperatorNames(environ []string, account paneuser.Account, paneEnv map[string]string, providerKeys []string, dispatchConfigured, broker bool) error {
	carries := everyPaneCarries(environ, account, dispatchConfigured, broker)
	carried := func(name string) bool { return carries[name] || sudoSets(name, account) }
	for _, name := range providerKeys {
		switch why := runtime.PaneVariableRefusal(name, ""); {
		case why != "":
			return fmt.Errorf("tmux runtime: provider key %s: %s", name, why)
		case githubSessionOwned[name]:
			return fmt.Errorf("tmux runtime: provider key %s belongs to the Cipher GitHub session", name)
		case carried(name):
			return fmt.Errorf("tmux runtime: provider key %s is a variable every pane already carries", name)
		case launcherOwned[name]:
			return fmt.Errorf("tmux runtime: provider key %s is one only a pod's launcher sets, which no pane is told", name)
		case carried(name + "_FILE"):
			return fmt.Errorf("tmux runtime: provider key %s would not reach OMP: every pane carries %s_FILE", name, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(paneEnv)) {
		_, isIdentity := gitIdentityNames[name]
		why := runtime.PaneVariableRefusal(name, paneEnv[name])
		switch {
		case !runtime.IsEnvName(name):
			return fmt.Errorf("tmux runtime: pane variable %q is not an environment variable name", name)
		case why != "" && theRuntimeSets(name, account, broker):
			return fmt.Errorf("tmux runtime: pane variable %s: %s", name, why)
		case theRuntimeSets(name, account, broker):
			return fmt.Errorf("tmux runtime: pane variable %s is one the runtime sets on every pane itself", name)
		case githubSessionOwned[name]:
			return fmt.Errorf("tmux runtime: pane variable %s belongs to the Cipher GitHub session", name)
		case launcherOwned[name]:
			return fmt.Errorf("tmux runtime: pane variable %s is one only a pod's launcher sets, which no pane is told", name)
		case isIdentity:
			return fmt.Errorf("tmux runtime: pane variable %s is part of the git identity each launch sets for its role", name)
		case runtime.HoldsSecretValue(name):
			return fmt.Errorf("tmux runtime: pane variable %s is credential-shaped: a secret reaches a pane as a file (provider_keys), never as a value", name)
		case why != "":
			return fmt.Errorf("tmux runtime: pane variable %s: %s", name, why)
		}
		for _, key := range providerKeys {
			if name == key || name == key+"_FILE" {
				return fmt.Errorf("tmux runtime: pane variable %s would keep provider key %s from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries", name, key)
			}
		}
	}
	return nil
}

func theRuntimeSets(name string, account paneuser.Account, broker bool) bool {
	if runtimeOwned[name] || controllerOwned[name] || sudoSets(name, account) || (broker && slices.Contains(paneBrokerNames, name)) {
		return true
	}
	return account != (paneuser.Account{}) && slices.Contains(paneUserAccountNames, name)
}

var variablesTheRuntimeRemoves = []func(name, value string) bool{
	func(name, _ string) bool { return runtime.IsSecretLikeName(name) },
	func(name, _ string) bool { return strings.HasPrefix(name, legionPrefix) },
	named(runtime.PostgresNames),
	named(runtime.SessionIdentityNames),
	named(machineIdentityNames),
	named(runtime.GitConfigurationNames),
	prefixed(runtime.GitConfigurationPrefixes),
	named(tmuxServerVariables),
	func(name, value string) bool { return runtime.PaneVariableRefusal(name, value) != "" },
}

var machineIdentityNames = []string{"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_AUDIENCE", "AGENT_SECRETS_POOL_ACCOUNT", "AGENT_SECRETS_POOL_AUDIENCE"}

func named(list []string) func(name, value string) bool {
	return func(name, _ string) bool { return slices.Contains(list, name) }
}

func prefixed(prefixes []string) func(name, value string) bool {
	return func(name, _ string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	}
}

func legionOwns(name, value string) bool {
	for _, owns := range variablesTheRuntimeRemoves {
		if owns(name, value) {
			return true
		}
	}
	if runtimeOwned[name] || controllerOwned[name] || composed[name] {
		return true
	}
	_, identity := gitIdentityNames[name]
	return identity
}

func PaneEnvironment(environ []string, stateDir string) map[string]string {
	env := make(map[string]string, len(environ))
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || legionOwns(name, value) {
			continue
		}
		env[name] = value
	}
	return env
}

var daemonAccountNames = []string{
	"TMPDIR", "MAIL", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK",
	"GOCACHE", "GOMODCACHE", "BUN_INSTALL_CACHE_DIR",
}

const xdgPrefix = "XDG_"

var paneUserAccountNames = []string{"HOME", "USER", "LOGNAME"}

const sudoPrefix = "SUDO_"

func sudoSets(name string, account paneuser.Account) bool {
	return account != (paneuser.Account{}) && strings.HasPrefix(name, sudoPrefix)
}

func PaneUserEnvironment(environ []string, account paneuser.Account) map[string]string {
	env := PaneEnvironment(environ, "")
	if account == (paneuser.Account{}) {
		return env
	}
	for _, name := range daemonAccountNames {
		delete(env, name)
	}
	for name := range env {
		if strings.HasPrefix(name, xdgPrefix) {
			delete(env, name)
		}
	}
	env["HOME"], env["USER"], env["LOGNAME"] = account.Home, account.Name, account.Name
	return env
}

var modelEndpointNames = []string{"ANTHROPIC_BASE_URL"}

func modelHostsPastTheAirlock(env, operatorEnv map[string]string, environ []string) {
	if len(runtime.AirlockProxy(environ)) == 0 {
		return
	}
	for _, name := range modelEndpointNames {
		value, set := operatorEnv[name]
		if !set {
			value = env[name]
		}
		endpoint, err := url.Parse(value)
		if err != nil || endpoint.Hostname() == "" {
			continue
		}
		for _, bypass := range []string{"NO_PROXY", "no_proxy"} {
			if !slices.Contains(strings.Split(env[bypass], ","), endpoint.Hostname()) {
				env[bypass] = strings.TrimPrefix(env[bypass]+","+endpoint.Hostname(), ",")
			}
		}
	}
}

func daemonClientEnvironment(paneEnv map[string]string, environ []string) []string {
	env := make(map[string]string, len(paneEnv))
	maps.Copy(env, paneEnv)
	for _, name := range paneUserAccountNames {
		delete(env, name)
	}
	for _, entry := range environ {
		if name, value, ok := strings.Cut(entry, "="); ok && slices.Contains(paneUserAccountNames, name) {
			env[name] = value
		}
	}
	entries := make([]string, 0, len(env))
	for name, value := range env {
		entries = append(entries, name+"="+value)
	}
	slices.Sort(entries)
	return entries
}

var VariablesTheRuntimeSets = func() []string {
	names := map[string]bool{leakguard.CheckVar: true, runtime.ClaudeConfigDirVariable: true, runtime.SessionExclusiveVariable: true}
	for _, set := range []map[string]bool{runtimeOwned, controllerOwned, composed} {
		maps.Copy(names, set)
	}
	for name := range gitIdentityNames {
		names[name] = true
	}
	for _, name := range runtime.ClaudeDisabledFeatures {
		names[name] = true
	}
	for _, name := range EmptiedGHVariables {
		delete(names, name)
	}
	return slices.Sorted(maps.Keys(names))
}()

const cStyleEscapes, cStyleBytes = "rbavf", "\r\b\a\v\f"

func valueEscape(raw string, i int) (c byte, width int, ok bool) {
	if i+3 < len(raw) && raw[i+1] == '\\' && raw[i+2] == '$' {
		if next := raw[i+3]; next >= 'a' && next <= 'z' || next >= 'A' && next <= 'Z' || next == '_' || next == '{' {
			return '$', 3, true
		}
	}
	if i+1 >= len(raw) {
		return 0, 0, false
	}
	switch next := raw[i+1]; {
	case next == '$' || next == '`' || next == '"' || next == '\\':
		return next, 2, true
	case strings.IndexByte(cStyleEscapes, next) >= 0:
		return cStyleBytes[strings.IndexByte(cStyleEscapes, next)], 2, true
	case i+3 < len(raw) && next >= '0' && next <= '3':
		parsed, err := strconv.ParseUint(raw[i+1:i+4], 8, 8)
		if err != nil {
			return 0, 0, false
		}
		c = byte(parsed)
		if c == 0 || c == '\t' || c == '\n' || c >= ' ' && c <= '~' || strings.IndexByte(cStyleBytes, c) >= 0 {
			return 0, 0, false
		}
		return c, 4, true
	}
	return 0, 0, false
}

type envEntry struct{ name, value string }

type envTableContents struct {
	entries []envEntry
	markers []string
}

func parseShellEnvironment(dump string, table envTable) (envTableContents, error) {
	contents := envTableContents{entries: []envEntry{}, markers: []string{}}
	fail := func(offset int, what string) (envTableContents, error) {
		return envTableContents{}, fmt.Errorf("tmux show-environment -s (%s): %s at byte %d, cannot read the table", table, what, offset)
	}
	i := 0
	for i < len(dump) {
		lineEnd := strings.IndexByte(dump[i:], '\n')
		line := dump[i:]
		if lineEnd >= 0 {
			lineEnd += i
			line = dump[i:lineEnd]
		}
		if strings.HasPrefix(line, "unset ") && !strings.Contains(line, "=") {
			if lineEnd < 0 || !strings.HasSuffix(line, ";") || line == "unset ;" {
				return fail(i, "malformed unset marker")
			}
			contents.markers = append(contents.markers, strings.TrimSuffix(strings.TrimPrefix(line, "unset "), ";"))
			i = lineEnd + 1
			continue
		}
		eq := strings.IndexByte(dump[i:], '=')
		if eq >= 0 {
			eq += i
		}
		if eq < 0 || eq == i || (lineEnd >= 0 && lineEnd < eq) {
			return fail(i, "expected NAME=")
		}
		name := dump[i:eq]
		if eq+1 >= len(dump) || dump[eq+1] != '"' {
			return fail(eq+1, "expected `\"` after NAME=")
		}
		start := eq + 2
		j, removed := start, 0
		for {
			if j >= len(dump) {
				return fail(j, "unterminated value")
			}
			if dump[j] == '\\' {
				_, width, ok := valueEscape(dump, j)
				if !ok {
					return fail(j, "unknown escape in value")
				}
				removed += width - 1
				j += width
				continue
			}
			if dump[j] == '$' {
				return fail(j, "unescaped `$` in value")
			}
			if dump[j] == '"' {
				break
			}
			j++
		}
		trailer := "\"; export " + name + ";\n"
		if !strings.HasPrefix(dump[j:], trailer) {
			return fail(j, "expected `\"; export NAME;` closing the entry")
		}
		contents.entries = append(contents.entries, envEntry{name, unescapeShellValue(dump[start:j], removed)})
		i = j + len(trailer)
	}
	return contents, nil
}

func unescapeShellValue(raw string, removed int) string {
	if removed == 0 {
		return raw
	}
	var value strings.Builder
	value.Grow(len(raw) - removed)
	for i := 0; i < len(raw); {
		if raw[i] != '\\' {
			value.WriteByte(raw[i])
			i++
			continue
		}
		c, width, _ := valueEscape(raw, i)
		value.WriteByte(c)
		i += width
	}
	return value.String()
}
