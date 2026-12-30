package core

import (
	"cmp"
	"context"

	"fmt"

	"strings"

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

type firstStepRecords struct {
	records []model.StepRecord
	runs    int
}

func issuesFirstStepRecords(ctx context.Context, q store.Queryer, keys []string, limit int) (map[string]firstStepRecords, error) {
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
	runs, err := workflowstore.IssuesFirstStepReads(ctx, q, keys, planned, limit)
	if err != nil {
		return nil, err
	}
	read := make(map[string]firstStepRecords, len(keys))
	for _, key := range keys {
		tasks := IssueStepTasks(key, plans[key].Versions, runs[key].Steps).Tasks
		read[key] = firstStepRecords{records: StepRecordsOf(tasks), runs: runs[key].Runs}
	}
	return read, nil
}

func hideListedStepSessions(ctx context.Context, q store.Queryer, read map[string]firstStepRecords) error {
	var ids []string
	for _, first := range read {
		for _, record := range first.records {
			if record.Session != "" {
				ids = append(ids, record.Session)
			}
		}
	}
	shown, err := ShownSessionsTo(ctx, q, ViewerFrom(ctx), ids)
	if err != nil {
		return err
	}
	for _, first := range read {
		for index := range first.records {
			if record := &first.records[index]; record.Session != "" && !shown(record.Session) {
				record.Session = ""
			}
		}
	}
	return nil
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
