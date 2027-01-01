package gcp_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	roleDispatchName       = "dispatch"
	roleDispatchWorker     = "dispatch-worker"
	dispatchAutoscalerType = "kubernetes:autoscaling/v2:HorizontalPodAutoscaler"
)

func dispatchRoleArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.Hostname = roleDispatchName
	args.Roles = []gcp.DispatchRoleArgs{
		{Name: roleDispatchName, Roles: []string{"rooms", "api"}, Replicas: pulumi.IntRef(2), PdbMinAvailable: pulumi.IntRef(1)},
		{
			Name: roleDispatchWorker, Roles: []string{"worker"},
			Autoscaler: &gcp.DispatchAutoscalerArgs{MinReplicas: 1, MaxReplicas: 4, TargetCpuUtilization: 70},
			Cpu:        pulumi.StringRef("2"), Memory: pulumi.StringRef("8Gi"),
		},
	}
	return args
}

const (
	dispatchSchedulerName          = "dispatch-codegraph"
	dispatchSchedulerAccount       = "codegraph-bases"
	dispatchSchedulerGoogleAccount = "example-scheduler@example-project.iam.gserviceaccount.com"
)

func withDispatchScheduler(args *gcp.DispatchArgs) {
	setApp(args)
	args.Roles = append(args.Roles, gcp.DispatchRoleArgs{
		Name: dispatchSchedulerName, Roles: []string{"codegraph-bases"}, Replicas: pulumi.IntRef(1),
		ServiceAccount: &gcp.DispatchRoleServiceAccountArgs{Name: dispatchSchedulerAccount, GoogleServiceAccount: dispatchSchedulerGoogleAccount},
		Env:            schedulerBuilderEnv(),
	})
}

// schedulerBuilderEnv is the env of a scheduler entry that schedules builder Jobs: every setting
// Dispatch requires at startup for that, with a value startup accepts.
func schedulerBuilderEnv() map[string]string {
	return map[string]string{
		"DISPATCH_CODEGRAPH_NAMESPACE":               "example-builds",
		"DISPATCH_CODEGRAPH_BUILDER_IMAGE":           "example.invalid/builder:pinned",
		"DISPATCH_CODEGRAPH_BUILDER_SERVICE_ACCOUNT": "example-builder",
		"DISPATCH_CODEGRAPH_BUILDER_GOOGLE_ACCOUNT":  "example-builder@example-project.iam.gserviceaccount.com",
		"DISPATCH_CODEGRAPH_QUEUE":                   "example-queue",
		"DISPATCH_CODEGRAPH_SPOT_CLASS":              "example-spot",
		"DISPATCH_CODEGRAPH_ON_DEMAND_CLASS":         "example-full",
		"DISPATCH_CODEGRAPH_BUCKETS":                 "us-west1=example-west,us-central1=example-central",
		"DISPATCH_CODEGRAPH_TEST_BUCKETS":            "us-west1=example-test-west,us-central1=example-test-central",
		"DISPATCH_CODEGRAPH_DISK_PROFILES":           `[{"version":1,"mode":"list","computeClass":"example-spot","requiredBytes":80,"requestBytes":80,"limitBytes":80,"availableBytes":100}]`,
		"DISPATCH_CODEGRAPH_PROBE_WORKERS":           `[{"worker":"example-worker","cluster":"example-cluster","computeClass":"example-spot"}]`,
		"DISPATCH_CODEGRAPH_BROKER_URL":              "https://broker.example.invalid",
		"DISPATCH_CODEGRAPH_BROKER_PROFILE":          "EXAMPLE_BUILDER_GITHUB_READ",
		"DISPATCH_CODEGRAPH_MANAGER_PROJECT":         "example-manager-project",
		"DISPATCH_CODEGRAPH_MANAGER_LOCATION":        "us-central1",
		"DISPATCH_CODEGRAPH_MANAGER_CLUSTER":         "example-manager",
	}
}

// discoveryOnlySchedulerEnv is the env of a discovery-only scheduler entry whose mode setting holds
// value: the mode and the build manager it reads.
func discoveryOnlySchedulerEnv(value string) map[string]string {
	return map[string]string{
		"DISPATCH_CODEGRAPH_DISCOVERY_ONLY":   value,
		"DISPATCH_CODEGRAPH_MANAGER_PROJECT":  "example-manager-project",
		"DISPATCH_CODEGRAPH_MANAGER_LOCATION": "us-central1",
		"DISPATCH_CODEGRAPH_MANAGER_CLUSTER":  "example-manager",
	}
}

func TestDispatchRegistersTheAPIWhenTheSchedulerDeploymentFails(t *testing.T) {
	t.Parallel()
	m := newMocks()
	m.RegistrationError = func(r pulumi.MockResourceArgs) error {
		if r.TypeToken == deploymentType && r.Name == dispatchSchedulerName {
			return errors.New("scheduler rollout failed")
		}
		return nil
	}
	args := rolloutArgs()
	withDispatchScheduler(args)
	err := runDispatchOnMocks(t, m, roleDispatchName, args, newGCPProvider, newRandomProvider, newTailscaleProvider)
	require.ErrorContains(t, err, "scheduler rollout failed")

	job := m.One(t, dispatchMigrateJobType)
	scheduler := m.Named(t, deploymentType, dispatchSchedulerName)
	api := m.Named(t, deploymentType, roleDispatchName)
	childURN := func(typ, name string) string { return "urn:pulumi:s::p::" + dispatchType + "$" + typ + "::" + name }
	require.Contains(t, scheduler.RPC.GetDependencies(), childURN(job.Type, job.Name))
	require.Contains(t, api.RPC.GetDependencies(), childURN(job.Type, job.Name))
	require.Contains(t, api.RPC.GetDependencies(), childURN(deploymentType, roleDispatchWorker))
	require.NotContains(t, api.RPC.GetDependencies(), childURN(scheduler.Type, scheduler.Name))
}

func TestDispatchConstructIsolatesTheSchedulerPod(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	setConstructApp(inputs)
	inputs["migrateStep"] = property.New(true)
	inputs["roles"] = property.New(property.NewArray([]property.Value{
		prodRenderObject(map[string]property.Value{
			"name": property.New("example-dispatch"), "roles": prodRenderStrings("all"), "replicas": prodRenderInt(2),
		}),
		prodRenderObject(map[string]property.Value{
			"name": property.New(dispatchSchedulerName), "roles": prodRenderStrings("codegraph-bases"), "replicas": prodRenderInt(1),
			"serviceAccount": prodRenderObject(map[string]property.Value{
				"name": property.New(dispatchSchedulerAccount), "googleServiceAccount": property.New(dispatchSchedulerGoogleAccount),
			}),
			"env":       prodRenderObject(constructSchedulerEnv()),
			"poolSizes": prodRenderObject(map[string]property.Value{"codegraphBases": prodRenderInt(1)}),
		}),
	}))
	const serverBudget = 2_000
	inputs["connectionBudget"] = prodRenderObject(map[string]property.Value{
		"maxConnections": prodRenderInt(serverBudget + 4 + 3), "otherDatabases": prodRenderInt(0),
		"roles": prodRenderObject(map[string]property.Value{"server": prodRenderInt(serverBudget), dispatchSchedulerName: prodRenderInt(4)}),
	})
	m, _, err := constructDispatch(t, inputs, true)
	require.NoError(t, err)
	require.Empty(t, registrationsOf(m, dispatchAutoscalerType))
	require.EqualValues(t, 1, deploymentSpec(t, m, dispatchSchedulerName)["replicas"])
	require.Equal(t, map[string]any{"type": "Recreate"}, deploymentSpec(t, m, dispatchSchedulerName)["strategy"])

	const accountType = "kubernetes:core/v1:ServiceAccount"
	account := m.Named(t, accountType, "example-dispatch-role-"+dispatchSchedulerName)
	meta := account.Inputs.Mappable()["metadata"].(map[string]any)
	require.Equal(t, "codegraph-bases", meta["name"])
	require.Equal(t, "dispatch", meta["namespace"])
	require.Equal(t, "example-scheduler@example-project.iam.gserviceaccount.com", meta["annotations"].(map[string]any)["iam.gke.io/gcp-service-account"])
	apiAccount := m.Named(t, accountType, "example-dispatch").Inputs.Mappable()["metadata"].(map[string]any)
	require.NotContains(t, apiAccount, "annotations")
	scheduler := m.Named(t, deploymentType, dispatchSchedulerName)
	require.Contains(t, scheduler.RPC.GetDependencies(), dispatchConstructChildURN(accountType, account.Name))

	pod := deploymentPodTemplate(t, m, dispatchSchedulerName)
	spec := pod["spec"].(map[string]any)
	require.Equal(t, "codegraph-bases", spec["serviceAccountName"])
	require.Len(t, spec["initContainers"], 1)
	require.Empty(t, spec["volumes"])
	require.NotEmpty(t, proxyContainer(t, pod))
	api := deploymentPodTemplate(t, m, "example-dispatch")
	require.Equal(t, "example-dispatch", api["spec"].(map[string]any)["serviceAccountName"])
	job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
	require.Equal(t, "example-dispatch", job["spec"].(map[string]any)["serviceAccountName"])

	container := podContainer(t, pod, "envoy-dispatch")
	require.Empty(t, container["volumeMounts"])
	for probe, path := range map[string]string{
		"startupProbe": "/livez", "livenessProbe": "/livez", "readinessProbe": "/readyz",
	} {
		command := container[probe].(map[string]any)["exec"].(map[string]any)["command"]
		require.Equal(t, []any{"curl", "-fsS", "http://127.0.0.1:8766" + path}, command, probe)
	}
	env := containerEnv(t, container)
	require.Subset(t, env, map[string]any{
		"DISPATCH_ROLES": "codegraph-bases", "DISPATCH_MIGRATE_STEP": "on",
		"DISPATCH_CODEGRAPH_BROKER_PROFILE":  "EXAMPLE_SOURCE_READ",
		"DISPATCH_CODEGRAPH_BROKER_URL":      "https://broker.example.invalid",
		"DISPATCH_CODEGRAPH_TEST_BUCKETS":    "us-west1=example-test-west,us-central1=example-test-central",
		"DISPATCH_POOL_SIZE_CODEGRAPH_BASES": "1", "DISPATCH_CONNECTION_BUDGET": "4", "DISPATCH_CONNECTION_PROCESSES": "1",
		"DATABASE_URL": map[string]any{"name": "example-dispatch-dispatch", "key": "DATABASE_URL"},
	})
	require.Subset(t, env, dispatchAppEnv)
	require.NotContains(t, env, "NATS_URLS")
	for _, other := range []map[string]any{appEnv(t, m), containerEnv(t, podContainer(t, job, "envoy-dispatch"))} {
		require.NotContains(t, other, "DISPATCH_CODEGRAPH_BROKER_PROFILE")
		require.NotContains(t, other, "DISPATCH_CODEGRAPH_BROKER_URL")
		require.NotContains(t, other, "DISPATCH_CODEGRAPH_TEST_BUCKETS")
		require.NotContains(t, other, "DISPATCH_POOL_SIZE_CODEGRAPH_BASES")
	}
}

