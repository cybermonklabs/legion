package gcp

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const postgresReservedConnections = 3

const dispatchServerRole = "server"

type dispatchConnectionBudget struct {
	budget, processes int
}

type connectionTerm struct {
	kind               string
	count, connections int
}

func (t connectionTerm) held() *big.Int {
	return new(big.Int).Mul(big.NewInt(int64(t.count)), big.NewInt(int64(t.connections)))
}

// String is the term as the account writes it: its kind, its count and its connections.
func (t connectionTerm) String() string {
	return fmt.Sprintf("%s %d × %d", t.kind, t.count, t.connections)
}

const dispatchMigrateJobs = 2

func dispatchServerProcesses(replicas, previous int, replaceUnderHold bool, migrateJobConnections int) []connectionTerm {
	strategy := dispatchStrategyFor(replicas)
	if replaceUnderHold {
		strategy = heldReplacementStrategy
	}
	pods := max(previous, replicas)
	var terms []connectionTerm
	if rolling := strategy.rollingUpdate; rolling == nil {
		terms = []connectionTerm{{"pods", pods, dispatchConnectionsPerPod}}
	} else {
		terms = []connectionTerm{
			{"new pods", replicas, dispatchConnectionsPerPod},
			{"surge pods", rolling.maxSurge, dispatchConnectionsPerPod},
			{"terminating pods", pods, dispatchConnectionsPerPod},
		}
	}
	if migrateJobConnections > 0 {
		terms = append(terms, connectionTerm{"migrate Jobs", dispatchMigrateJobs, migrateJobConnections})
	}
	return terms
}

func newDispatchConnectionBudget(args *DispatchArgs, replicas int, replaceUnderHold bool, migrateJobConnections int) (dispatchConnectionBudget, error) {
	b := args.ConnectionBudget
	if b == nil {
		return dispatchConnectionBudget{}, nil
	}
	if err := refuseDispatchConnectionBudget(b); err != nil {
		return dispatchConnectionBudget{}, err
	}
	previous := replicas
	if b.PreviousReplicas != nil {
		previous = *b.PreviousReplicas
	}
	server := dispatchServerProcesses(replicas, previous, replaceUnderHold, migrateJobConnections)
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
	return dispatchConnectionBudget{budget: serverBudget, processes: int(processes.Int64())}, nil
}

func refuseDispatchConnectionBudget(b *DispatchConnectionBudgetArgs) error {
	if b.MaxConnections < 1 {
		return core.InputErrorf("connectionBudget.maxConnections", "connectionBudget.maxConnections %d is below 1: it is the instance's max_connections", b.MaxConnections)
	}
	if b.OtherDatabases < 0 {
		return core.InputErrorf("connectionBudget.otherDatabases", "connectionBudget.otherDatabases %d is negative: it is the connections the instance keeps for its other databases, 0 for none", b.OtherDatabases)
	}
	if b.PreviousReplicas != nil && *b.PreviousReplicas < 1 {
		return core.InputErrorf("connectionBudget.previousReplicas", "connectionBudget.previousReplicas %d is below 1: it is the replicas that an apply lowering replicas lowers from; leave it unset when the apply does not lower replicas", *b.PreviousReplicas)
	}
	if _, ok := b.Roles[dispatchServerRole]; !ok {
		return core.InputErrorf("connectionBudget.roles", "connectionBudget.roles has no server: the server role's budget, which the app's pods are checked against and DISPATCH_CONNECTION_BUDGET renders, is required")
	}
	for _, role := range dispatchConnectionRoles(b.Roles) {
		switch {
		case role == "":
			return core.InputErrorf("connectionBudget.roles", "connectionBudget.roles has an empty role name: each key names the role in the budget's account, such as server")
		case b.Roles[role] < 1:
			return core.InputErrorf("connectionBudget.roles", "connectionBudget.roles.%s %d is below 1: a role's budget is the most connections all its processes may hold together", role, b.Roles[role])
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

func dispatchConnectionRoles(roles map[string]int) []string {
	names := []string{dispatchServerRole}
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		if name != dispatchServerRole {
			names = append(names, name)
		}
	}
	return names
}
