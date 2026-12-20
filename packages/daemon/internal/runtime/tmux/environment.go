package tmux

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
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
// configuration home, which are the operator's own or `pane_env`'s and need hold no check of this
// machine's at all, and an inherited PUBLIC_LEAK_CHECK, which names whatever check the operator's
// shell was set up with.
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
// daemon's own environment a pane inherits (PaneUserEnvironment of environ and the account the
// panes run as) and the names the runtime gives a pane a value of its own
// (VariablesTheRuntimeSets, and the gh names it sets to the empty value, EmptiedGHVariables —
// two of the lists the deployment guide's `runtime.tmux` table is written from, read here rather
// than written out a second time). Under a pane user the names of the
// daemon's own account are not among them and the pane's HOME, USER and LOGNAME are the pane
// user's, which is exactly what that environment answers.
//
// DISPATCH_URL and DISPATCH_TOKEN_FILE are the runtime's only where the deployment configured
// Dispatch (dispatchConfigured): a daemon with no dispatch_url tells a pane neither, so neither
// is a name every pane carries.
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
			// A name the runtime sets itself that runtime.PaneVariableRefusal refuses too is refused
			// for that refusal's reason: a session-placing name the runtime sets only under a
			// session database (OMP_SESSION_STORAGE, OMP_SESSION_SQL_DSN_FILE), whatever store this
			// daemon runs, and any of its names whose value is a URL carrying a password.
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

// theRuntimeSets reports whether the runtime gives every pane a value of name itself, whatever
// the operator writes: the names of a tree pane (runtimeOwned) and of the controller's
// (controllerOwned), and, under a pane user, the three of that user's account
// (paneUserAccountNames), which PaneUserEnvironment sets, and every name the `sudo -H -u` of a
// pane's own command sets (sudoSets). account is the Unix user the panes run as, the zero Account
// being no pane user.
func theRuntimeSets(name string, account paneuser.Account) bool {
	if runtimeOwned[name] || controllerOwned[name] || sudoSets(name, account) {
		return true
	}
	return account != (paneuser.Account{}) && slices.Contains(paneUserAccountNames, name)
}

// removedClass is one class of the daemon's own environment that reaches no pane: rows, the
// first cell of each row of the deployment guide's `runtime.tmux` table the class answers for —
// a name, a pattern for a class of names (`LEGION_*`), or, for a class that is a shape rather
// than a set of names, that shape in words — and owns, whether name, which the daemon's own
// environment sets to value, belongs to the class.
type removedClass struct {
	rows []string
	owns func(name, value string) bool
}

// variablesTheRuntimeRemoves is every class of the daemon's own environment that reaches no pane,
// whether or not the deployment names a pane user, and that the runtime does not set itself.
// legionOwns reads it, and so does the test that holds the guide's table to the runtime
// (TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves), so a class added here gains
// its rows in the guide and a class the guide has no row for fails that test.
//
// The names a runtime tells a pane itself are no class here: their rows are the ones
// VariablesTheRuntimeSets and EmptiedGHVariables name, and legionOwns reads those lists of its
// own after these classes. That test reads the other rows of a variable a pane is told from where
// each is set: PATH from the export in the pane's own command (shimShellCommand), every other name
// a launch spec carries and each launch secret's pointer from the list internal/daemon holds to the
// daemon's builders (testdata/launch_spec_names.txt), and, under a pane user, HOME, USER and
// LOGNAME (paneUserAccountNames) and the SUDO_* the sudo of the pane's own command sets.
//
// The names of the daemon's own account that PaneUserEnvironment removes under a pane user
// (daemonAccountNames, and every name xdgPrefix begins) are no class here either, since a pane of
// a deployment with no pane user keeps them; that test reads each as a row of its own.
var variablesTheRuntimeRemoves = []removedClass{
	// A credential-shaped name, a `_FILE` pointer of one included, so a provider key the operator
	// exported in the daemon's shell reaches no pane by inheritance.
	{[]string{"a credential-shaped name"}, func(name, _ string) bool { return runtime.IsSecretLikeName(name) }},
	{[]string{legionPrefix + "*"}, func(name, _ string) bool { return strings.HasPrefix(name, legionPrefix) }},
	// The PG* names the daemon's database connection reads.
	{runtime.PostgresNames, named(runtime.PostgresNames)},
	// The names of another agent's session, and git's environment configuration, which would make
	// a pane register as that session or commit under that configuration.
	{runtime.SessionIdentityNames, named(runtime.SessionIdentityNames)},
	// The machine identity a process trades at the secrets broker (cipherclient.MachineIdentity;
	// its token file is a credential-shaped name): under dispatch_token_broker the daemon's own,
	// which it trades for a token of the session legion-daemon:<project>, so a pane told it could
	// trade it for that token.
	{machineIdentityNames, named(machineIdentityNames)},
	{runtime.GitConfigurationNames, named(runtime.GitConfigurationNames)},
	{gitConfigurationPatterns(), prefixed(runtime.GitConfigurationPrefixes)},
	// The private server the daemon's own tmux client talks to, and the pane it runs in.
	{tmuxServerVariables, named(tmuxServerVariables)},
	// Every name an operator may not write into a pane either, read with the value: the names
	// that place a session and a value carrying a URL with a password are its rows, and the rest
	// of what it refuses has its row elsewhere — the Claude Code names, a resumed pane's
	// OMP_SESSION_EXCLUSIVE and the role identities are the runtime's own sets, and a launch
	// secret's pointer is a credential-shaped name.
	{append(slices.Clone(runtime.SessionPlacingNames), "a value holding a URL with a password"),
		func(name, value string) bool { return runtime.PaneVariableRefusal(name, value) != "" }},
}

