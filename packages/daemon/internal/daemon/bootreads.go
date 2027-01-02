package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"

	"github.com/sjawhar/envoy/pgdsn"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
	instructions           []byte
	planGuidance           []byte
	variantInstructions    []variantInstructions
	hookPrompts            map[string]string
	tmux                   tmuxReads
	sandbox                sandboxReads
	answers             answersReads

	warnings               []string
	callerRecords          kubernetes.Interface
}

const sharedBearerRefusal = "dispatch_url is set but dispatch_token_broker is not true: Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the token it trades at the secrets broker, so a daemon on the shared dispatch_token_file bearer can finish no step; set dispatch_token_broker: true, beside dispatch_token_file under runtime tmux (the bearer each Claude Code pane and each agent of a role in acp_roles presents, where every other Oh My Pi pane trades a session of its own) and beside runtime.kubernetes.agent_secrets.exchange_audience under runtime kubernetes"

type variantInstructions struct {
	experiment string
	variant    config.Variant
	contents   []byte
}

func readBoot(cfg config.Config, environ []string, getenv func(string) string, hostOMP bool, host paneUserHost, paneLegion string, log *slog.Logger) (bootReads, error) {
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
	if cfg.RoleService && natsCredential.Source() != natsauth.SourceServiceToken {
		return bootReads{}, fmt.Errorf("role_service: true needs the daemon's own service token, by %s or %s: the auth service gives the rights to the role service to that token alone", natsauth.ServiceTokenFileKey, natsauth.ServiceTokenFileVariable)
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
	case cfg.DispatchURL != "" && cfg.Runtime.Name == "tmux" && !cfg.PanesUseOnlyTheBroker():
		if r.paneDispatchToken, err = config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile); err != nil {
			return bootReads{}, err
		}
	}
	switch cfg.Runtime.Name {
	case "tmux":
		r.tmux, err = readTmux(cfg, environ, getenv, hostOMP, host, paneLegion, log)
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
	if cfg.CallerRecords != nil {
		if r.callerRecords, err = callerRecordsClient(cfg); err != nil {
			return bootReads{}, err
		}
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

func (c natsConnection) log(log *slog.Logger, scopedIntake bool) {
	log.Info("legion daemon connects to NATS", "user", c.user, "paneUser", c.paneUser, "seed", string(c.credential.Source()), "scopedIntake", scopedIntake)
}

type tmuxReads struct {
	launches map[runtime.Backend]launchReads
	tmuxPath string
	tools    map[string]string
	sessionDSN string                          // "" under the files store

	environ  []string
	pane     *paneuser.Deployment
	unproven *launchProbe
}

func readTmux(cfg config.Config, environ []string, getenv func(string) string, hostOMP bool, host paneUserHost, paneLegion string, log *slog.Logger) (tmuxReads, error) {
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
	if err := tmux.CheckOperatorNames(environ, account, paneEnv, providerKeys, cfg.DispatchURL != "", cfg.DispatchTokenBroker); err != nil {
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
		read, err := host.deployment(cfg, environ, lookup, account, sudo, paneLegion)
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

type roleOverlay struct {
	config.KeyFile
	reader string
}

func roleOverlays(cfg config.Config) []roleOverlay {
	var overlays []roleOverlay
	for _, role := range config.RoleConfigRoles {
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

type CheckedNATS struct {
	PaneUser, DaemonUser, DaemonServiceAccount string
}

// Where a separate tmux pane user is configured, paneLegion is the legion its sudo rule permits.
func CheckStart(cfg config.Config, environ []string, paneLegion string) (CheckedNATS, []string, error) {
	return checkStartWith(cfg, environ, os.Getenv, thisHost(), paneLegion)
}

func checkStartWith(cfg config.Config, environ []string, getenv func(string) string, host paneUserHost, paneLegion string) (CheckedNATS, []string, error) {
	r, err := readBoot(cfg, environ, getenv, true, host, paneLegion, slog.New(slog.DiscardHandler))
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
