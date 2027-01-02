package gcp_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const perPod = gcp.DispatchConnectionsPerPod

const exampleMaxConnections = 900

const previousReplicasNamesNoWorkload = "connectionBudget.previousReplicas.%s names no workload: its keys are server, for the single app or the api entry, the name of each other role entry, and signInFrontend's name"

func exampleConnectionBudget(server, otherDatabases int) *gcp.DispatchConnectionBudgetArgs {
	return &gcp.DispatchConnectionBudgetArgs{
		MaxConnections: exampleMaxConnections,
		OtherDatabases: otherDatabases,
		Roles:          map[string]int{"server": server},
		OtherProcesses: []gcp.DispatchProcessArgs{
			{Kind: "migration-lock-watch", Count: 1, Connections: 1},
			{Kind: "census", Count: 1, Connections: 2},
		},
	}
}

func connectionBudgetArgs(replicas int, held bool, budget *gcp.DispatchConnectionBudgetArgs) *gcp.DispatchArgs {
	args := dispatchArgs()
	args.Replicas = pulumi.IntRef(replicas)
	args.ReplaceUnderHold = held
	args.ConnectionBudget = budget
	args.MigrateStep = pulumi.BoolRef(false)
	return args
}

func fittingConnectionBudget(server int) *gcp.DispatchConnectionBudgetArgs {
	budget := exampleConnectionBudget(server, 0)
	budget.MaxConnections = server + 1 + 2 + 3
	return budget
}

var dispatchProvidersOnly = []string{gcpProviderType, randomProviderType, tailscaleProviderType}

// The app's envoy-dispatch container gets DISPATCH_CONNECTION_BUDGET, roles.server, and
// DISPATCH_CONNECTION_PROCESSES, the most app pods that hold connections at one time under the
// update rule its Deployment renders: rolling at two replicas with maxSurge 1 and maxUnavailable
// 0, the two new pods, the surge pod and the two old pods still in their grace period, 5;
// recreated at one replica, 1; recreated under the writer hold at three replicas, 3. Each row's
// roles.server holds exactly its pods at perPod connections each, and the instance's budget exactly
// roles.server with the lock watch's 1 × 1 and the census Job's 1 × 2, so a budget its processes
// fill is taken. The two variables render last in the container's environment, and nothing else
// of the render changes.
func TestTheConnectionBudgetRendersBothSettingsCountingTerminatingPods(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		replicas  int
		held      bool
		processes int
		strategy  map[string]any
	}{
		{"two replicas rolling", 2, false, 5, map[string]any{
			"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": float64(0), "maxSurge": float64(1)},
		}},
		{"one replica recreated", 1, false, 1, map[string]any{"type": "Recreate"}},
		{"three replicas recreated under the writer hold", 3, true, 3, map[string]any{"type": "Recreate"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := row.processes * perPod
			budget := exampleConnectionBudget(server, exampleMaxConnections-3-(server+1+2))
			settings, err := gcp.ResolveDispatch(connectionBudgetArgs(row.replicas, row.held, budget))
			require.NoError(t, err)
			require.Equal(t, server, settings.ConnectionBudget)
			require.Equal(t, row.processes, settings.ConnectionProcesses)

			base, err := runDispatch(t, connectionBudgetArgs(row.replicas, row.held, nil), true)
			require.NoError(t, err)
			m, err := runDispatch(t, connectionBudgetArgs(row.replicas, row.held, budget), true)
			require.NoError(t, err)
			env := appEnv(t, m)
			requireOptionalEnv(t, env, "DISPATCH_CONNECTION_BUDGET", strconv.Itoa(server))
			requireOptionalEnv(t, env, "DISPATCH_CONNECTION_PROCESSES", strconv.Itoa(row.processes))
			require.Equal(t, row.strategy, deploymentSpec(t, m, "example-dispatch")["strategy"])

			want := deploymentPodTemplate(t, base, "example-dispatch")
			app := podContainer(t, want, "envoy-dispatch")
			app["env"] = append(app["env"].([]any),
				map[string]any{"name": "DISPATCH_CONNECTION_BUDGET", "value": strconv.Itoa(server)},
				map[string]any{"name": "DISPATCH_CONNECTION_PROCESSES", "value": strconv.Itoa(row.processes)})
			require.Equal(t, want, deploymentPodTemplate(t, m, "example-dispatch"))
			appDeployment := deploymentType + "::example-dispatch"
			wantObjects, gotObjects := renderedObjects(base), renderedObjects(m)
			delete(wantObjects, appDeployment)
			delete(gotObjects, appDeployment)
			require.Equal(t, wantObjects, gotObjects, "every other object renders as it does with no block")
		})
	}
}

