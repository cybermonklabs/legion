package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// bootReads is what boot reads from the configuration, the daemon's environment and the files they
// name before it writes anything (readBoot).
type bootReads struct {
	project, operatorToken, dispatchToken string
	secrets                               map[string]string
	paneNatsUser                          string             // the pane seed's user's public key, "" with no pane seed
	nats                                  natsConnection     // the user the daemon's own NATS connection authenticates as
	privateNameRules                      *leakguard.RuleSet // compiled from the launch secret leakguard.RulesSecret; nil when the deployment names no rule file
	instructions                          []byte             // nil when the configuration names none
	planGuidance                          []byte             // nil when the configuration names none
	variantInstructions                   []variantInstructions
	hookPrompts                           map[string]string // the words of each hook whose prompt_file names a file, by hook name; nil while no hook names one
	rolePrompts                           []rolePrompt      // the words read for each role with a configured prompt file
	tmux                                  tmuxReads         // runtime: tmux
	sandbox                               sandboxReads      // runtime: kubernetes
	// warnings are the lines of what the operator configured that the daemon takes and warns of
	// (checkOperatorConfig), and the line of a boot probe of the pane user that ended before it
	// answered or finished, or could not read its self-test helper's /proc entry
	// (launchProbe.warning).
	warnings []string
}

// variantInstructions is one declared variant's instructions file as boot read it: the experiment
// and the arm that name it, and the operator's file verbatim. Boot writes one copy per entry
// under the state directory (writeInstructionsCopies), named and headed as the arm's declaration
// says (config.Variant.MemoryBlock), each launch reads the file again into that copy
// (instructionsCopies.refresh), and a launch's prompt ends with the copies of the arms its unit was
// drawn into.
type variantInstructions struct {
	experiment string
	variant    config.Variant
	contents   []byte
}

// rolePrompt records a role prompt boot read and how to read it again before a launch.
// The source is the path as diagnostics may show it, not necessarily the actual path.
type rolePrompt struct {
	name   claim.Role
	source string
	words  []byte
	read   func() ([]byte, error)
}

// readBoot is every refusal boot makes from the configuration, the daemon's environment (environ,
// the `os.Environ()` form this process was started with, and getenv for the OMP invocation) and
// the files they name, writing nothing: the project key's
// shape (config.CheckProjectKey), the project token, the operator bearer's file, operator
// configuration colliding with Legion's own (checkOperatorConfig, whose warnings it logs on log,
// each as it reads), the daemon's service token set beside a setting of its own NATS nkey seed
// (natsauth.RefuseServiceTokenBesideDaemonSeed, on presence alone, before the launch secrets or
// any seed is read, so the refusal names both settings whatever the pane seed's file holds), the
// launch secrets (readLaunchSecrets), the deployment's private-name rule file among them, which it
// compiles (compilePrivateNameRules), the daemon's own NATS credential (natsauth.DaemonCredential:
// its service token's file, else its own nkey seed, else the pane seed, with their refusals), the
// instructions file, the owners' plan guidance file, every declared variant's instructions file,
// the file of every hook that reads its words from one (`hooks[].prompt_file`), the configured
// role prompt files (`roles.<name>.prompt_file` and `role_prompt_files`), the Dispatch bearer's
// file, or under dispatch_token_broker the transition token's file where the configuration names
// one, and the runtime's own reads (readTmux, readSandbox).
// hostOMP is whether boot runs the host's Oh My Pi, false only for a test that replaced the
// runtime, and host the steps readTmux asks this host about the pane user through
// (paneUserHost): thisHost everywhere but a boot's test, which stands in for them
// (overrides.paneUser). prepare runs it first; CheckStart is it
// for `legion config check`, so the check refuses whatever boot refuses before its first write,
// with one exception: under dispatch_token_broker, the identity variables boot trades with and
// its first trade at the secrets broker are boot's alone (dispatchCredential), so a check reads
// the file and needs no identity. What boot does after it is not a
// check's to do: create the state directory, write the instructions and plan guidance copies and
// the Dispatch token file, read provider keys from secretsd, and run the plugin gate or the image
// probe.
func readBoot(cfg config.Config, environ []string, getenv func(string) string, hostOMP bool, host paneUserHost, log *slog.Logger) (bootReads, error) {
	var r bootReads
	var err error
	lookup := environLookup(environ)
	if err := config.CheckProjectKey(cfg.Project); err != nil {
		return bootReads{}, err
	}
	if r.project, err = claim.ProjectToken(cfg.Project); err != nil {
		return bootReads{}, err
	}
	if cfg.OperatorTokenFile == "" {
		return bootReads{}, errors.New("operator_token_file is required: the operator routes that spawn and drive claims authenticate against the bearer it names")
	}
	if r.operatorToken, err = config.ReadSecretPointer("operator_token_file", cfg.OperatorTokenFile); err != nil {
		return bootReads{}, err
	}
	if r.warnings, err = checkOperatorConfig(cfg, lookup); err != nil {
		return bootReads{}, err
	}
	for _, warning := range r.warnings {
		log.Warn(warning)
	}
	// The service token beside a daemon seed setting is refused before the launch secrets are
	// read, so a pane seed file the daemon cannot read does not hide which two settings collide.
	if err := natsauth.RefuseServiceTokenBesideDaemonSeed(cfg.NatsDaemonNkeySeedFile, cfg.NatsDaemonServiceTokenFile, lookup); err != nil {
		return bootReads{}, err
	}
	if r.secrets, err = readLaunchSecrets(cfg, lookup); err != nil {
		return bootReads{}, err
	}
	// The rule file is compiled from the bytes every launch carries, read once (launchSecrets), so
	// the rules the daemon's branch create runs and the rules each role runs are one file.
	if content, named := r.secrets[leakguard.RulesSecret]; named {
		if r.privateNameRules, err = compilePrivateNameRules(cfg.PrivateNameRulesNamedBy, cfg.PrivateNameRulesFile, content); err != nil {
			return bootReads{}, err
		}
	}
	paneSeed := r.secrets[natsauth.SeedVariable]
	if paneSeed != "" {
		if r.paneNatsUser, err = natsauth.PublicKey(paneSeed); err != nil {
			return bootReads{}, err
		}
	}
	natsCredential, err := natsauth.DaemonCredential(cfg.NatsDaemonNkeySeedFile, cfg.NatsDaemonServiceTokenFile, cfg.NatsURLs, paneSeed, lookup)
	if err != nil {
		return bootReads{}, err
	}
	if r.nats, err = chooseNATSConnection(natsCredential, r.paneNatsUser); err != nil {
		return bootReads{}, err
	}
	if cfg.InstructionsPath != "" {
		if r.instructions, err = cfg.ReadInstructions(); err != nil {
			return bootReads{}, err
		}
	}
	if cfg.PlanGuidancePath != "" {
		if r.planGuidance, err = cfg.ReadPlanGuidance(); err != nil {
			return bootReads{}, err
		}
	}
	// Every hook that reads its words from a file rather than writing them in the key, read as
	// the deployment's instructions are and refused the same way. The engine is given words and
	// never a path, so a file a hook names is as much a part of boot as the instructions are: a
	// missing one refuses boot, and `legion config check` with it.
	for index, hook := range cfg.Hooks {
		if hook.PromptFile == "" {
			continue
		}
		words, err := config.ReadHookPrompt(index, hook)
		if err != nil {
			return bootReads{}, err
		}
		if r.hookPrompts == nil {
			r.hookPrompts = map[string]string{}
		}
		r.hookPrompts[hook.Name] = words
	}
	// The prompt file of every role of `roles`, read and refused as a hook's is
	// (config.ReadRolePrompt), so a missing, unreadable or empty one refuses boot, `legion config
	// check` and `legion probe-boot` alike. Boot writes the words it read to the role's copy
	// (writeInstructionsCopies), which each launch of the role reads.
	for _, role := range cfg.Roles {
		words, err := config.ReadRolePrompt(role)
		if err != nil {
			return bootReads{}, err
		}
		r.rolePrompts = append(r.rolePrompts, rolePrompt{
			name: role.Name, source: role.PromptFile, words: words,
			read: func() ([]byte, error) { return config.ReadRolePrompt(role) },
		})
	}
	for _, role := range slices.Sorted(maps.Keys(cfg.RolePromptFiles)) {
		file := cfg.RolePromptFiles[role]
		words, err := file.Read(role)
		if err != nil {
			return bootReads{}, err
		}
		r.rolePrompts = append(r.rolePrompts, rolePrompt{
			name: role, source: file.PathShown(role), words: words,
			read: func() ([]byte, error) { return file.Read(role) },
		})
	}
	// Every declared variant's instructions, read as the deployment's are and refused the same
	// way, in the order the project's file declares the experiments
	// (config.Config.ExperimentsDeclared, the list that maps the `memory` block in as the
	// experiment named memory). No mode decides it: a unit already drawn into an arm is given
	// that arm's instructions whatever the mode is now, and only removing the key takes them away.
	for _, experiment := range cfg.ExperimentsDeclared() {
		for _, variant := range experiment.Variants {
			if variant.InstructionsPath == "" {
				continue
			}
			contents, err := readArmInstructions(experiment.Name, variant)
			if err != nil {
				return bootReads{}, err
			}
			r.variantInstructions = append(r.variantInstructions, variantInstructions{experiment: experiment.Name, variant: variant, contents: contents})
		}
	}
	// The loader takes dispatch_token_broker only beside dispatch_url, and the transition file only
	// beside the broker, so the broker reads no bearer file. A launch's Dispatch credential is the
	// bearer, or under the broker the role's own trade and the shared token
	// dispatch_token_transition_file holds ("" with no such file), which a launch into a pod built
	// before the setting carries and the daemon's own calls never present.
	credential := sandbox.DispatchCredential{Broker: cfg.DispatchTokenBroker}
	switch {
	case cfg.DispatchTokenBroker && cfg.DispatchTokenTransitionFile != "":
		if credential.Transition, err = config.ReadSecretPointer("dispatch_token_transition_file", cfg.DispatchTokenTransitionFile); err != nil {
			return bootReads{}, err
		}
	case cfg.DispatchURL != "" && !cfg.DispatchTokenBroker:
		if r.dispatchToken, err = config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile); err != nil {
			return bootReads{}, err
		}
		credential.Bearer = r.dispatchToken
	}
	switch cfg.Runtime.Name {
	case "tmux":
		r.tmux, err = readTmux(cfg, environ, getenv, hostOMP, host, log)
	case "kubernetes":
		r.sandbox, err = readSandbox(cfg, r.project, credential, r.paneNatsUser, lookup, log)
		// The git origin's CA bundle is the launch secret's bytes, read once (launchSecrets), so a
		// pod's workspace-init, a repository cache and every role trust the one bundle boot read.
		if ca := r.secrets[workspace.GitOriginCASecret]; ca != "" {
			r.sandbox.opts.GitCA = []byte(ca)
		}
		r.sandbox.opts.GitBaseURL = cfg.GitOrigin.Base
	default:
		err = fmt.Errorf("runtime %q is neither tmux nor kubernetes", cfg.Runtime.Name)
	}
	if err != nil {
		return bootReads{}, err
	}
	// A boot probe of the pane user that proved nothing, because it ended before it answered or
	// finished or this daemon could not read its self-test helper's /proc entry, is the one
	// warning of the runtime's reads: logged here as the boot reads it, and printed by `legion
	// config check`.
	if r.tmux.unproven != nil {
		warning := r.tmux.unproven.warning()
		log.Warn(warning)
		r.warnings = append(r.warnings, warning)
	}
	return r, nil
}

