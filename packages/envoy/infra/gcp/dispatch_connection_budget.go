package gcp

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

// postgresReservedConnections is the connections PostgreSQL keeps out of max_connections from a
// login that holds no superuser: superuser_reserved_connections at its default 3, and PostgreSQL
// 16's reserved_connections at its default 0. The instance's budget for Dispatch is
// connectionBudget's maxConnections less its otherDatabases less these.
const postgresReservedConnections = 3

// dispatchServerRole is the budget key for the API Deployment, or the single Deployment
// when roles are unset.
const dispatchServerRole = "server"

// dispatchConnectionBudget is the checked DISPATCH_CONNECTION_BUDGET and
// DISPATCH_CONNECTION_PROCESSES for one Deployment: its processes are its peak pods and, for the
// entry that runs api with migrateStep, the migrate Job beside them. A zero value renders neither.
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

func (t dispatchRoleConnectionTerm) budgetKey(hostname string) string {
	// The API entry is always named after the hostname; the default app is too.
	if t.Name == hostname {
		return dispatchServerRole
	}
	return t.Name
}

// held is the most connections the term's pods and its migrate Job hold together, exact at any
// pod count, so no demand wraps under the budget it is checked against.
func (t dispatchRoleConnectionTerm) held() *big.Int {
	held := new(big.Int).Mul(new(big.Int).SetUint64(t.PodsAtOneTime), big.NewInt(int64(t.ConnectionsPerPod)))
	return held.Add(held, big.NewInt(int64(t.MigrateJobConnections)))
}

// newDispatchConnectionBudget checks the peak demand of each Deployment, with the migrate Job in
// the budget of the entry that runs api, against its role budget, and all role budgets and other
// processes against the instance's available connections.
// The result, indexed by Deployment name, supplies the two settings its container renders.
func newDispatchConnectionBudget(b *DispatchConnectionBudgetArgs, s dispatchSettings) (map[string]dispatchConnectionBudget, error) {
	if b == nil {
		return nil, nil
	}
	legacy := len(s.roles) == 0
	if err := refuseDispatchConnectionBudget(b, legacy); err != nil {
		return nil, err
	}
	var instanceHeld, value big.Int
	for _, budget := range b.Roles {
		instanceHeld.Add(&instanceHeld, value.SetInt64(int64(budget)))
	}
	for _, process := range b.OtherProcesses {
		term := connectionTerm{process.Kind, process.Count, process.Connections}
		instanceHeld.Add(&instanceHeld, term.held())
	}
	instanceBudget := new(big.Int).Sub(big.NewInt(int64(b.MaxConnections)), big.NewInt(int64(b.OtherDatabases)))
	instanceBudget.Sub(instanceBudget, big.NewInt(postgresReservedConnections))
	account := func() string {
		return dispatchConnectionBudgetAccount(b, s, &instanceHeld, instanceBudget)
	}

	budgets := make(map[string]dispatchConnectionBudget, max(1, len(s.roles)))
	for term := range dispatchRoleConnectionTerms(s) {
		key := term.budgetKey(s.hostname)
		if key == dispatchServerRole && term.Name != s.hostname {
			return nil, core.InputErrorf("connectionBudget.roles", "role entry %q cannot use connectionBudget.roles.server: that key is reserved for the api entry %q",
				term.Name, s.hostname)
		}
		budget, ok := b.Roles[key]
		if !ok {
			return nil, core.InputErrorf("connectionBudget.roles", "connectionBudget.roles.%s is required for role entry %q", key, term.Name)
		}
		if held := term.held(); held.Cmp(big.NewInt(int64(budget))) > 0 {
			if legacy {
				return nil, core.InputErrorf("connectionBudget.roles",
					"connectionBudget.roles.server %d is under the %d connections the server's pods can hold at one time: %s; raise roles.server to at least %d",
					budget, held, account(), held)
			}
			processes := fmt.Sprintf("%d pods", term.PodsAtOneTime)
			if term.MigrateJobConnections > 0 {
				processes += " and the migrate Job"
			}
			return nil, core.InputErrorf("connectionBudget.roles",
				"connectionBudget.roles.%s %d is under the %d connections role entry %q can hold with %s at one time: %s; raise roles.%s to at least %d",
				key, budget, held, term.Name, processes, account(), key, held)
		}
		// The process count fits in int because its demand fits in budget.
		processes := int(term.PodsAtOneTime)
		if term.MigrateJobConnections > 0 {
			processes++
		}
		budgets[term.Name] = dispatchConnectionBudget{budget: budget, processes: processes}
	}
	if instanceHeld.Cmp(instanceBudget) > 0 {
		return nil, core.InputErrorf("connectionBudget",
			"connectionBudget's roles and other processes can hold %d connections, above the instance's budget of %d: %s; raise maxConnections, or lower a role's budget or another process's count or connections",
			&instanceHeld, instanceBudget, account())
	}
	return budgets, nil
}

