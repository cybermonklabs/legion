package gcp_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEnvoyDispatchConfigCheckKnowsEveryDispatchVariableThePodRenders(t *testing.T) {
	t.Parallel()
	type inputRow struct {
		name    string
		args    func() *gcp.DispatchArgs
		renders []string
	}
	rows := []inputRow{
		{"defaults", dispatchArgs, nil},
		{"values in named Secrets", dispatchArgsWith(setDispatchSecretNames), nil},
		{"generated signing key in a list", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.SigningKeys = []gcp.DispatchSigningKeyArgs{{Generation: pulumi.IntRef(1)}}
		}), nil},
		{"broker and App", func() *gcp.DispatchArgs { return dispatchBrokerAndAppArgs(t) }, nil},
		{"verdict App", func() *gcp.DispatchArgs { return dispatchVerdictAppArgs(t) }, nil},
		{"GitHub link", dispatchArgsWith(setGitHubLink), nil},
		{"Azure key", dispatchArgsWith(setAzureKey), nil},
		{"Azure federation", dispatchArgsWith(setAzureFederation), nil},
		{"Azure hedge and keep-warm", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			setAzureFederation(a)
			a.AzureEmbedHedgeDeployment = pulumi.String("example-hedge-deployment")
			a.AzureEmbedKeepWarmInterval = pulumi.StringRef("45s")
			a.AzureEmbedKeepWarmDeployment = pulumi.String("example-embed-deployment")
			a.AzureFederationAudience = pulumi.StringRef("api://AzureADTokenExchange")
		}), []string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT", "DISPATCH_EMBED_KEEP_WARM_INTERVAL", "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT"}},
		{"Azure reranker", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			setAzureSignIn(a)
			a.AzureRerankEndpoint = pulumi.String("https://rerank.example.com")
			a.AzureRerankDeployment = pulumi.String("example-rerank")
			a.RerankTimeout = pulumi.StringRef("650ms")
			a.RerankEverySearch = pulumi.BoolRef(true)
		}), []string{
			"DISPATCH_RERANKER", "DISPATCH_AZURE_RERANK_ENDPOINT", "DISPATCH_AZURE_RERANK_DEPLOYMENT", "DISPATCH_RERANK_TIMEOUT",
			"DISPATCH_RERANK_EVERY_SEARCH",
		}},
		{"public origin", dispatchPublicOriginArgs, nil},
		{"load balancer", dispatchEntranceArgs, nil},
		{"existing network, cluster and database", func() *gcp.DispatchArgs {
			args := existingNetworkArgs("example-dispatch-network")
			args.DatabaseName, args.DatabaseUser = pulumi.StringRef(exampleDatabaseName), pulumi.StringRef(exampleDatabaseUser)
			args.DatabasePassword = pulumi.String(exampleDatabasePassword)
			return args
		}, nil},
		{"own cluster, database and pod sizes", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.RbacSecurityGroup = pulumi.StringRef("gke-security-groups@example.com")
			a.DatabaseVersion, a.DatabaseAvailabilityType = pulumi.StringRef("POSTGRES_18"), pulumi.StringRef("REGIONAL")
			a.AppCpu, a.AppMemory, a.AppEphemeralStorage = pulumi.StringRef("1"), pulumi.StringRef("4Gi"), pulumi.StringRef("2Gi")
			a.ProxyCpu, a.ProxyMemory, a.ProxyEphemeralStorage = pulumi.StringRef("1"), pulumi.StringRef("2Gi"), pulumi.StringRef("1Gi")
			a.TerminationGracePeriodSeconds = pulumi.IntRef(60)
			a.AppPdbMinAvailable = pulumi.IntRef(1)
			a.ConsumerNames = "fresh"
			a.NativeNatsUrls = []string{"nats://one.example:4222", "nats://two.example:4222"}
			a.MergeBotRunnerGoogleServiceAccount = dispatchMergeBotRunnerGoogleAccount
		}), nil},
		{"IAP", dispatchIAPArgs, nil},
		{"service identity", func() *gcp.DispatchArgs {
			args := dispatchServiceIdentityArgs()
			args.DispatchEndpoints = true
			return args
		}, nil},
		{"listener alarms", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ListenerAlarms = &gcp.ListenerAlarmsArgs{
				Project:              "example-observability",
				ClusterName:          "example-gke",
				ClusterLocation:      "us-central1",
				NotificationChannels: pulumi.StringArray{pulumi.String(listenerChannel)},
			}
		}), nil},
		{"event store", dispatchArgsWith(setEventStore), nil},
		{"tailnet identity", dispatchArgsWith(func(a *gcp.DispatchArgs) { useDispatchTailnetIdentity(a) }), nil},
		{"settings without pod goldens", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ServedOrigins = []string{dispatchServedOrigin}
			a.FormerOrigins = []string{dispatchFormerOrigin}
			a.TrustedProxyRanges = []string{"192.0.2.0/24"}
			a.ConversationFrameOrigins = []string{"https://evals.example"}
			a.ParentStatusRuleProjects = []string{"ACME"}
			a.ProjectOwnerFallback = "owner@example.com"
			a.PprofPort = pulumi.IntRef(6060)
			a.MergeWindowImage = dispatchMergeWindowImage
			setMergeGroupCancel(a)
			a.SignInWorkspaceDomains = dispatchWorkspaceDomains
		}), nil},
		{"adopted network", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.AdoptedNetwork = &gcp.DispatchAdoptedNetworkArgs{
				Network: exampleExistingNetworkPath, Subnetwork: "projects/example-project/regions/us-central1/subnetworks/example-shared-subnet",
			}
		}), nil},
		{"issue-create scope", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.IssueCreateScope = true
			a.IssueCreateOutageProjects = []string{"LEGION", "ACME"}
		}), []string{"DISPATCH_ISSUE_CREATE_SCOPE", "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"}},
		{"outside-task architect session", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.RequireOutsideTaskArchitectSession = true
		}), []string{"DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION"}},
		{"forward-merge manual results", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ForwardMergeManualResults = true
		}), []string{"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS"}},
		{"role delivery", dispatchArgsWith(func(a *gcp.DispatchArgs) { a.RoleDelivery = "service" }), []string{"DISPATCH_ROLE_DELIVERY"}},
		{"session delivery", dispatchArgsWith(func(a *gcp.DispatchArgs) { a.SessionDelivery = "envoy" }), []string{"DISPATCH_SESSION_DELIVERY"}},
		{"shared access delivery", dispatchArgsWith(func(a *gcp.DispatchArgs) { a.AuthorityOnShared = true }), []string{"DISPATCH_AUTHORITY_ON_SHARED"}},
		{"merge window lists", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.MergeWindowImage = dispatchMergeWindowImage
			a.MergeWindowRepos = []string{"owner-a/repo-a"}
			a.MergeWindowQueueCaps = map[string]int{"owner-a/repo-a": 6}
			a.MergeWindowRunningHolderLimits = map[string]string{"owner-a/repo-a": "90m"}
			a.MergeBotModes = map[string]string{"owner-a/repo-a": "print"}
			a.MergeBotGroupSizes = map[string]int{"owner-a/repo-a": 4}
			a.MergeBotStacks = []string{"owner-a/repo-a"}
			a.MergeBotProfiles = map[string]string{"owner-a/repo-a": "OWNER_A_BOT"}
			a.MergeWindowCIGateRepos = []string{"owner-a/repo-a"}
		}), []string{
			"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS", "DISPATCH_MERGE_BOT_MODES",
			"DISPATCH_MERGE_BOT_GROUP_SIZES", "DISPATCH_MERGE_BOT_STACKS", "DISPATCH_MERGE_BOT_PROFILES", "DISPATCH_MERGE_WINDOW_CI_GATE",
		}},
		{"merge bot broker", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.BrokerUrl, a.BrokerProxyUrl, a.BrokerCaConfigMap = dispatchBrokerURL, dispatchBrokerProxyURL, dispatchBrokerConfigMap
			account := dispatchBrokerAccount
			a.BrokerServiceAccount = &account
		}), []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE", "DISPATCH_BROKER_SERVICE_ACCOUNT"}},
		{"broker GitHub reader with a merge window", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.AgentSecretsUrl, a.AgentSecretsAudience = dispatchBrokerURL, "example-broker-audience"
			a.GitHubReadBrokerProfile, a.GitHubReadRepository = "EXAMPLE_GITHUB_READ", "example/widgets"
			a.GitHubReadBrokerService = "example-dispatch-reader"
			a.MergeWindowRepos, a.MergeWindowImage = []string{"example/widgets"}, dispatchMergeWindowImage
			a.MergeWindowContentsBrokerProfile = "EXAMPLE_GITHUB_FETCH"
		}), []string{
			"DISPATCH_GITHUB_READ_BROKER_PROFILE", "DISPATCH_GITHUB_READ_REPOSITORY",
			"DISPATCH_GITHUB_READ_BROKER_SERVICE", "DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE",
		}},
		{"web search", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.WebSearchKind = pulumi.StringRef("parallel")
			a.WebSearchEndpoint = pulumi.String(webSearchEndpoint)
			a.WebSearchKeySecret = pulumi.String(webSearchKeySecret)
		}), webSearchEnv},
		{"session-move consumers", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "other="+dispatchOidcIssuer+",own="+azureIssuer
			a.SessionMoveConsumers = []string{"system:serviceaccount:watch:agent-session-watch=other"}
		}), []string{"DISPATCH_SESSION_MOVE_CONSUMERS"}},
		{"Legion state tokens", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.LegionStateTokens = []gcp.DispatchLegionStateTokenArgs{legionStateToken("LEGION", "http://legion-legion.legion.svc:13370")}
		}), []string{"DISPATCH_LEGION_STATE_TOKEN_DIR", "DISPATCH_LEGION_STATE_TOKEN_URLS"}},
		{"meaning graph builds and meaning search", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.MeaningGraphBuildMemory, a.MeaningGraphBuildCpus, a.MeaningGraphBuildWorkers = pulumi.StringRef("1GB"), pulumi.IntRef(4), pulumi.IntRef(3)
			a.MeaningVectorArms, a.MeaningSlots = pulumi.BoolRef(true), pulumi.IntRef(7)
			a.MeaningPrewarmScope, a.MeaningPrewarmSessions = pulumi.StringRef("rerank"), pulumi.IntRef(2)
		}), []string{
			"DISPATCH_MEANING_GRAPH_BUILD_MEMORY", "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS", "DISPATCH_MEANING_VECTOR_ARMS",
			"DISPATCH_MEANING_SLOTS", "DISPATCH_MEANING_PREWARM_SCOPE", "DISPATCH_MEANING_PREWARM_SESSIONS",
		}},
		{"connection budget", func() *gcp.DispatchArgs {
			budget := exampleConnectionBudget(7*perPod, 0)
			budget.MaxConnections = 3 + 7*perPod + 3
			budget.PreviousReplicas = map[string]int{"server": 1}
			return connectionBudgetArgs(2, false, budget)
		}, []string{"DISPATCH_CONNECTION_BUDGET", "DISPATCH_CONNECTION_PROCESSES"}},
		{"role entries with every pool size", dispatchRoleArgsWithEveryPoolSize, append([]string{"DISPATCH_ROLES"}, dispatchPoolSettingNames()...)},
		{"sign-in frontend with a named client secret", signInFrontendArgs, []string{"DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_ISSUER", "DISPATCH_SERVED_ORIGINS"}},
		{"sign-in frontend with an inline client secret", signInFrontendArgsWith(func(a *gcp.DispatchArgs) {
			a.SignInFrontend.ClientSecretName, a.SignInFrontend.ClientSecretKey = "", ""
			a.SignInFrontend.ClientSecret = pulumi.String(signInFrontendInlineSecret)
			a.SignInFrontend.Replicas = pulumi.IntRef(2)
		}), []string{"DISPATCH_SIGNIN_GROUP"}},
		{"Azure answerer of the legacy chat branch", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			setAzureSignIn(a)
			a.AzureChatEndpoint = pulumi.String("https://example.services.ai.azure.com/models")
			a.AzureChatDeployment = pulumi.String("example-chat")
			a.AzureChatTokensPerMinute = pulumi.IntRef(120000)
			a.AzureChatApiVersion = pulumi.StringRef("2024-05-01-preview")
			a.AzureChatScope = pulumi.StringRef("https://cognitiveservices.azure.com/.default")
		}), []string{
			"DISPATCH_ANSWERER", "DISPATCH_AZURE_CHAT_ENDPOINT", "DISPATCH_AZURE_CHAT_DEPLOYMENT",
			"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", "DISPATCH_AZURE_CHAT_API_VERSION", "DISPATCH_AZURE_CHAT_SCOPE",
		}},
		{"endpoint answerer of the legacy chat branch", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ChatEndpoint = pulumi.String("https://example.invalid/v1")
			a.ChatModel = pulumi.StringRef("example-chat-model")
			a.ChatTokenSecret = pulumi.String("projects/example-project/secrets/dispatch-chat")
		}), []string{"DISPATCH_ANSWERER", "DISPATCH_CHAT_ENDPOINT", "DISPATCH_CHAT_MODEL", "DISPATCH_CHAT_TOKEN_FILE"}},
	}
	inputs := map[string]bool{}
	optionalDispatchInputs(reflect.TypeFor[gcp.DispatchArgs](), "", inputs)
	const rendersNoPod = "clusterOnly"
	refused := []string{"outsideOrigin", "signInOutside", "signInPasskey"}
	for _, input := range append(refused, rendersNoPod) {
		require.Contains(t, inputs, input)
		delete(inputs, input)
	}
	for _, row := range rows {
		args := row.args()
		setMigrateStep(args)
		markSetDispatchInputs(reflect.ValueOf(args), "", inputs)
	}
	generated := dispatchArgsWithGeneratedInputs(dispatchArgs(), inputs)
	generatedSplit := dispatchArgsWithGeneratedInputs(dispatchRoleArgs(), inputs)
	markSetDispatchInputs(reflect.ValueOf(generated), "", inputs)
	for _, input := range slices.Sorted(maps.Keys(inputs)) {
		if !inputs[input] {
			t.Errorf("no row sets %s: set it in one", input)
		}
	}
	for name, set := range map[string]*gcp.DispatchArgs{"one deployment": generated, "a split deployment": generatedSplit} {
		rows = append(rows, inputRow{"each input that no row above sets, at a value made from its type, in " + name, func() *gcp.DispatchArgs {
			args := *set
			return &args
		}, nil})
	}

	var mu sync.Mutex
	rendered := map[string]string{}
	t.Run("render", func(t *testing.T) {
		for _, row := range rows {
			for _, step := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/step=%t", row.name, step), func(t *testing.T) {
					t.Parallel()
					args := row.args()
					if step {
						setMigrateStep(args)
					}
					m, err := runDispatchNamed(t, args.Hostname, args, true)
					require.NoError(t, err, "where the component refuses a value made from an input's type, set that input in a row of its own")
					names := renderedDispatchVariables(m)
					for _, name := range row.renders {
						require.Contains(t, names, name, "the row's inputs render %s", name)
					}
					mu.Lock()
					defer mu.Unlock()
					for name, where := range names {
						if _, seen := rendered[name]; !seen {
							rendered[name] = fmt.Sprintf("%s with %s/step=%t", where, row.name, step)
						}
					}
				})
			}
		}
	})
	if t.Failed() {
		return
	}
	const unlisted = "DISPATCH_NO_SETTING_LISTS_THIS"
	classes := configCheckClasses(t, append(slices.Sorted(maps.Keys(rendered)), unlisted))
	if classes[unlisted] != "unknown" {
		t.Fatalf("envoy-dispatch config check classed %s %q, want unknown: the test reads its output wrongly and would judge no rendered name", unlisted, classes[unlisted])
	}
	for name, class := range classes {
		if _, emitted := rendered[name]; emitted && (class == "unknown" || class == "removed" || class == "refused") {
			t.Errorf("envoy-dispatch config check classes %s %s, which the component renders in %s", name, class, rendered[name])
		}
	}
}

func TestDispatchRendersSharedAuthorityOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	const setting = "DISPATCH_AUTHORITY_ON_SHARED"
	for _, enabled := range []bool{false, true} {
		args := dispatchArgs()
		args.AuthorityOnShared = enabled
		m, err := runDispatchNamed(t, args.Hostname, args, true)
		require.NoError(t, err)
		env := appEnv(t, m)
		if enabled {
			require.Equal(t, "1", env[setting])
		} else {
			require.NotContains(t, env, setting)
		}
	}
}

func optionalDispatchInputs(typ reflect.Type, prefix string, inputs map[string]bool) {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		optionalDispatchInputs(typ.Elem(), prefix, inputs)
	case reflect.Struct:
		for i := range typ.NumField() {
			name, flag, _ := strings.Cut(typ.Field(i).Tag.Get("pulumi"), ",")
			if flag == "optional" {
				inputs[prefix+name] = false
			}
			optionalDispatchInputs(typ.Field(i).Type, prefix+name+".", inputs)
		}
	}
}

func markSetDispatchInputs(value reflect.Value, prefix string, inputs map[string]bool) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			markSetDispatchInputs(value.Elem(), prefix, inputs)
		}
	case reflect.Slice, reflect.Map:
		for _, item := range value.Seq2() {
			markSetDispatchInputs(item, prefix, inputs)
		}
	case reflect.Struct:
		for i := range value.NumField() {
			name, _, _ := strings.Cut(value.Type().Field(i).Tag.Get("pulumi"), ",")
			if _, optional := inputs[prefix+name]; optional && !value.Field(i).IsZero() {
				inputs[prefix+name] = true
			}
			markSetDispatchInputs(value.Field(i), prefix+name+".", inputs)
		}
	}
}

