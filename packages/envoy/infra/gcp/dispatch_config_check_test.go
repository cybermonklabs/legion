package gcp_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
			{"values in named Secrets", dispatchArgsWith(setDispatchSecretNames), nil},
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
			{"scheduler airlock read", func() *gcp.DispatchArgs { return schedulerAirlockArgs(true) }, []string{
				"DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILES", "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE",
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE",
			}},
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

func TestDispatchAndItsStartupRefuseTheSameSchedulerGitHubReads(t *testing.T) {
	t.Parallel()
	const sources, discoveryOnly, testOnly, brokerURL = "DISPATCH_CODEGRAPH_PRIVATE_SOURCES", "DISPATCH_CODEGRAPH_DISCOVERY_ONLY", "DISPATCH_CODEGRAPH_TEST_ONLY", "DISPATCH_AGENT_SECRETS_URL"
	const bundleBucket, bundleFallback = "DISPATCH_CODEGRAPH_SOURCE_BUNDLE_BUCKET", "DISPATCH_CODEGRAPH_SOURCE_BUNDLE_FALLBACK"
	readSettings := []string{schedulerReadProfilesEnv, schedulerReadServiceEnv, sources, "DISPATCH_APP_PEM_B64", discoveryOnly, testOnly, brokerURL, "DISPATCH_CODEGRAPH_MANAGER_CONTEXT", bundleBucket, bundleFallback}
	readSettings = append(readSettings, slices.Collect(maps.Keys(schedulerBuilderEnv()))...)
	discovery := func(env map[string]string, value string) {
		clear(env)
		maps.Copy(env, discoveryOnlySchedulerEnv(value))
	}
	base := func() *gcp.DispatchArgs {
		args := schedulerAirlockArgs(true)
		args.AppClientId, args.AppId, args.AppPrivateKeySecretName, args.AppPrivateKeySecretKey = "", "", "", ""
		return args
	}
	rendered := map[string]string{}
	for name, value := range dispatchRoleEnv(t, renderDispatchRoles(t, base()), dispatchSchedulerName) {
		if text, plain := value.(string); plain {
			rendered[name] = text
		}
	}
	require.Equal(t, "codegraph-bases", rendered["DISPATCH_ROLES"])
	for _, row := range []struct {
		name, refusedBy string
		edit            func(env map[string]string)
	}{
		{"the complete read", "", func(map[string]string) {}},
		{"spaces around each entry", "", func(env map[string]string) {
			env[schedulerReadProfilesEnv] = " example = EXAMPLE_SCHEDULER_GITHUB_READ , partner=EXAMPLE_PARTNER_GITHUB_READ "
			env[sources] = " github.com/example/private , github.com/partner/widgets "
		}},
		{"an empty private source and a trailing comma", "", func(env map[string]string) {
			env[sources] = "github.com/example/private,,github.com/partner/widgets,"
		}},
		{"no private sources", "", func(env map[string]string) { delete(env, sources) }},
		{"test-only mode", "", func(env map[string]string) { env["DISPATCH_CODEGRAPH_TEST_ONLY"] = "1" }},
		{"a private source whose owner no entry covers", sources, func(env map[string]string) {
			env[sources] = "github.com/example/private,github.com/stranger/widgets"
		}},
		{"a private source whose owner is in upper case", sources, func(env map[string]string) {
			env[sources] = "github.com/Example/private,github.com/partner/widgets"
		}},
		{"a private source whose name is in upper case", sources, func(env map[string]string) {
			env[sources] = "github.com/example/Private,github.com/partner/widgets"
		}},
		{"a private source that ends in .git", sources, func(env map[string]string) {
			env[sources] = "github.com/example/private.git,github.com/partner/widgets"
		}},
		{"a private source with a longer path", sources, func(env map[string]string) {
			env[sources] = "github.com/example/private/extra,github.com/partner/widgets"
		}},
		{"a private source on another host", sources, func(env map[string]string) {
			env[sources] = "gitlab.com/example/private,github.com/partner/widgets"
		}},
		{"a private source that names no owner", sources, func(env map[string]string) { env[sources] = "example/private" }},
		{"an entry with no profile", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an empty entry", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"a trailing comma in the profiles", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ,"
		}},
		{"an owner in upper case", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "Example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an owner that is no GitHub login", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "-example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an owner named twice", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ,example=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"two owners with one profile", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_SCHEDULER_GITHUB_READ"
		}},
		{"a profile that is no broker name", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=not a profile"
		}},
		{"a reserved profile", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=DISPATCH_RESULTS_TOKEN"
		}},
		{"the builder's profile", schedulerReadProfilesEnv, func(env map[string]string) {
			env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=" + env["DISPATCH_CODEGRAPH_BROKER_PROFILE"]
		}},
		{"the service with no profiles", schedulerReadProfilesEnv, func(env map[string]string) { delete(env, schedulerReadProfilesEnv) }},
		{"no service", schedulerReadServiceEnv, func(env map[string]string) { delete(env, schedulerReadServiceEnv) }},
		{"a reserved service", schedulerReadServiceEnv, func(env map[string]string) { env[schedulerReadServiceEnv] = "person" }},
		{"a service that is no broker service", schedulerReadServiceEnv, func(env map[string]string) { env[schedulerReadServiceEnv] = "Not_A_Service" }},
		{"the profiles in discovery-only mode", schedulerReadProfilesEnv, func(env map[string]string) { env[discoveryOnly] = "1" }},
		{"discovery-only mode", "", func(env map[string]string) { discovery(env, " 1 ") }},
		{"the private sources in discovery-only mode", sources, func(env map[string]string) {
			discovery(env, "1")
			env[sources] = "github.com/example/private"
		}},
		{"test-only mode in discovery-only mode", testOnly, func(env map[string]string) {
			discovery(env, "1")
			env[testOnly] = "1"
		}},
		{"a builder namespace in discovery-only mode", "DISPATCH_CODEGRAPH_NAMESPACE", func(env map[string]string) {
			discovery(env, "1")
			env["DISPATCH_CODEGRAPH_NAMESPACE"] = "example-builds"
		}},
		{"discovery-only mode with no manager project", "DISPATCH_CODEGRAPH_MANAGER_PROJECT", func(env map[string]string) {
			discovery(env, "1")
			delete(env, "DISPATCH_CODEGRAPH_MANAGER_PROJECT")
		}},
		{"a manager kubeconfig with no context", "DISPATCH_CODEGRAPH_MANAGER_CONTEXT", func(env map[string]string) {
			env["DISPATCH_CODEGRAPH_MANAGER_KUBECONFIG_FILE"] = "/etc/dispatch/manager/kubeconfig"
		}},
		{"a discovery-only value of 2", discoveryOnly, func(env map[string]string) { env[discoveryOnly] = "2" }},
		{"a discovery-only value of true", discoveryOnly, func(env map[string]string) { env[discoveryOnly] = "true" }},
		{"a discovery-only value of 0", discoveryOnly, func(env map[string]string) { env[discoveryOnly] = "0" }},
		{"test-only mode with spaces", "", func(env map[string]string) { env[testOnly] = " 1 " }},
		{"a test-only value of true", testOnly, func(env map[string]string) { env[testOnly] = "true" }},
		{"a test-only value of 0", testOnly, func(env map[string]string) { env[testOnly] = "0" }},
		{"a test-only value of 2", testOnly, func(env map[string]string) { env[testOnly] = "2" }},
		{"a GitHub API base over plain http", "DISPATCH_GITHUB_API_BASE", func(env map[string]string) {
			env["DISPATCH_GITHUB_API_BASE"] = "http://github.example.test"
		}},
		{"no read profiles and no GitHub App", "DISPATCH_APP_PEM_B64", func(env map[string]string) {
			delete(env, schedulerReadProfilesEnv)
			delete(env, schedulerReadServiceEnv)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireSchedulerReadParity(t, base, rendered, readSettings, row.refusedBy, "roles", func(a *gcp.DispatchArgs) { row.edit(a.Roles[2].Env) })
		})
	}
	for name := range schedulerBuilderEnv() {
		t.Run("no "+name, func(t *testing.T) {
			t.Parallel()
			requireSchedulerReadParity(t, base, rendered, readSettings, name, "roles", func(a *gcp.DispatchArgs) { delete(a.Roles[2].Env, name) })
		})
	}
	t.Run("a blank builder namespace", func(t *testing.T) {
		t.Parallel()
		requireSchedulerReadParity(t, base, rendered, readSettings, "DISPATCH_CODEGRAPH_NAMESPACE", "roles", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env["DISPATCH_CODEGRAPH_NAMESPACE"] = "  "
		})
	})
	const buckets, testBuckets, diskProfiles, probeWorkers, builderBroker = "DISPATCH_CODEGRAPH_BUCKETS", "DISPATCH_CODEGRAPH_TEST_BUCKETS", "DISPATCH_CODEGRAPH_DISK_PROFILES", "DISPATCH_CODEGRAPH_PROBE_WORKERS", "DISPATCH_CODEGRAPH_BROKER_URL"
	for _, row := range []struct{ name, setting, value string }{
		{"production buckets in one region", buckets, "us-west1=example-west"},
		{"production buckets in the wrong regions", buckets, "us-east1=example-east,us-central1=example-central"},
		{"production buckets with a space", buckets, "us-west1=example west,us-central1=example-central"},
		{"production buckets that name one bucket twice", buckets, "us-west1=example-west,us-central1=example-west"},
		{"test buckets that are the production buckets", testBuckets, "us-west1=example-west,us-central1=example-central"},
		{"test buckets with no region", testBuckets, "example-test-west"},
		{"disk profiles that are no JSON", diskProfiles, "not json"},
		{"an empty array of disk profiles", diskProfiles, "[]"},
		{"a disk profile of an unknown mode", diskProfiles, `[{"version":1,"mode":"compile","computeClass":"example-spot","requiredBytes":80,"requestBytes":80,"limitBytes":80,"availableBytes":100}]`},
		{"a disk profile with an unknown field", diskProfiles, `[{"version":1,"mode":"list","computeClass":"example-spot","requiredBytes":80,"requestBytes":80,"limitBytes":80,"availableBytes":100,"extra":1}]`},
		{"a disk profile that needs more than it limits", diskProfiles, `[{"version":1,"mode":"list","computeClass":"example-spot","requiredBytes":80,"requestBytes":80,"limitBytes":60,"availableBytes":100}]`},
		{"probe workers that are no JSON", probeWorkers, "example-worker"},
		{"an empty array of probe workers", probeWorkers, "[]"},
		{"a probe worker with no cluster", probeWorkers, `[{"worker":"example-worker","computeClass":"example-spot"}]`},
		{"a probe worker named twice", probeWorkers, `[{"worker":"example-worker","cluster":"example-cluster","computeClass":"example-spot"},{"worker":"example-worker","cluster":"example-other","computeClass":"example-spot"}]`},
		{"a probe worker on another compute class", probeWorkers, `[{"worker":"example-worker","cluster":"example-cluster","computeClass":"example-full"}]`},
		{"a builder broker that is no http URL", builderBroker, "ftp://broker.example.invalid"},
		{"a builder broker with a password", builderBroker, "https://builder:secret@broker.example.invalid"},
		{"a builder broker with a query", builderBroker, "https://broker.example.invalid?profile=other"},
		{"a builder broker with no host", builderBroker, "https://"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireSchedulerReadParity(t, base, rendered, readSettings, row.setting, "roles", func(a *gcp.DispatchArgs) { a.Roles[2].Env[row.setting] = row.value })
		})
	}
	for _, row := range []struct{ name, setting, value string }{
		{"a builder broker over plain http", builderBroker, "http://broker.example.invalid"},
		{"a builder broker with a trailing slash", builderBroker, "https://broker.example.invalid/"},
		{"production buckets in the other order", buckets, "us-central1=example-central,us-west1=example-west"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireSchedulerReadParity(t, base, rendered, readSettings, "", "", func(a *gcp.DispatchArgs) { a.Roles[2].Env[row.setting] = row.value })
		})
	}
	for _, row := range []struct {
		name, refusedBy, bucket, fallback string
		edit                              func(env map[string]string)
	}{
		{"a source bundle bucket alone", "", "example-sources", "", nil},
		{"a source bundle bucket with spaces", "", " example-sources ", "", nil},
		{"a source bundle fallback", "", "example-sources", "github.com/example/private", nil},
		{"a source bundle fallback with spaces and empty entries", "", "example-sources", " github.com/partner/widgets , ,github.com/example/private,", nil},
		{"a source bundle bucket with a path", bundleBucket, "example-sources/bundles", "", nil},
		{"a source bundle bucket as a gs URL", bundleBucket, "gs://example-sources", "", nil},
		{"a source bundle bucket in upper case", bundleBucket, "Example-Sources", "", nil},
		{"a source bundle bucket that ends in a hyphen", bundleBucket, "example-sources-", "", nil},
		{"a source bundle bucket that is a production bucket", bundleBucket, "example-west", "", nil},
		{"a source bundle bucket that is a test bucket", bundleBucket, "example-test-central", "", nil},
		{"a source bundle bucket in test-only mode", bundleBucket, "example-sources", "", func(env map[string]string) { env[testOnly] = "1" }},
		{"a source bundle fallback with no bucket", bundleBucket, "", "github.com/example/private", nil},
		{"a source bundle fallback outside the private sources", bundleFallback, "example-sources", "github.com/example/other", nil},
		{"a source bundle fallback in upper case", bundleFallback, "example-sources", "github.com/Example/private", nil},
		{"a source bundle fallback that ends in .git", bundleFallback, "example-sources", "github.com/example/private.git", nil},
		{"a source bundle fallback with no private sources", bundleFallback, "example-sources", "github.com/example/private", func(env map[string]string) { delete(env, sources) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			input := ""
			if row.refusedBy != "" {
				input = "roles"
			}
			requireSchedulerReadParity(t, base, rendered, readSettings, row.refusedBy, input, func(a *gcp.DispatchArgs) {
				env := a.Roles[2].Env
				if row.bucket != "" {
					env[bundleBucket] = row.bucket
				}
				if row.fallback != "" {
					env[bundleFallback] = row.fallback
				}
				if row.edit != nil {
					row.edit(env)
				}
			})
		})
	}
	for _, row := range []struct{ name, url string }{
		{"port 0", dispatchBrokerURL + ":0"},
		{"a port above 65535", dispatchBrokerURL + ":65536"},
		{"an empty port", dispatchBrokerURL + ":"},
		{"an IPv6 host with an empty port", "https://[2001:db8::1]:"},
		{"Kubernetes expansion of the host", "https://$(BROKER_HOST)"},
		{"Kubernetes expansion in an IPv6 zone", "https://[fe80::1%25eth$$]:443"},
		{"a bracketed name", "https://[broker.example.invalid]:443"},
		{"an IPv4 octet out of range", "https://192.0.2.999:443"},
		{"an all-numeric host", "https://1234"},
		{"an empty DNS label", "https://broker..example"},
		{"a soft hyphen that changes the DNS name", "https://\u00adbroker.example"},
	} {
		t.Run("a pod identity broker URL with "+row.name, func(t *testing.T) {
			t.Parallel()
			requireSchedulerReadParity(t, base, rendered, readSettings, brokerURL, "agentSecretsUrl", func(a *gcp.DispatchArgs) { a.AgentSecretsUrl = row.url })
		})
	}
	for _, url := range []string{dispatchBrokerURL + ":1", dispatchBrokerURL + ":65535", "https://[2001:db8::1]", "https://broker_read.internal", "https://BROKER.example.", "https://192.0.2.1:443", "https://bücher.example"} {
		t.Run("a pod identity broker URL of "+url, func(t *testing.T) {
			t.Parallel()
			requireSchedulerReadParity(t, base, rendered, readSettings, "", "", func(a *gcp.DispatchArgs) { a.AgentSecretsUrl = url })
		})
	}
}

