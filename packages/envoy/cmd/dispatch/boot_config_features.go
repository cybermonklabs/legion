//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/pgdsn"
)

var (
	// All Dispatch boot settings that name projects use the same whole-key pattern.
	projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)
	rosterServiceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

func exclusionRosterReaders(value string) (map[string]string, error) {
	const setting = "DISPATCH_EXCLUSION_ROSTER_READERS"
	readers := make(map[string]string)
	for i, entry := range strings.Fields(value) {
		project, service, found := strings.Cut(entry, "=")
		if !found || !projectKeyPattern.MatchString(project) || !rosterServiceName.MatchString(service) {
			return nil, fmt.Errorf("%s entry %d must be PROJECT=service", setting, i+1)
		}
		if readers[project] != "" {
			return nil, fmt.Errorf("%s repeats a project at entry %d", setting, i+1)
		}
		readers[project] = service
	}
	return readers, nil
}

// outageIssueProjects reads DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS: project keys separated by
// white space, as the broker's BROKER_EXCHANGE_ISSUE_CREATE_PODS separates its pairs. It refuses a
// word that is no project key and a key named twice.
func outageIssueProjects(value string) ([]string, error) {
	const setting = "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"
	projects := strings.Fields(value)
	for i, project := range projects {
		if !projectKeyPattern.MatchString(project) {
			return nil, fmt.Errorf("%s entry %d (%q) is no project key: %s", setting, i+1, project, contracts.ProjectKeyRule)
		}
		if slices.Contains(projects[:i], project) {
			return nil, fmt.Errorf("%s names project %s twice", setting, project)
		}
	}
	return projects, nil
}

func collectBootFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env, problems.logger)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	boot.RedeliveryHook, err = redeliveryHook(env)
	problems.invalid("DISPATCH_REDELIVERY_HOOK", err)
	boot.MergeWindowRepos, err = mergeWindowRepos(env, boot.NATSDisabled)
	problems.invalid("DISPATCH_MERGE_WINDOW_REPOS", err)
	mergeWindowReposValid := err == nil
	boot.MergeWindowWorkerURL = mergeWindowWorkerURL(env, boot.MergeWindowRepos, problems)
	// A setting whose entries name the window's repositories is judged on its own value
	// (withoutRepos), then each entry beside the list and bases (withRepos), on which its entries
	// rest, so it is open beside a refused list.
	keyedByRepository := func(name string, withoutRepos, withRepos func() error, bases ...string) {
		if err := withoutRepos(); err != nil {
			problems.invalid(name, err)
			return
		}
		var err error
		if mergeWindowReposValid {
			err = withRepos()
		}
		problems.beside(name, "invalid", err, append([]string{"DISPATCH_MERGE_WINDOW_REPOS"}, bases...)...)
	}
	keyedByRepository("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", func() error { return mergeWindowQueueCapsWithoutRepos(env) }, func() (err error) {
		boot.MergeWindowQueueCaps, err = mergeWindowQueueCaps(env, boot.MergeWindowRepos)
		return err
	})
	keyedByRepository("DISPATCH_MERGE_BOT_MODES", func() error { return mergeBotModesWithoutRepos(env) }, func() (err error) {
		boot.MergeBotModes, err = mergeBotModes(env, boot.MergeWindowRepos)
		return err
	})
	// Unset, the sizes are needed only beside a repository whose bot records.
	var sizesNeeded error
	sizesSet := strings.TrimSpace(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES")) != ""
	if sizesSet {
		keyedByRepository("DISPATCH_MERGE_BOT_GROUP_SIZES", func() error {
			err := mergeBotGroupSizesWithoutRepos(env)
			if err != nil && mergeWindowReposValid && !problems.has("DISPATCH_MERGE_BOT_MODES") {
				_, err = mergeBotGroupSizes(env, boot.MergeWindowRepos, boot.MergeBotModes)
			}
			return err
		}, func() (err error) {
			boot.MergeBotGroupSizes, err = mergeBotGroupSizes(env, boot.MergeWindowRepos, boot.MergeBotModes)
			return err
		}, "DISPATCH_MERGE_BOT_MODES")
	} else if mergeWindowReposValid {
		boot.MergeBotGroupSizes, sizesNeeded = mergeBotGroupSizes(env, boot.MergeWindowRepos, boot.MergeBotModes)
	}
	problems.setTogether([]togetherMember{member("DISPATCH_MERGE_BOT_GROUP_SIZES", sizesSet)}, func(accepted func(string) bool) bool {
		return sizesNeeded != nil && accepted("DISPATCH_MERGE_WINDOW_REPOS") && accepted("DISPATCH_MERGE_BOT_MODES")
	}, func([]string) error { return sizesNeeded })
	keyedByRepository("DISPATCH_MERGE_BOT_STACKS", func() error { return mergeBotStacksWithoutRepos(env) }, func() (err error) {
		boot.MergeBotStacks, err = mergeBotStacks(env, boot.MergeWindowRepos)
		return err
	})
	writes := slices.ContainsFunc(boot.MergeWindowRepos, func(repo string) bool { return mergeBotModeProfiles(boot.MergeBotModes.Of(repo)) != nil })
	boot.MergeBotBroker = mergeBotBroker(env, boot.TestHooksEnabled, func(accepted func(string) bool) bool {
		return writes && accepted("DISPATCH_MERGE_WINDOW_REPOS") && accepted("DISPATCH_MERGE_BOT_MODES")
	}, problems)
	boot.MergeGroupCancels, err = mergeGroupCancels(env, boot.NATSDisabled)
	problems.invalid("DISPATCH_MERGE_GROUP_CANCELS", err)
	boot.CancelApp = cancelApp(env, boot.MergeGroupCancels, problems)
	boot.MergeWindowApprovalCheck = mergeWindowApprovalCheck(env, boot.MergeWindowRepos, mergeWindowReposValid, problems)
	if value, set := env.lookup("DISPATCH_CLOSE_PULL_REQUESTS"); set {
		if value != "on" {
			problems.invalid("DISPATCH_CLOSE_PULL_REQUESTS", errors.New(`DISPATCH_CLOSE_PULL_REQUESTS must be unset or set to "on"`))
		} else {
			boot.ClosePullRequests = true
		}
	}
	for _, setting := range []struct {
		name   string
		target *bool
	}{
		{"DISPATCH_TEST_ROSTER_UNCACHED", &boot.ListenerRosterUncached},
		{"DISPATCH_TEST_EMBEDDER_OFF", &boot.EmbedderOff},
		{"DISPATCH_TEST_CREATE_STAGED", &boot.CreateStaged},
		{"DISPATCH_TEST_RECONCILE_AT_START", &boot.ReconcileAtStart},
		{"DISPATCH_TEST_MIGRATE_WAIT_ONCE", &boot.MigrateWaitOnce},
		// kept for one release: decisions-step
		{"DISPATCH_TEST_HOLD_DECISIONS_STEP", &boot.HoldDecisionsStep},
		{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", &boot.ArchitectureImportAtStart},
		{"DISPATCH_TEST_CI_RECONCILE_AT_START", &boot.CIReconcileAtStart},
		{"DISPATCH_TEST_MERGE_BOT_FAST", &boot.MergeBotFast},
	} {
		problems.invalid(setting.name, testHookBool(env, setting.name, boot.TestHooksEnabled, setting.target))
	}
	if step, set := env.lookup("DISPATCH_MIGRATE_STEP"); set {
		switch step {
		case "off":
		case "on":
			boot.MigrateStep = true
		default:
			problems.invalid("DISPATCH_MIGRATE_STEP", fmt.Errorf("DISPATCH_MIGRATE_STEP=%q (expected on or off)", step))
		}
	}
	boot.ParentStatusRuleProjects, err = parentStatusRuleProjects(env)
	problems.invalid("DISPATCH_PARENT_STATUS_RULE_PROJECTS", err)
	identityMode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	checkSignInSettings(boot, identityMode, problems)
	var devSignIn bool
	switch flag := env.get("DISPATCH_DEV_SIGNIN"); flag {
	case "":
	case "1":
		devSignIn = true
	default:
		problems.invalid("DISPATCH_DEV_SIGNIN", fmt.Errorf("DISPATCH_DEV_SIGNIN=%q (expected 1 or unset)", flag))
	}
	// The shared key only ever replaces dev sign-in's per-process key; a server without the flag
	// would ignore it, and a value an operator sets expecting it to sign their deployment's cookies
	// would sign nothing.
	if boot.DevSignInSharedKey != "" {
		var refusal error
		if !devSignIn {
			refusal = errors.New("DISPATCH_DEV_SIGNIN_SHARED_KEY is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_SIGNING_KEY to give a deployment's processes one key")
		}
		problems.beside("DISPATCH_DEV_SIGNIN_SHARED_KEY", "conflict", refusal, "DISPATCH_DEV_SIGNIN")
	}

	resolveIdentity(&boot, env, identityMode, problems)
	envoyURL := strings.TrimSpace(env.get("ENVOY_URL"))
	if envoyURL == "" {
		envoyURL = defaultEnvoyURL
	}
	if value, err := httpURLSetting("ENVOY_URL", "the Envoy listener's URL", envoyURL); err != nil {
		problems.invalid("ENVOY_URL", err)
	} else {
		boot.EnvoyURL = value
	}

	// The pair's both-or-neither rule lives in internal/oidc so the listener applies the same one,
	// and the list's form is the broker's BROKER_K8S_OIDC_ISSUER's (oidc.ParseNamedIssuers); no
	// verifier is built here, since this function reads the environment and returns errors and
	// nothing else. The two are set together (setTogether).
	_, audience, pairErr := oidc.PairFromEnv(env.get, "DISPATCH_OIDC_ISSUER", "DISPATCH_OIDC_AUDIENCE")
	issuers := strings.TrimSpace(env.get("DISPATCH_OIDC_ISSUER"))
	boot.OIDCIssuers, err = oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", issuers)
	problems.invalid("DISPATCH_OIDC_ISSUER", err)
	audienceSet := strings.TrimSpace(env.get("DISPATCH_OIDC_AUDIENCE")) != ""
	problems.setTogether([]togetherMember{member("DISPATCH_OIDC_ISSUER", issuers != ""), member("DISPATCH_OIDC_AUDIENCE", audienceSet)}, nil,
		func([]string) error { return pairErr })
	boot.OIDCAudience = audience
	// The readers' and the access accounts' issuer names are judged beside the issuers, so a
	// refused or missing issuer setting withholds that judgment, and only an entry with no subject
	// is named beside it.
	issuersJudged := err == nil && (issuers != "" || !audienceSet)
	readers := strings.Fields(env.get("DISPATCH_PROJECT_REPOSITORY_READERS"))
	err = serviceSubjectShapes("DISPATCH_PROJECT_REPOSITORY_READERS", readers)
	problems.invalid("DISPATCH_PROJECT_REPOSITORY_READERS", err)
	if err == nil && issuersJudged {
		boot.ProjectRepositoryReaders, err = serviceSubjects("DISPATCH_PROJECT_REPOSITORY_READERS", readers, boot.OIDCIssuers)
		problems.beside("DISPATCH_PROJECT_REPOSITORY_READERS", "invalid", err, "DISPATCH_OIDC_ISSUER")
	}
	var accessAccounts []string
	for entry := range strings.SplitSeq(env.get("DISPATCH_ACCESS_ACCOUNTS"), ",") {
		if subject := strings.TrimSpace(entry); subject != "" {
			accessAccounts = append(accessAccounts, subject)
		}
	}
	err = serviceSubjectShapes("DISPATCH_ACCESS_ACCOUNTS", accessAccounts)
	problems.invalid("DISPATCH_ACCESS_ACCOUNTS", err)
	if err == nil && issuersJudged {
		boot.AccessAccounts, err = serviceSubjects("DISPATCH_ACCESS_ACCOUNTS", accessAccounts, boot.OIDCIssuers)
		problems.beside("DISPATCH_ACCESS_ACCOUNTS", "invalid", err, "DISPATCH_OIDC_ISSUER")
	}
	boot.ExclusionRosterReaders, err = exclusionRosterReaders(env.get("DISPATCH_EXCLUSION_ROSTER_READERS"))
	problems.invalid("DISPATCH_EXCLUSION_ROSTER_READERS", err)

	agentSecretsURL := strings.TrimSuffix(strings.TrimSpace(env.get("DISPATCH_AGENT_SECRETS_URL")), "/")
	tokenFile := strings.TrimSpace(env.get(dispatchcipher.TokenFileSetting))
	if agentSecretsURL != "" {
		if err := agentSecretsURLRefusal(agentSecretsURL); err != nil {
			problems.invalid("DISPATCH_AGENT_SECRETS_URL", err)
		} else {
			boot.AgentSecretsURL, boot.AgentSecretsTokenFile = agentSecretsURL, tokenFile
		}
	}
	problems.setTogether([]togetherMember{member(dispatchcipher.TokenFileSetting, tokenFile != "")}, func(accepted func(string) bool) bool {
		return agentSecretsURL != "" && accepted("DISPATCH_AGENT_SECRETS_URL")
	}, func([]string) error {
		return errors.New(dispatchcipher.TokenFileSetting + " is required when DISPATCH_AGENT_SECRETS_URL is set: Dispatch calls the broker with its own projected Kubernetes ServiceAccount token")
	})
	collectResultsGitHub(env, &boot, problems)
	// The value is strict, as DISPATCH_DEV_SIGNIN's is: a misspelt `on` must refuse the boot, not
	// leave a deployment that meant to refuse issue creation taking it.
	boot.IssueCreateScope, err = strictOnOffSetting(env, "DISPATCH_ISSUE_CREATE_SCOPE")
	problems.invalid("DISPATCH_ISSUE_CREATE_SCOPE", err)
	boot.OutageIssueProjects, err = outageIssueProjects(env.get("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"))
	problems.invalid("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", err)
	boot.ProofOrigins, err = proofOriginEntries(env.get("DISPATCH_PROOF_ORIGINS"))
	problems.invalid("DISPATCH_PROOF_ORIGINS", err)
	// Their hosts beside the canonical origin's are checked once it is read (checkServedOrigins).
	boot.ServedOrigins, err = parseOriginList("DISPATCH_SERVED_ORIGINS", env.get("DISPATCH_SERVED_ORIGINS"))
	problems.invalid("DISPATCH_SERVED_ORIGINS", err)
	boot.FormerOrigins, err = parseOriginList("DISPATCH_FORMER_ORIGINS", env.get("DISPATCH_FORMER_ORIGINS"))
	problems.invalid("DISPATCH_FORMER_ORIGINS", err)
	// Their hosts beside Dispatch's own addresses are checked with those (checkConversationFrameOrigins).
	boot.ConversationFrameOrigins, err = parseConversationFrameOrigins(env.get(conversationFrameSetting))
	problems.invalid(conversationFrameSetting, err)
	boot.TrustedProxyRanges, err = parseTrustedProxyRanges(env.get("DISPATCH_TRUSTED_PROXY_RANGES"))
	problems.invalid("DISPATCH_TRUSTED_PROXY_RANGES", err)
	boot.Embedder = resolveEmbedder(env, problems)
	boot.Decision = resolveDecisionModel(env, problems)
	boot.Writing = resolveWritingSettings(env, boot.TestHooksEnabled, problems)
	// The dev embedder's vectors mean nothing beyond the words a text and a query share, so a
	// deployment that set it would answer meaning search with them and never know.
	if boot.Embedder.Place == embed.PlaceDev {
		var refusal error
		if !devSignIn {
			refusal = errors.New("DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_EMBEDDER to embed a deployment's text at a model service")
		}
		problems.beside("DISPATCH_DEV_EMBEDDER", "conflict", refusal, "DISPATCH_DEV_SIGNIN")
	}
	devSignInFence(boot, env, devSignIn, problems)
	boot.DevSignIn = devSignIn
	// The test intake override is the one RUM setting refused: without a local fixture it conflicts
	// with the listener and identity, and with one it must be a loopback origin.
	localRUMFixture := boot.DevSignIn || (boot.IdentityHeader != "" && routes.LoopbackHostPort(boot.ListenAddr))
	// Beside a refused DISPATCH_DEV_SIGNIN, whose fix 1 is a local fixture, or a refused
	// DISPATCH_IDENTITY or listen setting under which a fix may leave header identity on a loopback
	// listener, the override is judged as a local fixture judges it: what that refuses, every fix
	// refuses.
	headerIdentity := boot.IdentityHeader != "" || identityModeRefusal(identityMode) != nil
	judgedLocal := localRUMFixture || problems.has("DISPATCH_DEV_SIGNIN") ||
		(headerIdentity && listenMayBeLoopback(env, boot.ListenAddr))
	if boot.RUM, err = resolveRUMConfig(env, judgedLocal); err != nil {
		class := "invalid"
		if !judgedLocal {
			class = "conflict"
		}
		problems.add("DISPATCH_TEST_RUM_INTAKE_ORIGIN", class, err)
	}
	boot.ClickHouse = clickHouseConfig(env, problems)
	signInHasNoReader(env, boot.Embedder, boot.Writing, problems)
	return boot
}

// clickHouseConfig is the DISPATCH_CLICKHOUSE_* settings as the boot takes them: none set, no
// ClickHouse; a URL, which must be an absolute http(s) URL naming no credential, with the schema
// user beside it. Each setting that is missing or malformed is a problem of its own; the schema
// user is missing only beside a URL httpURLSetting takes, since a refused URL's fix to unset reads
// no user. The read user, beside the URL alone, is the login Dispatch's reads of the store's views
// run as; a URL with no read user runs the migrations and reads nothing (telemetry.Config.Reads).
// The passwords and the read user are read once, here (fileSetting). A refusal names settings,
// never their values.
func clickHouseConfig(env settingValues, problems *settingProblems) telemetry.Config {
	raw := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL"))
	user := strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_SCHEMA_USER"))
	reader, readerErr := fileSetting(env, "DISPATCH_CLICKHOUSE_READ_USER")
	if readerErr != nil {
		problems.file(readerErr)
	}
	// Each user is read only beside the URL, so beside a refused one it is open.
	for _, login := range []struct{ name, value string }{{"DISPATCH_CLICKHOUSE_SCHEMA_USER", user}, {"DISPATCH_CLICKHOUSE_READ_USER", reader}} {
		if login.value == "" {
			continue
		}
		var refusal error
		if raw == "" {
			refusal = fmt.Errorf("%s is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user", login.name)
		}
		problems.beside(login.name, "invalid", refusal, "DISPATCH_CLICKHOUSE_URL")
	}
	problems.setTogether([]togetherMember{member("DISPATCH_CLICKHOUSE_SCHEMA_USER", user != "")}, func(accepted func(string) bool) bool {
		return raw != "" && accepted("DISPATCH_CLICKHOUSE_URL")
	}, func([]string) error {
		return errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL: the event store's migrations run as that user")
	})
	if raw == "" {
		return telemetry.Config{}
	}
	base, urlErr := httpURLSetting("DISPATCH_CLICKHOUSE_URL", "ClickHouse's HTTP interface", raw)
	problems.invalid("DISPATCH_CLICKHOUSE_URL", urlErr)
	password, passwordErr := fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	if passwordErr != nil {
		problems.file(passwordErr)
	}
	var readPassword string
	var readPasswordErr *settingFileError
	if reader != "" {
		if readPassword, readPasswordErr = fileSetting(env, "DISPATCH_CLICKHOUSE_READ_PASSWORD"); readPasswordErr != nil {
			problems.file(readPasswordErr)
		}
	}
	if urlErr != nil || user == "" || passwordErr != nil || readerErr != nil || readPasswordErr != nil {
		return telemetry.Config{}
	}
	config := telemetry.Config{URL: base, Schema: telemetry.Login{User: user, Password: password}}
	if reader != "" {
		config.Read = telemetry.Login{User: reader, Password: readPassword}
	}
	return config
}

func strictOnOffSetting(env settingValues, name string) (bool, error) {
	switch value := env.get(name); value {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q (expected on, off or unset)", name, value)
	}
}

// rumIntakeHosts are Datadog's supported production sites and their Browser SDK intake hosts.
var rumIntakeHosts = map[string]string{
	"datadoghq.com":     "browser-intake-datadoghq.com",
	"us3.datadoghq.com": "browser-intake-us3-datadoghq.com",
	"us5.datadoghq.com": "browser-intake-us5-datadoghq.com",
	"datadoghq.eu":      "browser-intake-datadoghq.eu",
	"ddog-gov.com":      "browser-intake-ddog-gov.com",
	"us2.ddog-gov.com":  "browser-intake-us2-ddog-gov.com",
	"ap1.datadoghq.com": "browser-intake-ap1-datadoghq.com",
	"ap2.datadoghq.com": "browser-intake-ap2-datadoghq.com",
	"uk1.datadoghq.com": "browser-intake-uk1-datadoghq.com",
}

// resolveRUMConfig refuses unsafe test overrides even when the production settings disable RUM.
// Neither a refusal nor a warning includes setting values.
func resolveRUMConfig(env settingValues, localFixture bool) (*routes.RUMConfig, error) {
	var config routes.RUMConfig
	const overrideSetting = "DISPATCH_TEST_RUM_INTAKE_ORIGIN"
	if override := env.get(overrideSetting); override != "" {
		if !localFixture {
			return nil, errors.New(overrideSetting + " requires a loopback listener with trusted-header identity or fenced dev sign-in")
		}
		origin, err := url.Parse(strings.TrimSpace(override))
		if err != nil || origin.Scheme != "http" || !routes.LoopbackName(origin.Hostname()) ||
			origin.User != nil || origin.RawQuery != "" || origin.ForceQuery || strings.Contains(override, "#") ||
			(origin.EscapedPath() != "" && origin.EscapedPath() != "/") {
			return nil, errors.New(overrideSetting + " must be a loopback HTTP origin, with no credentials, path other than /, query or fragment")
		}
		config.IntakeOrigin = url.URL{Scheme: origin.Scheme, Host: origin.Host}
	}
	const siteSetting = "DISPATCH_RUM_SITE"
	missing := make([]string, 0, 4)
	for _, setting := range []struct {
		name   string
		target *string
	}{
		{"DISPATCH_RUM_APPLICATION_ID", &config.ApplicationID},
		{"DISPATCH_RUM_CLIENT_TOKEN", &config.ClientToken},
		{siteSetting, &config.Site},
		{"DISPATCH_RUM_ENV", &config.Env},
	} {
		*setting.target = strings.TrimSpace(env.get(setting.name))
		if *setting.target == "" {
			missing = append(missing, setting.name)
		}
	}
	if config == (routes.RUMConfig{}) {
		return nil, nil
	}
	host := rumIntakeHosts[config.Site]
	if len(missing) != 0 || host == "" {
		attrs := make([]slog.Attr, 0, 2)
		if len(missing) != 0 {
			attrs = append(attrs, slog.String("missing", strings.Join(missing, ", ")))
		}
		if config.Site != "" && host == "" {
			attrs = append(attrs, slog.String("unsupported", siteSetting))
		}
		slog.LogAttrs(context.Background(), slog.LevelWarn, "dispatch: browser RUM disabled", attrs...)
		return nil, nil
	}
	if config.IntakeOrigin.Host == "" {
		config.IntakeOrigin = url.URL{Scheme: "https", Host: host}
	}
	return &config, nil
}

// specRootsSetting is DISPATCH_SPEC_ROOTS as the server and the backfill commands read it: the
// issue keys of the roots of The Spec, trimmed, which api.NewSpecForm parses.
func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

// parentStatusRuleProjects is DISPATCH_PARENT_STATUS_RULE_PROJECTS: project keys separated by
// commas, each trimmed, a key named twice once. A blank value names no project, which is the rule
// off. An item that is no project key, an empty one among them, refuses startup. Startup reads no
// database here: the boot refuses a key that no project has once it can read them
// (api.NewParentStatusRule).
func parentStatusRuleProjects(env settingValues) ([]string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_PARENT_STATUS_RULE_PROJECTS"))
	if raw == "" {
		return nil, nil
	}
	var projects []string
	for item := range strings.SplitSeq(raw, ",") {
		key := strings.TrimSpace(item)
		if !projectKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("invalid DISPATCH_PARENT_STATUS_RULE_PROJECTS %q (expected project keys separated by commas): %q is not a project key: %s",
				raw, key, contracts.ProjectKeyRule)
		}
		if !slices.Contains(projects, key) {
			projects = append(projects, key)
		}
	}
	return projects, nil
}

