package main

import (
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type connectionBudget struct{ Budget, Processes int }

func (b connectionBudget) connections() int { return b.Processes * store.ConnectionsPerProcess }

func collectConnectionBudget(env settingValues, problems *settingProblems) connectionBudget {
	const budgetSetting, processesSetting = "DISPATCH_CONNECTION_BUDGET", "DISPATCH_CONNECTION_PROCESSES"
	var budget connectionBudget
	problems.judge(env, budgetSetting, "invalid", func(view settingValues) (err error) {
		budget.Budget, err = positiveSetting(view, budgetSetting)
		return err
	})
	problems.judge(env, processesSetting, "invalid", func(view settingValues) (err error) {
		budget.Processes, err = positiveSetting(view, processesSetting)
		return err
	})
	for _, pair := range [][2]string{{budgetSetting, processesSetting}, {processesSetting, budgetSetting}} {
		problems.judge(env, pair[0], "conflict", func(view settingValues) error {
			if strings.TrimSpace(view.get(pair[0])) == "" || strings.TrimSpace(view.get(pair[1])) == "" {
				return nil
			}
			budget, budgetErr := positiveSetting(view, budgetSetting)
			processes, processesErr := positiveSetting(view, processesSetting)
			if budgetErr != nil || processesErr != nil || budget == 0 || processes <= budget/store.ConnectionsPerProcess {
				return nil
			}
			product := new(big.Int).Mul(big.NewInt(int64(processes)), big.NewInt(store.ConnectionsPerProcess))
			return fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%d processes at up to %d connections each (store.ConnectionsPerProcess) may hold %s connections together, more than DISPATCH_CONNECTION_BUDGET=%d: raise the budget to at least %[3]s, or lower the processes",
				processes, store.ConnectionsPerProcess, product, budget)
		})
	}
	set := func(name string) bool { return strings.TrimSpace(env.get(name)) != "" }
	problems.setTogether([]togetherMember{newTogetherMember(budgetSetting, set(budgetSetting)), newTogetherMember(processesSetting, set(processesSetting))}, nil, func(unset []string) error {
		if slices.Contains(unset, processesSetting) {
			return fmt.Errorf("DISPATCH_CONNECTION_BUDGET=%s is set without DISPATCH_CONNECTION_PROCESSES, the most server processes that hold connections at one time, which the budget is checked against: set both, or neither", strings.TrimSpace(env.get(budgetSetting)))
		}
		return fmt.Errorf("DISPATCH_CONNECTION_PROCESSES=%s is set without DISPATCH_CONNECTION_BUDGET, the most connections those processes may hold together, which they are checked against: set both, or neither", strings.TrimSpace(env.get(processesSetting)))
	})
	return budget
}

func logConnectionBudget(budget connectionBudget) {
	if budget == (connectionBudget{}) {
		slog.Info("dispatch: no connection budget is set")
		return
	}
	slog.Info("dispatch: connection budget", "budget", budget.Budget, "processes", budget.Processes,
		"connections_per_process", store.ConnectionsPerProcess, "connections", budget.connections())
}
