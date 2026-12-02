package gcp

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"

	"github.com/sjawhar/envoy/infra/core"
)

// postgresReservedConnections is the connections PostgreSQL keeps out of max_connections from a
// login that holds no superuser: superuser_reserved_connections at its default 3, and PostgreSQL
// 16's reserved_connections at its default 0. The instance's budget for Dispatch is
// connectionBudget's maxConnections less its otherDatabases less these.
const postgresReservedConnections = 3

// dispatchServerRole is the key of connectionBudget's roles whose processes are the app
// Deployment's pods: the one key roles requires, and the budget DISPATCH_CONNECTION_BUDGET renders.
const dispatchServerRole = "server"

// dispatchConnectionBudget is connectionBudget as the app's envoy-dispatch container takes it:
// budget is roles.server, DISPATCH_CONNECTION_BUDGET, and processes the most app pods that hold
// connections at one time, DISPATCH_CONNECTION_PROCESSES. The zero value is no block, where
// neither renders; a block sets both to at least 1.
type dispatchConnectionBudget struct {
	budget, processes int
}

// connectionTerm is one kind of process in the budget's account: count processes, each opening up
// to connections.
type connectionTerm struct {
	kind               string
	count, connections int
}

// held is the most connections the term's processes hold together, exact at any count: a product
// taken in int wraps past math.MaxInt and could fall under the budget it passes.
func (t connectionTerm) held() *big.Int {
	return new(big.Int).Mul(big.NewInt(int64(t.count)), big.NewInt(int64(t.connections)))
}

// String is the term as the account writes it: its kind, its count and its connections.
func (t connectionTerm) String() string {
	return fmt.Sprintf("%s %d × %d", t.kind, t.count, t.connections)
}

// dispatchServerProcesses are the app pods that can hold connections at one time, by kind, at
// dispatchConnectionsPerPod each, for the update rule the app Deployment renders with: the
// strategy its replica count gives it (dispatchStrategyFor), or the writer hold's
// (heldReplacement) under replaceUnderHold. A rolling update runs the replicas new pods and the
// maxSurge pods above them, while up to as many old pods as the replicas are still in their grace
// period, each holding its connections until its server stops; maxUnavailable lets an old pod go
// sooner, never more of them. A Recreate roll starts no new pod until every old pod has gone, so
// it runs the replicas pods alone.
func dispatchServerProcesses(replicas int, replaceUnderHold bool) []connectionTerm {
	strategy := dispatchStrategyFor(replicas)
	if replaceUnderHold {
		// heldReplacement annotates the metadata it is given; only the strategy it returns is
		// read here.
		strategy = heldReplacement(&metav1.ObjectMetaArgs{})
	}
	rolling := strategy.rollingUpdate
	if rolling == nil {
		return []connectionTerm{{"pods", replicas, dispatchConnectionsPerPod}}
	}
	return []connectionTerm{
		{"new pods", replicas, dispatchConnectionsPerPod},
		{"surge pods", rolling.maxSurge, dispatchConnectionsPerPod},
		{"terminating pods", replicas, dispatchConnectionsPerPod},
	}
}

// newDispatchConnectionBudget resolves connectionBudget for the app's replicas and update rule, as
// newDispatchSettings resolved them: the zero value, rendering nothing and checking nothing, when
// the block is unset. A block refuseDispatchConnectionBudget refuses is refused first. Then two
// checks, each a core.InputError whose message carries the whole account: the server's pods
// (dispatchServerProcesses) passing roles.server, which names connectionBudget.roles; and every
// role's budget with every other process's count times its connections passing the instance's
// budget, maxConnections less otherDatabases less postgresReservedConnections, which names
// connectionBudget. The instance counts each role at its budget, the most its processes may hold,
// so a role the component runs no Deployment for counts there alone. Each sum is exact (held), so
// no value wraps past a budget.
func newDispatchConnectionBudget(args *DispatchArgs, replicas int, replaceUnderHold bool) (dispatchConnectionBudget, error) {
	b := args.ConnectionBudget
	if b == nil {
		return dispatchConnectionBudget{}, nil
	}
	if err := refuseDispatchConnectionBudget(b); err != nil {
		return dispatchConnectionBudget{}, err
	}
	server := dispatchServerProcesses(replicas, replaceUnderHold)
	processes, serverHeld := new(big.Int), new(big.Int)
	serverTerms := make([]string, len(server))
	for i, term := range server {
		processes.Add(processes, big.NewInt(int64(term.count)))
		serverHeld.Add(serverHeld, term.held())
		serverTerms[i] = term.String()
	}
	instanceHeld := new(big.Int)
	var instanceTerms []string
	for _, role := range dispatchConnectionRoles(b.Roles) {
		instanceHeld.Add(instanceHeld, big.NewInt(int64(b.Roles[role])))
		instanceTerms = append(instanceTerms, fmt.Sprintf("roles.%s %d", role, b.Roles[role]))
	}
	for _, process := range b.OtherProcesses {
		term := connectionTerm{process.Kind, process.Count, process.Connections}
		instanceHeld.Add(instanceHeld, term.held())
		instanceTerms = append(instanceTerms, term.String())
	}
	instanceBudget := new(big.Int).Sub(big.NewInt(int64(b.MaxConnections)), big.NewInt(int64(b.OtherDatabases)))
	instanceBudget.Sub(instanceBudget, big.NewInt(postgresReservedConnections))
	serverBudget := b.Roles[dispatchServerRole]
	account := fmt.Sprintf("the server's %s = %d against roles.server %d; on the instance, %s = %d against maxConnections %d − otherDatabases %d − %d reserved by PostgreSQL = %d",
		strings.Join(serverTerms, " + "), serverHeld, serverBudget, strings.Join(instanceTerms, " + "), instanceHeld,
		b.MaxConnections, b.OtherDatabases, postgresReservedConnections, instanceBudget)
	if serverHeld.Cmp(big.NewInt(int64(serverBudget))) > 0 {
		return dispatchConnectionBudget{}, core.InputErrorf("connectionBudget.roles",
			"connectionBudget.roles.server %d is under the %d connections the server's pods can hold at one time: %s; raise roles.server to at least %d",
			serverBudget, serverHeld, account, serverHeld)
	}
	if instanceHeld.Cmp(instanceBudget) > 0 {
		return dispatchConnectionBudget{}, core.InputErrorf("connectionBudget",
			"connectionBudget's roles and other processes can hold %d connections, above the instance's budget of %d: %s; raise maxConnections, or lower a role's budget or another process's count or connections",
			instanceHeld, instanceBudget, account)
	}
	// processes is at most serverHeld, which roles.server, an int, holds.
	return dispatchConnectionBudget{budget: serverBudget, processes: int(processes.Int64())}, nil
}