// constructSchedulerEnv is schedulerBuilderEnv, with the builder profile
// TestDispatchConstructIsolatesTheSchedulerPod looks for, as construct inputs.
func constructSchedulerEnv() map[string]property.Value {
	env := map[string]property.Value{}
	for name, value := range schedulerBuilderEnv() {
		env[name] = property.New(value)
	}
	env["DISPATCH_CODEGRAPH_BROKER_PROFILE"] = property.New("EXAMPLE_SOURCE_READ")
	return env
}

func TestDispatchGivesADiscoveryOnlySchedulerNoGitHubCredential(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"1", " 1 "} {
		t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
			args := schedulerAirlockArgs(false)
			args.Roles[2].Env = discoveryOnlySchedulerEnv(value)
			m := renderDispatchRoles(t, args)

			api := dispatchRoleEnv(t, m, roleDispatchName)
			require.Subset(t, api, dispatchAppEnv)
			require.Contains(t, api, "DISPATCH_APP_PEM_B64", "serving holds the primary App's key in this deployment")
			require.Contains(t, api, "DISPATCH_BROKER_PROXY_URL", "serving holds the airlock settings in this deployment")
			require.NotContains(t, api, "DISPATCH_CODEGRAPH_DISCOVERY_ONLY")

			scheduler := dispatchRoleEnv(t, m, dispatchSchedulerName)
			require.Equal(t, value, scheduler["DISPATCH_CODEGRAPH_DISCOVERY_ONLY"])
			require.Equal(t, map[string]any{"name": "dispatch-dispatch", "key": "DATABASE_URL"}, scheduler["DATABASE_URL"])
			require.NotContains(t, scheduler, "NATS_URLS")
			for name := range scheduler {
				for _, credential := range []string{"DISPATCH_APP_", "DISPATCH_AGENT_SECRETS_", "DISPATCH_BROKER_"} {
					require.False(t, strings.HasPrefix(name, credential), "a discovery-only scheduler reads no GitHub, but it holds %s", name)
				}
			}
			for name := range dispatchAppEnv {
				require.NotContains(t, scheduler, name)
			}
			pod := deploymentPodTemplate(t, m, dispatchSchedulerName)
			require.Empty(t, pod["spec"].(map[string]any)["volumes"])
			proxyStartup := proxyContainer(t, pod)["startupProbe"].(map[string]any)["httpGet"].(map[string]any)
			require.Equal(t, "/startup", proxyStartup["path"])
			readiness := podContainer(t, pod, "envoy-dispatch")["readinessProbe"].(map[string]any)["exec"].(map[string]any)
			require.Equal(t, []any{"curl", "-fsS", "http://127.0.0.1:8766/readyz"}, readiness["command"])
		})
	}
}

func TestDispatchGivesATestOnlySchedulerTheCredentialOfTheRealScheduler(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, credential string
		withProfiles     bool
	}{
		{"the primary App", "DISPATCH_APP_PEM_B64", false},
		{"the read profiles", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scheduler := func(testOnly bool) (map[string]any, map[string]any) {
				args := schedulerAirlockArgs(row.withProfiles)
				if testOnly {
					args.Roles[2].Env["DISPATCH_CODEGRAPH_TEST_ONLY"] = "1"
				}
				pod := deploymentPodTemplate(t, renderDispatchRoles(t, args), dispatchSchedulerName)
				return pod, containerEnv(t, podContainer(t, pod, "envoy-dispatch"))
			}
			full, fullEnv := scheduler(false)
			test, testEnv := scheduler(true)
			require.Contains(t, fullEnv, row.credential, "the real scheduler reads GitHub with %s", row.name)
			require.Equal(t, "1", testEnv["DISPATCH_CODEGRAPH_TEST_ONLY"])
			delete(testEnv, "DISPATCH_CODEGRAPH_TEST_ONLY")
			require.Equal(t, fullEnv, testEnv, "the test-only scheduler reads GitHub as the real one does")
			require.Equal(t, full["spec"].(map[string]any)["volumes"], test["spec"].(map[string]any)["volumes"])
			require.Equal(t, podContainer(t, full, "envoy-dispatch")["volumeMounts"], podContainer(t, test, "envoy-dispatch")["volumeMounts"])
		})
	}
}

func TestDispatchRefusesASchedulerThatWouldReadGitHubWithNoCredential(t *testing.T) {
	t.Parallel()
	withoutApp := func(args *gcp.DispatchArgs) *gcp.DispatchArgs {
		args.AppClientId, args.AppId, args.AppPrivateKeySecretName, args.AppPrivateKeySecretKey = "", "", "", ""
		return args
	}
	for _, row := range []struct {
		name    string
		args    func() *gcp.DispatchArgs
		refused bool
	}{
		{"no credential", func() *gcp.DispatchArgs { return withoutApp(schedulerAirlockArgs(false)) }, true},
		{"no credential in test-only mode", func() *gcp.DispatchArgs {
			args := withoutApp(schedulerAirlockArgs(false))
			args.Roles[2].Env["DISPATCH_CODEGRAPH_TEST_ONLY"] = "1"
			return args
		}, true},
		{"no credential beside broker-backed serving", func() *gcp.DispatchArgs { return brokerBackedServing(schedulerAirlockArgs(false)) }, true},
		{"the primary App", func() *gcp.DispatchArgs { return schedulerAirlockArgs(false) }, false},
		{"the read profiles", func() *gcp.DispatchArgs { return withoutApp(schedulerAirlockArgs(true)) }, false},
		{"no credential in discovery-only mode", func() *gcp.DispatchArgs {
			args := withoutApp(schedulerAirlockArgs(false))
			args.Roles[2].Env = discoveryOnlySchedulerEnv("1")
			return args
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := gcp.ResolveDispatch(row.args())
			if !row.refused {
				require.NoError(t, err)
				return
			}
			requireInputError(t, err, "roles")
			for _, naming := range []string{"reads GitHub only with a credential", "appClientId", schedulerReadProfilesEnv} {
				require.ErrorContains(t, err, naming)
			}
		})
	}
}

const (
	schedulerReadProfilesEnv = "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILES"
	schedulerReadServiceEnv  = "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE"
)

// schedulerAirlockArgs is a production-shaped deployment: serving holds the primary App's key, the
// broker's pod-identity and airlock inputs are set, and the scheduler entry maps the owner of each
// of its private sources to a read profile and names its own broker service. Without withProfiles
// the scheduler entry is the same but reads with the App.
func schedulerAirlockArgs(withProfiles bool) *gcp.DispatchArgs {
	args := dispatchRoleArgs()
	setApp(args)
	args.MigrateStep = true
	args.AgentSecretsUrl = dispatchBrokerURL
	args.AgentSecretsAudience = "example-broker-audience"
	args.BrokerUrl, args.BrokerProxyUrl, args.BrokerCaConfigMap = dispatchBrokerURL, dispatchBrokerProxyURL, dispatchBrokerConfigMap
	withDispatchScheduler(args)
	args.Roles[2].Env["DISPATCH_CODEGRAPH_PRIVATE_SOURCES"] = "github.com/example/private,github.com/partner/widgets"
	if withProfiles {
		args.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ"
		args.Roles[2].Env[schedulerReadServiceEnv] = "example-scheduler"
	}
	return args
}

func brokerBackedServing(args *gcp.DispatchArgs) *gcp.DispatchArgs {
	args.AppClientId, args.AppId, args.AppPrivateKeySecretName, args.AppPrivateKeySecretKey = "", "", "", ""
	args.GitHubReadBrokerProfile = "EXAMPLE_GITHUB_READ"
	args.GitHubReadRepository = "example/widgets"
	args.GitHubReadBrokerService = "example-results-reader"
	return args
}

