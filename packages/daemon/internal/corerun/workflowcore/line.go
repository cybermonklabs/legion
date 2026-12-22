package workflowcore

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// line is one task of an issue's run as the core reads it: the task's plan row, whether it is one
// (false for the one task of a run with no plan rows, which walks today's steps), its plan steps by
// place from 1, and the phases of its line: one for each step, then, where the task merges, the
// retro and the merge, or the merge alone where the run walks the retro beside it (the engine's
// Walk.walkLine). The core numbers places along that line from 1, so a step keeps its plan place,
// and the retro and the merge, both at plan place 0, take the places after the task's last step.
// overNamed says that some task of the plan is the one the record names as the task the issue's
// verifying stands over (record.PlanTask.VerifyingOver).
type line struct {
	task      record.PlanTask
	planned   bool
	steps     []record.PlanStep
	phases    []phase.Phase
	overNamed bool
}

func CompletionReadOverride(issue record.Issue, stored *record.StoredPlan, task string, position int, row record.PhaseRow, role claim.Role, verdict string, failed []string) (map[string]string, bool) {
	state := workflow.State{Attests: stored.TaskAttestations, Tasks: make([]workflow.Task, 0, len(stored.Tasks))}
	var reporting workflow.Task
	for _, l := range linesOf(stored) {
		t := l.inputTask(issue, false)
		t.Line = make([]workflow.LineStep, len(l.phases))
		for i, at := range l.phases {
			t.Line[i].Phase = workflow.Phase(at)
			if i < len(l.steps) {
				t.Line[i].Implements = l.steps[i].Type == plan.TypeImplementation
				t.Line[i].Attests = record.AttestingStep(l.steps[i])
			}
		}
		state.Tasks = append(state.Tasks, t)
		if t.ID == task {
			reporting = t
		}
	}
	if reporting.ID == "" {
		return nil, false
	}
	var reportRow workflow.Row
	if row.Decision != nil {
		reportRow.Decision.State = row.Decision.State
	}
	inputs, ready := workflow.CompletionReadOverride(state, reporting, int64(position), reportRow, workflow.Report{
		Role: string(role), Verdict: verdict, FailedTasks: failed,
	})
	if !ready {
		return nil, false
	}
	return headsOf(inputs), true
}

func (l line) inputTask(issue record.Issue, merged bool) workflow.Task {
	t := workflow.Task{ID: l.task.Task, At: l.at(issue), State: l.state(issue, merged), Pass: int64(l.task.Counts.Pass)}
	if l.planned {
		t.Needs = slices.Clone(l.task.Needs)
		t.AttestationTargets = l.task.Attests
		t.PassedHead, t.JoinedHead = l.task.PassedHead, l.task.JoinedHead
		t.JoinedInputs, t.ReadCompared, t.ReadComparedKnown = LoadedRead(l.task.JoinedInputs, l.task.Task)
		if len(l.task.Reruns) > 0 {
			t.Reruns, t.RerunWhy = slices.Clone(l.task.Reruns), l.task.RerunWhy
		}
		t.EndedUnmerged = l.task.EndedUnmerged
	}
	return t
}

// linesOf is the line of each task of stored, in task id order, and the one line of today's steps
// for a run with no plan rows, which merges. A plan with no one task that merges
// (record.StoredPlan.MergingTask: more than one task no task needs, which plan.Supported refuses,
// and not one of them standing at its merge with every other done) gives the line of a task that
// stands at its retro or its merge that retro and merge, as the engine's walk resolves those places
// of any task (Walk.resolveSite), so the runs of that place read as the core's own and not as runs
// of no place. The load refuses such a plan of an issue whose change has not merged where its two
// or more tasks record no needs (record.SinksHold, record.NeedsUnrecorded, record.ChangeMerged,
// Load), so such lines reach the core only of an issue in verifying or at done, of a held issue
// for the delivery of an owe (workflow.EventDelivered), the one event Load lets through the hold,
// which closes that owe and steps no work, and from a plan whose needs are recorded, which intake
// refuses with more than one such task and only rows no writer of a plan stores hold.
// The task the issue's verifying stands over (record.PlanTask.VerifyingOver) keeps the retro and
// the merge of its line once a version gave the plan another task no task needs, so its place at
// its merge is still a place of its line.
func linesOf(stored *record.StoredPlan) []line {
	if stored == nil {
		return []line{{steps: record.TodaysSteps, phases: phase.Order}}
	}
	merging, one := stored.MergingTask()
	named := slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.VerifyingOver })
	lines := make([]line, len(stored.Tasks))
	for i, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		merges := task.Task == merging || task.VerifyingOver ||
			!one && (task.Place.Kind == record.PlaceMerge || task.Place.Kind == record.PlaceRetro)
		phases := record.Line(steps, merges)
		if merges && stored.RetroBesideMerge {
			phases = append(record.Line(steps, false), phase.Merging)
		}
		lines[i] = line{task: task, planned: true, steps: steps, phases: phases, overNamed: named}
	}
	return lines
}