// natsConnection is the NATS credential the daemon's own connection presents, as
// natsauth.DaemonCredential resolved it, and whom it authenticates as: its service token
// (nats_daemon_service_token_file, else NATS_DAEMON_SERVICE_TOKEN_FILE) when it has one,
// presenting no seed, else its own seed (natsauth.DaemonSeed) when it has one, else the pane seed
// every pane receives (launchSecrets), else no credential. No launch carries it.
type natsConnection struct {
	seed       string              // the seed the connection presents; "" for the service token or no credential
	user       string              // seed's user's public key, or the account the service token names; "" with neither
	paneUser   bool                // whether user is the pane seed's user, as when the daemon seed is the pane seed; false for the service token
	credential natsauth.Credential // the credential resolved: where it came from, as the boot line names it (Credential.Source), the service token's file and setting (natsauth.ConnectService), and the start's wait decision (Credential.WaitsOut)
}

// chooseNATSConnection is the connection over credential, the daemon's own as
// natsauth.DaemonCredential resolved it, where paneUser is the pane seed's user's public key,
// already read ("" with no pane seed). For the service token, user is the account the token names,
// never the pane user, and the connection presents no seed; for the daemon seed, its user by public
// key, which may be the pane seed's user; for the pane seed, the pane user; else no credential.
func chooseNATSConnection(credential natsauth.Credential, paneUser string) (natsConnection, error) {
	switch credential.Source() {
	case natsauth.SourceServiceToken:
		_, _, account := credential.ServiceToken()
		return natsConnection{user: account, credential: credential}, nil
	case natsauth.SourceDaemonSeed:
		user, err := natsauth.PublicKey(credential.Seed())
		if err != nil {
			return natsConnection{}, err
		}
		return natsConnection{seed: credential.Seed(), user: user, paneUser: user == paneUser, credential: credential}, nil
	case natsauth.SourcePaneSeed:
		return natsConnection{seed: credential.Seed(), user: paneUser, paneUser: true, credential: credential}, nil
	default:
		return natsConnection{credential: credential}, nil
	}
}

// log logs, once, whom the connection authenticates as, never the credential: for a seed, its
// user by public key, whether that is the pane user, and where the seed came from; for the service
// token, the account the token names, paneUser=false, and seed=service-token.
func (c natsConnection) log(log *slog.Logger) {
	log.Info("legion daemon connects to NATS", "user", c.user, "paneUser", c.paneUser, "seed", string(c.credential.Source()))
}