func TestDispatchSchedulerReadsThroughTheAirlockWithItsOwnPodIdentity(t *testing.T) {
	t.Parallel()
	args := schedulerAirlockArgs(true)
	m := renderDispatchRoles(t, args)
	pod := deploymentPodTemplate(t, m, dispatchSchedulerName)
	spec := pod["spec"].(map[string]any)
	require.Equal(t, args.Roles[2].ServiceAccount.Name, spec["serviceAccountName"])
	container := podContainer(t, pod, "envoy-dispatch")
	env := containerEnv(t, container)

	mounts := map[string]string{}
	for _, item := range container["volumeMounts"].([]any) {
		mount := item.(map[string]any)
		mounts[mount["name"].(string)] = mount["mountPath"].(string)
	}
	volumes := spec["volumes"].([]any)
	require.Len(t, volumes, len(mounts), "each scheduler volume is mounted and each mount has its volume")
	var tokenFile, caFile string
	for _, item := range volumes {
		volume := item.(map[string]any)
		mountPath, mounted := mounts[volume["name"].(string)]
		require.True(t, mounted, "volume %s is not mounted in the scheduler container", volume["name"])
		switch {
		case volume["projected"] != nil:
			sources := volume["projected"].(map[string]any)["sources"].([]any)
			require.Len(t, sources, 1)
			token := sources[0].(map[string]any)["serviceAccountToken"].(map[string]any)
			require.Equal(t, args.AgentSecretsAudience, token["audience"])
			tokenFile = mountPath + "/" + token["path"].(string)
		case volume["configMap"] != nil:
			configMap := volume["configMap"].(map[string]any)
			require.Equal(t, args.BrokerCaConfigMap, configMap["name"])
			items := configMap["items"].([]any)
			require.Len(t, items, 1)
			caFile = mountPath + "/" + items[0].(map[string]any)["path"].(string)
		default:
			t.Fatalf("the scheduler pod has an unexpected volume %v", volume)
		}
	}
	require.NotEmpty(t, tokenFile, "the scheduler pod needs its projected ServiceAccount token")
	require.NotEmpty(t, caFile, "the scheduler pod needs the airlock's authority")
	require.Subset(t, env, map[string]any{
		schedulerReadProfilesEnv:                    args.Roles[2].Env[schedulerReadProfilesEnv],
		schedulerReadServiceEnv:                     args.Roles[2].Env[schedulerReadServiceEnv],
		"DISPATCH_CODEGRAPH_PRIVATE_SOURCES":        args.Roles[2].Env["DISPATCH_CODEGRAPH_PRIVATE_SOURCES"],
		"DISPATCH_AGENT_SECRETS_URL":                args.AgentSecretsUrl,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile,
		"DISPATCH_BROKER_URL":                       args.BrokerUrl,
		"DISPATCH_BROKER_PROXY_URL":                 args.BrokerProxyUrl,
		"DISPATCH_BROKER_CA_FILE":                   caFile,
	})

	serving := dispatchRoleEnv(t, m, roleDispatchName)
	var appSettings []string
	for name := range serving {
		if strings.HasPrefix(name, "DISPATCH_APP_") {
			appSettings = append(appSettings, name)
			require.NotContains(t, env, name, "the scheduler with read profiles must hold none of the primary App's settings")
		}
	}
	require.NotEmpty(t, appSettings, "serving holds the primary App's settings in this deployment")
	require.NotContains(t, serving, schedulerReadProfilesEnv)

	without := renderDispatchRoles(t, schedulerAirlockArgs(false))
	for _, name := range []string{roleDispatchName, roleDispatchWorker} {
		require.Equal(t, deploymentPodTemplate(t, without, name), deploymentPodTemplate(t, m, name), "the read profiles changed the %s pods", name)
	}
	require.Equal(t, renderedPodTemplate(without.One(t, dispatchMigrateJobType)), renderedPodTemplate(m.One(t, dispatchMigrateJobType)))
	legacy := dispatchRoleEnv(t, without, dispatchSchedulerName)
	require.True(t, slices.ContainsFunc(appSettings, func(name string) bool { _, held := legacy[name]; return held }),
		"a scheduler with no read profiles reads with the App")
}

func TestDispatchAcceptsEachFormOfTheSchedulerReadProfiles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*gcp.DispatchArgs)
	}{
		{"one profile for each owner", func(*gcp.DispatchArgs) {}},
		{"spaces around each entry", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = " example = EXAMPLE_SCHEDULER_GITHUB_READ , partner=EXAMPLE_PARTNER_GITHUB_READ "
			a.Roles[2].Env["DISPATCH_CODEGRAPH_PRIVATE_SOURCES"] = " github.com/example/private , github.com/partner/widgets "
		}},
		{"an owner with no private source", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env["DISPATCH_CODEGRAPH_PRIVATE_SOURCES"] = "github.com/example/private"
		}},
		{"no private sources", func(a *gcp.DispatchArgs) { delete(a.Roles[2].Env, "DISPATCH_CODEGRAPH_PRIVATE_SOURCES") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := schedulerAirlockArgs(true)
			row.edit(args)
			m := renderDispatchRoles(t, args)
			env := dispatchRoleEnv(t, m, dispatchSchedulerName)
			require.Equal(t, args.Roles[2].Env[schedulerReadProfilesEnv], env[schedulerReadProfilesEnv])
			require.Equal(t, args.BrokerProxyUrl, env["DISPATCH_BROKER_PROXY_URL"])
			require.NotContains(t, env, "DISPATCH_APP_PEM_B64")
		})
	}
}

func TestDispatchRefusesAnIncompleteSchedulerAirlockRead(t *testing.T) {
	t.Parallel()
	const sources = "DISPATCH_CODEGRAPH_PRIVATE_SOURCES"
	for _, row := range []struct {
		name, input, naming string
		edit                func(*gcp.DispatchArgs)
	}{
		{"no airlock proxy", "brokerProxyUrl", schedulerReadProfilesEnv, func(a *gcp.DispatchArgs) {
			a.BrokerUrl, a.BrokerProxyUrl, a.BrokerCaConfigMap = "", "", ""
		}},
		{"no pod identity", "agentSecretsUrl", schedulerReadProfilesEnv, func(a *gcp.DispatchArgs) {
			a.AgentSecretsUrl, a.AgentSecretsAudience = "", ""
		}},
		{"an untrusted pod identity broker", "agentSecretsUrl", "https URL", func(a *gcp.DispatchArgs) {
			a.AgentSecretsUrl = "http://secrets.example.test"
		}},
		{"only the service", "roles", schedulerReadProfilesEnv + " is required", func(a *gcp.DispatchArgs) {
			delete(a.Roles[2].Env, schedulerReadProfilesEnv)
		}},
		{"only the profiles", "roles", schedulerReadServiceEnv + " is required", func(a *gcp.DispatchArgs) {
			delete(a.Roles[2].Env, schedulerReadServiceEnv)
		}},
		{"an entry with no owner", "roles", schedulerReadProfilesEnv + ": entry 1 must be owner=PROFILE", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "=EXAMPLE_SCHEDULER_GITHUB_READ"
		}},
		{"an entry with no profile", "roles", schedulerReadProfilesEnv + ": entry 1 must be owner=PROFILE", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an entry with no equals sign", "roles", schedulerReadProfilesEnv + ": entry 1 must be owner=PROFILE", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "EXAMPLE_SCHEDULER_GITHUB_READ"
		}},
		{"an empty entry", "roles", schedulerReadProfilesEnv + ": entry 2 must be owner=PROFILE", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an owner in upper case", "roles", schedulerReadProfilesEnv + ": the owner of entry 1 must be a GitHub login in lower case", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "Example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an owner that is no GitHub login", "roles", schedulerReadProfilesEnv + ": the owner of entry 1 must be a GitHub login", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "-example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an owner named twice", "roles", schedulerReadProfilesEnv + ": entry 3 names the owner of entry 1 again", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ,example=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"two owners with one profile", "roles", schedulerReadProfilesEnv + ": entries 1 and 2 name the same profile: each owner needs a profile of its own account", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_SCHEDULER_GITHUB_READ"
		}},
		{"no broker name", "roles", schedulerReadProfilesEnv + ": the profile of entry 2 must name", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=not a profile"
		}},
		{"a GitHub access word", "roles", schedulerReadProfilesEnv + ": the profile of entry 2 must name", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=github.example.read"
		}},
		{"the results token's reserved name", "roles", schedulerReadProfilesEnv + ": the profile of entry 2 must name", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=DISPATCH_RESULTS_TOKEN"
		}},
		{"the builder's profile", "roles", schedulerReadProfilesEnv + ": the profile of entry 2 must name", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=" + a.Roles[2].Env["DISPATCH_CODEGRAPH_BROKER_PROFILE"]
		}},
		{"a private source whose owner no entry covers", "roles", sources + " lists github.com/stranger/widgets, whose owner no entry of " + schedulerReadProfilesEnv, func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[sources] = "github.com/example/private,github.com/stranger/widgets"
		}},
		{"a private source that names no owner", "roles", sources + " must name normalized GitHub repositories (github.com/owner/name) with " + schedulerReadProfilesEnv + ": entry 1 is not one", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[sources] = "example/private"
		}},
		{"a private source whose owner is in upper case", "roles", sources + " must name normalized GitHub repositories (github.com/owner/name) with " + schedulerReadProfilesEnv + ": entry 1 is not one", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[sources] = "github.com/Example/private,github.com/partner/widgets"
		}},
		{"an invalid service", "roles", schedulerReadServiceEnv + " must name", func(a *gcp.DispatchArgs) { a.Roles[2].Env[schedulerReadServiceEnv] = "Not_A_Service" }},
		{"the person service", "roles", schedulerReadServiceEnv + " must name", func(a *gcp.DispatchArgs) { a.Roles[2].Env[schedulerReadServiceEnv] = "person" }},
		{"the shared service", "roles", schedulerReadServiceEnv + " must name", func(a *gcp.DispatchArgs) { a.Roles[2].Env[schedulerReadServiceEnv] = "shared" }},
		{"discovery-only mode", "roles", "cannot be set in discovery-only mode", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env = map[string]string{
				"DISPATCH_CODEGRAPH_DISCOVERY_ONLY": "1",
				schedulerReadProfilesEnv:            a.Roles[2].Env[schedulerReadProfilesEnv],
				schedulerReadServiceEnv:             a.Roles[2].Env[schedulerReadServiceEnv],
			}
		}},
		{"the service in discovery-only mode", "roles", "cannot be set in discovery-only mode", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env = map[string]string{"DISPATCH_CODEGRAPH_DISCOVERY_ONLY": "1", schedulerReadServiceEnv: a.Roles[2].Env[schedulerReadServiceEnv]}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := schedulerAirlockArgs(true)
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, row.input)
			require.ErrorContains(t, err, row.naming)
		})
	}
}

func TestDispatchSchedulerReadRefusalNamesTheEntryAndEchoesNoValue(t *testing.T) {
	t.Parallel()
	const sources = "DISPATCH_CODEGRAPH_PRIVATE_SOURCES"
	const pasted, login = "pasted:marker/7f3e", "pasted-marker-7f3e"
	for _, row := range []struct {
		name, setting, value, marker, entry string
	}{
		{"an owner that is no GitHub login", schedulerReadProfilesEnv, "example=EXAMPLE_SCHEDULER_GITHUB_READ," + pasted + "=EXAMPLE_PARTNER_GITHUB_READ", pasted, "entry 2"},
		{"an owner in upper case", schedulerReadProfilesEnv, "example=EXAMPLE_SCHEDULER_GITHUB_READ," + strings.ToUpper(login) + "=EXAMPLE_PARTNER_GITHUB_READ", strings.ToUpper(login), "entry 2"},
		{"an owner named twice", schedulerReadProfilesEnv, login + "=EXAMPLE_SCHEDULER_GITHUB_READ,example=EXAMPLE_PARTNER_GITHUB_READ," + login + "=EXAMPLE_OTHER_GITHUB_READ", login, "entry 3"},
		{"an owner with no broker name", schedulerReadProfilesEnv, "example=EXAMPLE_SCHEDULER_GITHUB_READ," + login + "=not a profile", login, "entry 2"},
		{"an owner with the builder's profile", schedulerReadProfilesEnv, "example=EXAMPLE_SCHEDULER_GITHUB_READ," + login + "=EXAMPLE_BUILDER_GITHUB_READ", login, "entry 2"},
		{"a private source that is not one", sources, "github.com/example/private," + pasted, pasted, "entry 2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := schedulerAirlockArgs(true)
			args.Roles[2].Env[sources] = "github.com/example/private"
			args.Roles[2].Env[row.setting] = row.value
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "roles")
			require.ErrorContains(t, err, row.setting)
			require.ErrorContains(t, err, row.entry)
			require.NotContains(t, err.Error(), row.marker)
		})
	}
}

