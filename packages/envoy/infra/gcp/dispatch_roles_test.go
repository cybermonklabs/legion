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
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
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
	workerLeases := store.LeaseCallersFor(rolestest.Of(roles.Worker))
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
		{"shared below the floor without worker", `roles[0] "dispatch": pool shared (DISPATCH_POOL_SIZE_SHARED) size 12 is below its floor of 13: an entry of the roles api,rooms takes the 8 of its live pages out of this size; raise it to 13 or more`, func(a *gcp.DispatchArgs) {
			a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(12)}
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

	t.Run("a worker entry's shared size below 11 is refused with its reason and its fix", func(t *testing.T) {
		a := dispatchRoleArgs()
		a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(10)}
		_, err := gcp.ResolveDispatch(a)
		requireInputError(t, err, "roles")
		for _, words := range []string{`roles[1] "dispatch-worker": pool shared (DISPATCH_POOL_SIZE_SHARED) size 10 is below its floor of 11`, "takes the 6 of its background index builds out of this size", "11 or more", "unset it"} {
			require.ErrorContains(t, err, words)
		}
	})
	t.Run("an entry with worker alone takes a shared size of 11 and one with api and rooms a shared size of 13", func(t *testing.T) {
		a := dispatchRoleArgs()
		a.Roles[0].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(13)}
		a.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(11)}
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
		require.ErrorContains(t, err, `roles[0] "example-dispatch": pool shared (DISPATCH_POOL_SIZE_SHARED) size 0 is below its floor of 19`)
		require.ErrorContains(t, err, "takes the 8 of its live pages and the 6 of its background index builds out of this size; raise it to 19 or more")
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
	apiRooms := store.ConnectionsFor(rolestest.Of(roles.API, roles.Rooms), store.PoolSizes{})
	worker := store.ConnectionsFor(rolestest.Of(roles.Worker), store.PoolSizes{})
	all := store.ConnectionsFor(roles.All, store.PoolSizes{})
	workerSharing16 := store.ConnectionsFor(rolestest.Of(roles.Worker), store.PoolSizes{Shared: pulumi.IntRef(16)})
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
			apiDemand, workerDemand := store.ConnectionsFor(rolestest.Of(roles.API, roles.Rooms), store.PoolSizes{}), store.ConnectionsFor(rolestest.Of(roles.Worker), store.PoolSizes{})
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
	apiDemand := store.ConnectionsFor(rolestest.Of(roles.API, roles.Rooms), store.PoolSizes{})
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

func workerPoolSizeOverrides() map[string]int {
	sizes := map[string]int{}
	for _, row := range store.PoolTable() {
		if row.Configurable {
			sizes[row.Setting] = row.DefaultFor(rolestest.Of(roles.Worker)) + 1
		}
	}
	sizes["DISPATCH_POOL_SIZE_SHARED"] = 16
	return sizes
}

func TestDispatchRendersAnEntrysPoolSizes(t *testing.T) {
	t.Parallel()
	mask := rolestest.Of(roles.Worker)
	settings := gcp.DispatchPoolSettings()
	require.Len(t, settings, 8)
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
		size := overrides[row.Setting]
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