func TestDispatchPreviewsEachRoleEntrysConnectionBudget(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"fits exactly", "worker one short", "missing worker", "missing api", "worker named server"} {
		t.Run(scenario, func(t *testing.T) {
			args := dispatchRoleArgs()
			args.MigrateStep = pulumi.BoolRef(false)
			args.Roles[1].PoolSizes = &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(16)}
			terms, total, err := gcp.DispatchRoleConnections(args)
			require.NoError(t, err)
			require.Len(t, terms, 2)
			require.Equal(t, roleDispatchName, terms[0].Name)
			require.Equal(t, roleDispatchWorker, terms[1].Name)
			api, worker := terms[0], terms[1]
			apiBudget := int(api.PodsAtOneTime) * api.ConnectionsPerPod
			workerBudget := int(worker.PodsAtOneTime) * worker.ConnectionsPerPod
			budget := &gcp.DispatchConnectionBudgetArgs{
				MaxConnections: total + 3,
				Roles:          map[string]int{"server": apiBudget, roleDispatchWorker: workerBudget},
			}
			args.ConnectionBudget = budget

			var refusal []string
			switch scenario {
			case "worker one short":
				budget.Roles[roleDispatchWorker]--
				refusal = []string{
					fmt.Sprintf("connectionBudget.roles.%s %d is under the %d connections role entry %q can hold with %d pods at one time",
						worker.Name, workerBudget-1, workerBudget, worker.Name, worker.PodsAtOneTime),
					fmt.Sprintf("role entry %q: pods %d × %d = %d against roles.%s %d",
						worker.Name, worker.PodsAtOneTime, worker.ConnectionsPerPod, workerBudget, worker.Name, workerBudget-1),
					fmt.Sprintf("on the instance, roles.server %d + roles.%s %d = %d", apiBudget, worker.Name, workerBudget-1, total-1),
				}
			case "missing worker":
				delete(budget.Roles, roleDispatchWorker)
				refusal = []string{fmt.Sprintf("connectionBudget.roles.%s is required for role entry %q", worker.Name, worker.Name)}
			case "missing api":
				delete(budget.Roles, "server")
				refusal = []string{fmt.Sprintf("connectionBudget.roles.server is required for role entry %q", api.Name)}
			case "worker named server":
				args.Roles[1].Name = "server"
				refusal = []string{`role entry "server" cannot use connectionBudget.roles.server: that key is reserved for the api entry "dispatch"`}
			}

			m := newMocks()
			m.Preview = true
			err = runDispatchOnMocks(t, m, args.Hostname, args, newGCPProvider, newRandomProvider, newTailscaleProvider)
			if len(refusal) > 0 {
				for _, part := range refusal {
					require.ErrorContains(t, err, part)
				}
				_, inputErr := gcp.ResolveDispatch(args)
				requireInputError(t, inputErr, "connectionBudget.roles")
				require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
				return
			}
			require.NoError(t, err)
			for _, row := range []struct {
				term   gcp.DispatchRoleConnectionTerm
				budget int
			}{{api, apiBudget}, {worker, workerBudget}} {
				env := dispatchRoleEnv(t, m, row.term.Name)
				require.Equal(t, strconv.Itoa(row.budget), env["DISPATCH_CONNECTION_BUDGET"], row.term.Name)
				require.Equal(t, strconv.FormatUint(row.term.PodsAtOneTime, 10), env["DISPATCH_CONNECTION_PROCESSES"], row.term.Name)
			}
		})
	}
}