func TestDispatchSchedulerReadProfilesBesideBrokerBackedServing(t *testing.T) {
	t.Parallel()
	serving := func() *gcp.DispatchArgs { return brokerBackedServing(schedulerAirlockArgs(true)) }
	_, err := gcp.ResolveDispatch(serving())
	require.NoError(t, err)
	for _, row := range []struct {
		name, naming string
		edit         func(*gcp.DispatchArgs)
	}{
		{"the serving profile", schedulerReadProfilesEnv + ": the profile of entry 2 must name", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env[schedulerReadProfilesEnv] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=" + a.GitHubReadBrokerProfile
		}},
		{"the serving service", schedulerReadServiceEnv + " must name", func(a *gcp.DispatchArgs) { a.Roles[2].Env[schedulerReadServiceEnv] = a.GitHubReadBrokerService }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := serving()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "roles")
			require.ErrorContains(t, err, row.naming)
		})
	}
}

func TestDispatchRendersTheCodegraphOwnerProjectOnlyOnAPIWorkloads(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_CODEGRAPH_OWNER_PROJECT"
	const gate = "DISPATCH_CODEGRAPH_REGISTRATION_AUDIENCE"
	for _, mode := range []string{"legacy", "all", "split"} {
		t.Run(mode, func(t *testing.T) {
			args := dispatchRoleArgs()
			args.CodegraphOwnerProject = "EXAMPLE"
			args.CodegraphAPIEnv = map[string]string{gate: "https://dispatch.example.invalid/registration"}
			args.MigrateStep = true
			switch mode {
			case "legacy":
				args.Roles = nil
			case "all":
				args.Roles = args.Roles[:1]
				args.Roles[0].Roles = []string{"all"}
			case "split":
				withDispatchScheduler(args)
			}
			m := renderDispatchRoles(t, args)
			require.Equal(t, "EXAMPLE", dispatchRoleEnv(t, m, roleDispatchName)[name])
			require.Equal(t, args.CodegraphAPIEnv[gate], dispatchRoleEnv(t, m, roleDispatchName)[gate])
			job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
			require.NotContains(t, containerEnv(t, podContainer(t, job, "envoy-dispatch")), name)
			require.NotContains(t, containerEnv(t, podContainer(t, job, "envoy-dispatch")), gate)
			if mode == "split" {
				require.NotContains(t, dispatchRoleEnv(t, m, roleDispatchWorker), name)
				require.NotContains(t, dispatchRoleEnv(t, m, dispatchSchedulerName), name)
				require.NotContains(t, dispatchRoleEnv(t, m, roleDispatchWorker), gate)
				require.NotContains(t, dispatchRoleEnv(t, m, dispatchSchedulerName), gate)
			}
		})
	}
}

func TestDispatchRejectsSchedulerSettingsInCodegraphAPIEnv(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	args.CodegraphAPIEnv = map[string]string{"DISPATCH_CODEGRAPH_NAMESPACE": "builds"}
	_, err := gcp.ResolveDispatch(args)
	requireInputError(t, err, "codegraphApiEnv")
	require.ErrorContains(t, err, "DISPATCH_CODEGRAPH_NAMESPACE is not a CodeGraph API setting")
}

func TestDispatchRefusesAnInvalidCodegraphOwnerProject(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, value, want string }{
		{"malformed key", "example", "must be a Dispatch project key"},
		{"seed", seed, "codegraphOwnerProject holds an nkey seed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleArgs()
			args.CodegraphOwnerProject = row.value
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "codegraphOwnerProject")
			require.ErrorContains(t, err, row.want)
			require.NotContains(t, err.Error(), seed)
		})
	}
}

func TestDispatchRefusesInvalidSchedulerEntry(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name, want string
		change     func(*gcp.DispatchArgs)
	}{
		{"two replicas", "codegraph-bases requires exactly one replica", func(a *gcp.DispatchArgs) {
			a.Roles[2].Replicas = pulumi.IntRef(2)
		}},
		{"autoscaler", "codegraph-bases requires exactly one replica", func(a *gcp.DispatchArgs) {
			a.Roles[2].Replicas, a.Roles[2].Autoscaler = nil, &gcp.DispatchAutoscalerArgs{MinReplicas: 1, MaxReplicas: 2, TargetCpuUtilization: 70}
		}},
		{"no account", "codegraph-bases requires serviceAccount", func(a *gcp.DispatchArgs) { a.Roles[2].ServiceAccount = nil }},
		{"account override on api", "the api entry uses the application ServiceAccount", func(a *gcp.DispatchArgs) {
			a.Roles[0].ServiceAccount = a.Roles[2].ServiceAccount
		}},
		{"duplicate scheduler", "an earlier entry already runs codegraph-bases", func(a *gcp.DispatchArgs) {
			second := a.Roles[2]
			second.Name = "dispatch-codegraph-extra"
			a.Roles = append(a.Roles, second)
		}},
		{"app account name", "serviceAccount.name is reserved", func(a *gcp.DispatchArgs) { a.Roles[2].ServiceAccount.Name = roleDispatchName }},
		{"bad Google account", "serviceAccount.googleServiceAccount must be", func(a *gcp.DispatchArgs) {
			a.Roles[2].ServiceAccount.GoogleServiceAccount = "operator@example.com"
		}},
		{"scheduler settings on api", "env is only allowed for codegraph-bases", func(a *gcp.DispatchArgs) {
			a.Roles[0].Env = map[string]string{"DISPATCH_CODEGRAPH_NAMESPACE": "builds"}
		}},
		{"scheduler settings cannot override roles", "env key \"DISPATCH_ROLES\" must start with DISPATCH_CODEGRAPH_", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env = map[string]string{"DISPATCH_ROLES": "all"}
		}},
		{"scheduler cannot set the API owner project", "DISPATCH_CODEGRAPH_OWNER_PROJECT is set by codegraphOwnerProject on the api workload", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env = map[string]string{"DISPATCH_CODEGRAPH_OWNER_PROJECT": "EXAMPLE"}
		}},
		{"seed in account name", "roles[2].serviceAccount.name holds an nkey seed", func(a *gcp.DispatchArgs) { a.Roles[2].ServiceAccount.Name = seed }},
		{"seed in Google account", "roles[2].serviceAccount.googleServiceAccount holds an nkey seed", func(a *gcp.DispatchArgs) { a.Roles[2].ServiceAccount.GoogleServiceAccount = seed }},
		{"seed in scheduler env", "roles[2].env.DISPATCH_CODEGRAPH_NAMESPACE holds an nkey seed", func(a *gcp.DispatchArgs) {
			a.Roles[2].Env = map[string]string{"DISPATCH_CODEGRAPH_NAMESPACE": seed}
		}},
		{"pool below minimum", "size 0 is below its floor of 1", func(a *gcp.DispatchArgs) {
			a.Roles[2].PoolSizes = &gcp.DispatchPoolSizesArgs{CodegraphBases: pulumi.IntRef(0)}
		}},
		{"lease pool below minimum", "size 0 is below its floor of 1", func(a *gcp.DispatchArgs) {
			a.Roles[2].PoolSizes = &gcp.DispatchPoolSizesArgs{Leases: pulumi.IntRef(0)}
		}},
		{"scheduler pool on api", "pool codegraph bases (DISPATCH_POOL_SIZE_CODEGRAPH_BASES) is not open", func(a *gcp.DispatchArgs) {
			a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{CodegraphBases: pulumi.IntRef(2)}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleArgs()
			withDispatchScheduler(args)
			row.change(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "roles")
			require.ErrorContains(t, err, row.want)
			require.NotContains(t, err.Error(), seed)
		})
	}
}

// Six: the query, lease and health pools, the retiring health allowance, and the LISTEN on the
// role's due notification.
func TestDispatchCountsOneSchedulerPodWithSixConnections(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	withDispatchScheduler(args)
	terms, _, err := gcp.DispatchRoleConnections(args)
	require.NoError(t, err)
	require.Contains(t, terms, gcp.DispatchRoleConnectionTerm{
		Name: dispatchSchedulerName, PodsAtOneTime: 1, ConnectionsPerPod: 6,
	})
}

func renderDispatchRoles(t *testing.T, args *gcp.DispatchArgs) *pulumitest.Mocks {
	t.Helper()
	m, err := runDispatchNamed(t, args.Hostname, args, true)
	require.NoError(t, err)
	return m
}

func dispatchRoleEnv(t *testing.T, m *pulumitest.Mocks, name string) map[string]any {
	t.Helper()
	return containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, name), "envoy-dispatch"))
}