// tmuxReads is what a daemon on this host needs that readBoot reads: a launch for each harness its
// roles run on (resolveLaunchers), the tmux every pane runs in (resolveTmux), the host's git and
// jj its own provisioning runs (daemonTools), which no pane is told, and the daemon's own
// environment these were read from; and, where the deployment names a pane user, that user
// whole.
type tmuxReads struct {
	launches map[runtime.Backend]launchReads // Oh My Pi's absent when boot does not run the host's Oh My Pi
	tmuxPath string                          // the tmux this daemon's runtime runs (tmux.Options.TmuxPath)
	tools    map[string]string               // nil without a repository
	// environ is the daemon's own environment readTmux read (overrides.environment), which the
	// runtime builds every pane's out of (tmux.Options.Environ).
	environ []string
	// pane is the pane user (paneuser.NewDeployment): the account boot looked up, the sudo every
	// pane's command switches to it through, and the switch every act the daemon may no longer
	// make in its own process runs through, built over the pane user's own environment and that
	// sudo. Boot builds it once here and hands it to the runtime, the pane acts, the boot gate and
	// the capability reads; nil where the deployment names no pane user.
	pane *paneuser.Deployment
	// unproven is the probe each launch under the pane user runs again before its pane starts,
	// where the boot's own ended or was stopped before it answered or finished, or could not read
	// its self-test helper's /proc entry (probedPaneUser); nil where it answered with no fault,
	// finished and read that entry, and with no pane user.
	unproven *launchProbe
}

// readTmux is tmux's share of readBoot: the daemon's own PATH and the PATH of
// `runtime.tmux.pane_env` where the operator sets one, each led by the daemon's launcher
// directory (tmux.CheckLauncherFirst), the pane user's account and the sudo its helpers run
// through (paneuser.Lookup, resolveSudo), the names the operator gave the panes
// (tmux.CheckOperatorNames), each backend's launch (resolveLaunchers), Oh My Pi's only
// when boot runs the host's Oh My Pi (hostOMP), every overlay role_config_files names, which must
// be a file a pane can read (checkRoleConfigFiles), and, for a configuration with a repository, the
// host's git and jj Legion runs itself. environ is the daemon's own environment, the
// `os.Environ()` form this process was started with (overrides.environment), which every pane
// inherits less the names Legion owns (tmux.PaneEnvironment).
//
// The two PATHs are read first, before any tool is resolved: what the wrappers under the launcher
// directory answer for — a pane's gh, git and jj — is decided by them, and a daemon whose PATH
// does not lead with that directory is told so rather than told which tool it is missing. The
// check runs whatever the configuration's projects are, since every pane of this runtime reads
// one of those two PATHs.
//
// The pane user comes next, where the deployment names one: a pane that runs as a user of its
// own carries that user's HOME, USER and LOGNAME, so the name rule below is run with the
// account boot read, and a daemon that cannot act as that user — no sudo, or a daemon outside
// the user's group — is refused here rather than at the first launch.
//
// The names come after that, still before any tool: they are the operator's own file read
// against that environment, which `legion config check` answers with nothing started. The
// runtime runs the same rule again when it is built, over the keys it reads from the
// provider-env directory the daemon wrote; here they are the names `provider_keys` holds, so a
// check that opens no secret store refuses what boot will.
//
// The tools come after the names: the tmux every pane of this runtime runs (resolveTmux),
// whatever the configuration's projects are, and then, for a configuration with a repository,
// the host's git, jj and gh (resolveTools). Both are the one rule LEGION_<TOOL>_PATH is read
// by, so `legion config check` refuses the tmux a start would refuse rather than leaving it to
// the runtime's first build.
//
// The probe comes after the tools, and only under a pane user: the switch is built over the
// environment that user's helpers run under, and it then runs as that user once to prove the
// operator's sudo rule works and once to prove the daemon's own keys are unreadable and the
// panes' overlays readable (paneUserProbe). Under a pane user that second run replaces
// checkRoleConfigFiles, whose read is the daemon user's own and so answers for the wrong user.
// A probe a pane ended or stopped before it answered or finished, or whose self-test helper's
// /proc entry the daemon could not read while that helper ran, refuses nothing: readTmux answers
// the probe each launch then runs again (tmuxReads.unproven), and readBoot logs that end as one
// warning (probedPaneUser).
//
// Whether there is a pane user is runtime.tmux.pane_user's alone: every step here that reads one,
// the account the name rule runs with and the skip of checkRoleConfigFiles among them, reads it
// from that setting. The four that ask this host about that user — its account, its sudo, the
// daemon's membership of its group, and the pane user whole with its probe — go through host
// (paneUserHost), which a boot's test stands in for, since they need a second Unix user and the
// operator's sudo rule.
//
// The state directory comes last, under that pane user: a shared clone or an issue's workspace an
// earlier daemon made as its own user is refused, naming the `chown -R` that puts it right
// (refuseWhatThePaneUserDoesNotOwn). It writes nothing, so the check makes it
// too, and it passes what a pane could have left there, logging on log each symlink, file or
// directory of another user's it meets, which for the check is a logger that drops every line
// (CheckStart).
func readTmux(cfg config.Config, environ []string, getenv func(string) string, hostOMP bool, host paneUserHost, log *slog.Logger) (tmuxReads, error) {
	r := tmuxReads{environ: environ}
	var err error
	lookup := environLookup(environ)
	path, _ := lookup("PATH")
	if err := tmux.CheckLauncherFirst(path, cfg.StateDir); err != nil {
		return tmuxReads{}, fmt.Errorf("the daemon's own PATH %w", err)
	}
	var paneEnv map[string]string
	var paneUser string
	if block := cfg.Runtime.Tmux; block != nil {
		paneEnv, paneUser = block.PaneEnv, block.PaneUser
		if paneEnvPath, ok := block.PaneEnv["PATH"]; ok {
			if err := tmux.CheckLauncherFirst(paneEnvPath, cfg.StateDir); err != nil {
				return tmuxReads{}, fmt.Errorf("runtime.tmux.pane_env's PATH %w", err)
			}
		}
	}
	var account paneuser.Account
	var sudo string
	if paneUser != "" {
		if account, err = host.account(paneUser); err != nil {
			return tmuxReads{}, fmt.Errorf("runtime.tmux.pane_user: %w", err)
		}
		if sudo, err = host.sudo(lookup, cfg.StateDir, account.Name); err != nil {
			return tmuxReads{}, err
		}
		if err := host.inGroup(account); err != nil {
			return tmuxReads{}, err
		}
	}
	providerKeys := make([]string, 0, len(cfg.ProviderKeys))
	for _, key := range cfg.ProviderKeys {
		providerKeys = append(providerKeys, key.Env)
	}
	if err := tmux.CheckOperatorNames(environ, account, paneEnv, providerKeys, cfg.DispatchURL != ""); err != nil {
		return tmuxReads{}, err
	}
	if r.launches, err = resolveLaunchers(cfg, lookup, getenv, hostOMP); err != nil {
		return tmuxReads{}, err
	}
	if paneUser == "" {
		if err := checkRoleConfigFiles(cfg); err != nil {
			return tmuxReads{}, err
		}
	}
	if r.tmuxPath, err = resolveTmux(lookup, cfg.StateDir); err != nil {
		return tmuxReads{}, err
	}
	if _, ok := cfg.Projects[cfg.Project]; ok {
		if r.tools, err = resolveTools(lookup, cfg.StateDir); err != nil {
			return tmuxReads{}, err
		}
	}
	if paneUser != "" {
		read, err := host.deployment(cfg, environ, lookup, account, sudo)
		if err != nil {
			return tmuxReads{}, err
		}
		r.pane, r.unproven = read.pane, read.unproven
	}
	if err := refuseWhatThePaneUserDoesNotOwn(cfg.StateDir, r.pane, log); err != nil {
		return tmuxReads{}, err
	}
	return r, nil
}

