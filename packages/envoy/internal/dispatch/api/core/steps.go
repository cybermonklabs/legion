package core

import (
	"cmp"
	"context"
	"slices"

	"fmt"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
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

const (
	stepReport        = "report"
	stepDocument      = "document"
	stepHiddenProject = "hidden project"
)

const stepIdentitiesStatement = `
	select '` + stepReport + `', h.id::text from public.handoffs h join public.issues i on i.key = h.issue_key where h.id = any($1::uuid[])
	union all
	select '` + stepDocument + `', a.id::text from public.artifacts a where a.id = any($2::uuid[])
	union all
	select '` + stepHiddenProject + `', key from public.dispatch_hidden_projects($3::text[])`

// HideStepIdentities clears each session, report, plan document and agent's name that the steps of tasks give and that
// the reader may not see. The steps stay, and so do their order and number.
func HideStepIdentities(ctx context.Context, q store.Queryer, tasks []model.StepTask) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	ctx = asof.WithoutCut(ctx)
	var sessions, reports, documents, projects []string
	for _, task := range tasks {
		if task.Document != nil {
			documents = append(documents, task.Document.ArtifactID)
		}
		for _, step := range task.Steps {
			if step.Session != "" {
				sessions = append(sessions, step.Session)
			}
			if step.Report != nil {
				reports = append(reports, *step.Report)
			}
			if step.PlanDocument != nil {
				documents = append(documents, step.PlanDocument.ArtifactID)
			}
			projects = append(projects, legionclaim.RoleProjects(step.Agent)...)
		}
	}
	for _, named := range []*[]string{&sessions, &reports, &documents, &projects} {
		slices.Sort(*named)
		*named = slices.Compact(*named)
	}
	shown, err := ShownSessionsTo(ctx, q, ViewerFrom(ctx), sessions)
	if err != nil {
		return fmt.Errorf("read which sessions of the steps the reader sees: %w", err)
	}
	type identity struct{ kind, id string }
	found := map[identity]bool{}
	if len(reports)+len(documents)+len(projects) > 0 {
		rows, err := q.Query(ctx, stepIdentitiesStatement, reports, documents, projects)
		if err != nil {
			return fmt.Errorf("read what the steps name: %w", err)
		}
		var of identity
		if _, err := pgx.ForEachRow(rows, []any{&of.kind, &of.id}, func() error {
			found[of] = true
			return nil
		}); err != nil {
			return fmt.Errorf("read what the steps name: %w", err)
		}
	}
	hidden := func(document *model.StepPlanDocument) bool {
		return document != nil && !found[identity{stepDocument, document.ArtifactID}]
	}
	for index := range tasks {
		task := &tasks[index]
		if hidden(task.Document) {
			task.Document = nil
		}
		for at := range task.Steps {
			step := &task.Steps[at]
			if !shown(step.Session) {
				step.Session = ""
			}
			if step.Report != nil && !found[identity{stepReport, *step.Report}] {
				step.Report = nil
			}
			if hidden(step.PlanDocument) {
				step.PlanDocument = nil
			}
			if slices.ContainsFunc(legionclaim.RoleProjects(step.Agent), func(project string) bool {
				return found[identity{stepHiddenProject, project}]
			}) {
				step.Agent = ""
			}
		}
	}
	return nil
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