// devSignInFence is the dev sign-in fence over the environment; devSignInLoadedFence covers what
// main loads after it. With the flag (devSignIn) any loopback client signs in as any person it
// names, so the process must listen, keep its data and reach the services that act on a human's
// word (NATS, the secrets broker, the Envoy listener that delivers mentions and messages, GitHub as
// the App, and the merge-group cancel App) on this machine alone, and sign its cookies with a key no
// production server holds: one of its own, or one derived from DISPATCH_DEV_SIGNIN_SHARED_KEY under
// a dev-only label (sessionSigningKey), which the other processes of its harness derive too and a
// production server never signs with. It judges each fenced setting's own value, never a value
// built from a group, and each rests on DISPATCH_DEV_SIGNIN, so it is open beside a refused flag.
func devSignInFence(boot bootConfig, env settingValues, devSignIn bool, problems *settingProblems) {
	fence := func(name, class string, set bool, refusal func() error, bases ...string) {
		if !set {
			return
		}
		var err error
		if devSignIn {
			err = refusal()
		}
		problems.beside(name, class, err, append([]string{"DISPATCH_DEV_SIGNIN"}, bases...)...)
	}
	identityMode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	fence("DISPATCH_IDENTITY", "conflict", identityMode == "iap" || strings.HasPrefix(identityMode, "header:"), func() error {
		return errors.New("DISPATCH_DEV_SIGNIN=1 mints session cookies, so DISPATCH_IDENTITY must be cookie")
	})
	signInErr := errors.New("DISPATCH_DEV_SIGNIN=1 signs people in without the sign-in issuer, so every DISPATCH_SIGNIN_* setting but DISPATCH_SIGNIN_WORKSPACE_DOMAINS must be unset: a loopback server holds no sign-in client secret")
	for _, setting := range signInSettings(boot) {
		fence(setting.name, "conflict", setting.value != "", func() error { return signInErr })
	}
	fence("DISPATCH_LISTEN_FD", "invalid", boot.ListenSocket != nil, func() error {
		if routes.LoopbackHostPort(boot.ListenAddr) {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: %s, must be on 127.0.0.1 or [::1]", boot.ListenSocket)
	})
	fence("DISPATCH_LISTEN_HOST", "invalid", boot.ListenSocket == nil && boot.ListenAddr != "", func() error {
		if routes.LoopbackHostPort(boot.ListenAddr) {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: DISPATCH_LISTEN_HOST=%q (listen address %q) must be 127.0.0.1 or [::1]", env.get("DISPATCH_LISTEN_HOST"), boot.ListenAddr)
	})
	fence("DATABASE_URL", "invalid", !problems.has("DATABASE_URL"), func() error { return loopbackDatabase(boot.DatabaseURL) })
	fence("DISPATCH_SIGNING_KEY", "conflict", !boot.SigningKey.Empty(), func() error {
		return errors.New("DISPATCH_DEV_SIGNIN=1 signs cookies with a key generated for this process, or derived from DISPATCH_DEV_SIGNIN_SHARED_KEY when the processes of one local harness share their cookies; unset DISPATCH_SIGNING_KEY")
	})
	fence(bus.AllowRemoteEnvVar, "conflict", !boot.NATSDisabled && env.get(bus.AllowRemoteEnvVar) == "1", func() error {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 publishes to this machine's NATS only: unset %s, or set DISPATCH_NATS_DISABLED=1", bus.AllowRemoteEnvVar)
	})
	fence("DISPATCH_AGENT_SECRETS_URL", "invalid", boot.AgentSecretsURL != "", func() error {
		if routes.LoopbackURL(boot.AgentSecretsURL) {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 decides credential requests on this machine's secrets broker only: DISPATCH_AGENT_SECRETS_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(boot.AgentSecretsURL))
	})
	fence("ENVOY_URL", "invalid", boot.EnvoyURL != "", func() error {
		if routes.LoopbackURL(boot.EnvoyURL) {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 delivers through this machine's Envoy listener only: ENVOY_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(boot.EnvoyURL))
	})
	// Judged on the key's own value, so a cancel App set in part is fenced too.
	fence("DISPATCH_CANCEL_APP_PEM_B64", "conflict", strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_PEM_B64")) != "", func() error {
		if routes.LoopbackURL(boot.GitHubAPIBase) {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the merge-group cancel App's private key (DISPATCH_CANCEL_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(boot.GitHubAPIBase))
	}, "DISPATCH_GITHUB_API_BASE")
}

// devSignInLoadedFence is the dev sign-in fence over what main loads after the environment: the
// dashboard origin from envoy.json, and the GitHub App from the environment or the data dir's
// app.json. With the flag a loopback client acts as any person it names, and a person can make the
// App act: saving an architecture source has the App probe and import the repository the caller
// names. The private key is the credential that acts (githubapp.New builds no client without it,
// the App JWT names the client ID, and nothing sends the numeric App ID), so:
//   - a key from app.json, where a developer keeps the real App's key, is refused whatever the
//     base;
//   - a key from the environment may sign calls only to a loopback host. That checks the host, not
//     what listens there: every App call hands a signed App JWT to whatever owns the port, so the
//     key must be a throwaway, as the one packages/dispatch/e2e/run-server.sh generates.
//
// The merge-group cancel App's key acts too, and comes from the environment alone
// (DISPATCH_CANCEL_APP_PEM_B64), so devSignInFence holds it to the second rule.
func devSignInLoadedFence(boot bootConfig, serverURL string, app *auth.AppConfig, source appCredentialSource) error {
	if !boot.DevSignIn {
		return nil
	}
	if _, err := routes.DevSignInOrigin(serverURL); err != nil {
		return err
	}
	return devSignInAppFence(boot, app, source)
}

// loopbackDatabase refuses a DATABASE_URL with a host that is not this machine: the data a
// dev-sign-in server serves to any local process must be a scratch database here. pgx parses
// both the URL and the key=value forms, multi-host lists included, exactly as store.Open will. A
// DSN pgx cannot parse is named through pgdsn.ConnectError, never by pgx's text, which quotes it;
// resolveBootConfig has refused one whose host would hold part of a password (pgdsn.Refusal).
func loopbackDatabase(databaseURL string) error {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return pgdsn.ConnectError(store.DSNSetting, databaseURL, err)
	}
	hosts := []string{config.Host}
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		if !strings.HasPrefix(host, "/") && !routes.LoopbackName(host) {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 serves a loopback database only: DATABASE_URL names host %q", host)
		}
	}
	return nil
}

// proofOriginEntries reads DISPATCH_PROOF_ORIGINS: each comma-separated entry as the bare origin
// it is, written scheme://host. A value of nothing but whitespace is unset. An entry that is not a
// bare origin - empty, a scheme other than http or https, no host, a path, a query, a fragment or
// user info - refuses the start, naming the entry by its position and by its value where
// redact.URL prints it, as the DISPATCH_AGENT_SECRETS_URL refusal names its value.
func proofOriginEntries(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	origins := make([]string, 0, len(entries))
	for i, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("DISPATCH_PROOF_ORIGINS entry %d of %d is empty", i+1, len(entries))
		}
		parsed, err := url.Parse(entry)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
			parsed.Path != "" || parsed.User != nil || strings.ContainsAny(entry, "?#") {
			return nil, fmt.Errorf("DISPATCH_PROOF_ORIGINS entry %d of %d is %q (expected an origin: an absolute http(s) URL with no path, query, fragment or user)",
				i+1, len(entries), redact.URL(entry))
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins, nil
}

// parseTrustedProxyRanges reads DISPATCH_TRUSTED_PROXY_RANGES: each comma-separated entry,
// trimmed, a range netaddr.TrustedRange takes: a CIDR, IPv4 or IPv6 but no IPv4-mapped IPv6 prefix,
// which no peer's address is ever inside, written as the network it names (10.129.0.0/23, not
// 10.129.0.5/23, so the setting trusts what it says), with a prefix longer than /0, since
// 0.0.0.0/0 or ::/0 would trust every peer's X-Forwarded-For and let any caller pick the address
// it is logged and rate limited by. A value of nothing but whitespace is unset. It refuses an
// empty entry and any other, naming the entry by its position; nil for none.
func parseTrustedProxyRanges(value string) ([]netip.Prefix, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	ranges := make([]netip.Prefix, len(entries))
	for index, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d is empty", index+1, len(entries))
		}
		prefix, err := netaddr.TrustedRange(entry)
		switch {
		case errors.Is(err, netaddr.ErrRangeNotCIDR):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d must be a CIDR such as 192.0.2.0/24 or 2001:db8::/64", index+1, len(entries))
		case errors.Is(err, netaddr.ErrRangeMapped):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d is an IPv4-mapped IPv6 prefix, which no peer's address is ever inside, since the server reads each peer's address as the IPv4 address it holds: write it as an IPv4 prefix", index+1, len(entries))
		case errors.Is(err, netaddr.ErrRangeNotNetwork):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d must be written as the network it names, %s", index+1, len(entries), prefix.Masked())
		case errors.Is(err, netaddr.ErrRangeEveryPeer):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d trusts every peer's X-Forwarded-For, so any caller would pick the address it is logged and rate limited by: name the proxies' own ranges", index+1, len(entries))
		}
		ranges[index] = prefix
	}
	return ranges, nil
}

