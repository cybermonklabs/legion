package main

import (
	"errors"
	"fmt"
	"log/slog"
	"math/big"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type connectionBudget struct{ Budget, Processes, ConnectionsPerProcess int }

func (b connectionBudget) connections() int { return b.Processes * b.ConnectionsPerProcess }

func collectConnectionBudget(env settingValues, perProcess int, problems *settingProblems) connectionBudget {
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
	if perProcess == 0 {
		return connectionBudget{}
	}
	if processes > budget/perProcess {
		product := new(big.Int).Mul(big.NewInt(int64(processes)), big.NewInt(int64(perProcess)))
		problems.group("invalid", fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d processes at up to %d connections each may hold %s connections together, more than DISPATCH_CONNECTION_BUDGET=%d: raise the budget to at least %[3]s, or lower the processes",
			processes, perProcess, product, budget), budgetSetting, processesSetting)
		return connectionBudget{}
	}
	return connectionBudget{Budget: budget, Processes: processes, ConnectionsPerProcess: perProcess}
}

func poolDemand(set roles.Set, sizes store.PoolSizes, problems *settingProblems) int {
	err := sizes.Check(set)
	if err == nil {
		return store.ConnectionsFor(set, sizes)
	}
	var refused *store.PoolSizeError
	if errors.As(err, &refused) {
		problems.invalid(refused.Setting, err)
		return 0
	}
	for _, pool := range sizes.Settings() {
		if *pool.Size != nil {
			problems.invalid(pool.Setting, err)
		}
	}
	return 0
}

func logConnectionBudget(budget connectionBudget) {
	if budget == (connectionBudget{}) {
		slog.Info("dispatch: no connection budget is set")
		return
	}
	slog.Info("dispatch: connection budget", "budget", budget.Budget, "processes", budget.Processes,
		"connections_per_process", budget.ConnectionsPerProcess, "connections", budget.connections())
}