// paneUserHost is the four steps readTmux asks this host about the pane user through, each of
// which needs what a test's host cannot give: that user's account (paneuser.Lookup), which must be
// a second Unix user's; the sudo its helpers run through (resolveSudo); this daemon's membership
// of that user's group (refuseOutsideThePaneUsersGroup); and the pane user whole, whose switch
// runs through the operator's sudo rule and whose probe runs through that switch
// (readPaneUser). Every boot and every `legion config check` runs thisHost's. A boot's test
// stands in for all four (overrides.paneUser) and names its stand-in account in
// runtime.tmux.pane_user as an operator names one, so every other step of readTmux reads the
// pane user as it does in production.
type paneUserHost struct {
	account    func(name string) (paneuser.Account, error)
	sudo       func(lookupEnv func(string) (string, bool), stateDir, paneUser string) (string, error)
	inGroup    func(account paneuser.Account) error
	deployment func(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo string) (paneUserRead, error)
}

// thisHost is the four steps of paneUserHost as the host this daemon runs on answers them.
func thisHost() paneUserHost {
	return paneUserHost{account: paneuser.Lookup, sudo: resolveSudo, inGroup: refuseOutsideThePaneUsersGroup, deployment: readPaneUser}
}

// paneUserRead is the pane user whole as readTmux reads it (paneUserHost.deployment): the
// deployment, and unproven, the probe each launch under that user runs again before its pane
// starts, where the boot's own ended or was stopped before it answered or finished, or could not
// read its self-test helper's /proc entry while that helper ran (probedPaneUser); nil where the
// boot's probe answered with no fault, finished and read that entry.
type paneUserRead struct {
	pane     *paneuser.Deployment
	unproven *launchProbe
}

// readPaneUser is the pane user whole as readTmux builds it for runtime.tmux.pane_user, over the
// account and the sudo readTmux read: the switch, built over the environment that user's helpers
// run under (tmux.PaneUserEnvironment) and this daemon's own binary, which the operator's sudo
// rule names, and the probe run through it (probedPaneUser).
func readPaneUser(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo string) (paneUserRead, error) {
	legion, err := os.Executable()
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: resolve this daemon's own binary, which that user's sudo rule names: %w", account.Name, err)
	}
	paneUserEnv := tmux.PaneUserEnvironment(environ, account)
	host, err := paneuser.NewSwitch(account, environPairs(paneUserEnv), sudo, legion)
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: %w", account.Name, err)
	}
	pane, err := paneuser.NewDeployment(account, host, sudo)
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: %w", account.Name, err)
	}
	return probedPaneUser(pane, newPaneUserProbe(host, account, cfg, paneUserEnv, lookup))
}

// probedPaneUser is pane once the boot's probe has run through its switch (paneUserProbe). Where
// the probe answered with no fault, finished and read its self-test helper's /proc entry it is
// pane alone. Where this host's /proc is mounted to hide that user's processes from the daemon,
// which run judges from the daemon's own mount before any helper runs (paneUserProbe.run), where
// sudo refused the rule, or where the probe answered a fault — another user, a variable sudo
// dropped, a key of the daemon's that user reads — it is the probe's refusal, which stops the
// boot and fails `legion config check`. Where a helper of the probe ended or was stopped before it
// answered or finished, or the daemon could not read the self-test helper's /proc entry while it
// ran (unansweredProbe), which a pane running as that user can make happen and which so proves no
// fault, it is pane with the probe each launch runs again before its pane starts (launchProbe):
// the boot goes on, logging that end as one warning, and no pane starts on a setup no probe has
// proven. Which of the two a failed run is, is read first from the daemon's own mount, which run
// judges before any helper runs and no pane can change, so it refuses whatever a helper then does,
// one a pane kills before it answers among them; then from what its helper answered, since a
// fault it answered refuses however it then ended; and otherwise from how it ended
// (paneuser.Unanswered), which says why no pane can make a clean rule read as refused, nor a
// refused one read as ended.
func probedPaneUser(pane *paneuser.Deployment, probe paneUserProbe) (paneUserRead, error) {
	err := probe.run(context.Background())
	var unanswered *unansweredProbe
	switch {
	case err == nil:
		return paneUserRead{pane: pane}, nil
	case errors.As(err, &unanswered):
		return paneUserRead{pane: pane, unproven: newLaunchProbe(probe, err)}, nil
	}
	return paneUserRead{}, err
}

// unansweredProbe is the probe's error where a helper of its ended or was stopped before it
// answered, or answered with no fault and then ended before it finished (paneuser.Unanswered):
// the op's bound passed, a signal ended it, or it exited with a status of its own that no refusal
// of sudo's is; and where the self-test's helper answered with no fault and finished, and the
// daemon could not read that helper's /proc/<pid>/stat while it ran (selfTest). A pane runs as
// the pane user and can end or stop that user's helper at any moment, so such an end, or a read
// it made fail, proves no fault of the setup.
type unansweredProbe struct{ err error }

func (e *unansweredProbe) Error() string { return e.err.Error() }

func (e *unansweredProbe) Unwrap() error { return e.err }

// launchProbe is the boot probe as each launch under the pane user runs it again, where the boot's
// own ended or was stopped before it answered or finished, or could not read its self-test
// helper's /proc entry while that helper ran (probedPaneUser). A launch runs it before its pane
// starts and is refused with its reason — an end or a read that failed, as at the boot, or the
// fault it answered, as the boot would have been refused — until a run answers with no fault,
// finishes and reads that entry. From then on no launch runs it again: what it proves is the
// operator's setup, the sudo rule, this host's /proc and the modes of the daemon's own keys, none
// of which a pane can change.
//
// Launches that ask while a run is in flight wait together for the one run that starts once it
// ends, as launches share the runs of the boot gate (sharedGate). Each run holds each of its two
// ops to the probe's own bound (paneUserProbe.opBound), whatever launch asked, and a run nobody
// waits on any longer ends.
type launchProbe struct {
	probe paneUserProbe
	// why is how the boot's own run ended, which the boot logs as one warning and `legion config
	// check` prints (warning).
	why    error
	proven atomic.Bool
	runs   sharedGate
}

func newLaunchProbe(probe paneUserProbe, why error) *launchProbe {
	l := &launchProbe{probe: probe, why: why}
	l.runs.gate = func(ctx context.Context) error {
		if l.proven.Load() {
			return nil
		}
		if err := l.probe.run(ctx); err != nil {
			return err
		}
		l.proven.Store(true)
		return nil
	}
	return l
}

// beforeLaunch is nil once a run of the probe has answered with no fault, finished and read its
// self-test helper's /proc entry, and otherwise the refusal of the launch that asked, with the
// reason the run it waited on gave.
func (l *launchProbe) beforeLaunch(ctx context.Context) error {
	if l.proven.Load() {
		return nil
	}
	if err := l.runs.run(ctx); err != nil {
		return fmt.Errorf("no run of the boot probe of the pane user %s has answered with no fault, finished and read its self-test helper's /proc entry, so each launch runs it again before its pane starts and is refused until one does: %w", l.probe.account.Name, err)
	}
	return nil
}

// warning is the one line the boot logs, and `legion config check` prints, of a boot probe that
// ended or was stopped before it answered or finished, or whose self-test helper's /proc entry
// the daemon could not read while that helper ran: what ended which op, or which read failed, and
// that each launch runs the probe again.
func (l *launchProbe) warning() string {
	return "legion daemon: the boot probe of the pane user ended before it answered or finished, or this daemon could not read its self-test helper's /proc entry while that helper ran, either of which a pane can make happen, so it proves no fault and the boot goes on; each launch under that user runs the probe again before its pane starts, and is refused with the probe's reason until a run answers with no fault, finishes and reads that entry (docs/deployment.md, \"Running panes as their own user\"): " + l.why.Error()
}