func TestDispatchRendersADeploymentForEachRoleEntry(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	args.AppCpu, args.AppMemory = pulumi.StringRef("1500m"), pulumi.StringRef("5Gi")
	m := renderDispatchRoles(t, args)
	require.ElementsMatch(t, []string{roleDispatchName, roleDispatchWorker, "dispatch-listener", "dispatch-tailnet"},
		registrationNames(registrationsOf(m, deploymentType)))
	for _, row := range []struct {
		name, roles, cpu, memory, strategy string
	}{
		{roleDispatchName, "api,rooms", "1500m", "5Gi", "RollingUpdate"},
		{roleDispatchWorker, "worker", "2", "8Gi", "Recreate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			deployment := m.Named(t, deploymentType, row.name).Inputs.Mappable()
			spec := deployment["spec"].(map[string]any)
			require.Equal(t, row.name, deployment["metadata"].(map[string]any)["name"])
			require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": row.name}}, spec["selector"])
			require.Equal(t, row.strategy, spec["strategy"].(map[string]any)["type"])
			pod := deploymentPodTemplate(t, m, row.name)
			meta := pod["metadata"].(map[string]any)
			require.Equal(t, map[string]any{"app": row.name}, meta["labels"])
			require.Equal(t, roleDispatchName, pod["spec"].(map[string]any)["serviceAccountName"])
			container := podContainer(t, pod, "envoy-dispatch")
			require.Equal(t, row.roles, containerEnv(t, container)["DISPATCH_ROLES"])
			require.Equal(t, appResources(row.cpu, row.memory), container["resources"])
			require.Equal(t, appResources("1", "2Gi"), proxyContainer(t, pod)["resources"])
			annotations := meta["annotations"].(map[string]any)
			const safeToEvict = "cluster-autoscaler.kubernetes.io/safe-to-evict"
			if row.name == roleDispatchName {
				require.Equal(t, float64(2), spec["replicas"])
				require.NotContains(t, annotations, safeToEvict)
			} else {
				require.NotContains(t, spec, "replicas")
				require.Equal(t, "false", annotations[safeToEvict])
			}
		})
	}

	service := m.Named(t, "kubernetes:core/v1:Service", roleDispatchName).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, map[string]any{"app": roleDispatchName}, service["selector"])
	require.Equal(t, []any{map[string]any{"port": float64(8766), "targetPort": float64(8766)}}, service["ports"])

	require.Equal(t, []string{roleDispatchWorker}, registrationNames(registrationsOf(m, dispatchAutoscalerType)))
	hpa := m.Named(t, dispatchAutoscalerType, roleDispatchWorker).Inputs.Mappable()
	require.Equal(t, roleDispatchWorker, hpa["metadata"].(map[string]any)["name"])
	require.Equal(t, map[string]any{
		"minReplicas": float64(1), "maxReplicas": float64(4),
		"scaleTargetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": roleDispatchWorker},
		"metrics": []any{map[string]any{
			"type":     "Resource",
			"resource": map[string]any{"name": "cpu", "target": map[string]any{"type": "Utilization", "averageUtilization": float64(70)}},
		}},
	}, hpa["spec"])

	const budgetType = "kubernetes:policy/v1:PodDisruptionBudget"
	require.Equal(t, []string{roleDispatchName}, registrationNames(registrationsOf(m, budgetType)))
	budget := m.Named(t, budgetType, roleDispatchName).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, float64(1), budget["minAvailable"])
	require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": roleDispatchName}}, budget["selector"])
}

func TestDispatchRollsTheAPIEntryAfterEachOtherEntry(t *testing.T) {
	t.Parallel()
	const skipAwait = "pulumi.com/skipAwait"
	deploymentURN := func(name string) string {
		return "urn:pulumi:s::p::" + dispatchType + "$" + deploymentType + "::" + name
	}
	for _, row := range []struct {
		name string
		held bool
	}{{"normal rollout", false}, {"under the writer hold", true}} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleArgs()
			args.ReplaceUnderHold = row.held
			m := renderDispatchRoles(t, args)
			require.Contains(t, m.Named(t, deploymentType, roleDispatchName).RPC.GetDependencies(), deploymentURN(roleDispatchWorker),
				"order: the Deployment of %s depends on the Deployment of %s", roleDispatchName, roleDispatchWorker)
			require.NotContains(t, m.Named(t, deploymentType, roleDispatchWorker).RPC.GetDependencies(), deploymentURN(roleDispatchName),
				"no order on the worker: the Deployment of %s depends on no Deployment of another entry", roleDispatchWorker)
			for _, name := range []string{roleDispatchName, roleDispatchWorker} {
				deployment := m.Named(t, deploymentType, name).Inputs.Mappable()
				annotations, _ := deployment["metadata"].(map[string]any)["annotations"].(map[string]any)
				if !row.held {
					require.NotContains(t, annotations, skipAwait, "wait: the Deployment of %s skips no rollout wait outside the hold", name)
					continue
				}
				require.Equal(t, "true", annotations[skipAwait], "hold annotation: the Deployment of %s carries %s under the hold", name, skipAwait)
				require.Equal(t, "Recreate", deployment["spec"].(map[string]any)["strategy"].(map[string]any)["type"],
					"hold strategy: the Deployment of %s is recreated under the hold", name)
			}
		})
	}
}

func TestDispatchAdmitsEveryEntrysPodsToTheListenerProxyAndMergeWindow(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	args.MergeWindowImage = dispatchMergeWindowImage
	m := renderDispatchRoles(t, args)
	require.Equal(t, []string{roleDispatchName, roleDispatchWorker}, policyIngressPods(t, m, "dispatch-listener", core.DefaultListenerPort))
	require.Equal(t, []string{roleDispatchName, roleDispatchWorker, "dispatch-listener"}, policyIngressPods(t, m, "dispatch-tailnet", 1055))
	require.Equal(t, []string{roleDispatchName, roleDispatchWorker}, policyIngressPods(t, m, "dispatch-merge-window", 8780))
}

func TestDispatchFencesTheIngressOfAnEntryThatServesNoAPI(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	args.AllowedNamespaces = []string{"envoy", "legion"}
	m := renderDispatchRoles(t, args)
	worker := m.Named(t, networkPolicyType, roleDispatchWorker).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": roleDispatchWorker}}, worker["podSelector"])
	require.Equal(t, []any{"Ingress"}, worker["policyTypes"])
	require.Empty(t, worker["ingress"])
	api := m.Named(t, networkPolicyType, roleDispatchName).Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": roleDispatchName}}, api["podSelector"])
	require.Equal(t, []any{namespaceRule(8766, "envoy", "legion"), podRule(8766, map[string]any{"app": "dispatch-tailnet"})},
		policyIngressRules(t, m, roleDispatchName, 2))
}