func dispatchArgsWithGeneratedInputs(args *gcp.DispatchArgs, inputs map[string]bool) *gcp.DispatchArgs {
	value := reflect.ValueOf(args).Elem()
	for i := range value.NumField() {
		name, _, _ := strings.Cut(value.Type().Field(i).Tag.Get("pulumi"), ",")
		if set, optional := inputs[name]; optional && !set {
			value.Field(i).Set(generatedInput(value.Field(i).Type()))
		}
	}
	return args
}

func generatedInput(typ reflect.Type) reflect.Value {
	value := reflect.New(typ).Elem()
	switch typ.Kind() {
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int:
		value.SetInt(1)
	case reflect.String:
		value.SetString("example")
	case reflect.Interface:
		value.Set(reflect.ValueOf(pulumi.String("example")))
	case reflect.Pointer:
		value.Set(reflect.New(typ.Elem()))
		value.Elem().Set(generatedInput(typ.Elem()))
	case reflect.Slice:
		value.Set(reflect.Append(value, generatedInput(typ.Elem())))
	case reflect.Map:
		value.Set(reflect.MakeMap(typ))
		value.SetMapIndex(generatedInput(typ.Key()), generatedInput(typ.Elem()))
	case reflect.Struct:
		for i := range typ.NumField() {
			value.Field(i).Set(generatedInput(typ.Field(i).Type))
		}
	}
	return value
}

