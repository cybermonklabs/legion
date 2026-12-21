package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"slices"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
	project, operatorToken string
	// paneDispatchToken is the bearer every tmux pane presents to Dispatch, dispatch_token_file's:
	// never the token the daemon trades for its own session, which is its only Dispatch credential.
	paneDispatchToken string
	// stateToken is the read-only bearer state_token_file holds, "" when the file names none.
	stateToken          string
	secrets             map[string]string
	paneNatsUser        string             // the pane seed's user's public key, "" with no pane seed
	nats                natsConnection     // the user the daemon's own NATS connection authenticates as
	privateNameRules    *leakguard.RuleSet // compiled from the launch secret leakguard.RulesSecret; nil when the deployment names no rule file
	instructions        []byte             // nil when the configuration names none
	planGuidance        []byte             // nil when the configuration names none
	variantInstructions []variantInstructions
	hookPrompts         map[string]string // the words of each hook whose prompt_file names a file, by hook name; nil while no hook names one
	rolePrompts         []rolePrompt      // the words read for each role with a configured prompt file
	tmux                tmuxReads         // runtime: tmux
	sandbox             sandboxReads      // runtime: kubernetes
	answers             answersReads
	// warnings are the lines of what the operator configured that the daemon takes and warns of
	// (checkOperatorConfig), and the line of a boot probe of the pane user that ended before it
	// answered or finished, or could not read its self-test helper's /proc entry
	// (launchProbe.warning).
	warnings []string
}

// sharedBearerRefusal is readBoot's refusal of a daemon that configures dispatch_url on the shared
// dispatch_token_file bearer, naming the setting that fixes it.
const sharedBearerRefusal = "dispatch_url is set but dispatch_token_broker is not true: Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the token it trades at the secrets broker, so a daemon on the shared dispatch_token_file bearer can finish no step; set dispatch_token_broker: true, beside dispatch_token_file under runtime tmux (the panes' bearer) and beside runtime.kubernetes.agent_secrets.exchange_audience under runtime kubernetes"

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
// shape (config.CheckProjectKey), the project token, the operator bearer's file, the read-only
// state bearer's file when configured (state_token_file), operator configuration colliding with
// Legion's own (checkOperatorConfig, whose warnings it logs on log, each as it reads), the
// daemon's service token set beside a setting of its own NATS nkey seed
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
	if cfg.StateTokenFile != "" {
		if r.stateToken, err = config.ReadSecretPointer("state_token_file", cfg.StateTokenFile); err != nil {
			return bootReads{}, err
		}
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
	// Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the
	// token it trades at the secrets broker, so a daemon that writes Dispatch is on
	// dispatch_token_broker; this refusal is where a loaded configuration and a test's own struct
	// meet it (run, `legion config check` and probe-image all read here). The loader takes the
	// transition file only beside the broker under kubernetes: a launch into a pod built before the
	// setting carries that shared token, and the daemon's own calls never present it. Under tmux a
	// pane has no identity to trade, so dispatch_token_file stays the panes' bearer, which the loader
	// requires there, and the daemon's own calls never present it.
	if cfg.DispatchURL != "" && !cfg.DispatchTokenBroker {
		return bootReads{}, errors.New(sharedBearerRefusal)
	}
	credential := sandbox.DispatchCredential{Broker: cfg.DispatchTokenBroker}
	switch {
	case cfg.DispatchTokenBroker && cfg.DispatchTokenTransitionFile != "":
		if credential.Transition, err = config.ReadSecretPointer("dispatch_token_transition_file", cfg.DispatchTokenTransitionFile); err != nil {
			return bootReads{}, err
		}
	case cfg.DispatchURL != "" && cfg.Runtime.Name == "tmux":
		if r.paneDispatchToken, err = config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile); err != nil {
			return bootReads{}, err
		}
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
	if cfg.Answers != nil {
		// A pod without a runner needs none of the answer loop's boot dependencies.
		if answerPodRefusal(*cfg.Answers, lookup) == nil {
			r.answers, err = readAnswersBoot(cfg, r.tmux, lookup)
			if err != nil {
				return bootReads{}, err
			}
		}
		r.answers.dispatch = answersDispatch(lookup, cfg.StateDir, cfg.DispatchURL, cfg.DispatchTokenFile, dispatchInstall, cfg.DispatchTokenBroker)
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

type answersReads struct {
	gh                      string
	leakCheck, leakCheckTag string
	backfillDSN             string
	sessionTableURL         string // Set only after starting the Cloud SQL proxy.
	dispatch                dispatchFound
}

func readAnswersBoot(cfg config.Config, tmux tmuxReads, lookup func(string) (string, bool)) (answersReads, error) {
	var r answersReads
	var err error
	if r.gh, err = answersGH(lookup, cfg.StateDir, tmux.tools); err != nil {
		return answersReads{}, err
	}
	if r.leakCheck, r.leakCheckTag, err = answersLeakCheck(cfg.Runtime.Name, cfg.LeakCheck, lookup); err != nil {
		return answersReads{}, err
	}
	r.backfillDSN = tmux.sessionDSN
	if file := cfg.Answers.ConversationStore.DSNFile; r.backfillDSN == "" && file != "" {
		r.backfillDSN, err = readPostgresURL("answers.conversation_store.dsn_file", file)
		if err != nil {
			return answersReads{}, err
		}
	}
	return r, nil
}

func readPostgresURL(key, file string) (string, error) {
	dsn, err := config.ReadSecretPointer(key, file)
	if err != nil {
		return "", err
	}
	if parsed, err := url.Parse(dsn); err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return "", fmt.Errorf("%s names %s, which holds no postgres:// URL", key, file)
	}
	if err := pgdsn.Refusal(key+" names "+file+", whose URL", dsn); err != nil {
		return "", err
	}
	return dsn, nil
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
	launches   map[runtime.Backend]launchReads // Oh My Pi's absent when boot does not run the host's Oh My Pi
	tmuxPath   string                          // the tmux this daemon's runtime runs (tmux.Options.TmuxPath)
	tools      map[string]string               // nil without a repository
	sessionDSN string                          // "" under the files store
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
	if file := cfg.Runtime.Tmux.SessionDSN(); file != "" {
		if r.sessionDSN, err = readPostgresURL("runtime.tmux.session_dsn_file", file); err != nil {
			return tmuxReads{}, err
		}
	}
	return r, nil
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
// (pg.PoolConfig, which parses the DSN and opens nothing): nil when boot would get past every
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
	if _, err := pg.PoolConfig(cfg.PostgresDSN); err != nil {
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
