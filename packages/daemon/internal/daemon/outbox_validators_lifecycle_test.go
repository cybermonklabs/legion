package daemon

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// staleLifecycleCases is one case for each stale-row check a lifecycle kind's validator holds
// (outbox_validators_lifecycle.go), supervise aside: each row is stale, its validator drops it
// before its executor runs, with the line its check writes and the runner's drop line, and a drop
// that owes a settle still makes it (a release's cancel, cancelRelease).
func staleLifecycleCases(t *testing.T) {
	t.Run("a workspace check of a release that is over", func(t *testing.T) {
		t.Parallel()
		rig := markedIdleRelease(t)
		endReleaseMark(t, rig)
		var s staleRun
		s.watch(rig.runner)
		s.run(t, rig.runner, rig.pool, releaseRow(t, rig, record.OutboxKindIssueBundle), "the pod's release is over")
		if lines := textLines(s.logs.String(), "outbox release workspace check finished without acting: the pod's release is over"); len(lines) != 1 {
			t.Fatalf("logged %q, want the check's own line once", lines)
		}
	})

	t.Run("a workspace check of a release whose pod was given work after its mark", func(t *testing.T) {
		t.Parallel()
		rig := markedIdleRelease(t)
		turnAfterMark(t, rig)
		var s staleRun
		s.watch(rig.runner)
		s.run(t, rig.runner, rig.pool, releaseRow(t, rig, record.OutboxKindIssueBundle), "the pod was given work after its release was marked")
		cancelledRelease(t, rig, s.logs)
	})

	t.Run("a teardown of a release that is over", func(t *testing.T) {
		t.Parallel()
		rig := markedIdleRelease(t)
		endReleaseMark(t, rig)
		var s staleRun
		s.watch(rig.runner)
		s.run(t, rig.runner, rig.pool, releaseRow(t, rig, record.OutboxKindIssueRelease), "the pod's release is over")
		if lines := textLines(s.logs.String(), "outbox release teardown finished without acting: the pod's release is over"); len(lines) != 1 {
			t.Fatalf("logged %q, want the teardown's own line once", lines)
		}
		if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
			t.Fatalf("the runtime was asked for teardowns %v, want none", asked)
		}
	})

	t.Run("a teardown of a release whose pod was given work after its mark", func(t *testing.T) {
		t.Parallel()
		rig := markedIdleRelease(t)
		turnAfterMark(t, rig)
		var s staleRun
		s.watch(rig.runner)
		s.run(t, rig.runner, rig.pool, releaseRow(t, rig, record.OutboxKindIssueRelease), "the pod was given work after its release was marked")
		cancelledRelease(t, rig, s.logs)
		if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
			t.Fatalf("the runtime was asked for teardowns %v, want none", asked)
		}
	})

	t.Run("a workspace removal of a tree the issue left", func(t *testing.T) {
		t.Parallel()
		runner, pool, removals := lingeringRemovalRig(t)
		var s staleRun
		s.watch(runner)
		// The adopted issue's new tree lingers at the generation the row names, so only the
		// tree's fence holds the row.
		s.run(t, runner, pool, leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-209",
			record.WorkspaceRemove{Linger: 4, Tree: "LEGION-209"}, time.Now())), "it serves a tree the issue left")
		if *removals != 0 {
			t.Fatalf("workspace removals = %d, want none", *removals)
		}
	})

	t.Run("a workspace removal of a linger that has ended", func(t *testing.T) {
		t.Parallel()
		runner, pool, removals := lingeringRemovalRig(t)
		var s staleRun
		s.watch(runner)
		s.run(t, runner, pool, leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-209",
			record.WorkspaceRemove{Linger: 3, Tree: "LEGION-208"}, time.Now())), "the linger it serves has ended")
		if *removals != 0 {
			t.Fatalf("workspace removals = %d, want none", *removals)
		}
	})

	t.Run("an issue branch of a member of a lingering tree", func(t *testing.T) {
		t.Parallel()
		r := newRunBranchRig(t, map[string]string{"main": nextBaseHead}, nil)
		until := time.Now().Add(time.Hour)
		putOutboxIssue(t, r.pool, r.runner.records, record.Issue{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-210", Title: "Closed", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V", LingerUntil: &until})
		child, root := branchRigIssue(), "LEGION-210"
		child.Tree, child.Parent = root, &root
		putOutboxIssue(t, r.pool, r.runner.records, child)
		var s staleRun
		s.watch(r.runner)
		s.run(t, r.runner, r.pool, leasedOutboxRow(t, r.pool, r.runner.records, mustOutboxRow(t, "LEGION-208",
			record.IssueBranch{Generation: child.Generation}, time.Now())), "its issue's tree lingers")
		if creates, moves, _ := r.github.writes(); len(creates) != 0 || len(moves) != 0 {
			t.Fatalf("creates %v and moves %v, want none", creates, moves)
		}
	})

	t.Run("an issue branch of a run whose own pull request merged", func(t *testing.T) {
		t.Parallel()
		r := newRunBranchRig(t, map[string]string{"main": nextBaseHead}, nil)
		at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.runner.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Branch: nextBranch,
				Base: "main", HeadSHA: nextLater, HeadUpdatedAt: at, State: record.PullRequestMerged, Failing: []string{},
				MergeSHA: strings.Repeat("6", 40), MergedAt: at}, record.PullRequestWritePut)
		}); err != nil {
			t.Fatalf("record the merged pull request of LEGION-208: %v", err)
		}
		var s staleRun
		s.watch(r.runner)
		s.run(t, r.runner, r.pool, leasedOutboxRow(t, r.pool, r.runner.records, mustOutboxRow(t, "LEGION-208",
			record.IssueBranch{Generation: 2}, time.Now())), "its run's own pull request merged")
		if creates, moves, _ := r.github.writes(); len(creates) != 0 || len(moves) != 0 {
			t.Fatalf("creates %v and moves %v, want none", creates, moves)
		}
	})

	t.Run("a task branch of a member of a lingering tree", func(t *testing.T) {
		t.Parallel()
		rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
		until := time.Now().Add(time.Hour)
		putOutboxIssue(t, rig.pool, rig.records, record.Issue{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-210", Title: "Closed", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V", LingerUntil: &until})
		child, root := taskBranchIssue, "LEGION-210"
		child.Tree, child.Parent = root, &root
		putOutboxIssue(t, rig.pool, rig.records, child)
		staleTaskBranch(t, rig, record.TaskBranch{Generation: 1, Task: "b", Attempt: rig.task(t, "b").JoinAttempt}, "its issue's tree lingers")
	})

	t.Run("a task branch of a task the plan no longer holds", func(t *testing.T) {
		t.Parallel()
		rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
		staleTaskBranch(t, rig, record.TaskBranch{Generation: 1, Task: "gone", Attempt: 1}, "the plan no longer holds its task")
	})

	t.Run("a task branch of a join the task's step does not wait for", func(t *testing.T) {
		t.Parallel()
		rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
		staleTaskBranch(t, rig, record.TaskBranch{Generation: 1, Task: "b", Attempt: rig.task(t, "b").JoinAttempt + 1},
			"the task's step does not wait for its join")
	})

	t.Run("a task attestation read of an attempt the task left", func(t *testing.T) {
		t.Parallel()
		rig, task, run := attestationReadRig(t, false)
		staleTaskBranch(t, rig, record.TaskBranch{Generation: 1, Task: "a", Attempt: task.JoinAttempt + 1, ReadAttestations: true,
			AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}, "its task waits for no attestation read of its attempt")
	})

	t.Run("a task attestation read of a stale run", func(t *testing.T) {
		t.Parallel()
		rig, task, run := attestationReadRig(t, false)
		staleTaskBranch(t, rig, record.TaskBranch{Generation: 1, Task: "a", Attempt: task.JoinAttempt, ReadAttestations: true,
			AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry + 1}, "it serves a stale run")
	})

	t.Run("a task attestation read already recorded", func(t *testing.T) {
		t.Parallel()
		rig, task, run := attestationReadRig(t, true)
		staleTaskBranch(t, rig, record.TaskBranch{Generation: 1, Task: "a", Attempt: task.JoinAttempt, ReadAttestations: true,
			AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}, "a read of the task's head already stands")
	})

	t.Run("a removal of a task's working copy whose branch a task of the plan holds", func(t *testing.T) {
		t.Parallel()
		later := copyIssue
		later.Generation = 2
		rig := newCopyRig(t, later, "a", "b")
		var s staleRun
		s.watch(rig.runner)
		row := rig.enqueue(t, later.Key, record.TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"})
		s.run(t, rig.runner, rig.pool, leasedRow(t, rig.pool, row.ID), "a task of the plan holds its branch")
		if len(rig.removed) != 0 {
			t.Fatalf("removed %+v, want nothing", rig.removed)
		}
	})

	for _, tc := range []struct {
		name     string
		recorded bool
		closed   bool
		why      string
	}{
		{name: "a check look of no recorded check", why: "the row names no recorded production check"},
		{name: "a check look of a closed check", recorded: true, closed: true, why: "the check closed as " + string(record.CheckRecorded)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := checkRoot()
			putOutboxIssue(t, pool, records, root)
			check := openCheck(root, "a1b2c3d4")
			if tc.closed {
				closed := time.Now().UTC().Truncate(time.Microsecond)
				check.LookOpen, check.ClosedAt, check.Outcome = false, &closed, record.CheckRecorded
			}
			if tc.recorded {
				putProductionCheck(t, pool, records, check)
			}
			facts := &outboxFactHandler{}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{facts}, now: time.Now}
			var s staleRun
			s.watch(runner)
			s.run(t, runner, pool, leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, record.CheckLook{Look: 1, OpenedAt: check.OpenedAt}, time.Now())), tc.why)
			if got := facts.facts(); len(got) != 0 {
				t.Fatalf("facts applied = %+v, want none", got)
			}
		})
	}

	t.Run("a retro bound of a run whose retro is not open", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		root := checkRoot()
		putOutboxIssue(t, pool, records, root)
		facts := &outboxFactHandler{}
		runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, handlers: []intake.Handler{facts}, now: time.Now}
		var s staleRun
		s.watch(runner)
		s.run(t, runner, pool, leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, record.RetroBound{Generation: root.Generation}, time.Now())),
			"the retro of no phase of the run is not open")
		if got := facts.facts(); len(got) != 0 {
			t.Fatalf("facts applied = %+v, want none", got)
		}
	})
}

