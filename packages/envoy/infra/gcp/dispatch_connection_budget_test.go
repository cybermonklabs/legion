package gcp_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const perPod = gcp.DispatchConnectionsPerPod

func exampleConnectionBudget(server, otherDatabases int) *gcp.DispatchConnectionBudgetArgs {
	return &gcp.DispatchConnectionBudgetArgs{
		MaxConnections: 800,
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
			budget := exampleConnectionBudget(server, 800-3-(server+1+2))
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
	fits := 800 - 3 - (5*perPod + 3)
	for _, row := range []struct {
		name, input string
		budget      *gcp.DispatchConnectionBudgetArgs
		want        string
	}{
		{"a server budget that holds the pods but the terminating ones", "connectionBudget.roles", exampleConnectionBudget(3*perPod, fits),
			fmt.Sprintf("connectionBudget.roles.server %[1]d is under the %[2]d connections the server's pods can hold at one time: %[3]s against roles.server %[1]d; "+
				"on the instance, roles.server %[1]d + migration-lock-watch 1 × 1 + census 1 × 2 = %[4]d against maxConnections 800 − otherDatabases %[5]d − 3 reserved by PostgreSQL = %[6]d; "+
				"raise roles.server to at least %[2]d", 3*perPod, 5*perPod, server, 3*perPod+3, fits, 5*perPod+3)},
		{"roles and other processes one connection over the instance's budget", "connectionBudget", exampleConnectionBudget(5*perPod, fits+1),
			fmt.Sprintf("connectionBudget's roles and other processes can hold %[1]d connections, above the instance's budget of %[2]d: %[3]s against roles.server %[4]d; "+
				"on the instance, roles.server %[4]d + migration-lock-watch 1 × 1 + census 1 × 2 = %[1]d against maxConnections 800 − otherDatabases %[5]d − 3 reserved by PostgreSQL = %[2]d; "+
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
		args.MigrateStep = migrateStep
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

// previousReplicas is the replicas that an apply lowering replicas lowers from, and the roll
// counts the old pods in their grace period at the larger of the two. Rolled from three replicas
// to two, the two new pods, the surge pod and the three old pods hold connections at one time, 6:
// a roles.server of five pods is refused, naming the three terminating pods and the least
// roles.server that fits, and that one is taken; the control is the same block without
// previousReplicas, which counts two old pods and is taken with 5. Recreated from two replicas to
// one with migrateStep, the two old pods and the two migrate Jobs are 4: three pods' roles.server
// is refused, naming both terms; without previousReplicas it is taken with 3. A previousReplicas
// below replicas renders exactly what no previousReplicas renders, and one below 1 is refused
// before anything registers, naming the field.
func TestTheConnectionBudgetCountsTheOldPodsOfAScaleDown(t *testing.T) {
	t.Parallel()
	args := func(replicas, server int, previous *int, migrateStep bool) *gcp.DispatchArgs {
		budget := fittingConnectionBudget(server)
		budget.PreviousReplicas = previous
		args := connectionBudgetArgs(replicas, false, budget)
		args.MigrateStep = migrateStep
		return args
	}

	t.Run("rolled from three replicas to two", func(t *testing.T) {
		t.Parallel()
		_, err := gcp.ResolveDispatch(args(2, 5*perPod, pulumi.IntRef(3), false))
		require.ErrorContains(t, err, fmt.Sprintf("connectionBudget.roles.server %[1]d is under the %[2]d connections the server's pods can hold at one time: "+
			"the server's new pods 2 × %[3]d + surge pods 1 × %[3]d + terminating pods 3 × %[3]d = %[2]d against roles.server %[1]d;",
			5*perPod, 6*perPod, perPod))
		require.ErrorContains(t, err, fmt.Sprintf("raise roles.server to at least %d", 6*perPod))
		requireInputError(t, err, "connectionBudget.roles")

		settings, err := gcp.ResolveDispatch(args(2, 6*perPod, pulumi.IntRef(3), false))
		require.NoError(t, err, "roles.server holds the three old pods")
		require.Equal(t, 6, settings.ConnectionProcesses)
		m, err := runDispatch(t, args(2, 6*perPod, pulumi.IntRef(3), false), true)
		require.NoError(t, err)
		requireOptionalEnv(t, appEnv(t, m), "DISPATCH_CONNECTION_PROCESSES", "6")

		settings, err = gcp.ResolveDispatch(args(2, 5*perPod, nil, false))
		require.NoError(t, err, "without previousReplicas the roll counts two old pods")
		require.Equal(t, 5, settings.ConnectionProcesses)
	})

	t.Run("recreated from two replicas to one with migrateStep", func(t *testing.T) {
		t.Parallel()
		_, err := gcp.ResolveDispatch(args(1, 3*perPod, pulumi.IntRef(2), true))
		require.ErrorContains(t, err, fmt.Sprintf("connectionBudget.roles.server %[1]d is under the %[2]d connections the server's pods can hold at one time: "+
			"the server's pods 2 × %[3]d + migrate Jobs 2 × %[3]d = %[2]d against roles.server %[1]d;",
			3*perPod, 4*perPod, perPod))
		requireInputError(t, err, "connectionBudget.roles")

		settings, err := gcp.ResolveDispatch(args(1, 4*perPod, pulumi.IntRef(2), true))
		require.NoError(t, err, "roles.server holds the two old pods and the two migrate Jobs")
		require.Equal(t, 4, settings.ConnectionProcesses)

		settings, err = gcp.ResolveDispatch(args(1, 3*perPod, nil, true))
		require.NoError(t, err, "without previousReplicas one pod and the two migrate Jobs fill roles.server")
		require.Equal(t, 3, settings.ConnectionProcesses)
	})

	t.Run("rolled from two replicas to three", func(t *testing.T) {
		t.Parallel()
		unset, err := runDispatch(t, args(3, 7*perPod, nil, false), true)
		require.NoError(t, err)
		m, err := runDispatch(t, args(3, 7*perPod, pulumi.IntRef(2), false), true)
		require.NoError(t, err)
		require.Equal(t, renderedObjects(unset), renderedObjects(m), "a scale-up renders what no previousReplicas renders")
		requireOptionalEnv(t, appEnv(t, m), "DISPATCH_CONNECTION_PROCESSES", "7")
	})

	t.Run("a previousReplicas of 0", func(t *testing.T) {
		t.Parallel()
		const want = "connectionBudget.previousReplicas 0 is below 1"
		_, err := gcp.ResolveDispatch(args(2, 5*perPod, pulumi.IntRef(0), false))
		require.ErrorContains(t, err, want)
		requireInputError(t, err, "connectionBudget.previousReplicas")
		m, err := runDispatch(t, args(2, 5*perPod, pulumi.IntRef(0), false), true)
		require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+want)
		require.ElementsMatch(t, dispatchProvidersOnly, m.Types(), "nothing registered beyond the test's providers")
	})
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
	args.MigrateStep = true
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
	requireOptionalEnv(t, job, "DISPATCH_CONNECTION_BUDGET", "")
	requireOptionalEnv(t, job, "DISPATCH_CONNECTION_PROCESSES", "")
	requireOptionalEnv(t, job, "DISPATCH_BROKER_SERVICE_ACCOUNT", "")
}
