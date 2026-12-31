package core

import (
	"cmp"
	"context"

	"fmt"
	"slices"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func IssueDaemonText(record, key string) string {
	return fmt.Sprintf(
		"a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, LegionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus)
}

// RecordStepRating is the Record of the rating routes. A credential that proves no session and acts
// for no person, such as the shared token, still writes a step's rating and reason, so its refusal
// names that path (IssueDaemonText). Every other daemon record needs a credential that proves the
// daemon session (the record handlers' requireDaemonRecordProof), and its refusal says so
// (ProvenDaemonRecordText).
const RecordStepRating = "a step rating"

// RecordStep is the Record of the step, commit-set and experiment routes.
const RecordStep = "a step record"

func ProvenDaemonRecordText(record, key string) string {
	switch record {
	case RecordStepRating:
		return "only " + IssueDaemonText(record, key)
	case RecordStep:
		return ProvenStepWriterText(key)
	}
	return fmt.Sprintf(
		"to write %s of %s, use a broker token with the %s scope that proves %s, or proves legion-daemon:<P> and names project P.",
		record, key, model.ScopeLegionStatus, LegionDaemonSessionOf(key))
}

func ProvenStepWriterText(key string) string {
	return fmt.Sprintf(
		"to write a daemon step record of %s, the credential must prove the daemon session and hold the %s scope. "+
			"Use a credential that proves %s, or a broker token that proves legion-daemon:<P> and names project P.",
		key, model.ScopeLegionStatus, LegionDaemonSessionOf(key))
}

// ReadIssueSteps reads an issue's historical and native steps from one snapshot.
func (s *Server) ReadIssueSteps(ctx context.Context, key string) (model.IssueSteps, error) {
	var read model.IssueSteps
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		project, _, err := IssueProject(ctx, tx, key)
		if err != nil {
			return err
		}
		if project == "" || !ProjectSeen(ctx)(project) {
			return pgx.ErrNoRows
		}
		read, err = issueStepsInSnapshot(ctx, tx, key, project)
		return err
	})
	return read, err
}

func issueStepsInSnapshot(ctx context.Context, q store.Queryer, key, project string) (model.IssueSteps, error) {
	steps, err := workflowstore.IssueStepsByWriter(ctx, q, key, func(writer model.Actor) bool {
		return !ViewerHidesRows(ctx) || !hidesDispatchActor(writer, project, ReferenceSeen(ctx))
	})
	if err != nil {
		return model.IssueSteps{}, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{key})
	if err != nil {
		return model.IssueSteps{}, err
	}
	versions := plans[key].Versions
	if err := RedactVisiblePlanVersions(ctx, q, versions); err != nil {
		return model.IssueSteps{}, err
	}
	native, err := workflowstore.IssueNativeSteps(ctx, q, key, versions, ReferenceSeen(ctx))
	if err != nil {
		return model.IssueSteps{}, err
	}
	read := IssueStepTasks(key, versions, steps)
	if len(native) != 0 {
		recorded := make(map[string]bool, len(steps))
		for _, step := range steps {
			recorded[step.ID] = true
		}
		native = slices.DeleteFunc(native, func(step model.StepRecord) bool { return recorded[step.ID] })
		read.Tasks = appendNativeStepTasks(read.Tasks, native)
	}
	return read, nil
}

func appendNativeStepTasks(tasks []model.StepTask, native []model.StepRecord) []model.StepTask {
	indexes := make(map[string]int, len(tasks))
	for index, task := range tasks {
		indexes[task.Task] = index
	}
	for _, step := range native {
		index, known := indexes[step.Task]
		if !known {
			index = len(tasks)
			indexes[step.Task] = index
			tasks = append(tasks, model.StepTask{Task: step.Task, Document: step.PlanDocument})
		}
		tasks[index].Steps = append(tasks[index].Steps, step)
	}
	return tasks
}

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
	read := make(map[string]firstStepRecords, len(keys))
	for _, key := range keys {
		tasks := tasksByIssue[key]
		if len(native[key]) != 0 {
			tasks = appendNativeStepTasks(tasks, native[key])
		}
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

func StepRecordsOf(tasks []model.StepTask) []model.StepRecord {
	runs := 0
	for _, task := range tasks {
		runs += len(task.Steps)
	}
	records := make([]model.StepRecord, 0, runs)
	for _, task := range tasks {
		records = append(records, task.Steps...)
	}
	return records
}

func IssueStepTasks(issue string, plans []workflowstore.MadePlan, steps []workflowstore.StepRead) model.IssueSteps {
	read := model.IssueSteps{Issue: issue, Tasks: []model.StepTask{}}
	tasks := map[string]int{}
	var plan *workflowstore.Plan
	if len(plans) > 0 {
		plan = &plans[len(plans)-1].Plan
	}
	if plan != nil {
		type stepOf struct {
			task string
			step int
			role string
		}
		newest := map[stepOf]string{}
		for _, step := range steps {
			if step.Generation == plan.Generation && step.Kind == workflowstore.StepKindStep {
				newest[stepOf{step.Task, step.Place, step.Role}] = step.Result
			}
		}
		document := stepPlanDocument(plan.Document)
		for _, task := range plan.Tasks {
			tasks[task.ID] = len(read.Tasks)
			planned := model.StepTask{Task: task.ID, Document: document, Planned: make([]model.PlannedStep, 0, len(task.Steps)), Steps: []model.StepRecord{}}
			for _, word := range task.Steps {
				for _, name := range workflowstore.JoinedSteps(word) {
					place := len(planned.Planned) + 1
					role, _, _ := strings.Cut(name, ":")
					state := contracts.PlannedStepNotStarted
					if result, ran := newest[stepOf{task.ID, place, role}]; ran {
						state = cmp.Or(result, contracts.PlannedStepRunning)
					}
					planned.Planned = append(planned.Planned, model.PlannedStep{Step: place, Name: name, State: state})
				}
			}
			if task.Needs != nil {
				needs := append([]string{}, (*task.Needs)...)
				planned.Needs = &needs
			}
			read.Tasks = append(read.Tasks, planned)
		}
	}
	for _, step := range steps {
		index, known := tasks[step.Task]
		if !known {
			index = len(read.Tasks)
			tasks[step.Task] = index
			read.Tasks = append(read.Tasks, model.StepTask{Task: step.Task})
		}
		record := step.Record()
		record.PlanDocument = stepPlanDocument(planInForce(plans, step))
		read.Tasks[index].Steps = append(read.Tasks[index].Steps, record)
	}
	return read
}

func planInForce(plans []workflowstore.MadePlan, step workflowstore.StepRead) *workflowstore.PlanDocument {
	for index := len(plans) - 1; index >= 0; index-- {
		plan := &plans[index]
		if plan.Plan.Generation == step.Generation && (step.StartedAt == nil || !plan.Made.After(*step.StartedAt)) {
			document := plan.Plan.Document
			if document == nil || document.Version == 0 {
				return nil
			}
			return document
		}
	}
	return nil
}

func stepPlanDocument(document *workflowstore.PlanDocument) *model.StepPlanDocument {
	if document == nil {
		return nil
	}
	return &model.StepPlanDocument{ArtifactID: document.ArtifactID, Version: document.Version}
}