// markedIdleRelease is an idle rig whose pass marked the release of its pod, which queued the
// release's rows: its workspace check, its role stops and its teardown.
func markedIdleRelease(t *testing.T) *idleRig {
	t.Helper()
	rig := newIdleRig(t)
	rig.w.releaseIdlePod(context.Background(), rig.issue.Key)
	if !rig.marked(t) {
		t.Fatal("the idle pass marked no release")
	}
	return rig
}

// endReleaseMark clears the mark of rig's release, as the teardown of a release that finished
// leaves it, so no row of it is held by the mark any more.
func endReleaseMark(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `delete from issue_releases where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("clear the release's mark: %v", err)
	}
}

// turnAfterMark records a turn of rig's implementer after its release's mark: the pod was given
// work since, so every read of the release cancels it (store.ReleaseCauseOvertaken).
func turnAfterMark(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update claims set last_turn_start = now() where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("record a turn after the mark: %v", err)
	}
}

// releaseRow is the one row of kind the release of rig's issue queued, leased as a lane leases it.
func releaseRow(t *testing.T, rig *idleRig, kind record.OutboxKind) record.OutboxRow {
	t.Helper()
	var id int64
	if err := rig.pool.QueryRow(context.Background(), `select id from outbox where issue = $1 and kind = $2`, rig.issue.Key, string(kind)).Scan(&id); err != nil {
		t.Fatalf("read the %s row of %s's release: %v", kind, rig.issue.Key, err)
	}
	return leasedRow(t, rig.pool, id)
}

// cancelledRelease holds rig's release to the cancel a stale row of it still owes: the mark is
// gone, with the cancel's line logged once.
func cancelledRelease(t *testing.T, rig *idleRig, logs *syncBuffer) {
	t.Helper()
	if rig.marked(t) {
		t.Fatal("the release is still marked, want it cancelled")
	}
	if got := count(logs, cancelLine); got != 1 {
		t.Fatalf("cancel lines = %d, want 1; log:\n%s", got, logs.String())
	}
}

// lingeringRemovalRig is the outbox of a root, LEGION-208, that lingers at generation 4, and an
// issue it adopted, LEGION-209, as TestAWorkspaceRemovalOfATreeTheIssueLeftActsOnNothing has
// them, with the count of the workspace removals it made.
func lingeringRemovalRig(t *testing.T) (*outbox, *store.Pool, *int) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(2 * time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root.Key, Parent: &parent, Title: "adopted", Phase: phase.Planning, Generation: 5, Status: "in_progress", Rank: "V"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	return &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key),
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }}}, pool, &removals
}

// staleTaskBranch runs a task_branch row of payload on rig, held to a drop for why, and holds the
// fake GitHub's refs to what they were.
func staleTaskBranch(t *testing.T, rig *taskBranchRig, payload record.TaskBranch, why string) {
	t.Helper()
	var s staleRun
	s.watch(rig.runner)
	before := rig.refs(t)
	s.run(t, rig.runner, rig.pool, leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, taskBranchIssue.Key, payload, time.Now())), why)
	if after := rig.refs(t); after != before {
		t.Fatalf("the refs after the stale row:\n%s\nwant them as they were:\n%s", after, before)
	}
}

// attestationReadRig is a task branch rig whose task a passed its implementation step in a run
// with task attestations, b keeping the issue in the workflow, as
// TestTaskAttestationReadsDropStaleEntriesAndPositions has it. Where stands, a read of a's passed
// head stands for the inputs a needs now (record.StoredPlan.ReadStands). It answers a's row and its
// run.
func attestationReadRig(t *testing.T, stands bool) (*taskBranchRig, record.PlanTask, record.Run) {
	t.Helper()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	rig.run(t, "a")
	head := rig.github.Head(t, rig.branch(t, "a"))
	var joined map[string]string
	if stands {
		joined = map[string]string{record.HeadReadKey("a"): head, record.ReadInputsKey("a"): record.ReadInputsDigest(map[string]string{})}
	}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
			return err
		}
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, "a"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		if err := rig.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head); err != nil {
			return err
		}
		return rig.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "a", head, joined)
	}); err != nil {
		t.Fatalf("pass task a: %v", err)
	}
	task := rig.task(t, "a")
	if !stands && task.JoinedInputs[record.HeadReadKey("a")] != "" {
		t.Fatalf("task a = %+v, want no read of its head standing", task)
	}
	return rig, task, roleEntryRun(t, rig.pool, taskBranchIssue.Key, claim.RoleImplementer)
}