// Each of the two migrate Jobs runs the api entry's container, whose start check counts both
// beside the entry's pods at the entry's own demand per pod (store.ConnectionsFor), so preview
// counts them at that demand too, above dispatchConnectionsPerPod or below it: a roles.server that
// holds the pods and the Jobs at that demand is taken and renders on the entry's pods and on the
// Job, and one connection less is refused, naming the entry's pods and the Jobs.
func TestDispatchPreviewCountsTheMigrateJobAtTheAPIEntrysDemand(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		roles []string
		mask  roles.Set
		sizes *gcp.DispatchPoolSizesArgs
		above bool
		short bool
	}{
		{"demand above perPod fits exactly", []string{"all"}, roles.All, &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(52)}, true, false},
		{"demand above perPod one short", []string{"all"}, roles.All, &gcp.DispatchPoolSizesArgs{Shared: pulumi.IntRef(52)}, true, true},
		{"demand below perPod fits exactly", []string{"rooms", "api"}, rolestest.Of(roles.API, roles.Rooms), nil, false, false},
		{"demand below perPod one short", []string{"rooms", "api"}, rolestest.Of(roles.API, roles.Rooms), nil, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sizes store.PoolSizes
			if row.sizes != nil {
				sizes.Shared = row.sizes.Shared
			}
			demand := store.ConnectionsFor(row.mask, sizes)
			require.Equal(t, row.above, demand > perPod, "the api entry's demand %d against perPod %d", demand, perPod)
			args := dispatchRoleArgs()
			args.MigrateStep = pulumi.BoolRef(true)
			args.Roles[0].Roles, args.Roles[0].PoolSizes = row.roles, row.sizes
			terms, _, err := gcp.DispatchRoleConnections(args)
			require.NoError(t, err)
			require.Len(t, terms, 2)
			api, worker := terms[0], terms[1]
			require.Equal(t, roleDispatchName, api.Name)
			require.Equal(t, demand, api.ConnectionsPerPod, "preview's demand per pod is the one the api entry's container checks")
			pods := int(api.PodsAtOneTime)
			apiBudget := (pods + 2) * demand
			workerBudget := int(worker.PodsAtOneTime) * worker.ConnectionsPerPod
			server := apiBudget
			if row.short {
				server--
			}
			args.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{
				MaxConnections: apiBudget + workerBudget + 3,
				Roles:          map[string]int{"server": server, roleDispatchWorker: workerBudget},
			}

			m := newMocks()
			m.Preview = true
			err = runDispatchOnMocks(t, m, args.Hostname, args, newGCPProvider, newRandomProvider, newTailscaleProvider)
			if row.short {
				require.ErrorContains(t, err, fmt.Sprintf("connectionBudget.roles.server %d is under the %d connections role entry %q can hold with %d pods and 2 migrate Jobs at one time",
					server, apiBudget, roleDispatchName, pods))
				require.ErrorContains(t, err, fmt.Sprintf("role entry %q: new pods 2 × %[2]d + surge pods 1 × %[2]d + terminating pods 2 × %[2]d + migrate Jobs 2 × %[2]d = %[3]d against roles.server %[4]d",
					roleDispatchName, demand, apiBudget, server))
				require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", apiBudget))
				_, err = gcp.ResolveDispatch(args)
				requireInputError(t, err, "connectionBudget.roles")
				require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
				return
			}
			require.NoError(t, err)
			job := podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch")
			for name, env := range map[string]map[string]any{
				"the api entry's pods": dispatchRoleEnv(t, m, roleDispatchName),
				"the migrate Job":      containerEnv(t, job),
			} {
				require.Equal(t, strconv.Itoa(apiBudget), env["DISPATCH_CONNECTION_BUDGET"], name)
				require.Equal(t, strconv.Itoa(pods+2), env["DISPATCH_CONNECTION_PROCESSES"], name)
			}
		})
	}
}