func lineOf(lines []line, task string) (line, bool) {
	for _, l := range lines {
		if l.task.Task == task {
			return l, true
		}
	}
	return line{}, false
}

// runTask is the task l's runs are kept under: its plan task, and for a run with no plan rows the
// task default the engine runs today's steps under (plan.DefaultTask).
func (l line) runTask() string {
	if !l.planned {
		return plan.DefaultTask
	}
	return l.task.Task
}

// lineOfRun is the line whose runs are kept under task.
func lineOfRun(lines []line, task string) (line, bool) {
	for _, l := range lines {
		if l.runTask() == task {
			return l, true
		}
	}
	return line{}, false
}

// place is the core's place of tp on l, 0 for no act and for a place l's line does not hold: the
// retro of a run that walks it beside the merge among them.
func (l line) place(tp record.TaskPlace) int64 {
	switch tp.Kind {
	case record.PlaceStep:
		if tp.Position >= 1 && tp.Position <= len(l.steps) {
			return int64(tp.Position)
		}
	case record.PlaceRetro:
		return l.after(phase.Retro)
	case record.PlaceMerge:
		return l.after(phase.Merging)
	}
	return 0
}

// after is the place of p on l past its steps, 0 where l holds none.
func (l line) after(p phase.Phase) int64 {
	for i := len(l.steps); i < len(l.phases); i++ {
		if l.phases[i] == p {
			return int64(i + 1)
		}
	}
	return 0
}

// taskPlace is the record's place of the core's place p on l.
func (l line) taskPlace(p int64) record.TaskPlace {
	switch {
	case p <= 0 || p > int64(len(l.phases)):
		return record.TaskPlace{}
	case p <= int64(len(l.steps)):
		return record.TaskPlace{Kind: record.PlaceStep, Position: int(p)}
	case l.phases[p-1] == phase.Retro:
		return record.TaskPlace{Kind: record.PlaceRetro}
	}
	return record.TaskPlace{Kind: record.PlaceMerge}
}

// role is the role that works the core's place p on l (record.PlaceRole).
func (l line) role(p int64) claim.Role {
	return record.PlaceRoleAt(l.steps, l.taskPlace(p))
}

// placeOfRole is the first place of l that role works, 0 for none: where the one row of each role
// of a run with no plan rows stands.
func (l line) placeOfRole(role claim.Role) int64 {
	for p := int64(1); p <= int64(len(l.phases)); p++ {
		if l.role(p) == role {
			return p
		}
	}
	return 0
}

// rowPlace is the core's place of row, a phases row of l's task: its step place, the retro on the
// implementer's row and the merge on the merger's at plan place 0, and on a run with no plan rows
// the place of its role.
func (l line) rowPlace(row record.PhaseRow) int64 {
	switch {
	case !l.planned:
		return l.placeOfRole(row.Role)
	case row.StepPlace >= 1:
		return l.place(record.TaskPlace{Kind: record.PlaceStep, Position: row.StepPlace})
	case row.Role == claim.RoleImplementer:
		return l.place(record.TaskPlace{Kind: record.PlaceRetro})
	case row.Role == claim.RoleMerger:
		return l.place(record.TaskPlace{Kind: record.PlaceMerge})
	}
	return 0
}

// rowKey is the step task and step place of the phases row of the core's place p on l.
func (l line) rowKey(p int64) (string, int) {
	if !l.planned {
		return "", 0
	}
	return l.task.Task, l.taskPlace(p).Position
}