// refuseDispatchConnectionBudget refuses a block whose account cannot be made: a maxConnections
// below 1, which no instance runs with; a negative otherDatabases; roles without server, whose
// budget the app's pods are checked against and DISPATCH_CONNECTION_BUDGET renders; a role's
// budget below 1; and a process with no kind, which the account could not name, or with a count
// or connections below 1, which would count nothing. Each refusal is a core.InputError naming the
// input as the schema does, roles and otherProcesses by their own names, and its message names
// the entry. dispatchSeededInput has refused a seed in a role's name or a kind already, so a
// refusal may quote one.
func refuseDispatchConnectionBudget(b *DispatchConnectionBudgetArgs) error {
	if b.MaxConnections < 1 {
		return core.InputErrorf("connectionBudget.maxConnections", "connectionBudget.maxConnections %d is below 1: it is the instance's max_connections", b.MaxConnections)
	}
	if b.OtherDatabases < 0 {
		return core.InputErrorf("connectionBudget.otherDatabases", "connectionBudget.otherDatabases %d is negative: it is the connections the instance keeps for its other databases, 0 for none", b.OtherDatabases)
	}
	if _, ok := b.Roles[dispatchServerRole]; !ok {
		return core.InputErrorf("connectionBudget.roles", "connectionBudget.roles has no server: the server role's budget, which the app's pods are checked against and DISPATCH_CONNECTION_BUDGET renders, is required")
	}
	for _, role := range dispatchConnectionRoles(b.Roles) {
		if budget := b.Roles[role]; budget < 1 {
			return core.InputErrorf("connectionBudget.roles", "connectionBudget.roles.%s %d is below 1: a role's budget is the most connections all its processes may hold together", role, budget)
		}
	}
	for i, process := range b.OtherProcesses {
		switch {
		case process.Kind == "":
			return core.InputErrorf("connectionBudget.otherProcesses", "connectionBudget.otherProcesses[%d].kind is empty: it names the process in the budget's account, such as census", i)
		case process.Count < 1:
			return core.InputErrorf("connectionBudget.otherProcesses", "connectionBudget.otherProcesses[%d].count %d is below 1: it is the most %s processes that hold connections at one time; leave the process out when none runs",
				i, process.Count, process.Kind)
		case process.Connections < 1:
			return core.InputErrorf("connectionBudget.otherProcesses", "connectionBudget.otherProcesses[%d].connections %d is below 1: it is the most connections one %s process opens; leave the process out when it opens none",
				i, process.Connections, process.Kind)
		}
	}
	return nil
}

// dispatchConnectionRoles are the names of roles, which holds server, in the order the account
// lists them: server first, then every other role by name, so a refusal reads the same on every
// run.
func dispatchConnectionRoles(roles map[string]int) []string {
	names := []string{dispatchServerRole}
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		if name != dispatchServerRole {
			names = append(names, name)
		}
	}
	return names
}

// dispatchConnectionBudgetSeedFields are the block's plain strings by their input paths, for
// dispatchSeededInput, none without the block: each role's name, by roles alone, since a path
// naming the role would quote the seed, and each process's kind. Both reach the budget's account.
func dispatchConnectionBudgetSeedFields(b *DispatchConnectionBudgetArgs) []struct{ path, value string } {
	if b == nil {
		return nil
	}
	var fields []struct{ path, value string }
	for _, role := range slices.Sorted(maps.Keys(b.Roles)) {
		fields = append(fields, struct{ path, value string }{"connectionBudget.roles", role})
	}
	for i, process := range b.OtherProcesses {
		fields = append(fields, struct{ path, value string }{fmt.Sprintf("connectionBudget.otherProcesses[%d].kind", i), process.Kind})
	}
	return fields
}
