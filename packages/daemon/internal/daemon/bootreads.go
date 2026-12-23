package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

type bootReads struct {
	project, operatorToken string
	paneDispatchToken      string
	stateToken             string
	secrets                map[string]string
	paneNatsUser           string
	nats                   natsConnection
	privateNameRules       *leakguard.RuleSet
	instructions           []byte
	planGuidance           []byte
	variantInstructions    []variantInstructions
	hookPrompts            map[string]string
	rolePrompts            []rolePrompt
	tmux                   tmuxReads
	sandbox                sandboxReads
	warnings               []string
}

const sharedBearerRefusal = "dispatch_url is set but dispatch_token_broker is not true: Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the token it trades at the secrets broker, so a daemon on the shared dispatch_token_file bearer can finish no step; set dispatch_token_broker: true, beside dispatch_token_file under runtime tmux (the panes' bearer) and beside runtime.kubernetes.agent_secrets.exchange_audience under runtime kubernetes"

type variantInstructions struct {
	experiment string
	variant    config.Variant
	contents   []byte
}

type rolePrompt struct {
	name   claim.Role
	source string
	words  []byte
	read   func() ([]byte, error)
}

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
	if err := natsauth.RefuseServiceTokenBesideDaemonSeed(cfg.NatsDaemonNkeySeedFile, cfg.NatsDaemonServiceTokenFile, lookup); err != nil {
		return bootReads{}, err
	}
	if r.secrets, err = readLaunchSecrets(cfg, lookup); err != nil {
		return bootReads{}, err
	}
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
	if r.tmux.unproven != nil {
		warning := r.tmux.unproven.warning()
		log.Warn(warning)
		r.warnings = append(r.warnings, warning)
	}
	return r, nil
}

type natsConnection struct {
	seed       string
	user       string
	paneUser   bool
	credential natsauth.Credential
}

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

func (c natsConnection) log(log *slog.Logger) {
	log.Info("legion daemon connects to NATS", "user", c.user, "paneUser", c.paneUser, "seed", string(c.credential.Source()))
}

type tmuxReads struct {
	launches map[runtime.Backend]launchReads
	tmuxPath string
	tools    map[string]string
	environ  []string
	pane     *paneuser.Deployment
	unproven *launchProbe
}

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

type roleOverlay struct {
	config.KeyFile
	reader string
}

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