func resolveIdentity(boot *bootConfig, env settingValues, mode string, problems *settingProblems) {
	iapAudience := strings.TrimSpace(env.get("DISPATCH_IAP_AUDIENCE"))
	modeErr := identityModeRefusal(mode)
	problems.invalid("DISPATCH_IDENTITY", modeErr)
	// Every identity refuses an audience of another shape: iap reads it and refuses it, and every
	// other identity refuses it as set.
	if iapAudience != "" && !iapAudienceShape.MatchString(iapAudience) {
		problems.invalid("DISPATCH_IAP_AUDIENCE", iapAudienceShapeRefusal(iapAudience))
	} else if iapAudience != "" {
		var refusal error
		if mode != "iap" {
			refusal = errors.New("DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap; unset it, or set DISPATCH_IDENTITY=iap")
		}
		problems.beside("DISPATCH_IAP_AUDIENCE", "conflict", refusal, "DISPATCH_IDENTITY")
	}
	switch {
	case mode == "iap":
		if iapAudienceShape.MatchString(iapAudience) {
			boot.IAPAudience, boot.IAPKeySetURL = iapAudience, oidc.IAPKeySetURL
		}
		problems.setTogether([]togetherMember{member("DISPATCH_IAP_AUDIENCE", iapAudience != "")}, func(accepted func(string) bool) bool {
			return accepted("DISPATCH_IDENTITY")
		}, func([]string) error {
			return errors.New("DISPATCH_IAP_AUDIENCE required: DISPATCH_IDENTITY=iap admits a request only on an assertion Identity-Aware Proxy signed for that audience, /projects/<project number>/global/backendServices/<backend service id> behind a load balancer")
		})
	case strings.HasPrefix(mode, "header:"):
		boot.IdentityHeader = strings.TrimSpace(strings.TrimPrefix(mode, "header:"))
		problems.setTogether([]togetherMember{member("DISPATCH_IDENTITY_HEADER_TRUSTED", env.get("DISPATCH_IDENTITY_HEADER_TRUSTED") == "1")}, func(accepted func(string) bool) bool {
			return modeErr == nil && accepted("DISPATCH_IDENTITY")
		}, func([]string) error {
			return errors.New("DISPATCH_IDENTITY_HEADER_TRUSTED=1 required: header identity is only for tests and local harnesses")
		})
	}
}