func TestDispatchRefusesARolesInputThatBreaksARule(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	workerLeases := store.LeaseCallersFor(roles.Of(roles.Worker))
	for _, row := range []struct {
		name, want string
		change     func(*gcp.DispatchArgs)
	}{
		{"empty entries", "roles must contain at least one entry", func(a *gcp.DispatchArgs) { a.Roles = []gcp.DispatchRoleArgs{} }},
		{"empty name", `roles[1] "": name must be a DNS label`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = "" }},
		{"malformed name", `roles[1] "Bad.name": name must be a DNS label`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = "Bad.name" }},
		{"long name", `roles[1] "` + strings.Repeat("a", 64) + `": name must be a DNS label`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = strings.Repeat("a", 64) }},
		{"repeated name", `roles[1] "dispatch": name repeats`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = a.Hostname }},
		{"listener name", `roles[1] "dispatch-listener": name is reserved`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = "dispatch-listener" }},
		{"front door name", `roles[1] "dispatch-tailnet": name is reserved`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = "dispatch-tailnet" }},
		{"merge window name", `roles[1] "dispatch-merge-window": name is reserved`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = "dispatch-merge-window" }},
		{"migrate Job name", `roles[1] "migrate-dispatch": name is reserved`, func(a *gcp.DispatchArgs) { a.Roles[1].Name = "migrate-dispatch" }},
		{"api name differs from hostname", `roles[0] "dispatch-api": the api entry must be named "dispatch"`, func(a *gcp.DispatchArgs) { a.Roles[0].Name = "dispatch-api" }},
		{"empty role list", `roles[1] "dispatch-worker": roles must contain at least one role word`, func(a *gcp.DispatchArgs) { a.Roles[1].Roles = nil }},
		{"empty word", `roles[1] "dispatch-worker": roles[0]: empty role word`, func(a *gcp.DispatchArgs) { a.Roles[1].Roles = []string{""} }},
		{"repeated word", `roles[1] "dispatch-worker": roles[1]: repeated role "worker"`, func(a *gcp.DispatchArgs) { a.Roles[1].Roles = []string{"worker", "worker"} }},
		{"unknown word", `roles[1] "dispatch-worker": roles[0]: unknown role "background"`, func(a *gcp.DispatchArgs) { a.Roles[1].Roles = []string{"background"} }},
		{"comma in word", `roles[0] "dispatch": roles[0]: unknown role "api,rooms"`, func(a *gcp.DispatchArgs) { a.Roles[0].Roles = []string{"api,rooms"} }},
		{"all with another word", `roles[0] "dispatch": roles[0]: role "all" must appear alone`, func(a *gcp.DispatchArgs) { a.Roles[0].Roles = []string{"all", "worker"} }},
		{"all repeated", `roles[0] "dispatch": roles[0]: role "all" must appear alone`, func(a *gcp.DispatchArgs) { a.Roles[0].Roles = []string{"all", "all"} }},
		{"no worker", "roles must include an entry that runs worker", func(a *gcp.DispatchArgs) { a.Roles = a.Roles[:1] }},
		{"no api", "roles must include an entry that runs api", func(a *gcp.DispatchArgs) { a.Roles = a.Roles[1:] }},
		{"two api entries", `roles[1] "dispatch-worker": an earlier entry already runs api`, func(a *gcp.DispatchArgs) { a.Roles[1].Roles = []string{"api", "rooms", "worker"} }},
		{"api without rooms", `roles[0] "dispatch": api requires rooms`, func(a *gcp.DispatchArgs) { a.Roles[0].Roles = []string{"api"} }},
		{"rooms without api", `roles[0] "dispatch": rooms requires api`, func(a *gcp.DispatchArgs) { a.Roles[0].Roles = []string{"rooms"} }},
		{"both replica modes", `roles[1] "dispatch-worker": set exactly one of replicas or autoscaler`, func(a *gcp.DispatchArgs) { a.Roles[1].Replicas = pulumi.IntRef(2) }},
		{"no replica mode", `roles[1] "dispatch-worker": set exactly one of replicas or autoscaler`, func(a *gcp.DispatchArgs) { a.Roles[1].Autoscaler = nil }},
		{"zero replicas", `roles[0] "dispatch": replicas 0 must be at least 1`, func(a *gcp.DispatchArgs) { a.Roles[0].Replicas = pulumi.IntRef(0) }},
		{"replicas above the maximum", `roles[0] "dispatch": replicas 2147483648 exceeds the maximum of 2147483647`, func(a *gcp.DispatchArgs) {
			a.Roles[0].Replicas = pulumi.IntRef(math.MaxInt32 + 1)
		}},
		{"zero minimum", `roles[1] "dispatch-worker": autoscaler.minReplicas 0 must be at least 1`, func(a *gcp.DispatchArgs) { a.Roles[1].Autoscaler.MinReplicas = 0 }},
		{"maximum above the maximum", `roles[1] "dispatch-worker": autoscaler.maxReplicas 2147483648 exceeds the maximum of 2147483647`, func(a *gcp.DispatchArgs) {
			a.Roles[1].Autoscaler.MaxReplicas = math.MaxInt32 + 1
		}},
		{"maximum below minimum", `roles[1] "dispatch-worker": autoscaler.maxReplicas 3 must be at least minReplicas (4)`, func(a *gcp.DispatchArgs) {
			a.Roles[1].Autoscaler.MinReplicas, a.Roles[1].Autoscaler.MaxReplicas = 4, 3
		}},
		{"zero target", `roles[1] "dispatch-worker": autoscaler.targetCpuUtilization 0 must be from 1 to 100`, func(a *gcp.DispatchArgs) { a.Roles[1].Autoscaler.TargetCpuUtilization = 0 }},
		{"target above 100", `roles[1] "dispatch-worker": autoscaler.targetCpuUtilization 101 must be from 1 to 100`, func(a *gcp.DispatchArgs) { a.Roles[1].Autoscaler.TargetCpuUtilization = 101 }},
		{"zero surge on a rolled entry", `roles[0] "dispatch": maxSurge 0 must be at least 1`, func(a *gcp.DispatchArgs) { a.Roles[0].MaxSurge = pulumi.IntRef(0) }},
		{"zero surge on a recreated entry", `roles[1] "dispatch-worker": maxSurge 0 must be at least 1`, func(a *gcp.DispatchArgs) { a.Roles[1].MaxSurge = pulumi.IntRef(0) }},
		{"surge above the maximum", `roles[0] "dispatch": maxSurge 2147483648 exceeds the maximum of 2147483647`, func(a *gcp.DispatchArgs) {
			a.Roles[0].MaxSurge = pulumi.IntRef(math.MaxInt32 + 1)
		}},
		{"zero budget", `roles[0] "dispatch": pdbMinAvailable 0 must be from 1 to replicas (2)`, func(a *gcp.DispatchArgs) { a.Roles[0].PdbMinAvailable = pulumi.IntRef(0) }},
		{"budget above fixed replicas", `roles[0] "dispatch": pdbMinAvailable 3 must be from 1 to replicas (2)`, func(a *gcp.DispatchArgs) { a.Roles[0].PdbMinAvailable = pulumi.IntRef(3) }},
		{"budget above autoscaler minimum", `roles[1] "dispatch-worker": pdbMinAvailable 2 must be from 1 to autoscaler.minReplicas (1)`, func(a *gcp.DispatchArgs) { a.Roles[1].PdbMinAvailable = pulumi.IntRef(2) }},
		{"top-level replicas", "roles cannot be set with top-level replicas", func(a *gcp.DispatchArgs) { a.Replicas = pulumi.IntRef(1) }},
		{"top-level budget", "roles cannot be set with top-level appPdbMinAvailable", func(a *gcp.DispatchArgs) { a.AppPdbMinAvailable = pulumi.IntRef(1) }},
		{"seed in name", "roles[1].name holds an nkey seed", func(a *gcp.DispatchArgs) { a.Roles[1].Name = seed }},
		{"seed in word", "roles[0].roles[1] holds an nkey seed", func(a *gcp.DispatchArgs) { a.Roles[0].Roles[1] = seed }},
		{"seed in cpu", "roles[1].cpu holds an nkey seed", func(a *gcp.DispatchArgs) { a.Roles[1].Cpu = &seed }},
		{"seed in memory", "roles[1].memory holds an nkey seed", func(a *gcp.DispatchArgs) { a.Roles[1].Memory = &seed }},
		{"invalid cpu", `roles[1] "dispatch-worker": cpu "invalid"`, func(a *gcp.DispatchArgs) { a.Roles[1].Cpu = pulumi.StringRef("invalid") }},
		{"invalid memory", `roles[1] "dispatch-worker": memory "invalid"`, func(a *gcp.DispatchArgs) { a.Roles[1].Memory = pulumi.StringRef("invalid") }},
		{"cpu over the pod maximum", `roles[1] "dispatch-worker": cpu "100" and proxyCpu "1" must make at most`, func(a *gcp.DispatchArgs) { a.Roles[1].Cpu = pulumi.StringRef("100") }},
		{"memory over the pod maximum", `roles[1] "dispatch-worker": memory "200Gi" and proxyMemory "2Gi" must make at most`, func(a *gcp.DispatchArgs) { a.Roles[1].Memory = pulumi.StringRef("200Gi") }},
		{"invalid pod ratio", "must hold between 1 and 6.5 GiB", func(a *gcp.DispatchArgs) {
			a.Roles[1].Cpu, a.Roles[1].Memory = pulumi.StringRef("8"), pulumi.StringRef("512Mi")
		}},
		{"below pool floor", `roles[1] "dispatch-worker": pool outbox (DISPATCH_POOL_SIZE_OUTBOX) size 1 is below its floor of 2`, func(a *gcp.DispatchArgs) {
			a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Outbox: pulumi.IntRef(1)}
		}},
		{"below lease callers", `roles[1] "dispatch-worker": pool lease (DISPATCH_POOL_SIZE_LEASES) size ` + strconv.Itoa(workerLeases-1) + ` is below its floor of ` + strconv.Itoa(workerLeases), func(a *gcp.DispatchArgs) {
			a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Leases: pulumi.IntRef(workerLeases - 1)}
		}},
		{"shared below the floor without worker", `roles[0] "dispatch": pool shared (DISPATCH_POOL_SIZE_SHARED) size 2 is below its floor of 3`, func(a *gcp.DispatchArgs) {
			a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(2)}
		}},
		{"above pool maximum", `roles[1] "dispatch-worker": pool shared (DISPATCH_POOL_SIZE_SHARED) size 2147483648 exceeds the maximum of 2147483647`, func(a *gcp.DispatchArgs) {
			a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(math.MaxInt32 + 1)}
		}},
		{"pool outside the roles", `roles[0] "dispatch": pool outbox (DISPATCH_POOL_SIZE_OUTBOX) is not open for roles api,rooms`, func(a *gcp.DispatchArgs) {
			a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Outbox: pulumi.IntRef(3)}
		}},
		{"lease pool with no caller", `roles[0] "dispatch": pool lease (DISPATCH_POOL_SIZE_LEASES) has no caller for roles api,rooms`, func(a *gcp.DispatchArgs) {
			a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Leases: pulumi.IntRef(3)}
		}},
		{"cluster-only", "roles configures Dispatch, which clusterOnly does not build", func(a *gcp.DispatchArgs) {
			*a = *dispatchClusterOnlyArgs()
			a.Roles = []gcp.DispatchRoleArgs{}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := dispatchRoleArgs()
			row.change(a)
			_, err := gcp.ResolveDispatch(a)
			requireInputError(t, err, "roles")
			require.ErrorContains(t, err, row.want)
			require.NotContains(t, err.Error(), seed)
		})
	}

	t.Run("a worker entry's shared size below 9 is refused with its reason and its fix", func(t *testing.T) {
		a := dispatchRoleArgs()
		a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(8)}
		_, err := gcp.ResolveDispatch(a)
		requireInputError(t, err, "roles")
		for _, words := range []string{`roles[1] "dispatch-worker": pool shared (DISPATCH_POOL_SIZE_SHARED) size 8 is below its floor of 9`, "background index builds", "9 or more", "unset it"} {
			require.ErrorContains(t, err, words)
		}
	})
	t.Run("an entry with worker takes a shared size of 9 and one without it a shared size of 3", func(t *testing.T) {
		a := dispatchRoleArgs()
		a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(3)}
		a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(9)}
		_, err := gcp.ResolveDispatch(a)
		require.NoError(t, err)
	})
	t.Run("Construct refuses an explicit empty list", func(t *testing.T) {
		inputs := dispatchConstructBaseInputs()
		inputs["roles"] = property.New(property.NewArray(nil))
		m, _, err := constructDispatch(t, inputs, true)
		require.ErrorContains(t, err, "roles must contain at least one entry")
		require.Empty(t, m.Types())
	})
	t.Run("Construct refuses a nested pool floor", func(t *testing.T) {
		inputs := dispatchConstructBaseInputs()
		inputs["roles"] = property.New(property.NewArray([]property.Value{
			prodRenderObject(map[string]property.Value{
				"name": property.New("example-dispatch"), "roles": prodRenderStrings("all"), "replicas": prodRenderInt(2),
				"poolSizes": prodRenderObject(map[string]property.Value{"shared": prodRenderInt(0)}),
			}),
		}))
		m, _, err := constructDispatch(t, inputs, true)
		require.ErrorContains(t, err, `roles[0] "example-dispatch": pool shared (DISPATCH_POOL_SIZE_SHARED) size 0 is below its floor of 9`)
		require.ErrorContains(t, err, "9 or more")
		require.Empty(t, m.Types())
	})
	t.Run("Construct refuses a nested maxSurge below 1", func(t *testing.T) {
		inputs := dispatchConstructBaseInputs()
		inputs["roles"] = property.New(property.NewArray([]property.Value{
			prodRenderObject(map[string]property.Value{
				"name": property.New("example-dispatch"), "roles": prodRenderStrings("all"), "replicas": prodRenderInt(2),
				"maxSurge": prodRenderInt(0),
			}),
		}))
		m, _, err := constructDispatch(t, inputs, true)
		require.ErrorContains(t, err, `roles[0] "example-dispatch": maxSurge 0 must be at least 1`)
		require.Empty(t, m.Types())
	})
	t.Run("Construct refuses a nested fractional pool size", func(t *testing.T) {
		inputs := dispatchConstructBaseInputs()
		inputs["roles"] = property.New(property.NewArray([]property.Value{
			prodRenderObject(map[string]property.Value{
				"name": property.New("example-dispatch"), "roles": prodRenderStrings("all"), "replicas": prodRenderInt(2),
				"poolSizes": prodRenderObject(map[string]property.Value{"shared": property.New(16.5)}),
			}),
		}))
		m, _, err := constructDispatch(t, inputs, true)
		require.ErrorContains(t, err, "roles[0].poolSizes.shared 16.5 must be a whole number")
		require.Empty(t, m.Types())
	})
}

