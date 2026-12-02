package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// EndHoldsOf reads what holds each issue of issues that stands held before its retro for its fix
// or for its CI where it keeps no slot (HoldForFix, HoldForCI), by key, for the held list to name
// beside the word the ladder gives such an issue (LineFacts.EndHolds; HeldFixRunning,
// HeldCIAtHead). The record of a hold keeps its reason alone, so the two reads the workflow's hold
// of a task's end makes (workflow's retroHold) are made again here:
//
//   - for a fix, the check and the head of the fix of the issue's task that reads its job or runs
//     (Store.RunningFix), the task being the one task of the plan at the issue's generation
//     (Store.Plan, StoredPlan.Task), as the workflow's walk names it;
//   - for CI, each check a CI job runs that has not passed at the head of the issue's open pull
//     request (CIWaits over Store.HeadStates), the head the workflow reads a task's checks at
//     (workflow's taskHead).
//
// An issue whose hold has nothing to name — no plan rows, no fix of its task that still runs, no
// open pull request, no set of checks held at the head, or no check left to pass there — has no
// entry, and its row names nothing. The map is never nil, so the caller can tell facts already
// read from facts never read (blockers.JudgeLine). Each issue held so costs two or three reads,
// and every other issue none.
func EndHoldsOf(ctx context.Context, tx pgx.Tx, store Store, issues []Issue) (map[string][]string, error) {
	holds := map[string][]string{}
	for _, issue := range issues {
		if !InWorkflow(issue) || KeepsSlot(issue) {
			continue
		}
		var held []string
		var err error
		switch {
		case HeldFor(issue, HoldForFix):
			held, err = fixHolding(ctx, tx, store, issue)
		case HeldFor(issue, HoldForCI):
			held, err = ciHolding(ctx, tx, store, issue.Key)
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(held) > 0 {
			holds[issue.Key] = held
		}
	}
	return holds, nil
}

// fixHolding is the check and the head of the fix of issue's task that reads its job or runs
// (TaskFixOf), and nothing where there is none.
func fixHolding(ctx context.Context, tx pgx.Tx, store Store, issue Issue) ([]string, error) {
	fix, err := TaskFixOf(ctx, tx, store, issue)
	if err != nil || fix == nil {
		return nil, err
	}
	return []string{fix.Check, fix.Head}, nil
}

// TaskFixOf is the fix of issue's task that reads its job or runs (Store.RunningFix), at the
// issue's generation, the task being the one the plan of that generation runs (Store.Plan,
// StoredPlan.Task): nil where that generation has no plan rows, which run no fix, or no fix of its
// task reads or runs any longer. It is the one read of a task's fix from its issue alone; a reader
// that holds the task already reads the fix beside the step with RunningFixOf.
func TaskFixOf(ctx context.Context, tx pgx.Tx, store Store, issue Issue) (*TaskFix, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	task, err := stored.Task()
	if err != nil {
		return nil, err
	}
	return store.RunningFix(ctx, tx, issue.Key, issue.Generation, task.Task)
}

// RunningFixOf is the fix of issue's running task that runs beside the issue's step, read in tx:
// the fix the issue record names (Issue.RunningFix), in state running with its entry raised on the
// implementer's phases row, which the task the fix's start queued carries (RunsBesideStep). It is
// nil while none runs: a fix that still reads its failed job has raised no entry, so no task of it
// is the implementer's work yet, and an issue with no plan rows (task "") runs no fix. The
// daemon's completion route and move back read the fix a claim works by it, and the projection the
// fix the state serves, so the three read one fix.
func RunningFixOf(ctx context.Context, tx pgx.Tx, store Store, issue *Issue, task string) (*TaskFix, error) {
	if issue.RunningFix == 0 || task == "" {
		return nil, nil
	}
	fix, err := store.RunningFix(ctx, tx, issue.Key, issue.Generation, task)
	if err != nil || !RunsBesideStep(issue, fix) {
		return nil, err
	}
	return fix, nil
}

// RunsBesideStep is whether fix, a fix of issue's running task, runs beside the issue's step: it
// is the fix the issue record names, it runs, and it raised its entry (RunningFixOf).
func RunsBesideStep(issue *Issue, fix *TaskFix) bool {
	return fix != nil && fix.Fix == issue.RunningFix && fix.State == FixRunning && fix.Entry != 0
}

// ciHolding is each check a CI job runs that has not passed at the head of key's open pull
// request (CIWaits), and nothing where key has no open pull request. It writes no record back, so
// it reads the pull request's row alone (Store.PullRequestRow), with none of what it remembers of
// its settled heads.
func ciHolding(ctx context.Context, tx pgx.Tx, store Store, key string) ([]string, error) {
	pr, err := store.PullRequestRow(ctx, tx, key)
	if err != nil || pr == nil || pr.State != PullRequestOpen {
		return nil, err
	}
	head, err := store.HeadStates(ctx, tx, key, pr.Repo, pr.HeadSHA)
	if err != nil {
		return nil, err
	}
	return CIWaits(head), nil
}
