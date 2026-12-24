//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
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
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/pgdsn"
)

var (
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
	boot.Push = collectPushSettings(env, problems)
	problems.judge(env, "DISPATCH_VERDICT_APP_ID", "invalid", func(view settingValues) (err error) {
		boot.VerdictAppID, err = verdictAppID(view)
		return err
	})
	problems.judge(env, "DISPATCH_REDELIVERY_HOOK", "invalid", func(view settingValues) (err error) {
		boot.RedeliveryHook, err = redeliveryHook(view)
		return err
	})
	problems.judge(env, "DISPATCH_MERGE_WINDOW_REPOS", "invalid", func(view settingValues) (err error) {
		boot.MergeWindowRepos, err = mergeWindowRepos(view, false)
		return err
	})
	problems.judge(env, "DISPATCH_MERGE_WINDOW_REPOS", "invalid", func(view settingValues) error {
		repos, err := mergeWindowRepos(view, false)
		if err != nil || len(repos) == 0 || view.get("DISPATCH_NATS_DISABLED") != "1" {
			return nil
		}
		return errors.New("DISPATCH_MERGE_WINDOW_REPOS requires NATS; unset DISPATCH_NATS_DISABLED")
	})
	boot.MergeWindowWorkerURL = mergeWindowWorkerURL(env, problems)
	problems.judge(env, "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "invalid", mergeWindowQueueCapsWithoutRepos)
	problems.judge(env, "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "invalid", func(view settingValues) (err error) {
		if !wellFormedSetting(view, "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", mergeWindowQueueCapsWithoutRepos) {
			return nil
		}
		repos := mergeWindowMembers(view)
		boot.MergeWindowQueueCaps, err = mergeWindowQueueCaps(view, repos)
		return err
	})
	problems.judge(env, "DISPATCH_MERGE_BOT_MODES", "invalid", mergeBotModesWithoutRepos)
	problems.judge(env, "DISPATCH_MERGE_BOT_MODES", "invalid", func(view settingValues) (err error) {
		if !wellFormedSetting(view, "DISPATCH_MERGE_BOT_MODES", mergeBotModesWithoutRepos) {
			return nil
		}
		repos := mergeWindowMembers(view)
		boot.MergeBotModes, err = mergeBotModes(view, repos)
		return err
	})
	boot.MergeBotGroupSizes = collectMergeBotSizes(env, problems)
	problems.judge(env, "DISPATCH_MERGE_BOT_STACKS", "invalid", mergeBotStacksWithoutRepos)
	problems.judge(env, "DISPATCH_MERGE_BOT_STACKS", "invalid", func(view settingValues) (err error) {
		if !wellFormedSetting(view, "DISPATCH_MERGE_BOT_STACKS", mergeBotStacksWithoutRepos) {
			return nil
		}
		repos := mergeWindowMembers(view)
		boot.MergeBotStacks, err = mergeBotStacks(view, repos)
		return err
	})
	problems.judge(env, "DISPATCH_MERGE_WINDOW_CI_GATE", "invalid", mergeWindowCIGateWithoutRepos)
	problems.judge(env, "DISPATCH_MERGE_WINDOW_CI_GATE", "invalid", func(view settingValues) (err error) {
		if !wellFormedSetting(view, "DISPATCH_MERGE_WINDOW_CI_GATE", mergeWindowCIGateWithoutRepos) {
			return nil
		}
		repos := mergeWindowMembers(view)
		boot.MergeWindowCIGate, err = mergeWindowCIGate(view, repos)
		return err
	})
	writes := slices.ContainsFunc(boot.MergeWindowRepos, func(repo string) bool { return mergeBotModeProfiles(boot.MergeBotModes.Of(repo)) != nil })
	gated := len(boot.MergeWindowCIGate) > 0
	boot.MergeBotBroker = mergeBotBroker(env, func(accepted func(string) bool) bool {
		return writes && accepted("DISPATCH_MERGE_WINDOW_REPOS") && accepted("DISPATCH_MERGE_BOT_MODES") ||
			gated && accepted("DISPATCH_MERGE_WINDOW_REPOS") && accepted("DISPATCH_MERGE_WINDOW_CI_GATE")
	}, problems)
	problems.judge(env, "DISPATCH_MERGE_GROUP_CANCELS", "invalid", func(view settingValues) (err error) {
		boot.MergeGroupCancels, err = mergeGroupCancels(view, false)
		return err
	})
	problems.judge(env, "DISPATCH_MERGE_GROUP_CANCELS", "invalid", func(view settingValues) error {
		cancels, err := mergeGroupCancels(view, false)
		if err != nil || len(cancels) == 0 || view.get("DISPATCH_NATS_DISABLED") != "1" {
			return nil
		}
		return errors.New("DISPATCH_MERGE_GROUP_CANCELS requires NATS; unset DISPATCH_NATS_DISABLED")
	})
	boot.CancelApp = cancelApp(env, problems)
	boot.MergeWindowApprovalCheck = mergeWindowApprovalCheck(env, problems)
	problems.judge(env, "DISPATCH_CLOSE_PULL_REQUESTS", "invalid", func(view settingValues) error {
		if value, set := view.lookup("DISPATCH_CLOSE_PULL_REQUESTS"); set {
			if value != "on" {
				return errors.New(`DISPATCH_CLOSE_PULL_REQUESTS must be unset or set to "on"`)
			}
			boot.ClosePullRequests = true
		}
		return nil
	})
	for _, setting := range []struct {
		name   string
		target *bool
	}{
		{"DISPATCH_TEST_ROSTER_UNCACHED", &boot.ListenerRosterUncached},
		{"DISPATCH_TEST_EMBEDDER_OFF", &boot.EmbedderOff},
		{"DISPATCH_TEST_CREATE_STAGED", &boot.CreateStaged},
		{"DISPATCH_TEST_RECONCILE_AT_START", &boot.ReconcileAtStart},
		{"DISPATCH_TEST_MIGRATE_WAIT_ONCE", &boot.MigrateWaitOnce},
		{"DISPATCH_TEST_HOLD_DECISIONS_STEP", &boot.HoldDecisionsStep},
		{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", &boot.ArchitectureImportAtStart},
		{"DISPATCH_TEST_CI_RECONCILE_AT_START", &boot.CIReconcileAtStart},
		{"DISPATCH_TEST_MERGE_BOT_FAST", &boot.MergeBotFast},
	} {
		problems.judge(env, setting.name, "invalid", func(view settingValues) error {
			return testHookBool(view, setting.name, setting.target)
		})
	}
	problems.judge(env, "DISPATCH_MIGRATE_STEP", "invalid", func(view settingValues) error {
		if step, set := view.lookup("DISPATCH_MIGRATE_STEP"); set {
			switch step {
			case "off":
			case "on":
				boot.MigrateStep = true
			default:
				return fmt.Errorf("DISPATCH_MIGRATE_STEP=%q (expected on or off)", step)
			}
		}
		return nil
	})
	problems.judge(env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS", "invalid", func(view settingValues) (err error) {
		boot.ParentStatusRuleProjects, err = parentStatusRuleProjects(view)
		return err
	})
	problems.judge(env, "DISPATCH_DEV_SIGNIN", "invalid", func(view settingValues) error {
		switch flag := view.get("DISPATCH_DEV_SIGNIN"); flag {
		case "":
		case "1":
			boot.DevSignIn = true
		default:
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=%q (expected 1 or unset)", flag)
		}
		return nil
	})
	problems.judge(env, "DISPATCH_DEV_SIGNIN_SHARED_KEY", "conflict", func(view settingValues) error {
		if view.get("DISPATCH_DEV_SIGNIN_SHARED_KEY") != "" && view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return errors.New("DISPATCH_DEV_SIGNIN_SHARED_KEY is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_SIGNING_KEY to give a deployment's processes one key")
		}
		return nil
	})
	resolveIdentity(&boot, env, problems)
	problems.judge(env, "ENVOY_URL", "invalid", func(view settingValues) (err error) {
		value := strings.TrimSpace(view.get("ENVOY_URL"))
		if value == "" {
			value = defaultEnvoyURL
		}
		boot.EnvoyURL, err = httpURLSetting("ENVOY_URL", "the Envoy listener's URL", value)
		return err
	})
	problems.judge(env, "DISPATCH_OIDC_ISSUER", "invalid", func(view settingValues) (err error) {
		boot.OIDCIssuers, err = oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", strings.TrimSpace(view.get("DISPATCH_OIDC_ISSUER")))
		return err
	})
	issuers := strings.TrimSpace(env.get("DISPATCH_OIDC_ISSUER"))
	boot.OIDCAudience = strings.TrimSpace(env.get("DISPATCH_OIDC_AUDIENCE"))
	_, _, pairErr := oidc.PairFromEnv(env.get, "DISPATCH_OIDC_ISSUER", "DISPATCH_OIDC_AUDIENCE")
	problems.setTogether([]togetherMember{newTogetherMember("DISPATCH_OIDC_ISSUER", issuers != ""), newTogetherMember("DISPATCH_OIDC_AUDIENCE", boot.OIDCAudience != "")}, nil,
		func([]string) error { return pairErr })
	for _, name := range []string{"DISPATCH_PROJECT_REPOSITORY_READERS", "DISPATCH_SESSION_MOVE_CONSUMERS", "DISPATCH_ACCESS_ACCOUNTS"} {
		entries := func(view settingValues) []string {
			raw := view.get(name)
			if name != "DISPATCH_ACCESS_ACCOUNTS" {
				return strings.Fields(raw)
			}
			var subjects []string
			for entry := range strings.SplitSeq(raw, ",") {
				if subject := strings.TrimSpace(entry); subject != "" {
					subjects = append(subjects, subject)
				}
			}
			return subjects
		}
		problems.judge(env, name, "invalid", func(view settingValues) error {
			return serviceSubjectShapes(name, entries(view))
		})
		problems.judge(env, name, "invalid", func(view settingValues) error {
			subjects := entries(view)
			if len(subjects) == 0 {
				return nil
			}
			issuers, _ := oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", strings.TrimSpace(view.get("DISPATCH_OIDC_ISSUER")))
			parsed, err := serviceSubjects(name, subjects, issuers)
			switch name {
			case "DISPATCH_PROJECT_REPOSITORY_READERS":
				boot.ProjectRepositoryReaders = parsed
			case "DISPATCH_SESSION_MOVE_CONSUMERS":
				boot.SessionMoveConsumers = parsed
			default:
				boot.AccessAccounts = parsed
			}
			return err
		})
	}
	problems.judge(env, privacyStoresSetting, "invalid", func(view settingValues) error {
		_, _, err := privacyStoreEntries(view.get(privacyStoresSetting))
		return err
	})
	problems.judge(env, privacyStoresSetting, "invalid", func(view settingValues) (err error) {
		names, entries, err := privacyStoreEntries(view.get(privacyStoresSetting))
		if err != nil || len(entries) == 0 {
			return nil
		}
		issuers, _ := oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", strings.TrimSpace(view.get("DISPATCH_OIDC_ISSUER")))
		boot.PrivacyStores, err = privacyStores(names, entries, issuers)
		return err
	})
	problems.judge(env, "DISPATCH_EXCLUSION_ROSTER_READERS", "invalid", func(view settingValues) (err error) {
		boot.ExclusionRosterReaders, err = exclusionRosterReaders(view.get("DISPATCH_EXCLUSION_ROSTER_READERS"))
		return err
	})
	problems.judge(env, "DISPATCH_AGENT_SECRETS_URL", "invalid", func(view settingValues) error {
		value := strings.TrimSuffix(strings.TrimSpace(view.get("DISPATCH_AGENT_SECRETS_URL")), "/")
		if value == "" {
			return nil
		}
		if err := agentSecretsURLRefusal(value); err != nil {
			return err
		}
		boot.AgentSecretsURL = value
		return nil
	})
	boot.AgentSecretsTokenFile = strings.TrimSpace(env.get(dispatchcipher.TokenFileSetting))
	problems.setTogether([]togetherMember{newTogetherMember(dispatchcipher.TokenFileSetting, boot.AgentSecretsTokenFile != "")}, func(accepted func(string) bool) bool {
		return strings.TrimSpace(env.get("DISPATCH_AGENT_SECRETS_URL")) != "" && accepted("DISPATCH_AGENT_SECRETS_URL")
	}, func([]string) error {
		return errors.New(dispatchcipher.TokenFileSetting + " is required when DISPATCH_AGENT_SECRETS_URL is set: Dispatch calls the broker with its own projected Kubernetes ServiceAccount token")
	})
	problems.judge(env, "DISPATCH_ISSUE_CREATE_SCOPE", "invalid", func(view settingValues) (err error) {
		boot.IssueCreateScope, err = strictOnOffSetting(view, "DISPATCH_ISSUE_CREATE_SCOPE")
		return err
	})
	problems.judge(env, "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", "invalid", func(view settingValues) (err error) {
		boot.OutageIssueProjects, err = outageIssueProjects(view.get("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"))
		return err
	})
	problems.judge(env, "DISPATCH_PROOF_ORIGINS", "invalid", func(view settingValues) (err error) {
		boot.ProofOrigins, err = proofOriginEntries(view.get("DISPATCH_PROOF_ORIGINS"))
		return err
	})
	problems.judge(env, "DISPATCH_SERVED_ORIGINS", "invalid", func(view settingValues) (err error) {
		boot.ServedOrigins, err = parseOriginList("DISPATCH_SERVED_ORIGINS", view.get("DISPATCH_SERVED_ORIGINS"))
		return err
	})
	problems.judge(env, "DISPATCH_FORMER_ORIGINS", "invalid", func(view settingValues) (err error) {
		boot.FormerOrigins, err = parseOriginList("DISPATCH_FORMER_ORIGINS", view.get("DISPATCH_FORMER_ORIGINS"))
		return err
	})
	problems.judge(env, conversationFrameSetting, "invalid", func(view settingValues) (err error) {
		boot.ConversationFrameOrigins, err = parseConversationFrameOrigins(view.get(conversationFrameSetting))
		return err
	})
	problems.judge(env, "DISPATCH_TRUSTED_PROXY_RANGES", "invalid", func(view settingValues) (err error) {
		boot.TrustedProxyRanges, err = parseTrustedProxyRanges(view.get("DISPATCH_TRUSTED_PROXY_RANGES"))
		return err
	})
	boot.Embedder = resolveEmbedder(env, problems)
	boot.Decision = resolveDecisionModel(env, problems)
	boot.Writing = resolveWritingSettings(env, problems)
	problems.judge(env, "DISPATCH_DEV_EMBEDDER", "conflict", func(view settingValues) error {
		if strings.TrimSpace(view.get("DISPATCH_DEV_EMBEDDER")) == "1" && view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return errors.New("DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_EMBEDDER to embed a deployment's text at a model service")
		}
		return nil
	})
	devSignInFence(env, problems)
	checkSignInSettings(env, problems)
	collectResultsGitHub(env, problems)
	problems.judge(env, "DISPATCH_TEST_RUM_INTAKE_ORIGIN", "conflict", func(view settingValues) error {
		if view.get("DISPATCH_TEST_RUM_INTAKE_ORIGIN") == "" {
			return nil
		}
		if view.get("DISPATCH_DEV_SIGNIN") == "1" {
			return nil
		}
		if !listenMayBeLoopback(view) {
			return errors.New("DISPATCH_TEST_RUM_INTAKE_ORIGIN requires a loopback listener with trusted-header identity or fenced dev sign-in")
		}
		mode := strings.TrimSpace(view.get("DISPATCH_IDENTITY"))
		if !strings.HasPrefix(mode, "header:") {
			return errors.New("DISPATCH_TEST_RUM_INTAKE_ORIGIN requires a loopback listener with trusted-header identity or fenced dev sign-in")
		}
		return nil
	})
	problems.judge(env, "DISPATCH_TEST_RUM_INTAKE_ORIGIN", "invalid", func(view settingValues) (err error) {
		boot.RUM, err = resolveRUMConfig(view, true)
		return err
	})
	boot.ClickHouse = clickHouseConfig(env, problems)
	signInHasNoReader(env, problems)
	boot.PodView = podViewConfig(env, problems)
	return boot
}

