package issuekit

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const AssigneeQuery = `select assignee from issues where key = $1`

type IssueStepsFacts struct {
	Steps                   model.IssueSteps                           `json:"-" dispatch:"private"`
	Versions                []workflowstore.MadePlan                   `json:"-" dispatch:"private"`
	SelectedPlan            *workflowstore.MadePlan                    `json:"-" dispatch:"private"`
	Passes                  map[string]workflowstore.RecordedStepPass  `json:"-" dispatch:"private"`
	VisiblePositionalPasses map[string]*time.Time                      `json:"-" dispatch:"private"`
	AllRuns                 map[string][]model.StepRecord              `json:"-" dispatch:"private"`
	PrivatePulls            map[string][]workflowstore.StepPullRequest `json:"-" dispatch:"private"`
	FailedTargets           map[string][]string                        `json:"-" dispatch:"private"`
}

func IssueStepFacts(ctx context.Context, q store.Queryer, key string, includeDoneAt bool) (IssueStepsFacts, error) {
	var facts IssueStepsFacts
	var observePositional func(workflowstore.StepRead, bool)
	var observeNative func(model.StepRecord)
	var hiddenPull func(string, workflowstore.StepPullRequest)
	nativeTasks := make(map[string]bool)
	if includeDoneAt {
		facts.AllRuns = make(map[string][]model.StepRecord)
		facts.PrivatePulls = make(map[string][]workflowstore.StepPullRequest)
		positionalIDs := make(map[string]bool)
		hiddenPull = func(task string, pull workflowstore.StepPullRequest) {
			facts.PrivatePulls[task] = append(facts.PrivatePulls[task], pull)
		}
		observePositional = func(step workflowstore.StepRead, visible bool) {
			facts.AllRuns[step.Task] = append(facts.AllRuns[step.Task], step.Record())
			positionalIDs[step.ID] = true
			if !visible && step.PullRequest != nil {
				hiddenPull(step.Task, *step.PullRequest)
			}
		}
		observeNative = func(step model.StepRecord) {
			nativeTasks[step.Task] = true
			if !positionalIDs[step.ID] {
				facts.AllRuns[step.Task] = append(facts.AllRuns[step.Task], step)
			}
		}
	}
	steps, err := workflowstore.IssueStepsByWriter(ctx, q, key, core.RunSeen(ctx), observePositional)
	if err != nil {
		return IssueStepsFacts{}, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{key})
	if err != nil {
		return IssueStepsFacts{}, err
	}
	held := plans[key]
	versions := held.Versions
	facts.Versions = versions
	toRedact := versions
	if includeDoneAt {
		facts.SelectedPlan = held.SelectedPlan()
		if facts.SelectedPlan != nil {
			toRedact = append(toRedact, *facts.SelectedPlan)
		}
	}
	if err := RedactVisiblePlanVersions(ctx, q, toRedact); err != nil {
		return IssueStepsFacts{}, err
	}
	native, nativePasses, failures, err := workflowstore.IssueNativeSteps(ctx, q, key, versions, core.ReferenceSeen(ctx), observeNative, hiddenPull)
	if err != nil {
		return IssueStepsFacts{}, err
	}
	facts.FailedTargets = failures
	steps, _ = workflowstore.WithNativeEnds(steps, native)
	read := IssueStepTasks(key, versions, steps)
	if includeDoneAt {
		facts.Passes = make(map[string]workflowstore.RecordedStepPass)
		for task, steps := range facts.AllRuns {
			if pass := PositionalTaskPass(steps); pass != nil && !nativeTasks[task] {
				facts.Passes[task] = workflowstore.RecordedStepPass{RunID: pass.ID, At: pass.EndedAt}
			}
		}
		facts.VisiblePositionalPasses = make(map[string]*time.Time)
		for _, task := range read.Tasks {
			if pass := PositionalTaskPass(task.Steps); pass != nil && !nativeTasks[task.Task] {
				facts.VisiblePositionalPasses[task.Task] = pass.EndedAt
			}
		}
		if selected := facts.SelectedPlan; selected != nil && selected.Plan.TaskForm() {
			for _, task := range selected.Plan.Tasks {
				delete(facts.Passes, task.ID)
				delete(facts.VisiblePositionalPasses, task.ID)
			}
		}
		maps.Copy(facts.Passes, nativePasses)
	}
	if len(native) != 0 {
		recorded := make(map[string]bool, len(steps))
		for _, step := range steps {
			recorded[step.ID] = true
		}
		native = slices.DeleteFunc(native, func(step model.StepRecord) bool { return recorded[step.ID] })
		read.Tasks = AppendNativeStepTasks(read.Tasks, native)
	}
	facts.Steps = read
	return facts, nil
}

func PositionalTaskPass(steps []model.StepRecord) *model.StepRecord {
	var merged *model.StepRecord
	for i := range steps {
		step := &steps[i]
		if step.Kind == workflowstore.StepKindMerge && step.Result == workflowstore.ResultPassed && step.EndedAt != nil &&
			(merged == nil || step.EndedAt.After(*merged.EndedAt)) {
			merged = step
		}
	}
	if merged != nil && slices.ContainsFunc(steps, func(step model.StepRecord) bool {
		return step.Kind == workflowstore.StepKindStep && step.StartedAt != nil && step.StartedAt.After(*merged.EndedAt)
	}) {
		return nil
	}
	return merged
}

func AppendNativeStepTasks(tasks []model.StepTask, native []model.StepRecord) []model.StepTask {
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
			read.Tasks = append(read.Tasks, PlannedStepTask(task, document, func(place int, role string) string {
				if result, ran := newest[stepOf{task.ID, place, role}]; ran {
					return cmp.Or(result, contracts.PlannedStepRunning)
				}
				return contracts.PlannedStepNotStarted
			}))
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

func PlannedStepTask(task workflowstore.PlanTask, document *model.StepPlanDocument, stateOf func(int, string) string) model.StepTask {
	planned := model.StepTask{Task: task.ID, Document: document, Planned: make([]model.PlannedStep, 0, len(task.Steps)), Steps: []model.StepRecord{}}
	for _, word := range task.Steps {
		for _, name := range workflowstore.JoinedSteps(word) {
			place := len(planned.Planned) + 1
			state := contracts.PlannedStepNotStarted
			if stateOf != nil {
				role, _, _ := strings.Cut(name, ":")
				state = stateOf(place, role)
			}
			planned.Planned = append(planned.Planned, model.PlannedStep{Step: place, Name: name, State: state})
		}
	}
	if task.Needs != nil {
		needs := append([]string{}, (*task.Needs)...)
		planned.Needs = &needs
	}
	return planned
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