// requireSchedulerReadParity edits the scheduler deployment that base gives and requires the
// component and envoy-dispatch config check, run on the environment the component renders for the
// scheduler, to give the same answer: both accept it, or the component refuses input and config
// check refuses refusedBy. Of config check's answer, only the settings in judged count.
func requireSchedulerReadParity(t *testing.T, base func() *gcp.DispatchArgs, rendered map[string]string, judged []string, refusedBy, input string, edit func(*gcp.DispatchArgs)) {
	t.Helper()
	args := base()
	edit(args)
	env := maps.Clone(rendered)
	for name := range base().Roles[2].Env {
		delete(env, name)
	}
	maps.Copy(env, args.Roles[2].Env)
	env["DISPATCH_AGENT_SECRETS_URL"] = args.AgentSecretsUrl
	_, componentErr := gcp.ResolveDispatch(args)
	startup := configCheckProblems(t, env)
	if refusedBy == "" {
		require.NoError(t, componentErr)
		for _, name := range judged {
			require.NotContains(t, startup, name, "envoy-dispatch config check refuses a scheduler read that the component accepts")
		}
		return
	}
	requireInputError(t, componentErr, input)
	require.Contains(t, startup, refusedBy, "the component refuses this scheduler read (%v), and envoy-dispatch config check does not refuse %s", componentErr, refusedBy)
}

