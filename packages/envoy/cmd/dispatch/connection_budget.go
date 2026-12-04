package main

import (
	"fmt"
	"log/slog"
	"math/big"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// connectionBudget is DISPATCH_CONNECTION_BUDGET and DISPATCH_CONNECTION_PROCESSES as the boot
// takes them: Budget, the most connections to Postgres that every server process of the
// deployment may hold together, and Processes, the most of those processes that hold connections
// at one time, the old pods of a rolling update still in their grace period among them. The zero
// value is neither set: no budget, which the boot logs and starts with.
type connectionBudget struct{ Budget, Processes int }

// connections is the most connections the processes hold together, each at its ceiling
// (store.ConnectionsPerProcess). resolveConnectionBudget answers only a budget that holds it.
func (b connectionBudget) connections() int { return b.Processes * store.ConnectionsPerProcess }

// resolveConnectionBudget reads the pair, each a positive integer (positiveSetting). Neither set is
// no budget. One set alone refuses, naming the other, since a budget with no process count, or a
// count with no budget, cannot be checked. Both set refuses when the processes, each opening
// store.ConnectionsPerProcess at its ceiling, would hold more than the budget, naming the budget,
// the processes, the connections of one process and their product. It checks the configured worst
// case rather than the connections open now, because the worst case is what reaches the
// database's max_connections while a release rolls. resolveBootConfig runs it before anything
// connects, so a refused process opens no connection.
func resolveConnectionBudget(env settingValues) (connectionBudget, error) {
	budget, err := positiveSetting(env, "DISPATCH_CONNECTION_BUDGET")
	if err != nil {
		return connectionBudget{}, err
	}
	processes, err := positiveSetting(env, "DISPATCH_CONNECTION_PROCESSES")
	if err != nil {
		return connectionBudget{}, err
	}
	switch {
	case budget == 0 && processes == 0:
		return connectionBudget{}, nil
	case processes == 0:
		return connectionBudget{}, fmt.Errorf("DISPATCH_CONNECTION_BUDGET=%d is set without DISPATCH_CONNECTION_PROCESSES, the most server processes that hold connections at one time, which the budget is checked against: set both, or neither", budget)
	case budget == 0:
		return connectionBudget{}, fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d is set without DISPATCH_CONNECTION_BUDGET, the most connections those processes may hold together, which they are checked against: set both, or neither", processes)
	}
	// Compared by division, which holds exactly when the product does: a product taken in int
	// wraps for a count past math.MaxInt / store.ConnectionsPerProcess and could fall below the
	// budget.
	if processes > budget/store.ConnectionsPerProcess {
		product := new(big.Int).Mul(big.NewInt(int64(processes)), big.NewInt(store.ConnectionsPerProcess))
		return connectionBudget{}, fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d processes at up to %d connections each (store.ConnectionsPerProcess) may hold %s connections together, more than DISPATCH_CONNECTION_BUDGET=%d: raise the budget to at least %[3]s, or lower the processes",
			processes, store.ConnectionsPerProcess, product, budget)
	}
	return connectionBudget{Budget: budget, Processes: processes}, nil
}

// logConnectionBudget logs, once at start, the budget the boot checked: the budget, the processes,
// the connections of one process and their product, which a reader of the start line holds
// against the database's connections; with neither setting, that no budget is set.
func logConnectionBudget(budget connectionBudget) {
	if budget == (connectionBudget{}) {
		slog.Info("dispatch: no connection budget is set")
		return
	}
	slog.Info("dispatch: connection budget", "budget", budget.Budget, "processes", budget.Processes,
		"connections_per_process", store.ConnectionsPerProcess, "connections", budget.connections())
}