// machineIdentityNames are the variables that name the machine identity a process proves at the
// secrets broker, beside the token file AGENT_SECRETS_MACHINE_TOKEN_FILE names (envoy's
// cipherclient.MachineIdentity): the kind of identity, and the audience or the account it is
// proved for. A pane inherits none of them (variablesTheRuntimeRemoves).
var machineIdentityNames = []string{"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_AUDIENCE", "AGENT_SECRETS_POOL_ACCOUNT", "AGENT_SECRETS_POOL_AUDIENCE"}

// named is the class of exactly the names in list, and prefixed the class of every name one of
// prefixes begins.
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

// legionOwns reports whether name, which the daemon's own environment sets to value, is Legion's
// rather than the operator's, so no pane inherits it (PaneEnvironment): one of the classes the
// runtime removes (variablesTheRuntimeRemoves), a name a runtime tells a pane itself
// (runtimeOwned, controllerOwned, composed), or part of the git identity each launch sets for
// its role (gitIdentityNames), since the launch sets its own.
func legionOwns(name, value string) bool {
	for _, class := range variablesTheRuntimeRemoves {
		if class.owns(name, value) {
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

// daemonAccountNames are the variables of the daemon's own Unix account that a pane running as a
// user of its own inherits none of (PaneUserEnvironment). Each names a resource that belongs to
// the daemon's user and that the pane user cannot use: a TMPDIR under the daemon's private
// directory fails every mktemp in the pane, MAIL and the session bus are the daemon user's own,
// and the agent socket is the key agent of whoever started the daemon. The XDG base directories
// go the same way and are a prefix rather than a list (xdgPrefix), XDG_RUNTIME_DIR among them. An
// operator who wants a pane to hold one of these names it in `runtime.tmux.pane_env`, all but
// TMPDIR: the dynamic linker drops TMPDIR from the environment of the pane's own sudo, a
// set-user-ID program, so no value of it reaches a pane, and the boot's probe refuses it
// (internal/daemon's refuseDroppedNames).
var daemonAccountNames = []string{"TMPDIR", "MAIL", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK"}

// xdgPrefix begins every XDG base directory variable. Under a pane user the daemon's own are
// dropped: they name directories under the daemon user's home, which the pane user neither reads
// nor writes.
const xdgPrefix = "XDG_"

// paneUserAccountNames are the three variables of the pane user's own Unix account that the
// runtime gives every pane under a pane user (PaneUserEnvironment), which the `sudo -H -u` of a
// pane's own command gives its process anyway: `pane_env` may set none of them (theRuntimeSets),
// and the daemon's own tmux clients carry the daemon's own three instead
// (daemonClientEnvironment).
var paneUserAccountNames = []string{"HOME", "USER", "LOGNAME"}

// sudoPrefix begins every variable the `sudo -H -u` of a pane's own command sets on the pane's
// process under a pane user: sudo 1.9.16p2, Debian 13's, sets SUDO_COMMAND, SUDO_USER, SUDO_UID,
// SUDO_GID and SUDO_HOME, and a later sudo may set more, so the rule is the class, as the
// deployment guide's `runtime.tmux` table writes it (`SUDO_*`).
const sudoPrefix = "SUDO_"

// sudoSets reports whether the sudo of a pane's own command sets name on every pane (sudoPrefix):
// under a pane user a provider key of such a name is one the shim refuses to start over, and a
// pane variable of one is replaced by sudo's own value before the pane reads it. With no pane
// user no sudo runs, and it sets nothing.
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

// modelEndpointNames are the variables that name the model endpoint a pane's agent calls:
// Claude Code reads ANTHROPIC_BASE_URL. Oh My Pi calls its profile's own baseUrl.
var modelEndpointNames = []string{"ANTHROPIC_BASE_URL"}

// modelHostsPastTheAirlock adds to env's NO_PROXY and no_proxy the host of each model endpoint a
// pane is told (modelEndpointNames, operatorEnv's value over env's), when environ, the daemon's own
// environment, holds the secrets broker's airlock proxy (runtime.AirlockProxy), which every pane's
// agent is then given as a file (config.MaterializeProviderKeys). The airlock opens no tunnel to a
// host its grant does not name, so a pane's model calls through it fail (ERR_PROXY_TUNNEL, 403),
// while the pane's git and gh need it for their placeholder. A daemon started inside
// `agent-secrets NAME -- legion start` holds that proxy, and the loopback and cluster names
// agent-secrets puts in NO_PROXY do not cover a model gateway outside the cluster. It adds a host
// only once, keeps every entry already there, and changes nothing when environ holds no airlock
// proxy. An operator's own NO_PROXY in pane_env outranks the table this writes, as every pane
// variable does.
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

// daemonClientEnvironment is the environment the daemon's own tmux clients run under, and the
// private server one of them forks is started with: paneEnv, the environment the panes get
// (PaneUserEnvironment), with the daemon's own HOME, USER and LOGNAME (paneUserAccountNames)
// from environ in place of the pane user's, and with a name environ does not carry left out
// altogether. It is the pane environment itself where the deployment names no pane user, which
// carries the daemon's own three already.
//
// A client and the server are the daemon's own processes: tmux takes the server's default-shell
// from the SHELL of the client that starts it, and such a shell reads the startup files under
// the HOME it is given — under the pane user's HOME, files that user writes, which would then
// run as the daemon's user. A pane still gets the pane user's three, from the server's
// environment tables and from the `sudo -H -u` of its own command (shimShellCommand).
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
// its own sets, one row of the `runtime.tmux` table of docs/deployment.md each
// (TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves). It is the runtime's own sets
// read here rather than written out a second time: the names of a tree pane (runtimeOwned), of the
// controller's (controllerOwned), the one the operator begins and the runtime finishes (composed),
// the git identity each launch sets for its role (gitIdentityNames), the shared public leak check
// the daemon resolves for each launch (leakguard.CheckVar), the configuration directory, MCP idle
// timeout and turned-off features of a Claude Code pane and the variable that holds a resumed Oh
// My Pi pane to its session — each less the gh names it sets to the empty value, which are their
// own rows
// (EmptiedGHVariables). The table's other rows of a variable a pane is told are not here, and
// that test reads each from where it is set: PATH from the export in the pane's own command
// (shimShellCommand), every other name a launch spec carries and each launch secret's `<NAME>_FILE`
// pointer from the list internal/daemon holds to the daemon's builders
// (testdata/launch_spec_names.txt), and, under a pane user, HOME, USER and LOGNAME
// (paneUserAccountNames) and the SUDO_* the sudo of the pane's own command sets.
var VariablesTheRuntimeSets = func() []string {
	names := map[string]bool{leakguard.CheckVar: true, runtime.ClaudeConfigDirVariable: true, claudelaunch.IdleTimeoutVariable: true, runtime.SessionExclusiveVariable: true}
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

// gitConfigurationPatterns names the numbered git configuration keys and values as the guide's
// table lists them, one pattern per prefix (runtime.GitConfigurationPrefixes).
func gitConfigurationPatterns() []string {
	patterns := make([]string, 0, len(runtime.GitConfigurationPrefixes))
	for _, prefix := range runtime.GitConfigurationPrefixes {
		patterns = append(patterns, prefix+"*")
	}
	return patterns
}

// cStyleEscapes are the letters vis writes after a backslash for the control bytes it names
// (VIS_CSTYLE), in the order of the bytes in cStyleBytes: carriage return, backspace, bell,
// vertical tab and form feed. Its `\n`, `\t` and `\s` never come out of the printer, which leaves
// newline, tab and space as they are (no VIS_NL, VIS_TAB or VIS_SP), and its `\0` never does
// either, since no value of an environment holds a NUL.
const cStyleEscapes, cStyleBytes = "rbavf", "\r\b\a\v\f"

// valueEscape is the byte an escape of a value tmux printed stands for, and how many bytes of raw
// the escape takes from i, a backslash; ok is false where no tmux prints one. show-environment
// writes escapes into the line and the printer encodes that line again, and each escape of either
// is undone here:
//
//   - show-environment writes a backslash before each dollar, backtick, double quote and
//     backslash of the value (cmd-show-environment.c:57-62 in tmux 3.4 and 3.5a), so a backslash
//     of the value is always `\\`.
//   - The printer then encodes the whole line (cmdq_print at cmd-queue.c:857, server_client_print
//     at server-client.c:3338-3341 in 3.5a; cmd-queue.c:848 and server-client.c:3282-3284 in
//     3.4, the same code): utf8_strvis with VIS_OCTAL, VIS_CSTYLE and VIS_NOSLASH. Each byte
//     that is neither printable ASCII, a space, a tab, a newline nor part of a UTF-8 character
//     the terminal can show comes out as `\r`, `\b`, `\a`, `\v` or `\f`, else as three octal
//     digits (vis.c:59-119), and a backslash is left as it is.
//   - tmux 3.4's printer also writes a backslash before each `$` a letter, `_` or `{` follows,
//     whatever its flags (utf8.c:528-533), on top of show-environment's: a value's `$SUB` prints
//     as `\\$SUB` under 3.4 and as `\$SUB` under 3.5a, where that rule needs VIS_DQ, which the
//     printer does not pass (utf8.c:555).
//
// None of these is read as another: a backslash of the value is always `\\`, and show-environment
// escapes every `$`, so a `\\` that a bare `$` follows is 3.4's rendering of `$` and nothing
// else, and a backslash before a letter or a digit is the printer's. Every other escape is no
// tmux's, and so is an octal escape of a byte the printer writes as itself or by its letter, or of
// a NUL.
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

// envEntry is one entry of a tmux environment table: its name and its value, the escapes tmux
// printed it with undone.
type envEntry struct{ name, value string }

// envTableContents is one tmux environment table whole: its entries, and the names it marks
// unset for new panes (markers), which carry no value. A session table's marker hides whatever
// the server's global table holds for that name, so no pane the session opens inherits it
// (ScrubServerEnvironment).
type envTableContents struct {
	entries []envEntry
	markers []string
}

// parseShellEnvironment reads `show-environment -s` output — the whole text, never line by line —
// into the table's entries, each with its value (tmux.ts:62-120). tmux prints each entry as
// `NAME="value"; export NAME;` and a newline, the value's escapes those valueEscape undoes: a
// backslash before each dollar, backtick, double quote, and backslash, the printer's encoding of
// each control byte, and under tmux 3.4 a second backslash before each `$` a letter, `_` or `{`
// follows. A value's own newlines are left in place for a
// UTF-8 client and printed as `_` for any other, which is why the runtime reads a table with
// `-u` (utf8Argv) and a value read from any other dump is not the value
// (TestParseShellEnvironmentReadsEachValueAsTmuxPrintsIt). A variable unset for new panes prints
// as `unset NAME;`, which is no entry: its name is a marker. A name is everything up to the
// first `=`: tmux refuses `=` in a name, but a space, `"`, or `;` in one is fine.
//
// Marker or entry is decided by structure, never by the `unset ` prefix alone: a line is a marker
// only when it is exactly `unset <NAME>;` and a newline and holds no `=`, so an entry named
// `unset X` is the entry it is and a marker missing its `;` swallows nothing. The value closes at
// the first unescaped `"`, and the entry only on the exact `"; export <the same NAME>;` — so a
// multi-line value's continuation line, whatever it holds (`HOME;=x`, `key = value`, a PEM's
// `=`-padded last line, even the escaped text `"; export X;`), is never read as a name. Anything
// else is a refusal naming the table and the byte offset, never the text there, which is a value.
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
			// No `=` on the line, so it cannot open an entry: it is a marker or nothing.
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

// unescapeShellValue is the value tmux printed as raw, each escape replaced by the byte it stands
// for (valueEscape); removed is how many bytes those escapes add, so a value with none is the
// substring itself and copies nothing.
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