// identityModeRefusal is why mode, DISPATCH_IDENTITY trimmed, names no identity the server takes,
// or nil: cookie (or unset), iap, or header identity of identity.UserHeader. Header identity of
// any other header is refused, so no setting can make it read a credential header such as
// Authorization or Cookie as a person.
func identityModeRefusal(mode string) error {
	switch {
	case mode == "" || mode == "cookie" || mode == "iap":
		return nil
	case strings.HasPrefix(mode, "header:"):
		switch header := strings.TrimSpace(strings.TrimPrefix(mode, "header:")); {
		case header == "":
			return errors.New("DISPATCH_IDENTITY header name required")
		case http.CanonicalHeaderKey(header) != identity.UserHeader:
			return fmt.Errorf("DISPATCH_IDENTITY=%q: header identity reads %s alone; set DISPATCH_IDENTITY=header:%s", mode, identity.UserHeader, identity.UserHeader)
		}
		return nil
	}
	return fmt.Errorf("DISPATCH_IDENTITY=%q (expected cookie, iap or header:%s)", mode, identity.UserHeader)
}

// iapAudienceShapeRefusal is the refusal of audience, DISPATCH_IAP_AUDIENCE's value, where
// iapAudienceShape does not match it.
func iapAudienceShapeRefusal(audience string) error {
	return fmt.Errorf("DISPATCH_IAP_AUDIENCE=%q must be the audience IAP signs its assertions for, which begins /projects/<project number>/, such as /projects/<project number>/global/backendServices/<backend service id>", audience)
}

func devSignInAppFence(boot bootConfig, app *auth.AppConfig, source appCredentialSource) error {
	if app == nil || app.PEM == "" {
		return nil
	}
	if source.Path != "" {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 refuses the App private key in %s, whatever DISPATCH_GITHUB_API_BASE names: that file is where the real App's key is kept, and with the flag any loopback client can have the App sign calls. Pass a throwaway App in the environment instead (DISPATCH_APP_CLIENT_ID and a generated DISPATCH_APP_PEM_B64, which take precedence over app.json), with DISPATCH_GITHUB_API_BASE naming a GitHub fake on a loopback host, as packages/dispatch/e2e/run-server.sh does", source.Path)
	}
	if !routes.LoopbackURL(boot.GitHubAPIBase) {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the App private key (DISPATCH_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(boot.GitHubAPIBase))
	}
	return nil
}
