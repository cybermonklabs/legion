package workflow

import (
	"fmt"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// FixWorld is a world in which fix 1 of a run's task runs, given as values rather than read from a
// store: the run's issue, by its key, its Dispatch title and its repository (`owner/name`), at
// Generation; the directory the runtime gives its working copy (Config.WorkspaceDir); the number
// of its open pull request; the check that a CI job runs and that failed at Head, the pull
// request's head, how that job ended there (CICase), and its name and page as the read of the job
// found them; and the version of the implement record with which the implementer completed its
// step at Head. The project's default steps (Config.DefaultSteps) are fixWorldSteps, which the
// run's one task, default, runs, as the run of an issue whose owner gave no plan does
// (defaultRows).
//
// FixTask and BesideFixTask compose the world's tasks with the writers that compose them in the
// engine, from the records and the start facts those writers read there, and
// TestAFixWorldsTasksAreTheTasksTheEngineWrites holds each to the task a walk of the same world
// through the engine writes. The skill-scenario rig gives its fix worlds their tasks with them
// (packages/pi-legion/scripts/skill-scenarios/fix-task.go).
type FixWorld struct {
	Issue, Title, Repository string
	Generation               uint64
	Workspace                string
	PullRequest              int
	Check, Head, Case        string
	Job, Page                string
	Implemented              int
}

// fixWorldSteps are a fix world's default steps, `implementer tester reviewer`. The fix runs again
// the first of them, the implementation step, so no step before it reports: the engine's writers
// name a report of each earlier step that has a record (reportsBefore), and the phases rows FixTask
// passes (none) and BesideFixTask passes (the implementer's completion, the one step before the
// step after the fix's) are then every report the engine names in the same world.
var fixWorldSteps = []plan.Step{{Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}}

// FixTask is the task the start of fix 1 of world's task tells its implementer (fixTaskText), in
// the phase of the task's first implementation step, the step a fix runs again (openFix), with the
// facts of the fix's own start (ownFacts).
func FixTask(world FixWorld) (string, error) {
	at, err := world.records()
	if err != nil {
		return "", err
	}
	fixing := at.issue
	fixing.Phase = at.w.steps()[at.fix.Place-1]
	return fixTaskText(fixing, at.w, nil, at.pr, at.fix, at.engine.ownFacts(fixing, at.fix, world.Case))
}

// BesideFixTask is the task the start of the step after the fix's tells its worker while fix 1 of
// world's task runs: the start that the implementer's completion at the head moves the task to, so
// it names that completion's report (transition's start, task), with the lines of a step that
// starts beside a fix (stepStanding, besideStepSentence) from the facts of a start that no branch
// is bound to yet (unboundFacts).
func BesideFixTask(world FixWorld) (string, error) {
	at, err := world.records()
	if err != nil {
		return "", err
	}
	place := at.fix.Place + 1
	if place > len(at.w.Steps) {
		return "", fmt.Errorf("the world of %s: its steps %v hold no step after the fix's, step %d", world.Issue, plan.Words(fixWorldSteps), at.fix.Place)
	}
	issue := at.issue
	issue.Phase = at.w.steps()[place-1]
	// The implementer's phases row as its completion wrote it. The record's id is no part of any
	// task, which names the record by its word and its version, so the word stands in for it.
	report := record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, HandoffRecord: handoffWord(claim.RoleImplementer),
		HandoffVersion: world.Implemented, HandoffCommit: world.Head}
	standing, err := standingText(issue, at.engine.cfg.WorkspaceDir, at.w, []record.PhaseRow{report})
	if err != nil {
		return "", err
	}
	standing.lines += besideStepSentence(at.engine.unboundFacts(issue, at.w, place, at.fix))
	return task(issue, standing, report, at.pr, ""), nil
}

// fixWorldAt is what the writers of a fix world's tasks read: an engine of the world's runtime and
// of fixWorldSteps, which reads no store; the issue's record; the walk of its run on the plan of
// the task default; its pull request; and its fix, running at the task's first step.
type fixWorldAt struct {
	engine *Engine
	issue  record.Issue
	w      Walk
	pr     *record.PullRequest
	fix    record.TaskFix
}

// records is world as fixWorldAt. It refuses a world the engine would open no such fix in: a
// repository that does not parse, a fix whose own branch cannot be named (refuseFixName), and no
// implement record. It refuses default steps that do not start with the implementation step too,
// since the tasks composed from them would leave out the reports of the steps before it.
func (world FixWorld) records() (fixWorldAt, error) {
	if _, err := ghrepo.Parse("the repository of the world of "+world.Issue, world.Repository); err != nil {
		return fixWorldAt{}, err
	}
	if world.Implemented < 1 {
		return fixWorldAt{}, fmt.Errorf("the world of %s names implement version %d; the implementer's completion names version 1 or later", world.Issue, world.Implemented)
	}
	if _, err := claim.BesideBranch(world.Issue, world.Generation, defaultTask, 1, claim.RoleImplementer); err != nil {
		return fixWorldAt{}, fmt.Errorf("the world of %s opens no fix: %w", world.Issue, err)
	}
	engine := New(nil, Config{DefaultSteps: fixWorldSteps, WorkspaceDir: func(string, ghrepo.Repository) string { return world.Workspace }},
		slog.New(slog.DiscardHandler))
	issue := record.Issue{Key: world.Issue, Title: world.Title, Repo: world.Repository, Tree: world.Issue, Generation: world.Generation}
	version, tasks, steps := engine.defaultRows(issue)
	w, err := storedWalk(issue, &record.StoredPlan{Version: version, Tasks: tasks, Steps: map[string][]record.PlanStep{defaultTask: steps}})
	if err != nil {
		return fixWorldAt{}, err
	}
	place, ok := firstImplementation(w)
	if !ok || place != 1 {
		return fixWorldAt{}, fmt.Errorf("the world of %s: its default steps %v do not start with the implementation step, which a fix runs again, so its tasks would leave out the reports of the steps before it", world.Issue, plan.Words(fixWorldSteps))
	}
	fix := record.TaskFix{Issue: issue.Key, Generation: issue.Generation, Task: w.Task, Fix: 1, State: record.FixRunning, Check: world.Check,
		Head: world.Head, Place: place, JobName: world.Job, JobURL: world.Page}
	pr := &record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: world.Repository, Number: world.PullRequest,
		Branch: claim.IssueBranch(issue.Key), HeadSHA: world.Head}
	return fixWorldAt{engine: engine, issue: issue, w: w, pr: pr, fix: fix}, nil
}