func dispatchConnectionBudgetAccount(b *DispatchConnectionBudgetArgs, s dispatchSettings, instanceHeld, instanceBudget *big.Int) string {
	var workloads []string
	for term := range dispatchRoleConnectionTerms(s) {
		key := term.budgetKey(s.hostname)
		var migrateJob string
		if term.MigrateJobConnections > 0 {
			migrateJob = " + " + connectionTerm{"migrate Job", 1, term.MigrateJobConnections}.String()
		}
		if len(s.roles) == 0 {
			pods := dispatchRolePods(s.replicas, s.replicas, dispatchDefaultMaxSurge, s.replaceUnderHold)
			var terms string
			if pods.rolling == nil {
				terms = connectionTerm{"pods", pods.replicas, term.ConnectionsPerPod}.String()
			} else {
				terms = fmt.Sprintf("new pods %[1]d × %[3]d + surge pods %[2]d × %[3]d + terminating pods %[1]d × %[3]d",
					pods.replicas, pods.rolling.maxSurge, term.ConnectionsPerPod)
			}
			workloads = append(workloads, fmt.Sprintf("the server's %s%s = %d against roles.server %d", terms, migrateJob, term.held(), b.Roles[key]))
			continue
		}
		workload := fmt.Sprintf("role entry %q: %d pods × %d connections%s = %d", term.Name, term.PodsAtOneTime, term.ConnectionsPerPod, migrateJob, term.held())
		if budget, ok := b.Roles[key]; ok {
			workload += fmt.Sprintf(" against roles.%s %d", key, budget)
		} else {
			workload += fmt.Sprintf(" with no roles.%s budget", key)
		}
		workloads = append(workloads, workload)
	}
	instanceTerms := make([]string, 0, len(b.Roles)+len(b.OtherProcesses))
	for _, role := range dispatchConnectionRoles(b.Roles) {
		instanceTerms = append(instanceTerms, fmt.Sprintf("roles.%s %d", role, b.Roles[role]))
	}
	for _, process := range b.OtherProcesses {
		term := connectionTerm{process.Kind, process.Count, process.Connections}
		instanceTerms = append(instanceTerms, term.String())
	}
	return fmt.Sprintf("%s; on the instance, %s = %d against maxConnections %d − otherDatabases %d − %d reserved by PostgreSQL = %d",
		strings.Join(workloads, "; "), strings.Join(instanceTerms, " + "), instanceHeld,
		b.MaxConnections, b.OtherDatabases, postgresReservedConnections, instanceBudget)
}

// refuseDispatchConnectionBudget checks the ranges and names in the budget. With legacy (no roles
// input), it also refuses a missing server budget here.
// dispatchSeededInput has already refused a seed in a role's name or a process kind.
func refuseDispatchConnectionBudget(b *DispatchConnectionBudgetArgs, legacy bool) error {
	if b.MaxConnections < 1 {
		return core.InputErrorf("connectionBudget.maxConnections", "connectionBudget.maxConnections %d is below 1: it is the instance's max_connections", b.MaxConnections)
	}
	if b.OtherDatabases < 0 {
		return core.InputErrorf("connectionBudget.otherDatabases", "connectionBudget.otherDatabases %d is negative: it is the connections the instance keeps for its other databases, 0 for none", b.OtherDatabases)
	}
	if _, ok := b.Roles[dispatchServerRole]; legacy && !ok {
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

// dispatchConnectionRoles lists server first if present, then every other role by name,
// so a refusal reads the same on every run.
func dispatchConnectionRoles(roles map[string]int) []string {
	names := make([]string, 0, len(roles))
	if _, ok := roles[dispatchServerRole]; ok {
		names = append(names, dispatchServerRole)
	}
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		if name != dispatchServerRole {
			names = append(names, name)
		}
	}
	return names
}