func TestDispatchCountsEachEntrysPodsAtOneTime(t *testing.T) {
	t.Parallel()
	apiRooms := store.ConnectionsFor(roles.Of(roles.API, roles.Rooms), store.PoolSizes{})
	worker := store.ConnectionsFor(roles.Of(roles.Worker), store.PoolSizes{})
	all := store.ConnectionsFor(roles.All, store.PoolSizes{})
	workerSharing16 := store.ConnectionsFor(roles.Of(roles.Worker), store.PoolSizes{Shared: pulumi.IntRef(16)})
	for _, row := range []struct {
		name   string
		change func(*gcp.DispatchArgs)
		terms  []gcp.DispatchRoleConnectionTerm
		total  int
	}{
		{"fixed entries roll", func(a *gcp.DispatchArgs) {
			a.Roles[1].Autoscaler, a.Roles[1].Replicas = nil, pulumi.IntRef(3)
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 5, ConnectionsPerPod: apiRooms},
			{Name: roleDispatchWorker, PodsAtOneTime: 7, ConnectionsPerPod: worker},
		}, 5*apiRooms + 7*worker},
		{"autoscaler recreates at minimum one", func(a *gcp.DispatchArgs) {}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 5, ConnectionsPerPod: apiRooms},
			{Name: roleDispatchWorker, PodsAtOneTime: 4, ConnectionsPerPod: worker},
		}, 5*apiRooms + 4*worker},
		{"autoscaler rolls at its maximum", func(a *gcp.DispatchArgs) {
			a.Roles[1].Autoscaler.MinReplicas, a.Roles[1].Autoscaler.MaxReplicas = 2, 5
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 5, ConnectionsPerPod: apiRooms},
			{Name: roleDispatchWorker, PodsAtOneTime: 11, ConnectionsPerPod: worker},
		}, 5*apiRooms + 11*worker},
		{"hold prevents overlap", func(a *gcp.DispatchArgs) {
			a.Roles[1].Autoscaler.MinReplicas, a.Roles[1].Autoscaler.MaxReplicas = 2, 5
			a.ReplaceUnderHold = true
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 2, ConnectionsPerPod: apiRooms},
			{Name: roleDispatchWorker, PodsAtOneTime: 5, ConnectionsPerPod: worker},
		}, 2*apiRooms + 5*worker},
		{"hold recreates a surging entry", func(a *gcp.DispatchArgs) {
			a.Roles[0].MaxSurge = pulumi.IntRef(2)
			a.ReplaceUnderHold = true
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 2, ConnectionsPerPod: apiRooms},
			{Name: roleDispatchWorker, PodsAtOneTime: 4, ConnectionsPerPod: worker},
		}, 2*apiRooms + 4*worker},
		{"all beside worker", func(a *gcp.DispatchArgs) {
			a.Roles[0].Roles = []string{"all"}
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 5, ConnectionsPerPod: all},
			{Name: roleDispatchWorker, PodsAtOneTime: 4, ConnectionsPerPod: worker},
		}, 5*all + 4*worker},
		{"worker shares 16 connections", func(a *gcp.DispatchArgs) {
			a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(16)}
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 5, ConnectionsPerPod: apiRooms},
			{Name: roleDispatchWorker, PodsAtOneTime: 4, ConnectionsPerPod: workerSharing16},
		}, 5*apiRooms + 4*workerSharing16},
		{"legacy mode accounts for all roles", func(a *gcp.DispatchArgs) {
			a.Roles, a.Replicas = nil, pulumi.IntRef(2)
		}, []gcp.DispatchRoleConnectionTerm{
			{Name: roleDispatchName, PodsAtOneTime: 5, ConnectionsPerPod: perPod},
		}, 5 * perPod},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleArgs()
			row.change(args)
			terms, total, err := gcp.DispatchRoleConnections(args)
			require.NoError(t, err)
			require.Equal(t, row.terms, terms)
			require.Equal(t, row.total, total)
		})
	}
}

func TestDispatchRollsAndCountsAnEntryByItsMaxSurge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		maxSurge    *int
		surge, pods int
	}{
		{"unset", nil, 1, 5},
		{"two", pulumi.IntRef(2), 2, 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleArgs()
			args.Roles[0].MaxSurge = row.maxSurge
			args.Roles[1].MaxSurge = pulumi.IntRef(3)
			const workerPods = 4
			apiDemand, workerDemand := store.ConnectionsFor(roles.Of(roles.API, roles.Rooms), store.PoolSizes{}), store.ConnectionsFor(roles.Of(roles.Worker), store.PoolSizes{})
			api, worker := row.pods*apiDemand, workerPods*workerDemand
			args.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{
				MaxConnections: api + worker + 3,
				Roles:          map[string]int{"server": api, roleDispatchWorker: worker},
			}
			terms, _, err := gcp.DispatchRoleConnections(args)
			require.NoError(t, err)
			require.Equal(t, []gcp.DispatchRoleConnectionTerm{
				{Name: roleDispatchName, PodsAtOneTime: uint64(row.pods), ConnectionsPerPod: apiDemand},
				{Name: roleDispatchWorker, PodsAtOneTime: workerPods, ConnectionsPerPod: workerDemand},
			}, terms, "the count")

			m := renderDispatchRoles(t, args)
			require.Equal(t, map[string]any{
				"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": float64(0), "maxSurge": float64(row.surge)},
			}, deploymentSpec(t, m, roleDispatchName)["strategy"], "the roll")
			require.Equal(t, map[string]any{"type": "Recreate"}, deploymentSpec(t, m, roleDispatchWorker)["strategy"], "the worker's recreate")
			for name, pods := range map[string]int{roleDispatchName: row.pods, roleDispatchWorker: workerPods} {
				require.Equal(t, strconv.Itoa(pods), dispatchRoleEnv(t, m, name)["DISPATCH_CONNECTION_PROCESSES"], name)
			}
		})
	}
}

func TestDispatchReaderVerdictAppOnlyChangesServingDeployments(t *testing.T) {
	t.Parallel()
	const verdictEnv = "DISPATCH_VERDICT_APP_ID"
	args := dispatchRoleArgs()
	args.MigrateStep = true
	args.AgentSecretsUrl = dispatchBrokerURL
	args.AgentSecretsAudience = "example-broker-audience"
	args.GitHubReadBrokerProfile = "EXAMPLE_GITHUB_READ"
	args.GitHubReadRepository = "example/widgets"
	args.GitHubReadBrokerService = "example-dispatch-reader"
	base := renderDispatchRoles(t, args)
	base.One(t, dispatchMigrateJobType)
	for _, name := range []string{roleDispatchName, roleDispatchWorker} {
		require.NotContains(t, dispatchRoleEnv(t, base, name), verdictEnv)
	}

	args.VerdictAppId = pulumi.StringRef("4242")
	configured := renderDispatchRoles(t, args)
	migration := renderedPodTemplate(configured.One(t, dispatchMigrateJobType))
	require.NotContains(t, containerEnv(t, podContainer(t, migration, "envoy-dispatch")), verdictEnv)
	require.Equal(t, dispatchRegistrations(base), dispatchRegistrations(configured))
	for _, registration := range configured.Registrations() {
		before := base.Named(t, registration.Type, registration.Name)
		if registration.Type != deploymentType || (registration.Name != roleDispatchName && registration.Name != roleDispatchWorker) {
			require.Equal(t, before.Inputs, registration.Inputs, "%s %s", registration.Type, registration.Name)
			continue
		}
		inputs := registration.Inputs.Mappable()
		template := inputs["spec"].(map[string]any)["template"].(map[string]any)
		container := podContainer(t, template, "envoy-dispatch")
		require.Equal(t, "4242", containerEnv(t, container)[verdictEnv], registration.Name)
		env := container["env"].([]any)
		kept := slices.DeleteFunc(env, func(entry any) bool { return entry.(map[string]any)["name"] == verdictEnv })
		require.Len(t, kept, len(env)-1, registration.Name)
		container["env"] = kept
		require.Equal(t, before.Inputs.Mappable(), inputs, registration.Name)
	}
}

func TestTheMigrateJobRunsTheAPIEntrysPodBeforeEveryEntry(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	args.MigrateStep = true
	terms, total, err := gcp.DispatchRoleConnections(args)
	require.NoError(t, err)
	require.Len(t, terms, 2)
	api, worker := terms[0], terms[1]
	apiDemand := store.ConnectionsFor(roles.Of(roles.API, roles.Rooms), store.PoolSizes{})
	require.Equal(t, apiDemand, api.ConnectionsPerPod, "the api entry's demand per pod")
	require.Equal(t, apiDemand, api.MigrateJobConnections, "the Jobs count beside the api entry, at its demand per pod")
	require.Zero(t, worker.MigrateJobConnections, "the Jobs count beside no other entry")
	apiBudget := (int(api.PodsAtOneTime) + 2) * apiDemand
	workerBudget := int(worker.PodsAtOneTime) * worker.ConnectionsPerPod
	require.Equal(t, apiBudget+workerBudget, total)
	args.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{
		MaxConnections: total + 3,
		Roles:          map[string]int{"server": apiBudget, roleDispatchWorker: workerBudget},
	}

	m := renderDispatchRoles(t, args)
	job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
	app := deploymentPodTemplate(t, m, roleDispatchName)
	jobSpec, appSpec := job["spec"].(map[string]any), app["spec"].(map[string]any)
	for _, key := range []string{"initContainers", "volumes", "serviceAccountName"} {
		require.Equal(t, appSpec[key], jobSpec[key], key)
	}
	jobContainer, appContainer := podContainer(t, job, "envoy-dispatch"), podContainer(t, app, "envoy-dispatch")
	for _, key := range []string{"image", "env", "volumeMounts", "resources"} {
		require.Equal(t, appContainer[key], jobContainer[key], key)
	}
	require.Equal(t, []any{"/usr/local/bin/envoy-dispatch", "migrate"}, jobContainer["command"])
	require.Equal(t, "api,rooms", containerEnv(t, jobContainer)["DISPATCH_ROLES"])

	single := runDispatchWithMigrateStep(t, nil)
	singleTimeouts := single.Named(t, deploymentType, "example-dispatch").RPC.GetCustomTimeouts()
	singleContainer := podContainer(t, deploymentPodTemplate(t, single, "example-dispatch"), "envoy-dispatch")
	jobURN := "urn:pulumi:s::p::" + dispatchType + "$" + dispatchMigrateJobType + "::migrate-" + roleDispatchName
	for name, processes := range map[string]uint64{roleDispatchName: api.PodsAtOneTime + 2, roleDispatchWorker: worker.PodsAtOneTime} {
		deployment := m.Named(t, deploymentType, name)
		require.Contains(t, deployment.RPC.GetDependencies(), jobURN, "%s depends on the migrate Job", name)
		timeouts := deployment.RPC.GetCustomTimeouts()
		require.Equal(t, singleTimeouts.GetCreate(), timeouts.GetCreate(), name)
		require.Equal(t, singleTimeouts.GetUpdate(), timeouts.GetUpdate(), name)
		container := podContainer(t, deploymentPodTemplate(t, m, name), "envoy-dispatch")
		for _, key := range []string{"startupProbe", "readinessProbe", "livenessProbe", "lifecycle"} {
			require.Equal(t, singleContainer[key], container[key], "%s's %s", name, key)
		}
		env := containerEnv(t, container)
		require.Equal(t, "on", env["DISPATCH_MIGRATE_STEP"], name)
		require.Equal(t, strconv.FormatUint(processes, 10), env["DISPATCH_CONNECTION_PROCESSES"], name)
	}

	args.ConnectionBudget.Roles["server"]--
	_, err = gcp.ResolveDispatch(args)
	requireInputError(t, err, "connectionBudget.roles")
	require.ErrorContains(t, err, fmt.Sprintf("connectionBudget.roles.server %d is under the %d connections role entry %q can hold with %d pods and 2 migrate Jobs at one time",
		apiBudget-1, apiBudget, roleDispatchName, api.PodsAtOneTime))
	require.ErrorContains(t, err, fmt.Sprintf("role entry %q: new pods 2 × %[2]d + surge pods 1 × %[2]d + terminating pods 2 × %[2]d + migrate Jobs 2 × %[2]d = %[3]d against roles.server %[4]d",
		roleDispatchName, apiDemand, apiBudget, apiBudget-1))
	require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", apiBudget))
}

