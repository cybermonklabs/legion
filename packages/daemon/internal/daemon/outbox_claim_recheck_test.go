package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAnArchitectRecheckRetriesOnlyTheFailedLaunchItNames(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		state                supervise.ClaimState
		launch               uint64
		pause                bool
		pauseDuringPodRead   bool
		stopDuringPodRead    bool
		readmitDuringPodRead bool
		wantStarts           int
	}{
		{name: "matching failure", state: supervise.StateFailed, launch: 2, wantStarts: 1},
		{name: "newer failure", state: supervise.StateFailed, launch: 3},
		{name: "project paused", state: supervise.StateFailed, launch: 2, pause: true},
		{name: "project paused during the pod read", state: supervise.StateFailed, launch: 2, pauseDuringPodRead: true},
		{name: "issue stopped during the pod read", state: supervise.StateFailed, launch: 2, stopDuringPodRead: true},
		{name: "issue re-admitted during the pod read", state: supervise.StateFailed, launch: 2, readmitDuringPodRead: true},
		{name: "retired", state: supervise.StateRetired, launch: 2},
		{name: "suspended", state: supervise.StateSuspended, launch: 2},
		{name: "no claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			runner, sup, rt, issue := podWaitRunner(t, nil)
			token := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if tc.state != "" {
				c := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
					Role: claim.RoleArchitect, State: tc.state, Generation: tc.launch}
				if tc.state == supervise.StateSuspended {
					c.SuspendedBy = supervise.SuspendedByOperator
				}
				if _, _, err := createPinnedForTest(t, sup, ctx, c, ""); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			var paused bool
			pauseProject := func() {
				if _, err := runner.pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', $1, 'operator', 'pause the project')`, now); err != nil {
					t.Fatal(err)
				}
				paused = true
			}
			if tc.pause {
				pauseProject()
			}
			if tc.pauseDuringPodRead {
				sup.deps.Runtime = recheckPodReadRuntime{Runtime: rt, read: pauseProject}
			}
			changed := false
			if tc.stopDuringPodRead || tc.readmitDuringPodRead {
				sup.deps.Runtime = recheckPodReadRuntime{Runtime: rt, read: func() {
					next := issue
					if tc.stopDuringPodRead {
						next.Status, next.DispatchStatus = "backlog", "backlog"
						putOutboxIssue(t, runner.pool, runner.records, next)
					} else {
						next.Generation++
						readmitOutboxRoot(t, runner.pool, runner.records, next)
					}
					changed = true
				}}
			}
			launch := uint64(2)
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
				Generation: issue.TreeRun(), RecheckFailedLaunch: &launch}, now)
			enqueueOutbox(t, runner.pool, runner.records, row)
			id := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.pauseDuringPodRead && !paused {
				t.Fatal("the recheck never read the pod, so the test did not open the pause during the read")
			}
			if (tc.stopDuringPodRead || tc.readmitDuringPodRead) && !changed {
				t.Fatal("the recheck did not read the pod, so the lifecycle change did not happen")
			}
			if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != tc.wantStarts {
				t.Fatalf("recheck caused %d runtime starts, want %d", got, tc.wantStarts)
			}
			if tc.pause {
				var matching, untouched bool
				err := runner.pool.QueryRow(ctx, `select payload = $4::jsonb,
					attempts = 0 and lease_token = '' and lease_until is null and last_error = '' and next_at = $5
					from outbox where id = $1 and issue = $2 and kind = $3`,
					id, row.Issue, string(row.Kind), string(row.Payload), row.NextAt).Scan(&matching, &untouched)
				if got := outboxRows(t, runner.pool); err != nil || got != 1 || !matching || !untouched {
					t.Fatalf("paused recheck left %d rows, matching=%t untouched=%t err=%v; want only the original unleased start", got, matching, untouched, err)
				}
			} else if got := outboxRows(t, runner.pool); got != 0 {
				t.Fatalf("recheck left %d outbox rows, want none", got)
			}
		})
	}
}

func TestAFailedArchitectRecheckDoesNotReadAPodForReservedCleanup(t *testing.T) {
	t.Parallel()
	runner, sup, rt, issue := podWaitRunner(t, nil)
	ctx := t.Context()
	token := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2}
	if _, _, err := createPinnedForTest(t, sup, ctx, c, ""); err != nil {
		t.Fatal(err)
	}
	reserveArchitectRecoveryCleanup(t, runner, issue)
	read := false
	sup.deps.Runtime = recheckPodReadRuntime{Runtime: rt, read: func() { read = true }}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
		Generation: issue.TreeRun(), RecheckFailedLaunch: &c.Generation}, time.Now())
	err := runner.execute(ctx, row)
	if read {
		t.Fatalf("the queued recovery read the pod after cleanup was reserved; execute returned %v", err)
	}
	if err != nil {
		t.Fatalf("the queued recovery did not finish without acting: %v", err)
	}
	if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("the queued recovery started %d processes after cleanup was reserved", got)
	}
}

func TestAFailedRootArchitectsNoticeWaitsBeforeItsRetryIsQueued(t *testing.T) {
	t.Parallel()
	runner, sup, _, issue := podWaitRunner(t, nil)
	ctx := t.Context()
	token := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2}
	if _, _, err := createPinnedForTest(t, sup, ctx, c, ""); err != nil {
		t.Fatal(err)
	}
	notice := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: issue.Phase,
		Failure: &record.NoticeFailure{Cause: "died", Detail: "the process ended during its task"}}
	row := mustOutboxRow(t, issue.Key, notice, time.Now())
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: issue, issues: map[string]record.Issue{issue.Key: issue}}}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("the test requires no queued start yet, got %d rows", got)
	}
	if err := runner.noticeAnswered(ctx, row, notice, tree, token, notify.ErrNoHolder); !errors.Is(err, errNoticeWaits) {
		t.Fatalf("a failed active architect's notice = %v, want it held for the daemon's recovery", err)
	}
	tree.root.Status = "backlog"
	if err := runner.noticeAnswered(ctx, row, notice, tree, token, notify.ErrNoHolder); err != nil {
		t.Fatalf("a stopped issue's notice must not keep waiting for recovery: %v", err)
	}
	tree.root = issue
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
		Generation: issue.TreeRun(), RecheckFailedLaunch: &c.Generation,
	}, time.Now()))
	reserveArchitectRecoveryCleanup(t, runner, issue)
	if err := runner.noticeAnswered(ctx, row, notice, tree, token, notify.ErrNoHolder); err != nil {
		t.Fatalf("a queued retry on a tree reserved for cleanup kept the notice waiting: %v", err)
	}
}

func reserveArchitectRecoveryCleanup(t *testing.T, runner *outbox, issue record.Issue) {
	t.Helper()
	// Reserve cleanup without changing the mirrored issue's active status.
	if err := store.TransactScoped(t.Context(), runner.pool, "test reserve cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", issue.Tree, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type recheckPodReadRuntime struct {
	runtime.Runtime
	read func()
}

func (r recheckPodReadRuntime) PodLacks(string, claim.Agent, claim.Role) (string, runtime.PodLack) {
	r.read()
	return "", runtime.PodLack{}
}
