package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// ProjectKeptRun is a kept answer that is a run of a step, with the attempt that the request's viewer counts now.
func ProjectKeptRun(ctx context.Context, q store.Queryer, stored []byte) ([]byte, error) {
	var run model.StepRecord
	var members map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(stored, &run), json.Unmarshal(stored, &members)); err != nil {
		return nil, fmt.Errorf("decode a kept run: %w", err)
	}
	steps, err := workflowstore.IssueSteps(ctx, q, run.Issue)
	if err != nil {
		return nil, err
	}
	attempt := workflowstore.AttemptSeen(steps, run.ID, core.RunSeen(ctx))
	if attempt == run.Attempt {
		return stored, nil
	}
	members["attempt"] = strconv.AppendInt(nil, int64(attempt), 10)
	return contracts.EncodeInStoredOrder(stored, members)
}

// FirstStepRecords holds the runs of an issue that fit in its first steps and its total of runs.
type FirstStepRecords struct {
	Records []model.StepRecord
	Runs    int
}

// FirstStepRecordsOf reads, for each issue of keys, the runs that fit in its first limit steps.
func FirstStepRecordsOf(ctx context.Context, q store.Queryer, keys []string, plans map[string]workflowstore.IssuePlans, limit int, visibleProjects []string) (map[string]FirstStepRecords, error) {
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
	if err := nativeReader.WithEnds(ctx, q, runs); err != nil {
		return nil, err
	}
	tasksByIssue := make(map[string][]model.StepTask, len(keys))
	budgets := make(map[string]map[string]int, len(nativeCounts))
	for _, key := range keys {
		tasks := IssueStepTasks(key, plans[key].Versions, runs[key].Steps).Tasks
		tasksByIssue[key] = tasks
		if budget := listedNativeStepBudget(tasks, nativeCounts[key], limit); len(budget) != 0 {
			budgets[key] = budget
		}
	}
	native, err := nativeReader.Steps(ctx, q, budgets)
	if err != nil {
		return nil, err
	}
	read := make(map[string]FirstStepRecords, len(keys))
	for _, key := range keys {
		tasks := tasksByIssue[key]
		if len(native[key]) != 0 {
			tasks = AppendNativeStepTasks(tasks, native[key])
		}
		total := runs[key].Runs + nativeCounts[key].Total
		records := make([]model.StepRecord, 0, min(total, limit))
		for _, task := range tasks {
			records = append(records, task.Steps[:min(limit-len(records), len(task.Steps))]...)
			if len(records) == limit {
				break
			}
		}
		read[key] = FirstStepRecords{Records: records, Runs: total}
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
