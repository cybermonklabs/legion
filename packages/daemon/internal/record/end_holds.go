package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// EndHoldRead limits diagnostic end-hold reads to Issue when it is nonempty and supplies the
// merge pull request already read for each issue (Merges; the projection reads them with
// Store.ProjectionPullRequests). A plan of one task reads its task's pull request there, a missing
// entry meaning no pull request, not an instruction to read again; a plan of several tasks reads
// the held task's own pull request from the store, since the issue's merge is one task's. A nil
// *EndHoldRead reads every supplied issue and obtains each task's pull request from the store.
type EndHoldRead struct {
	Issue  string
	Merges map[string]PullRequest
}

// EndHoldsOf reads what holds each issue of issues that stands held before its retro for its fix
// or for its CI where it keeps no slot (HoldForFix, HoldForCI), by key, for the held list to name
// beside the word the ladder gives such an issue (LineFacts.EndHolds; HeldFixRunning,
// HeldCIAtHead). The record of a hold keeps its reason alone, so what each hold waits for is read
// here, of the task the hold is on: the first task of the plan at the issue's generation, in task
// id order, held for that reason (PlanTask.HoldReason, Store.Plan):
//
//   - for a fix, the check and the head of that task's fix that reads its job or runs
//     (Store.RunningFix);
//   - for CI, each check a CI job runs that has not passed at the head of that task's own open
//     pull request (CIWaits over Store.HeadStates), reusing read's pull requests where supplied.
//
// An issue whose hold has nothing to name — no plan rows, no task held for the reason, no fix of
// that task that still runs, no open pull request, no set of checks held at the head, or no check
// left to pass there — has no entry, and its row names nothing. The map is never nil, so the caller
// can tell facts already read from facts never read (blockers.JudgeLine). read scopes only these
// details, never the admission decision or waiting line. Each issue held so costs two or three
// reads without cached pull requests, and every other issue none.
func EndHoldsOf(ctx context.Context, tx pgx.Tx, store Store, issues []Issue, read *EndHoldRead) (map[string][]string, error) {
	holds := map[string][]string{}
	for _, issue := range issues {
		if read != nil && read.Issue != "" && issue.Key != read.Issue {
			continue
		}
		if !InWorkflow(issue) || KeepsSlot(issue) {
			continue
		}
		var held []string
		var err error
		switch {
		case HeldFor(issue, HoldForFix):
			held, err = fixHolding(ctx, tx, store, issue)
		case HeldFor(issue, HoldForCI):
			held, err = ciHolding(ctx, tx, store, issue, read)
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

// fixHolding is the check and the head of the fix that reads its job or runs of the task of
// issue's plan held for its fix (heldTask), and nothing where there is none.
func fixHolding(ctx context.Context, tx pgx.Tx, store Store, issue Issue) ([]string, error) {
	task, _, held, err := heldTask(ctx, tx, store, issue, HoldForFix)
	if err != nil || !held {
		return nil, err
	}
	fix, err := store.RunningFix(ctx, tx, issue.Key, issue.Generation, task.Task)
	if err != nil || fix == nil {
		return nil, err
	}
	return []string{fix.Check, fix.Head}, nil
}

// heldTask is the first task of the plan of issue at its generation, in task id order (Store.Plan),
// held for reason, the plan, and true; false where the generation has no plan rows or no task of
// it is held for reason.
func heldTask(ctx context.Context, tx pgx.Tx, store Store, issue Issue, reason HoldReason) (PlanTask, *StoredPlan, bool, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return PlanTask{}, nil, false, err
	}
	for _, task := range stored.Tasks {
		if task.State == TaskHeld && task.HoldReason == reason {
			return task, stored, true, nil
		}
	}
	return PlanTask{}, stored, false, nil
}

// TaskFixOf is the fix that reads its job or runs (Store.RunningFix), at the issue's generation,
// of the first task of the issue's plan, in task id order (Store.Plan), that has one: the task
// whose fix the issue's own read names once it runs (migrations.RunningFixSQL, Issue.RunningFix),
// so a reader that names no task reads the fix the issue names. A generation with no plan rows runs
// no fix. A reader that holds its task reads that task's fix (Store.RunningFix, RunningFixOf).
func TaskFixOf(ctx context.Context, tx pgx.Tx, store Store, issue Issue) (*TaskFix, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	for _, task := range stored.Tasks {
		fix, err := store.RunningFix(ctx, tx, issue.Key, issue.Generation, task.Task)
		if err != nil || fix != nil {
			return fix, err
		}
	}
	return nil, nil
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

// ciHolding is each check that has not passed at the head of the own open pull request of the task
// of issue's plan held for its CI (heldTask, CIWaits). A plan of one task takes that pull request
// from read where supplied; otherwise it reads PullRequestRowOfTask, which reads no settled-head
// memory, since this writes nothing back.
func ciHolding(ctx context.Context, tx pgx.Tx, store Store, issue Issue, read *EndHoldRead) ([]string, error) {
	task, stored, held, err := heldTask(ctx, tx, store, issue, HoldForCI)
	if err != nil || !held {
		return nil, err
	}
	var pr *PullRequest
	if read != nil && len(stored.Tasks) == 1 {
		if cached, ok := read.Merges[issue.Key]; ok {
			pr = &cached
		}
	} else {
		pr, err = store.PullRequestRowOfTask(ctx, tx, task.ID)
	}
	if err != nil || pr == nil || pr.State != PullRequestOpen {
		return nil, err
	}
	head, err := store.HeadStates(ctx, tx, issue.Key, pr.Repo, pr.HeadSHA)
	if err != nil {
		return nil, err
	}
	return CIWaits(head), nil
}