// defaultPaneProbeBound bounds a helper run of the probe where the configuration names no
// slow_command_timeout_seconds, which is a test's configuration: a boot's own always names one.
const defaultPaneProbeBound = 30 * time.Second

// paneUserSudoRule is what every refusal of the probe's first run tells the operator to write.
// It is the rule docs/deployment.md gives, named rather than quoted here: the file is where the
// whole of it, with the daemon's own user and binary filled in, belongs.
const paneUserSudoRule = "give the daemon's own user the sudo rule docs/deployment.md gives in \"The `runtime.tmux` block\" — NOPASSWD and SETENV on `legion worker-shim` as that user, and nothing else"

// paneUserProbe is the boot's one read through the pane user's own switch, which both boot and
// `legion config check` make (readTmux): one `self-test`, which proves the operator's sudo rule
// works, that sudo dropped none of the pane environment and that this host shows the daemon that
// user's processes, and one `can-read`, which proves that the pane user reads none of the
// daemon's own keys and every overlay a pane names. Before any helper runs, run judges the
// daemon's own /proc mount (refuseHiddenProcesses).
//
// It runs before the daemon has written anything, so an operator learns of a rule that is not
// there, of a key the pane user can read, and of an overlay it cannot, from `legion config
// check` rather than from a pane that will not start. Where a pane ended or stopped a run of it
// before it answered or finished, or the daemon could not read the self-test helper's /proc
// entry while it ran, each launch runs it again before its pane starts (launchProbe).
//
// readProc reads a file of /proc: os.ReadFile at boot, and a test's own for the rows that stand
// in for a /proc mount and for a kernel that refuses the daemon a read of the helper's own
// /proc/<pid>/stat. groups answers the groups the kernel counts this daemon a member of:
// daemonGroups at boot, and a test's own for the rows that stand in for a /proc mount whose
// `gid=` names one group or another.
type paneUserProbe struct {
	host     paneuser.Switch
	account  paneuser.Account
	cfg      config.Config
	paneEnv  map[string]string
	lookup   func(string) (string, bool)
	readProc func(string) ([]byte, error)
	groups   func() []int
}

// newPaneUserProbe is the probe boot and `legion config check` run through host, the switch of
// account, over paneEnv, the environment that user's helpers run under (tmux.PaneUserEnvironment),
// and lookup, the daemon's own environment: it reads this host's own /proc (os.ReadFile) and the
// groups the kernel counts this daemon a member of (daemonGroups).
func newPaneUserProbe(host paneuser.Switch, account paneuser.Account, cfg config.Config, paneEnv map[string]string, lookup func(string) (string, bool)) paneUserProbe {
	return paneUserProbe{host: host, account: account, cfg: cfg, paneEnv: paneEnv, lookup: lookup, readProc: os.ReadFile, groups: daemonGroups}
}

// daemonGroups is every group the kernel counts this process a member of where /proc's `gid=`
// lets a group see every process: its effective gid, which its filesystem gid follows, and its
// supplementary groups. Where the supplementary groups cannot be read it is the effective gid
// alone, which can refuse a host where the daemon is a member but never passes one where it is
// not.
func daemonGroups() []int {
	groups, _ := os.Getgroups()
	return append(groups, os.Getegid())
}

// run judges the daemon's own /proc mount first (refuseHiddenProcesses), before any helper runs:
// it is the daemon's own /proc/self/mountinfo and groups, which no pane can change, so it refuses
// however a helper would then answer or end, a helper a pane kills before it answers among them,
// at the boot, in `legion config check` and at each launch's run alike. It then makes both reads,
// the self-test first: what the second asks about is only worth asking once the daemon knows the
// helper is the pane user at all.
func (p paneUserProbe) run(ctx context.Context) error {
	if err := p.refuseHiddenProcesses(); err != nil {
		return err
	}
	if err := p.selfTest(ctx); err != nil {
		return err
	}
	return p.keys(ctx)
}

// opBound is ctx ended at the probe's own bound for op, one of its two ops:
// slow_command_timeout_seconds, or defaultPaneProbeBound where the configuration names none, with
// a paneuser.BoundError naming op and that bound as its cause. The switch holds op to its own
// bound too (paneuser.Bounds, a minute each), and the first of the two to pass ends the helper,
// so each op of a run, the boot's as each launch's, waits on a helper the pane user stopped no
// longer than that, and fails naming the op and the bound.
func (p paneUserProbe) opBound(ctx context.Context, op string) (context.Context, context.CancelFunc) {
	bound := p.cfg.SlowCommandTimeout
	if bound <= 0 {
		bound = defaultPaneProbeBound
	}
	return paneuser.WithBoundOf(ctx, op, bound)
}