// lineSteps is l's line as the core reads it: each place's phase, the role that works it, the
// claim its start runs under (record.StepRunClaim), whether its step is of the type
// implementation, whether it attests its task's inputs (record.AttestingStep), its plan step's type
// and whether the owner does it.
func (l line) lineSteps(project, issue string, readClaims bool) ([]workflow.LineStep, error) {
	steps := make([]workflow.LineStep, len(l.phases))
	for i := range l.phases {
		p := int64(i + 1)
		tp := l.taskPlace(p)
		role := l.role(p)
		step, found := record.StepOfPlace(l.steps, tp)
		var token claim.Token
		if readClaims {
			var err error
			token, err = record.StepRunClaim(project, issue, role, step, found && l.planned)
			if err != nil {
				return nil, err
			}
		}
		agent, claimAgent := record.PlaceAgents(step, found && l.planned, role)
		read := workflow.LineStep{Phase: workflow.Phase(l.phases[i]), Role: string(role), Claim: string(token),
			Agent: string(agent), ClaimAgent: string(claimAgent),
			Implements: tp.Kind == record.PlaceStep && step.Type == plan.TypeImplementation}
		if tp.Kind == record.PlaceStep && found {
			read.Attests, read.Type, read.Owner = record.AttestingStep(step), string(step.Type), step.PlanAgent().Owner()
			read.Together = step.Together
			read.Key = step.AgentKey
		}
		steps[i] = read
	}
	return steps, nil
}

// state is where l's task stands as the core reads it. A task held for its children before its
// retro (record.HoldForChildren) is held for them; a task the record holds for any other cause, its
// worker's failed claim among them, and a task the record holds stopped (record.TaskStopped, or
// held for its stop, record.HoldTaskStopped), is held, where no role works: the core keeps no
// stopped state. A running task whose start the issue's wait on its children holds
// (record.Issue.WaitHolds) awaits them. A task left by its issue reads as done, and the done task
// the issue's verifying stands over (verifiesOver; merged says its own pull request merged as the
// issue's work) reads as verifying while its issue's close waits. With no plan rows a held issue's
// one task is held, whatever the hold.
func (l line) state(issue record.Issue, merged bool) workflow.TaskState {
	if !l.planned {
		switch {
		case issue.OwnState == record.IssueDone:
			return workflow.TaskDone
		case issue.OwnState == record.IssueVerifying:
			return workflow.TaskVerifying
		case issue.Hold != nil:
			return workflow.TaskHeld
		}
		return workflow.TaskRunning
	}
	switch l.task.State {
	case record.TaskHeld:
		if l.task.HoldReason == record.HoldForChildren {
			return workflow.TaskHeldForChildren
		}
		return workflow.TaskHeld
	case record.TaskStopped:
		return workflow.TaskHeld
	case record.TaskPassed:
		return workflow.TaskPassed
	case record.TaskDone:
		if issue.OwnState == record.IssueVerifying && l.verifiesOver(merged) {
			return workflow.TaskVerifying
		}
		return workflow.TaskDone
	case record.TaskLeft:
		return workflow.TaskDone
	}
	if at := l.place(l.task.Place); at != 0 && issue.WaitHolds(l.task, l.phases[at-1]) {
		return workflow.TaskAwaitingChildren
	}
	return workflow.TaskRunning
}

// verifiesOver says whether the issue's verifying, read on l's done task, stands over it: the task
// the record names so (record.PlanTask.VerifyingOver, which every entry into verifying writes), the
// task whose own pull request merged as the issue's work (merged), and the task done at its merge
// place. The task whose line holds the merge, the plan's one task no task needs, counts only where
// the record names no task (rows a release before the name wrote): a version that adds a task
// needing the task that merged makes the added task the plan's sink, and the verifying still stands
// over the task that merged.
func (l line) verifiesOver(merged bool) bool {
	return l.task.VerifyingOver || merged || l.task.Place.Kind == record.PlaceMerge ||
		!l.overNamed && l.after(phase.Merging) != 0
}

// at is the core's place of l's task: its plan place, and for a run with no plan rows the place of
// the phase its issue stands in on today's line, a held issue's the phase its hold is from (the
// engine's noPlanScope reads the issue's own standing).
func (l line) at(issue record.Issue) int64 {
	if l.planned {
		return l.place(l.task.Place)
	}
	stands := issue.Phase
	if issue.Hold != nil {
		stands = issue.Hold.From
	}
	for i, p := range l.phases {
		if p == stands {
			return int64(i + 1)
		}
	}
	return 0
}

// recordState is the record's state of a task the core moved into state.
func recordState(state workflow.TaskState) record.TaskState {
	switch state {
	case workflow.TaskDone:
		return record.TaskDone
	case workflow.TaskPassed:
		return record.TaskPassed
	}
	return record.TaskRunning
}
