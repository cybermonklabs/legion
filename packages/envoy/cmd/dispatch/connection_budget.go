package main

import (
	"fmt"
	"log/slog"
	"math/big"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// connectionBudget is DISPATCH_CONNECTION_BUDGET and DISPATCH_CONNECTION_PROCESSES as the boot
// takes them: Budget, the most connections to Postgres that the processes of one role entry
// may hold together, and Processes, the most of those processes that hold connections at one time.
// ConnectionsPerProcess is their demand at the configured pool sizes. The zero value is no budget.
type connectionBudget struct{ Budget, Processes, ConnectionsPerProcess int }

// connections is the total demand. resolveConnectionBudget only returns a checked budget,
// so this product fits in int.
func (b connectionBudget) connections() int { return b.Processes * b.ConnectionsPerProcess }

// resolveConnectionBudget reads the pair, each a positive integer (positiveSetting). Neither set is
// no budget. One set alone refuses, naming the other, since a budget with no process count, or a
// count with no budget, cannot be checked. Both set refuses when the process count times
// the demand of one process is above the budget, naming the budget, the processes, the
// connections per process and their product.
// resolveBootConfig runs it before anything connects, so a refused process opens no connection.
func resolveConnectionBudget(env settingValues, set roles.Set, sizes store.PoolSizes) (connectionBudget, error) {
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
		return connectionBudget{}, fmt.Errorf("DISPATCH_CONNECTION_BUDGET=%d is set without DISPATCH_CONNECTION_PROCESSES, the most processes of the same role entry that hold connections at one time, which the budget is checked against: set both, or neither", budget)
	case budget == 0:
		return connectionBudget{}, fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d is set without DISPATCH_CONNECTION_BUDGET, the most connections those processes may hold together, which they are checked against: set both, or neither", processes)
	}
	// Check the sizes before summing them: an invalid size could make the sum overflow.
	if err := sizes.Check(set); err != nil {
		return connectionBudget{}, err
	}
	perProcess := store.ConnectionsFor(set, sizes)
	// Compare by division so the product cannot wrap past the budget.
	if processes > budget/perProcess {
		product := new(big.Int).Mul(big.NewInt(int64(processes)), big.NewInt(int64(perProcess)))
		return connectionBudget{}, fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d processes at up to %d connections each may hold %s connections together, more than DISPATCH_CONNECTION_BUDGET=%d: raise the budget to at least %[3]s, or lower the processes",
			processes, perProcess, product, budget)
	}
	return connectionBudget{Budget: budget, Processes: processes, ConnectionsPerProcess: perProcess}, nil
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
		"connections_per_process", budget.ConnectionsPerProcess, "connections", budget.connections())
}
