package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// EndHoldRead limits diagnostic end-hold reads to Issue when it is nonempty and supplies the
// pull requests already read for that scope (Store.PullRequestSetsAndMergesOf). Missing entries
// mean no pull request, not an instruction to read again. A nil *EndHoldRead reads every supplied
// issue and obtains each task's pull request from the store.
type EndHoldRead struct {
	Issue  string
	Sets   map[string][]PullRequest
	Merges map[string]PullRequest
}

// EndHoldsOf reads what holds each issue of issues that stands held before its retro for its fix
// or for its CI where it keeps no slot (HoldForFix, HoldForCI), by key, for the held list to name
// beside the word the ladder gives such an issue (LineFacts.EndHolds; HeldFixRunning,
// HeldCIAtHead). The record of a hold keeps its reason alone, so what each hold waits for is read
// here:
//
//   - for a fix, the check and the head of the fix of the issue's task that reads its job or runs
//     (Store.RunningFix), the task being the one task of the plan at the issue's generation
//     (Store.Plan, StoredPlan.Task), as the workflow's walk names it;
//   - for CI, each check a CI job runs that has not passed at the head of the task's own open
//     pull request (CIWaits over Store.HeadStates), reusing read's pull requests where supplied.
//
// An issue whose hold has nothing to name — no plan rows, no fix of its task that still runs, no
// open pull request, no set of checks held at the head, or no check left to pass there — has no
// entry, and its row names nothing. The map is never nil, so the caller can tell facts already
// read from facts never read (blockers.JudgeLine). read scopes only these details, never the
// admission decision or waiting line. Each issue held so costs two or three reads without cached
// pull requests, and every other issue none.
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
// issue's generation. A task view reads its named task (Issue.ViewTask); an issue without a view
// reads the plan's one task (StoredPlan.Task). A generation with no plan rows runs no fix.
// A reader that already holds the task uses RunningFixOf.
func TaskFixOf(ctx context.Context, tx pgx.Tx, store Store, issue Issue) (*TaskFix, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	if issue.ViewTask != "" {
		if _, held := stored.TaskOf(issue.ViewTask); !held {
			return nil, nil
		}
		return store.RunningFix(ctx, tx, issue.Key, issue.Generation, issue.ViewTask)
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

// ciHolding is each check that has not passed at the task's own open pull request's head
// (CIWaits). With no cached read, PullRequestRowOfTask reads no settled-head memory, since this
// writes nothing back.
func ciHolding(ctx context.Context, tx pgx.Tx, store Store, issue Issue, read *EndHoldRead) ([]string, error) {
	task := issue.ViewTask
	if task == "" {
		stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return nil, err
		}
		if stored != nil {
			one, err := stored.Task()
			if err != nil {
				return nil, err
			}
			task = one.Task
		}
	}
	var pr *PullRequest
	var err error
	if read == nil {
		pr, err = store.PullRequestRowOfTask(ctx, tx, issue.Key, task)
	} else {
		pr = read.pullRequest(issue, task)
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

// pullRequest is the task's own pull request from the cached read. An issue with no named task
// has already resolved its plan's one task (or no plan), so its merge is that task's own row.
// A named task can be another task of a multi-task plan: use the same ownPullRequest ranking
// among its rows, not the issue's merge or the first open pull request of its set.
func (read *EndHoldRead) pullRequest(issue Issue, task string) *PullRequest {
	if pr, ok := read.Merges[issue.Key]; ok && (issue.ViewTask == "" || pr.Task == task) {
		return &pr
	}
	if task == "" {
		return nil
	}
	set := read.Sets[issue.Key]
	rows := make([]pullRequestRow, 0, len(set))
	for i := range set {
		if set[i].Task == task {
			rows = append(rows, pullRequestRow{PullRequest: set[i], held: true, taskBase: issue.DefaultBranch})
		}
	}
	if at := ownPullRequest(rows, task); at >= 0 {
		return &rows[at].PullRequest
	}
	return nil
}
