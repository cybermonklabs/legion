package tmux

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// legionPrefix begins every variable Legion names itself: the ones a runtime tells a pane
// (runtimeOwned), the pointers to the secrets a launch hands it, and the settings an operator
// gives the daemon's own process. No pane inherits one from the daemon's environment
// (PaneEnvironment), whatever Legion does with the name: a LEGION_* value the daemon was started
// with — an outer pane's, or its unit's own — would otherwise tell a pane it is another claim, or
// point it at another deployment's state.
const legionPrefix = "LEGION_"

// tmuxServerVariables are the two variables tmux sets in a pane: the server a client talks to and
// the pane it runs in. The daemon's own name its private server, which no pane may drive, and the
// pane tmux opens is told its own by tmux itself, so no pane inherits either (PaneEnvironment).
var tmuxServerVariables = []string{"TMUX", "TMUX_PANE"}

// gitIdentityNames are the six variables that make a process commit as a role
// (runtime.GitIdentity.Env). Each launch sets its own, so an operator may set none of them
// (CheckOperatorNames) and a pane inherits none of the daemon's (PaneEnvironment).
var gitIdentityNames = runtime.GitIdentity{}.Env()

// resolveLeakCheck is the shared public leak check of the machine this daemon runs on, found the
// way the check itself says to find it and in the daemon's own environment (Options.Environ, the
// `os.Environ()` form this process was started with): PUBLIC_LEAK_CHECK, then
// public-leak-check.sh on PATH, then the pointer file under the configuration home. It is the
// guard's own resolution (leakguard's Resolve) rather than a second copy of those three places,
// and it is given the daemon's environment through the one seam the guard has for a caller that
// holds its own (leakguard.Options.Env).
//
// The daemon resolves it once per launch, in its own environment, and tells the pane the answer
// (panePairs). A launch resolves again rather than reading an answer taken at boot: the check is
// installed, moved and republished on an operator's machine while the daemon runs, and the pane
// is told where it is now. A pane that resolved for itself would read its own PATH and its own
// configuration home, which are the operator's own and need hold no check of this machine's at
// all, and the operator's PUBLIC_LEAK_CHECK, which names the check of the machine rather than of
// the deployment.
//
// A machine that carries none answers an error, which is no launch failure (the launch says what
// the pane is then told). Legion installs none there: the pinned install is a pod's, which the
// pod's launcher makes from the check the daemon reads at the worker image's pin and pushes to
// it. So the cure is the check's own installer, on the machine the daemon runs on.
func resolveLeakCheck(environ []string) (string, error) {
	return leakguard.New(leakguard.Options{Env: environ}).Resolve()
}

// readProviderKeyNames is the key names in the provider-env directory, which the runtime reads
// once at construction — boot, before any pane. Every entry must be a regular file named for an
// environment variable; which of those names a pane may be given is CheckOperatorNames's, the one
// rule the runtime and the daemon's boot both run.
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

