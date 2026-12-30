package gcp_test

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	var mu sync.Mutex
	rendered := map[string]string{}
	t.Run("render", func(t *testing.T) {
		for _, row := range []struct {
			name    string
			args    func() *gcp.DispatchArgs
			renders []string
		}{
			{"defaults", dispatchArgs, nil},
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
			}), []string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT", "DISPATCH_EMBED_KEEP_WARM_INTERVAL", "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT"}},
			{"public origin", dispatchPublicOriginArgs, nil},
			{"IAP", dispatchIAPArgs, nil},
			{"service identity", dispatchServiceIdentityArgs, nil},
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
				a.ApiV1End = dispatchAPIV1End
				a.MergeWindowImage = dispatchMergeWindowImage
				setMergeGroupCancel(a)
				a.SignInWorkspaceDomains = dispatchWorkspaceDomains
			}), nil},
			{"issue-create scope", dispatchArgsWith(func(a *gcp.DispatchArgs) {
				a.IssueCreateScope = true
				a.IssueCreateOutageProjects = []string{"LEGION", "ACME"}
			}), []string{"DISPATCH_ISSUE_CREATE_SCOPE", "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"}},
			{"outside-task architect session", dispatchArgsWith(func(a *gcp.DispatchArgs) {
				a.RequireOutsideTaskArchitectSession = true
			}), []string{"DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION"}},
			{"merge window lists", dispatchArgsWith(func(a *gcp.DispatchArgs) {
				a.MergeWindowImage = dispatchMergeWindowImage
				a.MergeWindowRepos = []string{"owner-a/repo-a"}
				a.MergeWindowQueueCaps = map[string]int{"owner-a/repo-a": 6}
				a.MergeBotModes = map[string]string{"owner-a/repo-a": "print"}
				a.MergeBotGroupSizes = map[string]int{"owner-a/repo-a": 4}
				a.MergeBotStacks = []string{"owner-a/repo-a"}
				a.MergeWindowCIGateRepos = []string{"owner-a/repo-a"}
			}), []string{
				"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "DISPATCH_MERGE_BOT_MODES",
				"DISPATCH_MERGE_BOT_GROUP_SIZES", "DISPATCH_MERGE_BOT_STACKS", "DISPATCH_MERGE_WINDOW_CI_GATE",
			}},
			{"merge bot broker", dispatchArgsWith(func(a *gcp.DispatchArgs) {
				a.BrokerUrl, a.BrokerProxyUrl, a.BrokerCaConfigMap = dispatchBrokerURL, dispatchBrokerProxyURL, dispatchBrokerConfigMap
				account := dispatchBrokerAccount
				a.BrokerServiceAccount = &account
			}), []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE", "DISPATCH_BROKER_SERVICE_ACCOUNT"}},
			{"session-move consumers", dispatchArgsWith(func(a *gcp.DispatchArgs) {
				a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "other="+dispatchOidcIssuer+",own="+azureIssuer
				a.SessionMoveConsumers = []string{"system:serviceaccount:watch:agent-session-watch=other"}
			}), []string{"DISPATCH_SESSION_MOVE_CONSUMERS"}},
			{"Legion state tokens", dispatchArgsWith(func(a *gcp.DispatchArgs) {
				a.LegionStateTokens = []gcp.DispatchLegionStateTokenArgs{legionStateToken("LEGION", "http://legion-legion.legion.svc:13370")}
			}), []string{"DISPATCH_LEGION_STATE_TOKEN_DIR", "DISPATCH_LEGION_STATE_TOKEN_URLS"}},
			{"connection budget", func() *gcp.DispatchArgs {
				budget := exampleConnectionBudget(7*perPod, 0)
				budget.MaxConnections = 3 + 7*perPod + 3
				return connectionBudgetArgs(2, false, budget)
			}, []string{"DISPATCH_CONNECTION_BUDGET", "DISPATCH_CONNECTION_PROCESSES"}},
			{"role entries with every pool size", dispatchRoleArgsWithEveryPoolSize, append([]string{"DISPATCH_ROLES"}, dispatchPoolSettingNames()...)},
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
		} {
			for _, step := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/step=%t", row.name, step), func(t *testing.T) {
					t.Parallel()
					args := row.args()
					args.MigrateStep = step
					m, err := runDispatchNamed(t, args.Hostname, args, true)
					require.NoError(t, err)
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
	for name, file := range dispatchVariablesInTheComponentsSource(t) {
		if _, emitted := rendered[name]; !emitted {
			t.Errorf("%s names %s, and no case above renders it: add the inputs that do, so that config check is asked about it", file, name)
		}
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

func dispatchVariablesInTheComponentsSource(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	variable := regexp.MustCompile(`^DISPATCH_[A-Z0-9_]+$`)
	names := map[string]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(gotoken.NewFileSet(), path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		ast.Inspect(file, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == gotoken.STRING {
				value, err := strconv.Unquote(literal.Value)
				require.NoError(t, err)
				if variable.MatchString(value) {
					names[value] = path
				}
			}
			return true
		})
	}
	require.Contains(t, names, "DISPATCH_SERVER_URL", "the component's source files are not beside this test")
	return names
}

func dispatchRoleArgsWithEveryPoolSize() *gcp.DispatchArgs {
	args := dispatchRoleArgs()
	overrides := workerPoolSizeOverrides()
	sizes := &gcp.DispatchPoolSizesArgs{}
	for _, setting := range gcp.DispatchPoolSettings() {
		size := overrides[setting.Setting]
		setting.Set(sizes, &size)
	}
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
