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

func everyPaneCarries(environ []string, account paneuser.Account, dispatchConfigured bool) map[string]bool {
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
	return carries
}

// CheckOperatorNames is the one rule the daemon's boot and `legion config check` run over the
// names an operator gave a tmux deployment: the provider keys (`provider_keys`, which the daemon
// materializes into the provider-env directory the runtime reads) and the pane variables
// (`runtime.tmux.pane_env`, Options.PaneEnv). The daemon runs it from its own boot reads, so a
// check refuses what boot refuses, in the same words, before an operator starts a daemon that
// will not start; the runtime runs it again at construction, over the names it read from the
// directory itself. environ is the daemon's own environment and account the Unix user the panes
// run as, the zero Account being no pane user.
//
// A provider key must name a variable no pane already carries (everyPaneCarries, and under a pane
// user every name the sudo of a pane's own command sets there, sudoSets), and whose `<NAME>_FILE`
// pointer no pane carries either: the shim refuses to start over a key its own environment names,
// an empty value included, and skips without a word a key whose pointer it holds
// (internal/shim/config.go:59-98), so either would open panes whose Oh My Pi lacks the key.
// A name only a pod's launcher sets (launcherOwned) is refused too: the shim would export it into
// the agent's environment, where the pane's guard reads it.
// A name runtime.PaneVariableRefusal refuses is refused with that function's reason first, since
// the shim exports a provider key into the agent's environment, where it acts as the pane
// variable of that name, and that reason says what the name does rather than who sets it. A
// credential-shaped name in the daemon's own environment reaches no pane (PaneEnvironment drops
// it), so a provider key of that name is no collision and is refused nowhere.
//
// A pane variable may not change what a pane is told by anything but the operator: a name the
// runtime sets on a tree or controller pane itself, and under a pane user the three of that
// user's account the runtime sets on every pane and every name the sudo of a pane's own command
// sets there (theRuntimeSets, PaneUserEnvironment, sudoSets), a name only a pod's launcher sets
// (launcherOwned), the git identity each launch sets for its role
// (runtime.GitIdentity.Env), a credential-shaped name, since a secret reaches a pane as a file
// and never as a value on tmux's command line, every variable runtime.PaneVariableRefusal
// refuses, and a provider key or its pointer, which the shim would then refuse to start over or
// skip. It reads runtimeOwned and controllerOwned and not the composed names (composed), which
// the operator may set because the runtime writes this launch's share into the value the
// operator wrote rather than over it. PATH is the operator's to set here: a pane's own command
// exports it (shimShellCommand), and boot holds it to the launcher directory first (daemon's
// readTmux, CheckLauncherFirst).
//
// The loader refuses what it can see without a runtime, in its own words (config's readPaneEnv
// and checkTmuxProviderKeyNames); this refuses that again and the rest. A refusal names the
// variable and why, never its value.
func CheckOperatorNames(environ []string, account paneuser.Account, paneEnv map[string]string, providerKeys []string, dispatchConfigured bool) error {
	carries := everyPaneCarries(environ, account, dispatchConfigured)
	carried := func(name string) bool { return carries[name] || sudoSets(name, account) }
	for _, name := range providerKeys {
		switch why := runtime.PaneVariableRefusal(name, ""); {
		case why != "":
			return fmt.Errorf("tmux runtime: provider key %s: %s", name, why)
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
		case why != "" && theRuntimeSets(name, account):
			return fmt.Errorf("tmux runtime: pane variable %s: %s", name, why)
		case theRuntimeSets(name, account):
			return fmt.Errorf("tmux runtime: pane variable %s is one the runtime sets on every pane itself", name)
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

func theRuntimeSets(name string, account paneuser.Account) bool {
	if runtimeOwned[name] || controllerOwned[name] || sudoSets(name, account) {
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

// PaneEnvironment is the environment every pane of the daemon inherits beneath its -e pairs,
// which the scrub settles the private server's tables on (ScrubServerEnvironment): the daemon's
// own environment (environ, the `os.Environ()` form this process was started with) less the
// names Legion owns (legionOwns), and nothing else. A boot probe that must see what a pane sees
// runs under it too.
//
// What is left is the operator's: their HOME, their XDG base directories, their locale, their
// proxy policy, their PATH and every variable of their own that Legion neither reads nor needs.
// PaneEnvironment moves no XDG directory and puts nothing in front of PATH: the launch exports a
// PATH of its own, the launcher directory first (launchPath), and the operator leads their own
// PATH with that directory, since boot refuses one that does not.
//
// stateDir is the daemon's state directory. Nothing of the environment is made from it any more.
// The parameter stays because the skill-scenario rig calls this function against older checkouts
// of this module as well as this one (packages/pi-legion/scripts/skill-scenarios/daemon-pane.go).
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

var daemonAccountNames = []string{"TMPDIR", "MAIL", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK"}

const xdgPrefix = "XDG_"

var paneUserAccountNames = []string{"HOME", "USER", "LOGNAME"}

const sudoPrefix = "SUDO_"

func sudoSets(name string, account paneuser.Account) bool {
	return account != (paneuser.Account{}) && strings.HasPrefix(name, sudoPrefix)
}

// PaneUserEnvironment is the environment a pane gets under a deployment whose panes run as a Unix
// user of their own: PaneEnvironment less the names of the daemon's own account
// (daemonAccountNames and every XDG_*), with account's home, name and name again as HOME, USER
// and LOGNAME (paneUserAccountNames) — the three `sudo -H -u` gives the pane's own process
// anyway, written here so that every reader of what a pane carries reads the same three
// (everyPaneCarries, CheckOperatorNames). The zero Account is a deployment with no pane user,
// and answers exactly PaneEnvironment, as the zero Modes is the modes every writer has always
// written (paneuser.ModesFor).
//
// Each helper the daemon runs as the pane user is given it with `runtime.tmux.pane_env` over it
// (internal/daemon's paneUserHelperEnvironment), as a pane is, so the pane and the helper hold one
// environment; and it is what the scrub puts on the private server's environment tables, where
// every pane opened afterwards inherits it beneath its -e pairs. The daemon's own tmux clients run
// under it less those three (daemonClientEnvironment): they are the daemon's own processes, not
// the pane's.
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

// VariablesTheRuntimeSets is the variables the tmux runtime gives a pane a value of its own from
// its own sets, one row of the `runtime.tmux` table of docs/deployment.md each. It is the runtime's
// own sets read here rather than written out a second time: the names of a tree pane
// (runtimeOwned), of the controller's (controllerOwned), the one the operator begins and the
// runtime finishes (composed), the git identity each launch sets for its role (gitIdentityNames),
// the shared public leak check the daemon resolves for each launch (leakguard.CheckVar), the
// configuration directory and turned-off features of a Claude Code pane and the variable that
// holds a resumed Oh My Pi pane to its session — each less the gh names it sets to the empty
// value, which are their own rows (EmptiedGHVariables). The table's other rows of a variable a
// pane is told are not here: PATH, which the pane's own command exports (shimShellCommand), every
// other name a launch spec carries and each launch secret's `<NAME>_FILE` pointer, which the list
// internal/daemon holds to the daemon's builders names (testdata/launch_spec_names.txt), and,
// under a pane user, HOME, USER and LOGNAME (paneUserAccountNames) and the SUDO_* the sudo of the
// pane's own command sets.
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