// dispatchRoleArgsWithEveryPoolSize sets each pool size on the entry that opens the pool: every
// worker size on the worker entry, and the CodeGraph bases size on a scheduler entry.
func dispatchRoleArgsWithEveryPoolSize() *gcp.DispatchArgs {
	args := dispatchRoleArgs()
	overrides := workerPoolSizeOverrides()
	sizes := &gcp.DispatchPoolSizesArgs{}
	scheduler := &gcp.DispatchPoolSizesArgs{}
	codegraph := roles.Of(roles.CodegraphBases)
	for _, row := range store.PoolTable() {
		if row.Configurable && row.Roles&codegraph != 0 && row.Roles&roles.Of(roles.Worker) == 0 {
			size := row.DefaultFor(codegraph) + 1
			for _, setting := range gcp.DispatchPoolSettings() {
				if setting.Setting == row.Setting {
					setting.Set(scheduler, &size)
				}
			}
		}
	}
	for _, setting := range gcp.DispatchPoolSettings() {
		size, applies := overrides[setting.Setting]
		if !applies {
			continue
		}
		setting.Set(sizes, &size)
	}
	args.Roles[1].PoolSizes = sizes
	withDispatchScheduler(args)
	args.Roles[len(args.Roles)-1].PoolSizes = scheduler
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
	env := map[string]string{}
	for _, name := range names {
		env[name] = "rendered"
	}
	return configCheckProblems(t, env)
}

func configCheckProblems(t *testing.T, settings map[string]string) map[string]string {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", "..", "cmd", "dispatch")})
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), binary, "config", "check")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home}
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		cmd.Env = append(cmd.Env, name+"="+settings[name])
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
