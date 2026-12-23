package main

import (
	"errors"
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

// connections is the total demand. collectConnectionBudget answers only a checked budget, so this
// product fits in int.
func (b connectionBudget) connections() int { return b.Processes * b.ConnectionsPerProcess }

// collectConnectionBudget reads the pair, each a positive integer (positiveSetting), and adds each
// refusal to problems under the setting it names. Neither set is no budget. One set alone refuses
// the other as required, since a budget with no process count, or a count with no budget, cannot be
// checked. Both set refuses a pool size the roles do not allow (store.PoolSizes.Check), under that
// size's setting, and refuses both when the process count times the demand of one process at the
// sizes in force is above the budget, naming the budget, the processes, the connections per
// process and their product. resolveBootConfig runs it before anything connects, so a refused
// process opens no connection. A refused pair answers no budget.
func collectConnectionBudget(env settingValues, set roles.Set, sizes store.PoolSizes, problems *settingProblems) connectionBudget {
	const budgetSetting, processesSetting = "DISPATCH_CONNECTION_BUDGET", "DISPATCH_CONNECTION_PROCESSES"
	budget, err := positiveSetting(env, budgetSetting)
	problems.invalid(budgetSetting, err)
	processes, err := positiveSetting(env, processesSetting)
	problems.invalid(processesSetting, err)
	if problems.has(budgetSetting, processesSetting) {
		return connectionBudget{}
	}
	switch {
	case budget == 0 && processes == 0:
		return connectionBudget{}
	case processes == 0:
		problems.add(processesSetting, "required", fmt.Errorf("DISPATCH_CONNECTION_BUDGET=%d is set without DISPATCH_CONNECTION_PROCESSES, the most processes of the same role entry that hold connections at one time, which the budget is checked against: set both, or neither", budget))
		return connectionBudget{}
	case budget == 0:
		problems.add(budgetSetting, "required", fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d is set without DISPATCH_CONNECTION_BUDGET, the most connections those processes may hold together, which they are checked against: set both, or neither", processes))
		return connectionBudget{}
	}
	// Check the sizes before summing them: an invalid size could make the sum overflow.
	if err := sizes.Check(set); err != nil {
		var refused *store.PoolSizeError
		if errors.As(err, &refused) {
			problems.invalid(refused.Setting, err)
		} else {
			problems.group("invalid", err, budgetSetting, processesSetting)
		}
		return connectionBudget{}
	}
	perProcess := store.ConnectionsFor(set, sizes)
	// Compared by division, which holds exactly when the product does: a product taken in int
	// wraps for a count past math.MaxInt / perProcess and could fall below the budget.
	if processes > budget/perProcess {
		product := new(big.Int).Mul(big.NewInt(int64(processes)), big.NewInt(int64(perProcess)))
		problems.group("invalid", fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d processes at up to %d connections each may hold %s connections together, more than DISPATCH_CONNECTION_BUDGET=%d: raise the budget to at least %[3]s, or lower the processes",
			processes, perProcess, product, budget), budgetSetting, processesSetting)
		return connectionBudget{}
	}
	return connectionBudget{Budget: budget, Processes: processes, ConnectionsPerProcess: perProcess}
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