// A roll whose pods pass roles.server only once the old pods in their grace period are counted is
// refused at preview, and so is a block whose roles and other processes pass the instance's
// budget. The first row is the control of the count: its roles.server holds the two new pods and
// the surge pod at perPod each and not the two old pods beside them, so a render that left the old
// pods out would take it. The second holds the five pods and is one connection over the instance's
// budget. Each refusal is a core.InputError whose message names every process kind with its count
// and connections, the server's total against roles.server, and the instance's terms, total and
// budget, and it comes before anything registers.
func TestTheConnectionBudgetRefusesARollWhoseTerminatingPodsPassIt(t *testing.T) {
	t.Parallel()
	server := fmt.Sprintf("the server's new pods 2 × %[1]d + surge pods 1 × %[1]d + terminating pods 2 × %[1]d = %[2]d", perPod, 5*perPod)
	fits := exampleMaxConnections - 3 - (5*perPod + 3)
	for _, row := range []struct {
		name, input string
		budget      *gcp.DispatchConnectionBudgetArgs
		want        string
	}{
		{"a server budget that holds the pods but the terminating ones", "connectionBudget.roles", exampleConnectionBudget(3*perPod, fits),
			fmt.Sprintf("connectionBudget.roles.server %[1]d is under the %[2]d connections the server's pods can hold at one time: %[3]s against roles.server %[1]d; "+
				"on the instance, roles.server %[1]d + migration-lock-watch 1 × 1 + census 1 × 2 = %[4]d against maxConnections "+strconv.Itoa(exampleMaxConnections)+" − otherDatabases %[5]d − 3 reserved by PostgreSQL = %[6]d; "+
				"raise roles.server to at least %[2]d", 3*perPod, 5*perPod, server, 3*perPod+3, fits, 5*perPod+3)},
		{"roles and other processes one connection over the instance's budget", "connectionBudget", exampleConnectionBudget(5*perPod, fits+1),
			fmt.Sprintf("connectionBudget's roles and other processes can hold %[1]d connections, above the instance's budget of %[2]d: %[3]s against roles.server %[4]d; "+
				"on the instance, roles.server %[4]d + migration-lock-watch 1 × 1 + census 1 × 2 = %[1]d against maxConnections "+strconv.Itoa(exampleMaxConnections)+" − otherDatabases %[5]d − 3 reserved by PostgreSQL = %[2]d; "+
				"raise maxConnections, or lower a role's budget or another process's count or connections", 5*perPod+3, 5*perPod+2, server, 5*perPod, fits+1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(connectionBudgetArgs(2, false, row.budget))
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
			m, err := runDispatch(t, connectionBudgetArgs(2, false, row.budget), true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.NotContains(t, m.Types(), deploymentType, "no Deployment registers")
			require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
		})
	}
}

// With migrateStep the migrate Job runs beside the earlier build's pods before the roll, and can
// run beside a roll that an earlier apply left unfinished, and beside the Job that an interrupted
// apply left, so the server's roll counts two migrate Jobs, at perPod connections each. A
// roles.server that holds the five pods of a two-replica roll and one Job is refused at preview,
// naming the Jobs' term after the pods' and the least roles.server that fits, before anything
// registers; the control is the same block without migrateStep, which drops the Jobs' term and
// is taken with five processes. A roles.server that holds both Jobs too is taken, and the app
// renders seven processes. Each row's maxConnections holds its roles.server with the lock watch's
// 1 and the census Job's 2.
func TestTheConnectionBudgetCountsTheMigrateJobInTheRoll(t *testing.T) {
	t.Parallel()
	args := func(migrateStep bool, server int) *gcp.DispatchArgs {
		args := connectionBudgetArgs(2, false, fittingConnectionBudget(server))
		args.MigrateStep = &migrateStep
		return args
	}

	settings, err := gcp.ResolveDispatch(args(false, 5*perPod))
	require.NoError(t, err, "without migrateStep the five pods fill roles.server")
	require.Equal(t, 5, settings.ConnectionProcesses)

	_, err = gcp.ResolveDispatch(args(true, 6*perPod))
	require.ErrorContains(t, err, fmt.Sprintf("connectionBudget.roles.server %[1]d is under the %[2]d connections the server's pods can hold at one time: "+
		"the server's new pods 2 × %[3]d + surge pods 1 × %[3]d + terminating pods 2 × %[3]d + migrate Jobs 2 × %[3]d = %[2]d against roles.server %[1]d;",
		6*perPod, 7*perPod, perPod))
	require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", 7*perPod))
	requireInputError(t, err, "connectionBudget.roles")
	m, err := runDispatch(t, args(true, 6*perPod), true)
	require.ErrorContains(t, err, "migrate Jobs 2 × "+strconv.Itoa(perPod))
	require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")

	settings, err = gcp.ResolveDispatch(args(true, 7*perPod))
	require.NoError(t, err, "roles.server holds the five pods and the two migrate Jobs")
	require.Equal(t, 7, settings.ConnectionProcesses)
	m, err = runDispatch(t, args(true, 7*perPod), true)
	require.NoError(t, err)
	requireOptionalEnv(t, appEnv(t, m), "DISPATCH_CONNECTION_PROCESSES", "7")
}

// previousReplicas.server is the replicas that an apply lowering the single app's replicas lowers
// from, and the app counts its old pods in their grace period at the larger of the two. Rolled
// from three replicas to two, the two new pods, the surge pod and the three old pods hold
// connections at one time, 6: a roles.server one connection short of six pods is refused, naming
// the three terminating pods and the least roles.server that fits, and six pods' is taken and
// renders six processes; the control is the same block without previousReplicas, which counts two
// old pods and is taken with 5. Recreated from two replicas to one, the two old pods are 2: a
// roles.server one connection short of two pods is refused, naming the two pods, and two pods' is
// taken and renders two processes; without previousReplicas one pod's is taken with 1. A
// previousReplicas below replicas renders exactly what no previousReplicas renders. A value below
// 1, and a key other than server, are refused before anything registers, naming the field.
func TestTheConnectionBudgetCountsTheOldPodsOfAScaleDown(t *testing.T) {
	t.Parallel()
	args := func(replicas, server int, previous map[string]int) *gcp.DispatchArgs {
		budget := fittingConnectionBudget(server)
		budget.PreviousReplicas = previous
		return connectionBudgetArgs(replicas, false, budget)
	}
	server := func(previous int) map[string]int { return map[string]int{"server": previous} }
	for _, row := range []struct {
		name               string
		replicas, previous int
		pods               string
		processes, without int
	}{
		{"rolled from three replicas to two", 2, 3, fmt.Sprintf("new pods 2 × %[1]d + surge pods 1 × %[1]d + terminating pods 3 × %[1]d", perPod), 6, 5},
		{"recreated from two replicas to one", 1, 2, fmt.Sprintf("pods 2 × %d", perPod), 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			full := row.processes * perPod
			_, err := gcp.ResolveDispatch(args(row.replicas, full-1, server(row.previous)))
			require.ErrorContains(t, err, fmt.Sprintf("connectionBudget.roles.server %[1]d is under the %[2]d connections the server's pods can hold at one time: "+
				"the server's %[3]s = %[2]d against roles.server %[1]d;", full-1, full, row.pods))
			require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", full))
			requireInputError(t, err, "connectionBudget.roles")
			m, err := runDispatch(t, args(row.replicas, full-1, server(row.previous)), true)
			require.ErrorContains(t, err, row.pods)
			require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")

			settings, err := gcp.ResolveDispatch(args(row.replicas, full, server(row.previous)))
			require.NoError(t, err, "roles.server holds the old pods")
			require.Equal(t, row.processes, settings.ConnectionProcesses)
			m, err = runDispatch(t, args(row.replicas, full, server(row.previous)), true)
			require.NoError(t, err)
			requireOptionalEnv(t, appEnv(t, m), "DISPATCH_CONNECTION_PROCESSES", strconv.Itoa(row.processes))

			settings, err = gcp.ResolveDispatch(args(row.replicas, row.without*perPod, nil))
			require.NoError(t, err, "without previousReplicas the app counts its replicas' old pods")
			require.Equal(t, row.without, settings.ConnectionProcesses)
		})
	}

	t.Run("rolled from two replicas to three", func(t *testing.T) {
		t.Parallel()
		unset, err := runDispatch(t, args(3, 7*perPod, nil), true)
		require.NoError(t, err)
		m, err := runDispatch(t, args(3, 7*perPod, server(2)), true)
		require.NoError(t, err)
		require.Equal(t, renderedObjects(unset), renderedObjects(m), "a scale-up renders what no previousReplicas renders")
		requireOptionalEnv(t, appEnv(t, m), "DISPATCH_CONNECTION_PROCESSES", "7")
	})

	for _, row := range []struct {
		name     string
		previous map[string]int
		want     string
	}{
		{"a previousReplicas of 0", server(0), "connectionBudget.previousReplicas.server 0 is below 1"},
		{"a previousReplicas under another role's key", map[string]int{"worker": 3}, fmt.Sprintf(previousReplicasNamesNoWorkload, "worker")},
		{"a previousReplicas under the app's own name", map[string]int{"example-dispatch": 3}, fmt.Sprintf(previousReplicasNamesNoWorkload, "example-dispatch")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := gcp.ResolveDispatch(args(2, 5*perPod, row.previous))
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, "connectionBudget.previousReplicas")
			m, err := runDispatch(t, args(2, 5*perPod, row.previous), true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
		})
	}
}