func rolloutArgs() *gcp.DispatchArgs {
	args := dispatchRoleArgs()
	args.MigrateStep, args.MergeWindowImage = true, dispatchMergeWindowImage
	args.Roles[0].Replicas, args.Roles[0].Autoscaler = nil, &gcp.DispatchAutoscalerArgs{MinReplicas: 2, MaxReplicas: 4, TargetCpuUtilization: 70}
	args.Roles[1].Replicas, args.Roles[1].Autoscaler = pulumi.IntRef(2), nil
	return args
}

func TestWithRolesEveryDeploymentWaitsForTheMigrateJob(t *testing.T) {
	t.Parallel()
	render := func(entries []gcp.DispatchRoleArgs, step bool) *pulumitest.Mocks {
		t.Helper()
		args := rolloutArgs()
		args.Roles, args.MigrateStep = entries, step
		return renderDispatchRoles(t, args)
	}
	jobURN := "urn:pulumi:s::p::" + dispatchType + "$" + dispatchMigrateJobType + "::migrate-" + roleDispatchName
	outside := []string{"dispatch-listener", "dispatch-tailnet", "dispatch-merge-window"}

	entries := rolloutArgs().Roles
	stepped := render(entries, true)
	deployments := registrationsOf(stepped, deploymentType)
	require.ElementsMatch(t, append([]string{roleDispatchName, roleDispatchWorker}, outside...), registrationNames(deployments))
	for _, deployment := range deployments {
		assert.Contains(t, deployment.RPC.GetDependencies(), jobURN, "the Deployment of %s waits for the migrate Job", deployment.Name)
	}

	single, unstepped := render(nil, false), render(entries, false)
	for _, name := range outside {
		today := single.Named(t, deploymentType, name).RPC.GetDependencies()
		assert.ElementsMatch(t, today, unstepped.Named(t, deploymentType, name).RPC.GetDependencies(), "%s with roles and no migrateStep", name)
		assert.ElementsMatch(t, append(slices.Clone(today), jobURN), stepped.Named(t, deploymentType, name).RPC.GetDependencies(), "%s with roles and migrateStep", name)
	}
}

func TestWithRolesAFailedMigrateJobRegistersNoDeployment(t *testing.T) {
	t.Parallel()
	m := newMocks()
	m.RegistrationError = func(args pulumi.MockResourceArgs) error {
		if args.TypeToken == dispatchMigrateJobType {
			return errors.New("migrate job failed")
		}
		return nil
	}
	err := runDispatchOnMocks(t, m, roleDispatchName, rolloutArgs(), newGCPProvider, newRandomProvider, newTailscaleProvider)
	require.ErrorContains(t, err, "migrate job failed")
	m.One(t, dispatchMigrateJobType)
	require.Empty(t, registrationNames(registrationsOf(m, deploymentType)))
	require.Empty(t, registrationNames(registrationsOf(m, dispatchAutoscalerType)))
}

func TestOnlyAnEntryWithoutAnAutoscalerGivesACount(t *testing.T) {
	t.Parallel()
	m := renderDispatchRoles(t, rolloutArgs())
	require.EqualValues(t, 2, deploymentSpec(t, m, roleDispatchWorker)["replicas"])
	require.NotContains(t, deploymentSpec(t, m, roleDispatchName), "replicas")
	for _, name := range []string{roleDispatchName, roleDispatchWorker} {
		require.Empty(t, m.Named(t, deploymentType, name).RPC.GetIgnoreChanges(), name)
	}
	require.Contains(t, m.One(t, dispatchAutoscalerType).RPC.GetDependencies(), "urn:pulumi:s::p::"+dispatchType+"$"+deploymentType+"::"+roleDispatchName)
}

func TestOnlyARoleEntrysDeploymentForcesItsFields(t *testing.T) {
	t.Parallel()
	const force, skipAwait = "pulumi.com/patchForce", "pulumi.com/skipAwait"
	render := func(entries []gcp.DispatchRoleArgs, held bool) map[string]map[string]any {
		t.Helper()
		args := rolloutArgs()
		args.Roles, args.ReplaceUnderHold = entries, held
		found := map[string]map[string]any{}
		for _, deployment := range registrationsOf(renderDispatchRoles(t, args), deploymentType) {
			annotations, _ := deployment.Inputs.Mappable()["metadata"].(map[string]any)["annotations"].(map[string]any)
			found[deployment.Name] = annotations
		}
		return found
	}
	entries := rolloutArgs().Roles
	rolled, held := render(entries, false), render(entries, true)
	for _, name := range []string{roleDispatchName, roleDispatchWorker} {
		require.Equal(t, map[string]any{force: "true"}, rolled[name], name)
		require.Equal(t, map[string]any{force: "true", skipAwait: "true"}, held[name], name)
		delete(rolled, name)
		delete(held, name)
	}
	for _, others := range []map[string]map[string]any{rolled, held, render(nil, false), render(nil, true)} {
		require.NotEmpty(t, others)
		for name, annotations := range others {
			require.NotContains(t, annotations, force, name)
		}
	}
}

func TestEveryKubernetesChildWaitsForTheNamespaceTheComponentCreates(t *testing.T) {
	t.Parallel()
	const namespaceType = "kubernetes:core/v1:Namespace"
	m := renderDispatchRoles(t, rolloutArgs())
	namespaceURN := "urn:pulumi:s::p::" + dispatchType + "$" + namespaceType + "::" + m.One(t, namespaceType).Name
	for _, r := range m.Registrations() {
		if strings.HasPrefix(r.Type, "kubernetes:") && r.Type != namespaceType {
			assert.Contains(t, r.RPC.GetDependencies(), namespaceURN, "%s %s", r.Type, r.Name)
		}
	}
}

// workerPoolSizeOverrides is a size above the default for each pool setting a worker entry takes;
// a setting of a pool that no worker opens is absent.
func workerPoolSizeOverrides() map[string]int {
	worker := roles.Of(roles.Worker)
	sizes := map[string]int{}
	for _, row := range store.PoolTable() {
		if row.Configurable && row.Roles&worker != 0 {
			sizes[row.Setting] = row.DefaultFor(worker) + 1
		}
	}
	sizes["DISPATCH_POOL_SIZE_SHARED"] = 16
	return sizes
}

func TestDispatchRendersAnEntrysPoolSizes(t *testing.T) {
	t.Parallel()
	mask := roles.Of(roles.Worker)
	settings := gcp.DispatchPoolSettings()
	require.Len(t, settings, 9)
	overrides := workerPoolSizeOverrides()
	check := func(t *testing.T, sizes *gcp.DispatchPoolSizesArgs, want map[string]string) {
		t.Helper()
		args := dispatchRoleArgs()
		args.Roles[1].PoolSizes = sizes
		m := renderDispatchRoles(t, args)
		workerEnv := dispatchRoleEnv(t, m, roleDispatchWorker)
		wantOrder := []string{"DISPATCH_ROLES"}
		apiEnv := dispatchRoleEnv(t, m, roleDispatchName)
		for _, row := range settings {
			if value, set := want[row.Setting]; set {
				require.Equal(t, value, workerEnv[row.Setting], row.Setting)
				wantOrder = append(wantOrder, row.Setting)
			} else {
				require.NotContains(t, workerEnv, row.Setting)
			}
			require.NotContains(t, apiEnv, row.Setting)
		}
		var order []string
		pod := deploymentPodTemplate(t, m, roleDispatchWorker)
		for _, item := range podContainer(t, pod, "envoy-dispatch")["env"].([]any) {
			name := item.(map[string]any)["name"].(string)
			if name == "DISPATCH_ROLES" || strings.HasPrefix(name, "DISPATCH_POOL_SIZE_") {
				order = append(order, name)
			}
		}
		require.Equal(t, wantOrder, order)
		var serverSizes store.PoolSizes
		if sizes != nil {
			serverSizes = store.PoolSizes(*sizes)
		}
		terms, _, err := gcp.DispatchRoleConnections(args)
		require.NoError(t, err)
		require.Len(t, terms, 2)
		require.Equal(t, gcp.DispatchRoleConnectionTerm{
			Name: roleDispatchWorker, PodsAtOneTime: 4, ConnectionsPerPod: store.ConnectionsFor(mask, serverSizes),
		}, terms[1])
	}
	t.Run("defaults render no overrides", func(t *testing.T) { check(t, nil, nil) })
	allSizes := &gcp.DispatchPoolSizesArgs{}
	allEnv := make(map[string]string, len(settings))
	for _, row := range settings {
		size, applies := overrides[row.Setting]
		if !applies {
			continue
		}
		row.Set(allSizes, &size)
		allEnv[row.Setting] = strconv.Itoa(size)
		t.Run(row.Setting, func(t *testing.T) {
			sizes := &gcp.DispatchPoolSizesArgs{}
			row.Set(sizes, &size)
			check(t, sizes, map[string]string{row.Setting: strconv.Itoa(size)})
		})
	}
	t.Run("all overrides", func(t *testing.T) { check(t, allSizes, allEnv) })
}
