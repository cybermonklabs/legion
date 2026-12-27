package main

import (
	"fmt"
	"log/slog"
	"math/big"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type connectionBudget struct{ Budget, Processes int }

func (b connectionBudget) connections() int { return b.Processes * store.ConnectionsPerProcess }

func collectConnectionBudget(env settingValues, problems *settingProblems) connectionBudget {
	const budgetSetting, processesSetting = "DISPATCH_CONNECTION_BUDGET", "DISPATCH_CONNECTION_PROCESSES"
	budgetValue, _, err := integerSetting(env, budgetSetting)
	problems.invalid(budgetSetting, err)
	processesValue, _, err := integerSetting(env, processesSetting)
	problems.invalid(processesSetting, err)
	budget, processes := int(budgetValue), int(processesValue)
	if problems.has(budgetSetting, processesSetting) {
		return connectionBudget{}
	}
	switch {
	case budget == 0 && processes == 0:
		return connectionBudget{}
	case processes == 0:
		problems.add(processesSetting, "required", fmt.Errorf("DISPATCH_CONNECTION_BUDGET=%d is set without DISPATCH_CONNECTION_PROCESSES, the most server processes that hold connections at one time, which the budget is checked against: set both, or neither", budget))
		return connectionBudget{}
	case budget == 0:
		problems.add(budgetSetting, "required", fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d is set without DISPATCH_CONNECTION_BUDGET, the most connections those processes may hold together, which they are checked against: set both, or neither", processes))
		return connectionBudget{}
	}
	if processes > budget/store.ConnectionsPerProcess {
		product := new(big.Int).Mul(big.NewInt(int64(processes)), big.NewInt(store.ConnectionsPerProcess))
		problems.group("invalid", fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d processes at up to %d connections each (store.ConnectionsPerProcess) may hold %s connections together, more than DISPATCH_CONNECTION_BUDGET=%d: raise the budget to at least %[3]s, or lower the processes",
			processes, store.ConnectionsPerProcess, product, budget), budgetSetting, processesSetting)
		return connectionBudget{}
	}
	return connectionBudget{Budget: budget, Processes: processes}
}

func logConnectionBudget(budget connectionBudget) {
	if budget == (connectionBudget{}) {
		slog.Info("dispatch: no connection budget is set")
		return
	}
	slog.Info("dispatch: connection budget", "budget", budget.Budget, "processes", budget.Processes,
		"connections_per_process", store.ConnectionsPerProcess, "connections", budget.connections())
}