// previousReplicas takes the keys of roles: server for the api entry, and each other entry's name.
// With migrateStep, the api entry rolled at 2 replicas from previousReplicas.server 3 holds its two
// new pods, the surge pod, three terminating pods and the two migrate Jobs at its own demand, 8
// processes. The autoscaled worker entry is recreated, so it holds its old pods at its own demand:
// 6 from previousReplicas 6, and its maximum of 4 from previousReplicas 2. With no
// previousReplicas and the worker entry at 2 fixed replicas, both entries roll: the api entry holds
// 2 new, 1 surge and 2 terminating pods and the two migrate Jobs, 7, and the worker entry 2 new, 1
// surge and 2 terminating pods, 5. Each budget that holds its entry's processes is taken and
// renders, with that process count, on the entry's pods, the api entry's on the migrate Job too;
// each one connection short is refused before anything registers, naming that entry's terms. A key
// under the api entry's own name or no entry's name, and a value of 0, are refused before anything
// registers, naming the field.
func TestTheConnectionBudgetCountsEachRoleEntrysOldPods(t *testing.T) {
	t.Parallel()
	apiDemand := store.ConnectionsFor(rolestest.Of(roles.API, roles.Rooms), store.PoolSizes{})
	workerDemand := store.ConnectionsFor(rolestest.Of(roles.Worker), store.PoolSizes{})
	for _, row := range []struct {
		name                   string
		previous               map[string]int
		fixedWorker            bool
		rolledAutoscaler       bool
		apiOldPods, workerPods int
		workerTerms            string
	}{
		{"the worker recreated from 6", map[string]int{"server": 3, roleDispatchWorker: 6}, false, false, 3, 6, "pods 6 × %d"},
		{"the worker recreated from 2, under its maximum of 4", map[string]int{"server": 3, roleDispatchWorker: 2}, false, false, 3, 4, "pods 4 × %d"},
		{"both entries rolled at 2 fixed replicas with no previousReplicas", nil, true, false, 2, 5,
			"new pods 2 × %[1]d + surge pods 1 × %[1]d + terminating pods 2 × %[1]d"},
		{"the worker rolled from 5 to 2 fixed replicas", map[string]int{"server": 3, roleDispatchWorker: 5}, true, false, 3, 8,
			"new pods 2 × %[1]d + surge pods 1 × %[1]d + terminating pods 5 × %[1]d"},
		{"the worker rolled while its autoscaler still allows 5, lowered to 2", map[string]int{"server": 3, roleDispatchWorker: 5}, false, true, 3, 11,
			"new pods 5 × %[1]d + surge pods 1 × %[1]d + terminating pods 5 × %[1]d"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			apiPods := 2 + 1 + row.apiOldPods
			apiProcesses := apiPods + 2
			apiBudget, workerBudget := apiProcesses*apiDemand, row.workerPods*workerDemand
			args := func(api, worker int) *gcp.DispatchArgs {
				args := dispatchRoleArgs()
				args.MigrateStep = pulumi.BoolRef(true)
				if row.fixedWorker {
					args.Roles[1].Replicas, args.Roles[1].Autoscaler = pulumi.IntRef(2), nil
				}
				if row.rolledAutoscaler {
					args.Roles[1].Autoscaler = &gcp.DispatchAutoscalerArgs{MinReplicas: 2, MaxReplicas: 2, TargetCpuUtilization: 70}
				}
				args.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{
					MaxConnections:   apiBudget + workerBudget + 3,
					Roles:            map[string]int{"server": api, roleDispatchWorker: worker},
					PreviousReplicas: row.previous,
				}
				return args
			}

			m := renderDispatchRoles(t, args(apiBudget, workerBudget))
			job := containerEnv(t, podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch"))
			for name, env := range map[string]map[string]any{
				"the api entry's pods": dispatchRoleEnv(t, m, roleDispatchName),
				"the migrate Job":      job,
			} {
				require.Equal(t, strconv.Itoa(apiBudget), env["DISPATCH_CONNECTION_BUDGET"], name)
				require.Equal(t, strconv.Itoa(apiProcesses), env["DISPATCH_CONNECTION_PROCESSES"], name)
			}
			worker := dispatchRoleEnv(t, m, roleDispatchWorker)
			require.Equal(t, strconv.Itoa(workerBudget), worker["DISPATCH_CONNECTION_BUDGET"])
			require.Equal(t, strconv.Itoa(row.workerPods), worker["DISPATCH_CONNECTION_PROCESSES"])

			for _, short := range []struct {
				name string
				args *gcp.DispatchArgs
				want []string
			}{
				{"the api entry one short", args(apiBudget-1, workerBudget), []string{
					fmt.Sprintf("connectionBudget.roles.server %d is under the %d connections role entry %q can hold with %d pods and 2 migrate Jobs at one time",
						apiBudget-1, apiBudget, roleDispatchName, apiPods),
					fmt.Sprintf("role entry %q: new pods 2 × %[2]d + surge pods 1 × %[2]d + terminating pods %[5]d × %[2]d + migrate Jobs 2 × %[2]d = %[3]d against roles.server %[4]d",
						roleDispatchName, apiDemand, apiBudget, apiBudget-1, row.apiOldPods),
				}},
				{"the worker one short", args(apiBudget, workerBudget-1), []string{
					fmt.Sprintf("connectionBudget.roles.%[1]s %[2]d is under the %[3]d connections role entry %[1]q can hold with %[4]d pods at one time",
						roleDispatchWorker, workerBudget-1, workerBudget, row.workerPods),
					fmt.Sprintf("role entry %q: %s = %d against roles.%s %d",
						roleDispatchWorker, fmt.Sprintf(row.workerTerms, workerDemand), workerBudget, roleDispatchWorker, workerBudget-1),
				}},
			} {
				_, err := gcp.ResolveDispatch(short.args)
				requireInputError(t, err, "connectionBudget.roles")
				for _, part := range short.want {
					require.ErrorContains(t, err, part, short.name)
				}
				m, err := runDispatchNamed(t, roleDispatchName, short.args, true)
				require.ErrorContains(t, err, short.want[0], short.name)
				require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "%s: nothing registered beyond the test's providers", short.name)
			}
		})
	}

	for _, row := range []struct {
		name     string
		previous map[string]int
		want     string
	}{
		{"a previousReplicas under the api entry's own name", map[string]int{roleDispatchName: 3}, fmt.Sprintf(previousReplicasNamesNoWorkload, roleDispatchName)},
		{"a previousReplicas under no entry's name", map[string]int{"dispatch-rooms": 3}, fmt.Sprintf(previousReplicasNamesNoWorkload, "dispatch-rooms")},
		{"a worker previousReplicas of 0", map[string]int{roleDispatchWorker: 0}, fmt.Sprintf("connectionBudget.previousReplicas.%s 0 is below 1", roleDispatchWorker)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchRoleArgs()
			args.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{
				MaxConnections:   100000,
				Roles:            map[string]int{"server": 10000, roleDispatchWorker: 10000},
				PreviousReplicas: row.previous,
			}
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, "connectionBudget.previousReplicas")
			m, err := runDispatchNamed(t, roleDispatchName, args, true)
			require.ErrorContains(t, err, row.want)
			require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
		})
	}
}

