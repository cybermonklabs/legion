package lists

import (
	"context"

	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type firstStepRecords struct {
	records []model.StepRecord
	runs    int
}

func issuesFirstStepRecords(ctx context.Context, q store.Queryer, keys []string, limit int, visibleProjects []string) (map[string]firstStepRecords, error) {
	plans, err := workflowstore.IssuesPlans(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	planned := make(map[string][]string, len(plans))
	for key, held := range plans {
		if len(held.Versions) == 0 {
			continue
		}
		tasks := held.Versions[len(held.Versions)-1].Plan.Tasks
		planned[key] = make([]string, len(tasks))
		for index, task := range tasks {
			planned[key][index] = task.ID
		}
	}
	nativeReader := workflowstore.NewListedNativeStepRead(plans, visibleProjects)
	nativeCounts, err := nativeReader.Counts(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]map[string]int, len(nativeCounts))
	for key, taskCounts := range nativeCounts {
		counts[key] = taskCounts.ByTask
	}
	runs, err := workflowstore.IssuesFirstStepReads(ctx, q, keys, planned, limit, counts, visibleProjects)
	if err != nil {
		return nil, err
	}
	imported, err := nativeReader.Imported(ctx, q, runs)
	if err != nil {
		return nil, err
	}
	tasksByIssue := make(map[string][]model.StepTask, len(keys))
	budgets := make(map[string]map[string]int, len(nativeCounts))
	for _, key := range keys {
		steps, _ := workflowstore.OverNodes(runs[key].Steps, imported[key])
		tasks := apiissues.IssueStepTasks(key, plans[key].Versions, steps).Tasks
		tasksByIssue[key] = tasks
		if budget := listedNativeStepBudget(tasks, nativeCounts[key], limit); len(budget) != 0 {
			budgets[key] = budget
		}
	}
	native, err := nativeReader.Steps(ctx, q, budgets)
	if err != nil {
		return nil, err
	}
	read := make(map[string]firstStepRecords, len(keys))
	for _, key := range keys {
		tasks := apiissues.AppendNativeStepTasks(tasksByIssue[key], native[key])
		total := runs[key].Runs + nativeCounts[key].Total
		records := make([]model.StepRecord, 0, min(total, limit))
		for _, task := range tasks {
			records = append(records, task.Steps[:min(limit-len(records), len(task.Steps))]...)
			if len(records) == limit {
				break
			}
		}
		read[key] = firstStepRecords{records: records, runs: total}
	}
	return read, nil
}

// History comes first within a task. Tasks that have only native records and
// are absent from the latest plan follow every task already in the history.
func listedNativeStepBudget(tasks []model.StepTask, native workflowstore.ListedNativeStepCounts, limit int) map[string]int {
	if native.Total == 0 {
		return nil
	}
	last := make(map[string]int, len(tasks))
	for index, task := range tasks {
		last[task.Task] = index
	}
	budget := map[string]int{}
	remaining := limit
	take := func(task string) {
		if slots := min(remaining, native.ByTask[task]); slots > 0 {
			budget[task] = slots
			remaining -= slots
		}
	}
	for index, task := range tasks {
		remaining -= len(task.Steps)
		if remaining <= 0 {
			return budget
		}
		if last[task.Task] == index {
			take(task.Task)
		}
	}
	for _, task := range native.Order {
		if remaining == 0 {
			break
		}
		if _, known := last[task]; !known {
			take(task)
		}
	}
	return budget
}