// selfTest refuses a sudo rule that does not work, a helper that turned out to be the wrong user,
// and a pane-environment name that did not survive sudo; run has judged the daemon's own /proc
// mount before it (refuseHiddenProcesses).
// A helper that answered no line, or more than one, is refused too. A line it cannot read is cut
// where it is read (paneuser.HostOne): the decode's error quotes a number the helper wrote whole,
// as long as the helper wrote it. A helper that ended or was stopped before it answered
// (paneuser.Unanswered) proves none of what the helper answers for, and is an unansweredProbe.
//
// The helper holds after its answer until the daemon replies (paneuser.HostOneHeld), and in that
// time the daemon reads the helper's own /proc/<pid>/stat, the read supervision makes of every
// pane it watches. A read that fails is an unansweredProbe too, and refuses no boot: a pane can
// make it fail by ending the helper before it, and a host that hides the pane user's processes
// from the daemon while /proc/self/mountinfo shows no hidepid option, such as one whose Linux
// security module refuses the read, makes it fail as well, so each launch then runs the probe
// again and is refused until a read succeeds (launchProbe).
//
// A fault the helper answered refuses whatever the helper did after its line: a pane can stop
// or kill the helper once it has answered, which makes how the helper ended read as unanswered,
// and takes back nothing the helper answered. An answer with no fault whose helper did not then
// finish is a run that did not finish all the same, and an unansweredProbe, judged before the
// read: the boot proves the setup only by a run whose every op answered whole with no fault and
// finished, and whose read of the self-test helper's stat succeeded.
func (p paneUserProbe) selfTest(ctx context.Context) error {
	ctx, done := p.opBound(ctx, paneuser.OpSelfTest)
	defer done()
	// read is the error of the read of the helper's own /proc/<pid>/stat, which the held answer
	// makes while the helper still runs. HostOneHeld runs held on the answer it returns, and an
	// op that ended with no error answered one line that decoded, so held ran wherever err is nil.
	var read error
	answer, err := paneuser.HostOneHeld(ctx, p.host, paneuser.OpSelfTest, nil, func(answered selfTestLine) {
		_, read = p.readProc(fmt.Sprintf("/proc/%d/stat", answered.PID))
	})
	if err != nil && !paneuser.Unanswered(err) {
		switch {
		case errors.Is(err, paneuser.ErrNoAnswer):
			return fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` answered no line, want one: %s", p.account.Name, paneUserSudoRule)
		case errors.Is(err, paneuser.ErrSecondAnswer):
			return fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` answered more than one line, want one: %s", p.account.Name, paneUserSudoRule)
		default:
			return fmt.Errorf("runtime.tmux.pane_user is %s, and this daemon could not run `legion worker-shim host` as that user: %w; %s", p.account.Name, err, paneUserSudoRule)
		}
	}
	if answer.whole {
		if fault := p.refuseSelfTestFault(answer.SelfTestAnswer); fault != nil {
			return fault
		}
	}
	if err != nil {
		if answer.whole {
			return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` as that user answered with no fault and then ended before it finished: %w", p.account.Name, err)}
		}
		return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` as that user ended before it answered: %w", p.account.Name, err)}
	}
	if read != nil {
		return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` as that user answered with no fault and finished, and this daemon could not read /proc/%d/stat, the entry of that helper's own pid, while the helper ran: %w. A pane can make that read fail by ending the helper before it; so can a host that hides the pane user's processes from the daemon with no `hidepid` option, such as a Linux security module that refuses the read. Supervision reads /proc/<pid>/stat of every pane it watches: on such a host it would read a pane whose entry the daemon cannot see as gone and relaunch its claim over a running agent, and would fail every check of a pane whose read is refused",
			p.account.Name, answer.PID, read)}
	}
	return nil
}

// selfTestLine is the self-test's one answer as the probe reads it (paneuser.HostOneHeld): the
// answer, and whether the helper's line decoded into it whole, which is what the probe judges for
// a fault however the helper ended after it (selfTest). A line that does not decode leaves whole
// false, whatever part of the answer the decode filled before it failed.
type selfTestLine struct {
	paneuser.SelfTestAnswer
	whole bool
}

func (l *selfTestLine) UnmarshalJSON(line []byte) error {
	if err := json.Unmarshal(line, &l.SelfTestAnswer); err != nil {
		return err
	}
	l.whole = true
	return nil
}

// refuseSelfTestFault refuses what answer, a self-test answer the helper wrote whole, says is at
// fault: a helper that ran as root, as the daemon's own user or as another user than the pane
// user, and a name of the pane environment that did not arrive (refuseDroppedNames). A /proc
// mounted to hide that user's processes is no part of the answer: run refuses it before any
// helper runs (refuseHiddenProcesses).
func (p paneUserProbe) refuseSelfTestFault(answer paneuser.SelfTestAnswer) error {
	switch {
	case answer.UID == 0:
		return fmt.Errorf("runtime.tmux.pane_user is %s, and `legion worker-shim host` ran as root (uid 0): the sudo rule must name that user and no other, so that a pane reads no more of this host than it does; %s", p.account.Name, paneUserSudoRule)
	case answer.UID == os.Getuid():
		return fmt.Errorf("runtime.tmux.pane_user is %s, and `legion worker-shim host` ran as this daemon's own user (uid %d): a pane under it reads every key the daemon reads, which is what a user of the panes' own is for; %s", p.account.Name, answer.UID, paneUserSudoRule)
	case answer.UID != p.account.UID:
		return fmt.Errorf("runtime.tmux.pane_user is %s (uid %d), and `legion worker-shim host` ran as uid %d: %s", p.account.Name, p.account.UID, answer.UID, paneUserSudoRule)
	}
	return p.refuseDroppedNames(answer.Names)
}

// refuseHiddenProcesses refuses a host whose /proc is mounted to hide a pane user's processes
// from the daemon. Supervision reads /proc/<pid>/stat and /proc/<pid>/cmdline of every pane it
// watches (the tmux runtime's verify), and counts only a read that answers no such file or no
// such process as a pane that is gone (processGone): under `hidepid` a daemon would read a pane
// whose entry it cannot see as gone and relaunch its claim over a process that is still running,
// and would fail every check of a pane whose read is refused.
//
// It reads the setting alone, from the options the daemon's own /proc is mounted with
// (hidepidOptions), beside the groups the kernel counts the daemon a member of, and reads no
// process of the pane user's: no pane can change the daemon's own mount or its groups, and a
// pane can make a read of its user's processes fail by ending the process whose entry the daemon
// reads. So run makes it before it runs any helper, and it refuses the boot, `legion config
// check` and each launch's run whatever the helper then does: a pane that kills the helper before
// it answers makes no warning of it (unansweredProbe). It judges the setting as the kernel judges
// a read of another user's process (proc(5)): every `hidepid` but `0` (`off`) hides it, unless
// the daemon is a member of the group `gid=` names, which is group 0 where the mount prints no
// `gid=`; under `hidepid=ptraceable` no group does, since the kernel then shows a process only to
// a caller that may trace it. A mountinfo this host does not answer refuses nothing: a read the
// daemon cannot make is no proof of anything, and a refusal here stops a deployment that may be
// perfectly good. A host that hides that user's processes with no `hidepid` option is met by the
// read of the self-test helper's own stat instead (selfTest).
func (p paneUserProbe) refuseHiddenProcesses() error {
	hidden := func(how, remedy string) error {
		return fmt.Errorf("runtime.tmux.pane_user is %s, and this host's /proc hides that user's processes from the daemon (%s): supervision reads /proc/<pid>/stat of every pane it watches, so it would read a pane whose entry the daemon cannot see as gone and relaunch its claim over a running agent, and would fail every check of a pane whose read is refused. %s",
			p.account.Name, how, remedy)
	}
	const remedy = "Mount /proc with hidepid=0, or with a `gid=` naming a group the daemon's own user is in"
	mountinfo, err := p.readProc("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	hidepid, gid := hidepidOptions(string(mountinfo))
	switch hidepid {
	case "", "0", "off":
		return nil
	case "ptraceable":
		return hidden("/proc is mounted hidepid=ptraceable",
			"Mount /proc with hidepid=0: under hidepid=ptraceable the kernel shows the daemon only the processes it may trace, whatever groups it is in")
	}
	admitted := gid
	if admitted == "" {
		admitted = "0"
	}
	for _, group := range p.groups() {
		if strconv.Itoa(group) == admitted {
			return nil
		}
	}
	if gid == "" {
		return hidden("/proc is mounted hidepid="+hidepid+" and no gid=", remedy)
	}
	return hidden("/proc is mounted hidepid="+hidepid+",gid="+gid+", a group this daemon is not a member of", remedy)
}

// hidepidOptions is the `hidepid` the /proc this daemon reads is mounted with, as
// /proc/self/mountinfo prints it, and the `gid=` beside it, each "" where /proc names none: the
// kernel prints `gid=` only for a group other than 0, its default. Each line ends with ` - <fs
// type> <source> <super options>` (proc(5), /proc/<pid>/mountinfo), and the mount point is the
// fifth field of what stands before that separator.
func hidepidOptions(mountinfo string) (hidepid, gid string) {
	for line := range strings.SplitSeq(mountinfo, "\n") {
		before, after, found := strings.Cut(line, " - ")
		fields, options := strings.Fields(before), strings.Fields(after)
		if !found || len(fields) < 5 || fields[4] != "/proc" || len(options) < 3 || options[0] != "proc" {
			continue
		}
		hidepid, gid = "", ""
		for option := range strings.SplitSeq(options[2], ",") {
			name, value, _ := strings.Cut(option, "=")
			switch name {
			case "hidepid":
				hidepid = value
			case "gid":
				gid = value
			}
		}
		if hidepid != "" {
			return hidepid, gid
		}
	}
	return "", ""
}

// refuseDroppedNames refuses a sudo rule under which a name of the pane environment did not
// reach the helper: a pane that is missing a name the daemon's own environment gave it runs
// under an environment nobody configured. sudo applies its env_delete and env_check lists to what
// `-E` keeps (sudoers(5)), its built-in lists among them, so it drops a name no rule of the
// operator's names, and the dynamic linker drops LD_LIBRARY_PATH and its kind from the
// environment of every set-user-ID program, sudo's own. The refusal names the names and never a
// value, since the pane environment holds the operator's own variables, and the two remedies:
// `env_delete -=`, for a name an env_delete list dropped, and taking the name out of the daemon's
// own environment, which works whatever dropped it.
//
// PATH is exempt: sudo replaces it with its `secure_path`, which is why every request carries
// the PATH a pane gets and the helper sets it first. The SUDO_* names are sudo's own additions,
// never the daemon's to send.
func (p paneUserProbe) refuseDroppedNames(arrived []string) error {
	held := make(map[string]bool, len(arrived))
	for _, name := range arrived {
		held[name] = true
	}
	var dropped []string
	for _, name := range slices.Sorted(maps.Keys(p.paneEnv)) {
		if name != "PATH" && !strings.HasPrefix(name, "SUDO_") && !held[name] {
			dropped = append(dropped, name)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	return fmt.Errorf("runtime.tmux.pane_user is %s, and sudo dropped %s from the environment a pane of this deployment runs under: where an env_delete list dropped them, sudo's built-in one among them, which holds PYTHONPATH, TERMINFO and other names no rule need name, let them through with `Defaults:<daemon user> env_delete -= \"%s\"`, or take them out of the daemon's own environment, which works whatever dropped them (docs/deployment.md, \"Running panes as their own user\", names what else drops a name)",
		p.account.Name, strings.Join(dropped, ", "), strings.Join(dropped, " "))
}

// keys refuses a deployment whose pane user reads a key of the daemon's own
// (config.DaemonKeyFiles) and one whose pane user cannot read an overlay a pane names
// (paneOverlays). Both are one `can-read` run, since both are the same question asked of the
// same user, and only of paths the daemon has already read as regular files itself.
//
// Each path is asked about once, as DaemonKeyFiles names each of its own once: a deployment that
// names one overlay for several roles — the shape docs/kubernetes.md and the running-legion guide
// write, where the implementer, the tester and the merger share one file — names that path as
// many times as it has roles, and the answers, which are one per path, would then be fewer than
// the paths asked about. The answers are the helper's, so a line that names a path the request
// did not ask about, or a second line for one it did, is refused as a line that does not decode
// is: what the probe reads is one answer for each path it asked about, and nothing else. Why an
// overlay could not be read is the helper's own words, which the refusal quotes cut
// (paneuser.CutText). A helper that ended or was stopped before it answered
// (paneuser.Unanswered) proves nothing of either, and is an unansweredProbe. A fault the helper
// already answered — a key of the daemon's that user can read, or an overlay it cannot — refuses
// whatever the helper did after that line, as selfTest's does; a run that answered for every path
// with no fault and whose helper did not then finish is still an unansweredProbe.
func (p paneUserProbe) keys(ctx context.Context) error {
	keys, overlays := config.DaemonKeyFiles(p.cfg, p.lookup), paneOverlays(p.cfg)
	paths := make([]string, 0, len(keys)+len(overlays))
	seen := map[string]bool{}
	for _, asked := range slices.Concat(keys, overlays) {
		if seen[asked.Path] {
			continue
		}
		seen[asked.Path] = true
		paths = append(paths, asked.Path)
	}
	if len(paths) == 0 {
		return nil
	}
	ctx, done := p.opBound(ctx, paneuser.OpCanRead)
	defer done()
	answers := make(map[string]paneuser.CanReadAnswer, len(paths))
	err := p.host.Host(ctx, paneuser.OpCanRead, paneuser.CanReadRequest{Paths: paths}, func(line []byte) error {
		var answer paneuser.CanReadAnswer
		if err := json.Unmarshal(line, &answer); err != nil {
			return fmt.Errorf("read what the pane user %s answered of a file it was asked about: %w", p.account.Name, paneuser.CutError(err.Error()))
		}
		switch _, again := answers[answer.Path]; {
		case !seen[answer.Path]:
			return fmt.Errorf("the pane user %s answered of %s, which it was not asked about", p.account.Name, paneuser.CutText(answer.Path))
		case again:
			return fmt.Errorf("the pane user %s answered of %s a second time, and the can-read op answers once for each file it is asked about", p.account.Name, answer.Path)
		}
		answers[answer.Path] = answer
		return nil
	})
	if err != nil && !paneuser.Unanswered(err) {
		return fmt.Errorf("runtime.tmux.pane_user is %s, and this daemon could not ask that user which of its files it reads: %w; %s", p.account.Name, err, paneUserSudoRule)
	}
	// Every fault an answer named refuses however the helper ended after writing it: a pane that
	// stops or kills the helper after its line cannot turn a readable key or an unreadable overlay
	// into an unanswered probe.
	for _, key := range keys {
		if answer, ok := answers[key.Path]; ok && answer.Readable {
			return fmt.Errorf("runtime.tmux.pane_user is %s, and that user can read %s (%s), which is a key of this daemon's own: every pane would read it. Make it unreadable to that user — `chmod o-rwx,g-rwx %s` as its owner, or move it under a directory only the daemon's user may enter — and start the daemon again",
				p.account.Name, key.Setting, key.Path, key.Path)
		}
	}
	for _, overlay := range overlays {
		if answer, ok := answers[overlay.Path]; ok && !answer.Readable {
			return fmt.Errorf("%s names %s, which the pane user %s could not read (%s): a pane's Oh My Pi refuses to start on an overlay it cannot read, and every pane runs as that user",
				overlay.Setting, overlay.Path, p.account.Name, paneuser.CutText(answer.Why))
		}
	}
	if err != nil {
		if len(answers) == len(paths) {
			return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the can-read of `legion worker-shim host` as that user answered for every file with no fault and then ended before it finished: %w", p.account.Name, err)}
		}
		return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the can-read of `legion worker-shim host` as that user ended before it answered which of this daemon's files that user reads: %w", p.account.Name, err)}
	}
	if len(answers) != len(paths) {
		return fmt.Errorf("runtime.tmux.pane_user is %s, and `legion worker-shim host can-read` answered for %d of the %d files it was asked about: %s", p.account.Name, len(answers), len(paths), paneUserSudoRule)
	}
	return nil
}

// roleOverlay is one Oh My Pi settings overlay a role of this deployment names in its
// PI_CONFIG_FILES after the operator's own: the key the operator wrote it under with its path
// (KeyFile), and who reads it, as a refusal of the file names the two (`<key> names <path>,
// which <reader>: <why>`).
type roleOverlay struct {
	config.KeyFile
	reader string
}

// roleOverlays is every overlay a role names after the operator's own: each role's own
// (`role_config_files`) and every declared arm's, whatever its experiment's mode is, since a
// unit already drawn into an arm names that arm's files under any mode. The block's own arm
// (config.Variant.MemoryBlock) names its reader in the block's own words, which the
// documentation quotes, and every arm of the `experiments` key, `experiments.memory` included,
// in the experiments'.
func roleOverlays(cfg config.Config) []roleOverlay {
	var overlays []roleOverlay
	for _, role := range cfg.OverlayRoles() {
		for _, file := range cfg.RoleConfigFiles[role] {
			overlays = append(overlays, roleOverlay{
				KeyFile: config.KeyFile{Setting: "role_config_files." + string(role), Path: file},
				reader:  fmt.Sprintf("the %s's Oh My Pi could not read", role),
			})
		}
	}
	for _, declared := range cfg.ExperimentsDeclared() {
		for _, variant := range declared.Variants {
			reader := "a role drawn into that arm could not read"
			if variant.MemoryBlock {
				reader = "a memory-group role's Oh My Pi could not read"
			}
			for _, file := range variant.ConfigFiles {
				overlays = append(overlays, roleOverlay{
					KeyFile: config.KeyFile{Setting: variant.ConfigFilesField, Path: file},
					reader:  reader,
				})
			}
		}
	}
	return overlays
}

// paneOverlays is every Oh My Pi settings overlay a pane of this deployment names in its
// PI_CONFIG_FILES, with the key the operator wrote each under: the operator's own
// (`runtime.tmux.pi_config_files`), which every pane names, and each role's (roleOverlays).
// Legion names no overlay of its own, so these are the whole of it.
func paneOverlays(cfg config.Config) []config.KeyFile {
	var overlays []config.KeyFile
	if block := cfg.Runtime.Tmux; block != nil {
		for _, file := range block.PiConfigFiles {
			overlays = append(overlays, config.KeyFile{Setting: "runtime.tmux.pi_config_files", Path: file})
		}
	}
	for _, overlay := range roleOverlays(cfg) {
		overlays = append(overlays, overlay.KeyFile)
	}
	return overlays
}

// refuseOutsideThePaneUsersGroup refuses a daemon that is not a member of the pane user's own
// group — neither its effective gid nor one of its supplementary groups, as daemonGroups counts
// membership — which is the group every file and directory the panes read is given
// (paneuser.Modes): a process may give a file away only to a group it is itself in, so such a
// daemon would write the launch secrets, the provider keys and the worker stream socket where no
// pane could read them, and every launch would fail. The refusal names the group and says to
// restart the daemon, because a process keeps the groups it started with: an operator who runs
// the usermod while the daemon runs sees nothing change until it is started again.
func refuseOutsideThePaneUsersGroup(account paneuser.Account) error {
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("read the groups this daemon is a member of: %w", err)
	}
	if os.Getegid() == account.GID || slices.Contains(groups, account.GID) {
		return nil
	}
	gid := strconv.Itoa(account.GID)
	group := gid
	if found, err := user.LookupGroupId(gid); err == nil {
		group = found.Name
	}
	return fmt.Errorf("runtime.tmux.pane_user is %s, and this daemon is not a member of that user's group %s (gid %s): run `usermod -aG %s <the daemon's user>` as root and start the daemon again, since a process keeps the groups it was started with", account.Name, group, gid, group)
}

// checkRoleConfigFiles refuses an overlay of role_config_files, or of the project's `memory`
// block, that is not a file a pane that names it could read, naming the key, the file and the
// role that reads it (roleOverlays): a pane's Oh My Pi refuses to start on an overlay it cannot
// read, and every pane of such a deployment runs on this host as this daemon's user. A
// deployment whose panes run as a Unix user of their own asks that user instead, of these
// overlays and of the operator's own (paneUserProbe.keys). Under kubernetes the files are the
// pods' mounts', which only the image probe reads.
func checkRoleConfigFiles(cfg config.Config) error {
	for _, overlay := range roleOverlays(cfg) {
		if err := podsafety.CheckOverlay(overlay.Path); err != nil {
			return fmt.Errorf("%s names %s, which %s: %w", overlay.Setting, overlay.Path, overlay.reader, err)
		}
	}
	return nil
}

// CheckedNATS is whom the daemon's NATS credentials authenticate as, as CheckStart read them: the
// pane seed's user and the daemon seed's user by public key, and the account the daemon's service
// token names (nats_daemon_service_token_file, else NATS_DAEMON_SERVICE_TOKEN_FILE), each "" when
// the daemon has no such credential; never a seed or a token. The service token is refused beside
// a daemon seed, so DaemonUser and DaemonServiceAccount are never both set.
type CheckedNATS struct {
	PaneUser, DaemonUser, DaemonServiceAccount string
}

// CheckStart is `legion config check`'s reading of what boot reads before it writes
// anything (readBoot), over the daemon's environment (environ, the `os.Environ()` form of the
// process the check runs in, which is the daemon's own; and the process's for the OMP
// invocation), then of postgres_dsn as the store reads it before it opens a connection
// (store.PoolConfig, which parses the DSN and opens nothing): nil when boot would get past every
// such refusal, whom the daemon's NATS credentials authenticate as (CheckedNATS), never a
// credential, and the warnings boot logs of what the operator configured that the daemon takes
// and warns of (checkOperatorConfig) and of a boot probe of the pane user that ended or was
// stopped before it answered or finished, or could not read its self-test helper's /proc entry,
// which refuses nothing at boot either (probedPaneUser):
// the check reads the probe by the boot's rule, refusing where this host's /proc hides the pane
// user's processes from the daemon, which the probe's run judges from the daemon's own mount
// before any helper runs (paneUserProbe.run), where sudo refused the rule or where the probe
// answered a fault. The store refuses a postgres_dsn pgx cannot parse, such as a
// malformed URL, a bad pool_* key or an sslrootcert, sslcert or sslkey file it cannot read, and
// one whose default_query_exec_mode the store's text rule cannot run in. pgx fills what the DSN
// leaves unset from the process's own PG* environment variables, whatever environ holds, as it
// does at boot. Each such refusal is pgdsn.ConnectError, as store.Open wraps it: a DSN pgx cannot
// parse is named by its setting alone, with none of pgx's text, since that text quotes the DSN (a
// keyword DSN's password among it, which pgx masks only when written `password=<value>`); any
// other refusal names the DSN's address and the driver's detail, never the DSN's password.
func CheckStart(cfg config.Config, environ []string) (CheckedNATS, []string, error) {
	return checkStartWith(cfg, environ, os.Getenv, thisHost())
}

// checkStartWith is CheckStart over getenv, the environment Oh My Pi is resolved from (readBoot),
// and host, the steps readTmux asks this host about the pane user through (paneUserHost), which a
// boot's test stands in for (overrides.paneUser). CheckStart passes os.Getenv and thisHost, which
// read the process's own and this host's.
func checkStartWith(cfg config.Config, environ []string, getenv func(string) string, host paneUserHost) (CheckedNATS, []string, error) {
	r, err := readBoot(cfg, environ, getenv, true, host, slog.New(slog.DiscardHandler))
	if err != nil {
		return CheckedNATS{}, nil, err
	}
	if _, err := store.PoolConfig(cfg.PostgresDSN); err != nil {
		return CheckedNATS{}, nil, pgdsn.ConnectError(store.DSNSetting, cfg.PostgresDSN, err)
	}
	checked := CheckedNATS{PaneUser: r.paneNatsUser}
	switch r.nats.credential.Source() {
	case natsauth.SourceDaemonSeed:
		checked.DaemonUser = r.nats.user
	case natsauth.SourceServiceToken:
		checked.DaemonServiceAccount = r.nats.user
	}
	return checked, r.warnings, nil
}