// roles takes a role beside server that the component runs no Deployment for, as the split of
// Dispatch's processes into roles gives each role a budget of its own: the render is every object
// roles.server alone renders, and the role's budget counts in the instance's check, so a block the
// two roles and the other processes fill exactly is taken and one connection more is refused,
// naming the role.
func TestTheConnectionBudgetTakesABudgetForASecondRole(t *testing.T) {
	t.Parallel()
	const otherDatabases = 165
	maxConnections := otherDatabases + 3 + 5*perPod + 100 + 3
	withWorker := func(worker int) *gcp.DispatchConnectionBudgetArgs {
		budget := exampleConnectionBudget(5*perPod, otherDatabases)
		budget.MaxConnections = maxConnections
		if worker > 0 {
			budget.Roles["worker"] = worker
		}
		return budget
	}
	alone, err := runDispatch(t, connectionBudgetArgs(2, false, withWorker(0)), true)
	require.NoError(t, err)

	args := connectionBudgetArgs(2, false, withWorker(100))
	settings, err := gcp.ResolveDispatch(args)
	require.NoError(t, err)
	require.Equal(t, 5*perPod, settings.ConnectionBudget)
	require.Equal(t, 5, settings.ConnectionProcesses)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	env := appEnv(t, m)
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_BUDGET", strconv.Itoa(5*perPod))
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_PROCESSES", "5")
	require.Equal(t, renderedObjects(alone), renderedObjects(m), "a second role renders what roles.server alone renders")

	want := fmt.Sprintf("connectionBudget's roles and other processes can hold %[1]d connections, above the instance's budget of %[2]d: "+
		"the server's new pods 2 × %[3]d + surge pods 1 × %[3]d + terminating pods 2 × %[3]d = %[4]d against roles.server %[4]d; "+
		"on the instance, roles.server %[4]d + roles.worker 101 + migration-lock-watch 1 × 1 + census 1 × 2 = %[1]d against maxConnections %[6]d − otherDatabases %[5]d − 3 reserved by PostgreSQL = %[2]d; "+
		"raise maxConnections, or lower a role's budget or another process's count or connections", 5*perPod+104, 5*perPod+103, perPod, 5*perPod, otherDatabases, maxConnections)
	_, err = gcp.ResolveDispatch(connectionBudgetArgs(2, false, withWorker(101)))
	require.EqualError(t, err, want)
	requireInputError(t, err, "connectionBudget")
	m, err = runDispatch(t, connectionBudgetArgs(2, false, withWorker(101)), true)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+want)
	require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
}