func mergeBotModeValues(env settingValues) (mergebot.Modes, error) {
	raw := env.get("DISPATCH_MERGE_BOT_MODES")
	var repos []string
	for entry := range strings.SplitSeq(raw, ",") {
		name, _, _ := strings.Cut(entry, "=")
		repos = append(repos, strings.ToLower(strings.TrimSpace(name)))
	}
	modes, err := mergebot.ParseModes(raw, repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return modes, nil
}

func collectMergeBotSizes(env settingValues, problems *settingProblems) mergebot.GroupSizes {
	const name = "DISPATCH_MERGE_BOT_GROUP_SIZES"
	problems.judge(env, name, "invalid", func(view settingValues) error {
		err := mergeBotGroupSizesWithoutRepos(view)
		if errors.As(err, new(mergebot.GroupSizeAboveMaximum)) {
			return fmt.Errorf("%s: N must be at most %d", name, math.MaxInt32)
		}
		return err
	})
	problems.judge(env, name, "invalid", func(view settingValues) error {
		raw := strings.TrimSpace(view.get(name))
		if raw == "" {
			return nil
		}
		repos := mergeWindowMembers(view)
		for entry := range strings.SplitSeq(raw, ",") {
			if _, _, ok := strings.Cut(entry, "="); !ok {
				continue
			}
			if err := mergebot.CheckGroupSizeRepository(entry, repos); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		return nil
	})
	var sizes mergebot.GroupSizes
	problems.judge(env, name, "invalid", func(view settingValues) error {
		raw := strings.TrimSpace(view.get(name))
		if !wellFormedSetting(view, name, mergeBotGroupSizesWithoutRepos) {
			return nil
		}
		modes, _ := mergeBotModeValues(view)
		var repos []string
		for entry := range strings.SplitSeq(raw, ",") {
			repo, _, _ := strings.Cut(entry, "=")
			repos = append(repos, strings.ToLower(strings.TrimSpace(repo)))
		}
		var err error
		sizes, err = mergebot.ParseGroupSizes(raw, repos, modes)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	})
	raw := strings.TrimSpace(env.get(name))
	var required error
	if raw == "" {
		repos, _ := mergeWindowRepos(env, false)
		modes, _ := mergeBotModes(env, repos)
		_, required = mergeBotGroupSizes(env, repos, modes)
	}
	problems.setTogether([]togetherMember{newTogetherMember(name, raw != "")}, func(accepted func(string) bool) bool {
		return required != nil && accepted("DISPATCH_MERGE_WINDOW_REPOS") && accepted("DISPATCH_MERGE_BOT_MODES")
	}, func([]string) error { return required })
	return sizes
}

var podViewSettings = []struct{ field, name string }{
	{"Project", podViewProjectSetting}, {"Locations", podViewLocationsSetting}, {"Evictions", podViewEvictionsSetting},
	{"OOMKills", podViewOOMKillsSetting}, {"DiskVolume", podViewDiskVolumeSetting}, {"SpendTable", podViewSpendTableSetting},
	{"CallsTable", podViewCallsTableSetting},
}

func podViewRead(env settingValues, names ...string) podview.Config {
	var config podview.Config
	for _, name := range names {
		value := strings.TrimSpace(env.get(name))
		switch name {
		case podViewProjectSetting:
			config.Project = value
		case podViewLocationsSetting:
			for entry := range strings.SplitSeq(value, ",") {
				if entry = strings.TrimSpace(entry); entry != "" {
					cluster, namespace, _ := strings.Cut(entry, "/")
					config.Locations = append(config.Locations, podview.Location{Cluster: cluster, Namespace: namespace})
				}
			}
		case podViewEvictionsSetting:
			for counter := range strings.SplitSeq(value, ",") {
				if counter = strings.TrimSpace(counter); counter != "" {
					config.Evictions = append(config.Evictions, counter)
				}
			}
		case podViewOOMKillsSetting:
			config.OOMKills = value
		case podViewDiskVolumeSetting:
			config.DiskVolume = value
		case podViewSpendTableSetting:
			config.SpendTable = value
		case podViewCallsTableSetting:
			config.CallsTable = value
		}
	}
	return config
}

func podViewRefusal(refusals []podview.Refusal, field, name string) error {
	for _, refusal := range refusals {
		if refusal.Field == field {
			return fmt.Errorf("%s: %w", name, refusal.Err)
		}
	}
	return nil
}

func podViewConfig(env settingValues, problems *settingProblems) podview.Config {
	names := make([]string, 0, len(podViewSettings))
	for _, setting := range podViewSettings {
		names = append(names, setting.name)
		problems.judge(env, setting.name, "invalid", func(view settingValues) error {
			return podViewRefusal(podViewRead(view, setting.name).ShapeRefusals(), setting.field, setting.name)
		})
		if setting.name == podViewProjectSetting {
			continue
		}
		problems.judge(env, setting.name, "invalid", func(view settingValues) error {
			config := podViewRead(view, setting.name)
			if podViewRefusal(config.UnreadRefusals(), setting.field, setting.name) == nil {
				return nil
			}
			config.Project = strings.TrimSpace(view.get(podViewProjectSetting))
			return podViewRefusal(config.UnreadRefusals(), setting.field, setting.name)
		})
	}
	return podViewRead(env, names...)
}

func clickHouseConfig(env settingValues, problems *settingProblems) telemetry.Config {
	var config telemetry.Config
	problems.judge(env, "DISPATCH_CLICKHOUSE_URL", "invalid", func(view settingValues) (err error) {
		raw := strings.TrimSpace(view.get("DISPATCH_CLICKHOUSE_URL"))
		if raw != "" {
			config.URL, err = httpURLSetting("DISPATCH_CLICKHOUSE_URL", "ClickHouse's HTTP interface", raw)
		}
		return err
	})
	problems.judge(env, "DISPATCH_CLICKHOUSE_SCHEMA_USER", "invalid", func(view settingValues) error {
		config.Schema.User = strings.TrimSpace(view.get("DISPATCH_CLICKHOUSE_SCHEMA_USER"))
		if config.Schema.User != "" && strings.TrimSpace(view.get("DISPATCH_CLICKHOUSE_URL")) == "" {
			return errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user")
		}
		return nil
	})
	problems.judge(env, "DISPATCH_CLICKHOUSE_READ_USER", "invalid", func(view settingValues) error {
		reader, err := fileSetting(view, "DISPATCH_CLICKHOUSE_READ_USER")
		config.Read.User = reader
		if err != nil {
			return err
		}
		if reader != "" && strings.TrimSpace(view.get("DISPATCH_CLICKHOUSE_URL")) == "" {
			return errors.New("DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL; set the URL, or unset the user")
		}
		return nil
	})
	problems.setTogether([]togetherMember{newTogetherMember("DISPATCH_CLICKHOUSE_SCHEMA_USER", strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_SCHEMA_USER")) != "")}, func(accepted func(string) bool) bool {
		return strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) != "" && accepted("DISPATCH_CLICKHOUSE_URL")
	}, func([]string) error {
		return errors.New("DISPATCH_CLICKHOUSE_SCHEMA_USER is required beside DISPATCH_CLICKHOUSE_URL: the event store's migrations run as that user")
	})
	config.Schema.Password, _ = fileSetting(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD")
	if config.Read.User != "" {
		config.Read.Password, _ = fileSetting(env, "DISPATCH_CLICKHOUSE_READ_PASSWORD")
	}
	if config.URL == "" || config.Schema.User == "" {
		return telemetry.Config{}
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
		value, _ := env.fact(setting.name, nil)
		*setting.target = strings.TrimSpace(value)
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

func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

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

func devSignInFence(env settingValues, problems *settingProblems) {
	problems.judge(env, "DISPATCH_IDENTITY", "conflict", func(view settingValues) error {
		mode := strings.TrimSpace(view.get("DISPATCH_IDENTITY"))
		if mode != "iap" && !strings.HasPrefix(mode, "header:") {
			return nil
		}
		if view.get("DISPATCH_DEV_SIGNIN") == "1" {
			return errors.New("DISPATCH_DEV_SIGNIN=1 mints session cookies, so DISPATCH_IDENTITY must be cookie")
		}
		return nil
	})
	signInErr := errors.New("DISPATCH_DEV_SIGNIN=1 signs people in without the sign-in issuer, so every DISPATCH_SIGNIN_* setting but DISPATCH_SIGNIN_WORKSPACE_DOMAINS must be unset: a loopback server holds no sign-in client secret")
	for _, setting := range signInSettings(bootConfig{}) {
		problems.judge(env, setting.name, "conflict", func(view settingValues) error {
			if strings.TrimSpace(view.get(setting.name)) != "" && view.get("DISPATCH_DEV_SIGNIN") == "1" {
				return signInErr
			}
			return nil
		})
	}
	problems.judge(env, "DISPATCH_LISTEN_FD", "invalid", func(view settingValues) error {
		descriptor, set := view.lookup("DISPATCH_LISTEN_FD")
		if !set {
			return nil
		}
		socket, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
		if err != nil || routes.LoopbackHostPort(socket.Addr().String()) || view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: %s, must be on 127.0.0.1 or [::1]", socket)
	})
	problems.judge(env, "DISPATCH_LISTEN_HOST", "invalid", func(view settingValues) error {
		host := listenHost(view)
		if routes.LoopbackIP(host) || view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		if _, set := view.lookup("DISPATCH_LISTEN_FD"); set {
			return nil
		}
		port, _ := view.fact("DISPATCH_PORT", nil)
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: DISPATCH_LISTEN_HOST=%q (listen address %q) must be 127.0.0.1 or [::1]", view.get("DISPATCH_LISTEN_HOST"), joinListenAddress(host, strings.TrimSpace(port)))
	})
	problems.judge(env, "DATABASE_URL", "invalid", func(view settingValues) error {
		err := loopbackDatabase(strings.TrimSpace(view.get("DATABASE_URL")))
		if err == nil || view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		return err
	})
	problems.judge(env, "DISPATCH_SIGNING_KEY", "conflict", func(view settingValues) error {
		if strings.TrimSpace(view.get("DISPATCH_SIGNING_KEY")) != "" && view.get("DISPATCH_DEV_SIGNIN") == "1" {
			return errors.New("DISPATCH_DEV_SIGNIN=1 signs cookies with a key generated for this process, or derived from DISPATCH_DEV_SIGNIN_SHARED_KEY when the processes of one local harness share their cookies; unset DISPATCH_SIGNING_KEY")
		}
		return nil
	})
	problems.judge(env, bus.AllowRemoteEnvVar, "conflict", func(view settingValues) error {
		if view.get(bus.AllowRemoteEnvVar) == "1" && view.get("DISPATCH_DEV_SIGNIN") == "1" && view.get("DISPATCH_NATS_DISABLED") != "1" {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 publishes to this machine's NATS only: unset %s, or set DISPATCH_NATS_DISABLED=1", bus.AllowRemoteEnvVar)
		}
		return nil
	})
	problems.judge(env, "DISPATCH_AGENT_SECRETS_URL", "invalid", func(view settingValues) error {
		value := strings.TrimSpace(view.get("DISPATCH_AGENT_SECRETS_URL"))
		if value != "" && !routes.LoopbackURL(value) && view.get("DISPATCH_DEV_SIGNIN") == "1" {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 decides credential requests on this machine's secrets broker only: DISPATCH_AGENT_SECRETS_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(value))
		}
		return nil
	})
	problems.judge(env, "ENVOY_URL", "invalid", func(view settingValues) error {
		value := strings.TrimSpace(view.get("ENVOY_URL"))
		if value == "" {
			value = defaultEnvoyURL
		}
		if routes.LoopbackURL(value) || view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 delivers through this machine's Envoy listener only: ENVOY_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(value))
	})
	problems.judge(env, "DISPATCH_CANCEL_APP_PEM_B64", "conflict", func(view settingValues) error {
		if strings.TrimSpace(view.get("DISPATCH_CANCEL_APP_PEM_B64")) == "" || view.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		base := strings.TrimSpace(view.get("DISPATCH_GITHUB_API_BASE"))
		if routes.LoopbackURL(base) {
			return nil
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the merge-group cancel App's private key (DISPATCH_CANCEL_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(base))
	})
}

func wellFormedSetting(view settingValues, name string, syntax func(settingValues) error) bool {
	return strings.TrimSpace(view.get(name)) != "" && syntax(view) == nil
}

// A local sign-in can make the App act as any person. Its private key must be a throwaway:
// every App request hands a signed App JWT to whatever listens on the loopback port.
func devSignInLoadedFence(boot bootConfig, serverURL string, app *auth.AppConfig, source appCredentialSource) error {
	if !boot.DevSignIn {
		return nil
	}
	if _, err := routes.DevSignInOrigin(serverURL); err != nil {
		return err
	}
	return devSignInAppFence(func() string { return boot.GitHubAPIBase }, app, source)
}

// pgx must parse both URL and key=value forms, including multi-host lists, as store.Open does.
// pgdsn.ConnectError withholds a DSN that pgx's error would quote.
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

// An IPv4-mapped prefix matches no peer address. A non-network prefix misstates the trust,
// and a /0 lets any caller choose the address used for logging and rate limits.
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

func resolveIdentity(boot *bootConfig, env settingValues, problems *settingProblems) {
	problems.judge(env, "DISPATCH_IDENTITY", "invalid", func(view settingValues) error {
		mode := strings.TrimSpace(view.get("DISPATCH_IDENTITY"))
		if err := identityModeRefusal(mode); err != nil {
			return err
		}
		if strings.HasPrefix(mode, "header:") {
			boot.IdentityHeader = strings.TrimSpace(strings.TrimPrefix(mode, "header:"))
		}
		return nil
	})
	problems.judge(env, "DISPATCH_IAP_AUDIENCE", "invalid", func(view settingValues) error {
		audience := strings.TrimSpace(view.get("DISPATCH_IAP_AUDIENCE"))
		if audience != "" && !iapAudienceShape.MatchString(audience) {
			return iapAudienceShapeRefusal(audience)
		}
		return nil
	})
	problems.judge(env, "DISPATCH_IAP_AUDIENCE", "conflict", func(view settingValues) error {
		audience := strings.TrimSpace(view.get("DISPATCH_IAP_AUDIENCE"))
		if audience == "" {
			return nil
		}
		if strings.TrimSpace(view.get("DISPATCH_IDENTITY")) != "iap" {
			return errors.New("DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap; unset it, or set DISPATCH_IDENTITY=iap")
		}
		boot.IAPAudience, boot.IAPKeySetURL = audience, oidc.IAPKeySetURL
		return nil
	})
	mode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	audience := strings.TrimSpace(env.get("DISPATCH_IAP_AUDIENCE"))
	problems.setTogether([]togetherMember{newTogetherMember("DISPATCH_IAP_AUDIENCE", audience != "")}, func(accepted func(string) bool) bool {
		return mode == "iap" && accepted("DISPATCH_IDENTITY")
	}, func([]string) error {
		return errors.New("DISPATCH_IAP_AUDIENCE required: DISPATCH_IDENTITY=iap admits a request only on an assertion Identity-Aware Proxy signed for that audience, /projects/<project number>/global/backendServices/<backend service id> behind a load balancer")
	})
	problems.setTogether([]togetherMember{newTogetherMember("DISPATCH_IDENTITY_HEADER_TRUSTED", env.get("DISPATCH_IDENTITY_HEADER_TRUSTED") == "1")}, func(accepted func(string) bool) bool {
		return strings.HasPrefix(mode, "header:") && accepted("DISPATCH_IDENTITY")
	}, func([]string) error {
		return errors.New("DISPATCH_IDENTITY_HEADER_TRUSTED=1 required: header identity is only for tests and local harnesses")
	})
}

// Restricting header identity to one header prevents a credential header from naming a person.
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

func iapAudienceShapeRefusal(audience string) error {
	return fmt.Errorf("DISPATCH_IAP_AUDIENCE=%q must be the audience IAP signs its assertions for, which begins /projects/<project number>/, such as /projects/<project number>/global/backendServices/<backend service id>", audience)
}

func devSignInAppFence(apiBase func() string, app *auth.AppConfig, source appCredentialSource) error {
	if app == nil || app.PEM == "" {
		return nil
	}
	if source.Path != "" {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 refuses the App private key in %s, whatever DISPATCH_GITHUB_API_BASE names: that file is where the real App's key is kept, and with the flag any loopback client can have the App sign calls. Pass a throwaway App in the environment instead (DISPATCH_APP_CLIENT_ID and a generated DISPATCH_APP_PEM_B64, which take precedence over app.json), with DISPATCH_GITHUB_API_BASE naming a GitHub fake on a loopback host, as packages/dispatch/e2e/run-server.sh does", source.Path)
	}
	if base := apiBase(); !routes.LoopbackURL(base) {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the App private key (DISPATCH_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(base))
	}
	return nil
}