// everyPaneCarries is every name a pane of this daemon holds whatever the operator writes: the
// daemon's own environment a pane inherits (PaneUserEnvironment of environ, stateDir and the
// account the panes run as) and the names the runtime gives a pane a value of its own
// (VariablesTheRuntimeSets, and the gh names it sets to the empty value,
// VariablesTheRuntimeEmpties — the lists the deployment guide's `runtime.tmux` table is written
// from, read here rather than written out a second time). Under a pane user the names of the
// daemon's own account are not among them and the pane's HOME, USER and LOGNAME are the pane
// user's, which is exactly what that environment answers.
//
// DISPATCH_URL and DISPATCH_TOKEN_FILE are the runtime's only where the deployment configured
// Dispatch (dispatchConfigured): a daemon with no dispatch_url tells a pane neither, so neither
// is a name every pane carries.
func everyPaneCarries(environ []string, stateDir string, account paneuser.Account, dispatchConfigured bool) map[string]bool {
	carries := map[string]bool{}
	for name := range PaneUserEnvironment(environ, stateDir, account) {
		carries[name] = true
	}
	for _, name := range slices.Concat(VariablesTheRuntimeSets, VariablesTheRuntimeEmpties) {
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
// directory itself. environ is the daemon's own environment, stateDir its state directory and
// account the Unix user the panes run as, the zero Account being no pane user.
//
// A provider key must name a variable no pane already carries (everyPaneCarries), and whose
// `<NAME>_FILE` pointer no pane carries either: the shim refuses to start over a key its own
// environment names, an empty value included, and skips without a word a key whose pointer it
// holds (internal/shim/config.go:59-98), so either would open panes whose Oh My Pi lacks the key.
// A name runtime.PaneVariableRefusal refuses is refused with that function's reason first, since
// the shim exports a provider key into the agent's environment, where it acts as the pane
// variable of that name, and that reason says what the name does rather than who sets it. A
// credential-shaped name in the daemon's own environment reaches no pane (PaneEnvironment drops
// it), so a provider key of that name is no collision and is refused nowhere.
//
// A pane variable may not change what a pane is told by anything but the operator: a name the
// runtime sets on a tree or controller pane itself, the git identity each launch sets for its
// role (runtime.GitIdentity.Env), a credential-shaped name, since a secret reaches a pane as a
// file and never as a value on tmux's command line, every variable runtime.PaneVariableRefusal
// refuses, and a provider key or its pointer, which the shim would then refuse to start over or
// skip. It reads runtimeOwned and controllerOwned and not the composed names (composed), which
// the operator may set because the runtime writes this launch's share into the value the operator
// wrote rather than over it. PATH is the operator's to set here: a pane's own command exports it
// (shimShellCommand), and boot holds it to the launcher directory first (daemon's readTmux,
// CheckLauncherFirst).
//
// The loader refuses what it can see without a runtime, in its own words (config's readPaneEnv
// and checkTmuxProviderKeyNames); this refuses that again and the rest. A refusal names the
// variable and why, never its value.
func CheckOperatorNames(environ []string, stateDir string, account paneuser.Account, paneEnv map[string]string, providerKeys []string, dispatchConfigured bool) error {
	carries := everyPaneCarries(environ, stateDir, account, dispatchConfigured)
	for _, name := range providerKeys {
		switch why := runtime.PaneVariableRefusal(name, ""); {
		case why != "":
			return fmt.Errorf("tmux runtime: provider key %s: %s", name, why)
		case carries[name]:
			return fmt.Errorf("tmux runtime: provider key %s is a variable every pane already carries", name)
		case carries[name+"_FILE"]:
			return fmt.Errorf("tmux runtime: provider key %s would not reach OMP: every pane carries %s_FILE", name, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(paneEnv)) {
		_, isIdentity := gitIdentityNames[name]
		why := runtime.PaneVariableRefusal(name, paneEnv[name])
		switch {
		case !runtime.IsEnvName(name):
			return fmt.Errorf("tmux runtime: pane variable %q is not an environment variable name", name)
		case runtimeOwned[name] || controllerOwned[name]:
			return fmt.Errorf("tmux runtime: pane variable %s is one the runtime sets on every pane itself", name)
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

// legionOwns reports whether name, which the daemon's own environment sets to value, is Legion's
// rather than the operator's, so no pane inherits it (PaneEnvironment). The classes, each with
// its row in the deployment guide's `runtime.tmux` table (VariablesTheRuntimeSets,
// VariablesTheRuntimeEmpties, VariablesTheRuntimeRemoves, which are these same lists):
//
//   - a credential-shaped name, a `_FILE` pointer of one included, so a provider key the operator
//     exported in the daemon's shell reaches no pane by inheritance;
//   - a value carrying a URL with a password, which the daemon's database URL is;
//   - every LEGION_* name (legionPrefix);
//   - the PG* names the daemon's database connection reads (runtime.PostgresNames);
//   - every name an operator may not write into a pane either (runtime.PaneVariableRefusal with
//     the value, which covers the names that place a session, the Claude Code names, the resumed
//     pane's OMP_SESSION_EXCLUSIVE, the role identities and the launch secrets' pointers);
//   - the names a runtime tells a pane itself (runtimeOwned, controllerOwned, composed) and the
//     git identity each launch sets (gitIdentityNames), since the launch sets its own;
//   - the private server and the pane the daemon's own tmux client talks to
//     (tmuxServerVariables);
//   - the names of another agent's session and git's environment configuration
//     (runtime.SessionIdentityNames, runtime.GitConfigurationNames and
//     runtime.GitConfigurationPrefixes), which would make a pane register as that session or
//     commit under that configuration.
func legionOwns(name, value string) bool {
	switch {
	case runtime.IsSecretLikeName(name),
		strings.HasPrefix(name, legionPrefix),
		slices.Contains(runtime.PostgresNames, name),
		slices.Contains(runtime.SessionIdentityNames, name),
		slices.Contains(runtime.GitConfigurationNames, name),
		slices.Contains(tmuxServerVariables, name),
		runtimeOwned[name] || controllerOwned[name] || composed[name],
		runtime.PaneVariableRefusal(name, value) != "":
		return true
	}
	for _, prefix := range runtime.GitConfigurationPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	_, identity := gitIdentityNames[name]
	return identity
}

// PaneEnvironment is the environment the daemon's private tmux server is forked under, every tmux
// command runs with, and every pane therefore inherits beneath its -e pairs: the daemon's own
// environment (environ, the `os.Environ()` form this process was started with) less the names
// Legion owns (legionOwns), and nothing else. A boot probe that must see what a pane sees runs
// under it too.
//
// What is left is the operator's: their HOME, their XDG base directories, their locale, their
// proxy policy, their PATH and every variable of their own that Legion neither reads nor needs.
// The runtime moves no XDG directory and puts nothing in front of PATH; the operator leads their
// own PATH with the daemon's launcher directory, and boot refuses one that does not.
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

// daemonAccountNames are the variables of the daemon's own Unix account that a pane running as a
// user of its own inherits none of (PaneUserEnvironment, departure P3 of the plan of
// dispatch://INFRA-3930). Each names a resource that belongs to the daemon's user and that the
// pane user cannot use: a TMPDIR under the daemon's private directory fails every mktemp in the
// pane, MAIL and the session bus are the daemon user's own, and the agent socket is the key
// agent of whoever started the daemon. The XDG base directories go the same way and are a prefix
// rather than a list (xdgPrefix), XDG_RUNTIME_DIR among them. An operator who wants a pane to
// hold one of these names it in `runtime.tmux.pane_env`.
var daemonAccountNames = []string{"TMPDIR", "MAIL", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK"}

// xdgPrefix begins every XDG base directory variable. Under a pane user the daemon's own are
// dropped: they name directories under the daemon user's home, which the pane user neither reads
// nor writes.
const xdgPrefix = "XDG_"

// PaneUserEnvironment is the environment a pane gets under a deployment whose panes run as a Unix
// user of their own: PaneEnvironment less the names of the daemon's own account
// (daemonAccountNames and every XDG_*), with account's home, name and name again as HOME, USER
// and LOGNAME — the three `sudo -H -u` gives the pane's own process anyway, written here so that
// every reader of what a pane carries reads the same three (everyPaneCarries,
// CheckOperatorNames). The zero Account is a deployment with no pane user, and answers exactly
// PaneEnvironment, as the zero Modes is the modes every writer has always written
// (paneuser.ModesFor).
//
// It is what the private tmux server is forked under and what each helper the daemon runs as the
// pane user is given (paneuser.NewSwitch), so the pane and the helper hold one environment.
func PaneUserEnvironment(environ []string, stateDir string, account paneuser.Account) map[string]string {
	env := PaneEnvironment(environ, stateDir)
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

// VariablesTheRuntimeSets is every variable the tmux runtime gives a pane a value of its own, one
// row of the `runtime.tmux` table of docs/deployment.md each
// (TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves). It is the runtime's own sets
// read here rather than written out a second time: the names of a tree pane (runtimeOwned), of the
// controller's (controllerOwned), the one the operator begins and the runtime finishes (composed),
// the git identity each launch sets for its role (gitIdentityNames), the shared public leak check
// the daemon resolves for each launch (leakguard.CheckVar), the configuration directory and
// turned-off features of a Claude Code pane and the variable that holds a resumed Oh My Pi pane to
// its session — each less the gh names it sets to the empty value, which are their own rows
// (VariablesTheRuntimeEmpties).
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
	for _, name := range emptiedGHVariables {
		delete(names, name)
	}
	return slices.Sorted(maps.Keys(names))
}()

// VariablesTheRuntimeEmpties is every variable the runtime sets to the empty value on a pane that
// has a gh bundle (emptiedGHVariables, panePairs): a token or a host in the daemon's environment
// would otherwise outrank the bundle's files.
var VariablesTheRuntimeEmpties = slices.Clone(emptiedGHVariables)

// VariablesTheRuntimeRemoves is every name of the daemon's own environment that reaches no pane
// and that the runtime does not set itself, one row of the same table each. The entries are the
// lists legionOwns reads, so neither this nor the pane environment can drift from the other. An
// entry is a name, a pattern for a class of names (`LEGION_*`), or, for the two classes that are
// a shape rather than a set of names, that shape in words.
var VariablesTheRuntimeRemoves = slices.Concat(
	[]string{"a credential-shaped name", "a value holding a URL with a password", legionPrefix + "*"},
	runtime.PostgresNames,
	runtime.SessionPlacingNames,
	runtime.SessionIdentityNames,
	runtime.GitConfigurationNames,
	gitConfigurationPatterns(),
	tmuxServerVariables,
)

// gitConfigurationPatterns names the numbered git configuration keys and values as the guide's
// table lists them, one pattern per prefix (runtime.GitConfigurationPrefixes).
func gitConfigurationPatterns() []string {
	patterns := make([]string, 0, len(runtime.GitConfigurationPrefixes))
	for _, prefix := range runtime.GitConfigurationPrefixes {
		patterns = append(patterns, prefix+"*")
	}
	return patterns
}

// shellEscaped is the set of characters tmux's `-s` output escapes inside a value with a backslash
// (tmux 3.7c, cmd-show-environment.c): dollar, backtick, double quote, backslash.
func shellEscaped(c byte) bool { return c == '$' || c == '`' || c == '"' || c == '\\' }

// envEntry is one entry of a tmux environment table: its name and its value, the escapes tmux
// printed it with undone.
type envEntry struct{ name, value string }

// parseShellEnvironment reads `show-environment -s` output — the whole text, never line by line —
// into the table's entries, each with its value (tmux.ts:62-120). tmux prints each entry as
// `NAME="value"; export NAME;` and a newline, escaping each dollar, backtick, double quote, and
// backslash inside the value with a backslash; a value's own newlines are left in place for a
// UTF-8 client and printed as `_` for any other, which is why the runtime reads a table with
// `-u` (utf8Argv) and a value read from any other dump is not the value
// (TestParseShellEnvironmentReadsEachValueAsTmuxPrintsIt). A variable unset for new panes prints
// as `unset NAME;` — a marker that reaches no pane, so no entry here. A name is everything up to
// the first `=`: tmux refuses `=` in a name, but a space, `"`, or `;` in one is fine.
//
// Marker or entry is decided by structure, never by the `unset ` prefix alone: a line is a marker
// only when it is exactly `unset <NAME>;` and a newline and holds no `=`, so an entry named
// `unset X` is the entry it is and a marker missing its `;` swallows nothing. The value closes at
// the first unescaped `"`, and the entry only on the exact `"; export <the same NAME>;` — so a
// multi-line value's continuation line, whatever it holds (`HOME;=x`, `key = value`, a PEM's
// `=`-padded last line, even the escaped text `"; export X;`), is never read as a name. Anything
// else is a refusal naming the table and the byte offset, never the text there, which is a value.
func parseShellEnvironment(dump string, table envTable) ([]envEntry, error) {
	entries := []envEntry{}
	fail := func(offset int, what string) ([]envEntry, error) {
		return nil, fmt.Errorf("tmux show-environment -s (%s): %s at byte %d, cannot read the table", table, what, offset)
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
			// No `=` on the line, so it cannot open an entry: it is a marker or nothing.
			if lineEnd < 0 || !strings.HasSuffix(line, ";") || line == "unset ;" {
				return fail(i, "malformed unset marker")
			}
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
		j, escapes := start, 0
		for {
			if j >= len(dump) {
				return fail(j, "unterminated value")
			}
			if dump[j] == '\\' {
				if j+1 >= len(dump) || !shellEscaped(dump[j+1]) {
					return fail(j, "unknown escape in value")
				}
				escapes++
				j += 2
				continue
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
		entries = append(entries, envEntry{name, unescapeShellValue(dump[start:j], escapes)})
		i = j + len(trailer)
	}
	return entries, nil
}

// unescapeShellValue is the value tmux printed as raw, its escapes undone; escapes is how many it
// counted, so a value with none is the substring itself and copies nothing.
func unescapeShellValue(raw string, escapes int) string {
	if escapes == 0 {
		return raw
	}
	var value strings.Builder
	value.Grow(len(raw) - escapes)
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' {
			i++
		}
		value.WriteByte(raw[i])
	}
	return value.String()
}