// A block the account cannot be made of is refused at preview, before anything registers, as a
// core.InputError naming the input as the schema does, roles and otherProcesses by their own
// names, with the entry in its message: roles without server, a value below 1 in maxConnections,
// in a role's budget, or in a process's count or connections, a negative otherDatabases, a role
// with no name, and a process with no kind.
func TestTheConnectionBudgetRefusesAnIncompleteBlock(t *testing.T) {
	t.Parallel()
	_, err := gcp.ResolveDispatch(connectionBudgetArgs(1, false, exampleConnectionBudget(perPod, 0)))
	require.NoError(t, err)

	const noServer = "connectionBudget.roles has no server: the server role's budget, which the app's pods are checked against and DISPATCH_CONNECTION_BUDGET renders, is required"
	for _, row := range []struct {
		name, input, want string
		edit              func(*gcp.DispatchConnectionBudgetArgs)
	}{
		{"roles without server", "connectionBudget.roles", noServer, func(b *gcp.DispatchConnectionBudgetArgs) { b.Roles = map[string]int{"worker": 100} }},
		{"no roles", "connectionBudget.roles", noServer, func(b *gcp.DispatchConnectionBudgetArgs) { b.Roles = nil }},
		{"a maxConnections of 0", "connectionBudget.maxConnections", "connectionBudget.maxConnections 0 is below 1: it is the instance's max_connections",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.MaxConnections = 0 }},
		{"a negative maxConnections", "connectionBudget.maxConnections", "connectionBudget.maxConnections -1 is below 1: it is the instance's max_connections",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.MaxConnections = -1 }},
		{"a server budget of 0", "connectionBudget.roles", "connectionBudget.roles.server 0 is below 1: a role's budget is the most connections all its processes may hold together",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.Roles["server"] = 0 }},
		{"a negative budget for a second role", "connectionBudget.roles", "connectionBudget.roles.worker -5 is below 1: a role's budget is the most connections all its processes may hold together",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.Roles["worker"] = -5 }},
		{"a role with no name", "connectionBudget.roles",
			"connectionBudget.roles has an empty role name: each key names the role in the budget's account, such as server",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.Roles[""] = 10 }},
		{"a process count of 0", "connectionBudget.otherProcesses",
			"connectionBudget.otherProcesses[1].count 0 is below 1: it is the most census processes that hold connections at one time; leave the process out when none runs",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.OtherProcesses[1].Count = 0 }},
		{"a negative process count", "connectionBudget.otherProcesses",
			"connectionBudget.otherProcesses[0].count -2 is below 1: it is the most migration-lock-watch processes that hold connections at one time; leave the process out when none runs",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.OtherProcesses[0].Count = -2 }},
		{"a process of no connections", "connectionBudget.otherProcesses",
			"connectionBudget.otherProcesses[0].connections 0 is below 1: it is the most connections one migration-lock-watch process opens; leave the process out when it opens none",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.OtherProcesses[0].Connections = 0 }},
		{"a negative otherDatabases", "connectionBudget.otherDatabases",
			"connectionBudget.otherDatabases -1 is negative: it is the connections the instance keeps for its other databases, 0 for none",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.OtherDatabases = -1 }},
		{"a process with no kind", "connectionBudget.otherProcesses",
			"connectionBudget.otherProcesses[1].kind is empty: it names the process in the budget's account, such as census",
			func(b *gcp.DispatchConnectionBudgetArgs) { b.OtherProcesses[1].Kind = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := func() *gcp.DispatchArgs {
				budget := exampleConnectionBudget(perPod, 0)
				row.edit(budget)
				return connectionBudgetArgs(1, false, budget)
			}
			_, err := gcp.ResolveDispatch(args())
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
			m, err := runDispatch(t, args(), true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
		})
	}
}