func setMigrateStep(args *gcp.DispatchArgs) {
	args.MigrateStep, args.MigrateDeadlineSeconds = true, pulumi.IntRef(300)
}

func dispatchRoleArgsWithEveryPoolSize() *gcp.DispatchArgs {
	args := dispatchRoleArgs()
	overrides := workerPoolSizeOverrides()
	sizes := &gcp.DispatchPoolSizesArgs{}
	for _, setting := range gcp.DispatchPoolSettings() {
		size := overrides[setting.Setting]
		setting.Set(sizes, &size)
	}
	args.Roles[0].MaxSurge = pulumi.IntRef(2)
	args.Roles[1].PoolSizes = sizes
	return args
}

func dispatchPoolSettingNames() []string {
	var names []string
	for _, setting := range gcp.DispatchPoolSettings() {
		names = append(names, setting.Setting)
	}
	return names
}

func renderedDispatchVariables(m *pulumitest.Mocks) map[string]string {
	rendered := map[string]string{}
	for _, r := range m.Registrations() {
		if r.Type != deploymentType && r.Type != dispatchMigrateJobType {
			continue
		}
		pod := renderedPodTemplate(r)["spec"].(map[string]any)
		for _, group := range []string{"containers", "initContainers"} {
			containers, _ := pod[group].([]any)
			for _, item := range containers {
				container := item.(map[string]any)
				env, _ := container["env"].([]any)
				for _, value := range env {
					if name := value.(map[string]any)["name"].(string); strings.HasPrefix(name, "DISPATCH_") {
						rendered[name] = fmt.Sprintf("%s/%s", r.Name, container["name"])
					}
				}
			}
		}
	}
	return rendered
}

func configCheckClasses(t *testing.T, names []string) map[string]string {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", "..", "cmd", "dispatch")})
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), binary, "config", "check")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home}
	for _, name := range names {
		cmd.Env = append(cmd.Env, name+"=rendered")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("envoy-dispatch config check: %v\n%s%s", err, &stdout, &stderr)
	}
	classes := map[string]string{}
	for line := range strings.Lines(stderr.String()) {
		name, problem, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
		class, _, _ := strings.Cut(problem, "; ")
		classes[name] = class
	}
	return classes
}