// With no connectionBudget the app's container carries neither variable and the app's pod is the
// one it always was (dispatch-pod.golden). Nothing is checked, so a roll no budget is given for,
// three replicas rolling seven pods, renders with neither too.
func TestNoConnectionBudgetRendersNeitherSetting(t *testing.T) {
	t.Parallel()
	settings, err := gcp.ResolveDispatch(dispatchArgs())
	require.NoError(t, err)
	require.Zero(t, settings.ConnectionBudget)
	require.Zero(t, settings.ConnectionProcesses)
	m, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	env := appEnv(t, m)
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_BUDGET", "")
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_PROCESSES", "")
	requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")

	m, err = runDispatch(t, connectionBudgetArgs(3, false, nil), true)
	require.NoError(t, err)
	env = appEnv(t, m)
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_BUDGET", "")
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_PROCESSES", "")
}

func TestTheConnectionBudgetKeepsBothBudgetAndBrokerAccountOnTheApp(t *testing.T) {
	t.Parallel()
	args := connectionBudgetArgs(2, false, fittingConnectionBudget(7*perPod))
	args.MigrateStep = pulumi.BoolRef(true)
	args.BrokerUrl = dispatchBrokerURL
	args.BrokerProxyUrl = dispatchBrokerProxyURL
	args.BrokerCaConfigMap = dispatchBrokerConfigMap
	account := dispatchBrokerAccount
	args.BrokerServiceAccount = &account

	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	env := appEnv(t, m)
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_BUDGET", strconv.Itoa(7*perPod))
	requireOptionalEnv(t, env, "DISPATCH_CONNECTION_PROCESSES", "7")
	requireOptionalEnv(t, env, "DISPATCH_BROKER_SERVICE_ACCOUNT", dispatchBrokerAccount)

	job := containerEnv(t, podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch"))
	requireOptionalEnv(t, job, "DISPATCH_CONNECTION_BUDGET", strconv.Itoa(7*perPod))
	requireOptionalEnv(t, job, "DISPATCH_CONNECTION_PROCESSES", "7")
	requireOptionalEnv(t, job, "DISPATCH_BROKER_SERVICE_ACCOUNT", "")
}
