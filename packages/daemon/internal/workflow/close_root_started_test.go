package workflow

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const startedCarrier = "LEGION-300"

func startedRoot(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	started := issueOf(t, pool, engine, root.Key)
	if started.Phase != phase.Implementing {
		t.Fatalf("the premise: %s stands in %s, want implementing", root.Key, started.Phase)
	}
	seedClaimTurn(t, pool, root.Key, claim.RoleArchitect, "last_turn_start")
	seedClaimTurn(t, pool, root.Key, claim.RoleImplementer, "last_turn_start")
	mirrorIssue(t, pool, root.Key, "in_progress", "legion")
	return pool, engine, started
}

func mirrorIssue(t *testing.T, pool *pgxpool.Pool, key, status string, labels ...string) {
	t.Helper()
	if labels == nil {
		labels = []string{}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var seq int64
		if err := tx.QueryRow(t.Context(), `select coalesce(max(dispatch_seq), 0) + 1 from dispatch_issues where key = $1`, key).Scan(&seq); err != nil {
			return err
		}
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Labels: record.Carry(labels)})
	})
}

func closeRowReason(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var reasons []string
	rows, err := pool.Query(t.Context(), `select payload->>'reason' from outbox where kind = 'dispatch_status' and issue = $1 and payload->>'kind' = $2`,
		key, string(record.CloseStatusRow))
	if err != nil {
		t.Fatalf("read the close rows of %s: %v", key, err)
	}
	if reasons, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(reasons) != 1 {
		t.Fatalf("the close rows of %s = %q, %v; want one", key, reasons, err)
	}
	return reasons[0]
}

func assertClosedByItsArchitect(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, reason string) {
	t.Helper()
	got := issueOf(t, pool, engine, key)
	if got.Phase != phase.Done || got.Status != record.DoneStatus || got.LingerUntil == nil {
		t.Fatalf("%s after the close stands in %s, status %s, linger %v; want done, parked in done, lingering", key, got.Phase, got.Status, got.LingerUntil)
	}
	if posted := closeRowReason(t, pool, key); posted != reason {
		t.Fatalf("the close posts %q, want %q", posted, reason)
	}
	assertOutboxCount(t, pool, "linger_close", 1)
}

func seedClosedCarrier(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: startedCarrier, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: startedCarrier,
		Project: "LEGION", Title: "carrier", Phase: phase.Done, Generation: 1, Status: record.DoneStatus, Rank: "W", LastDispatchSeq: 1,
		LingerUntil: new(stepClock.Add(time.Hour))})
}

func TestAnArchitectClosesItsStartedRootFoldedIntoItsCarrier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  string
		arrange func(t *testing.T, pool *pgxpool.Pool)
		read    *intake.BranchesRead
		posts   string
	}{
		{name: "an open carrier", status: "in_progress", read: branchesRead("legion/LEGION-208"),
			posts: "Closed by its architect after its work started, folded into dispatch://LEGION-300: LEGION-300 carries the proof at 4abc85b2"},
		{name: "a carrier in backlog whose linger after its own run ended", status: "backlog", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedIssue(t, pool, record.Issue{Key: startedCarrier, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: startedCarrier,
				Project: "LEGION", Title: "carrier", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "W", LastDispatchSeq: 1,
				LingerUntil: new(stepClock.Add(-time.Hour))})
		}, read: branchesRead("legion/LEGION-208"),
			posts: "Closed by its architect after its work started, folded into dispatch://LEGION-300: LEGION-300 carries the proof at 4abc85b2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := startedRoot(t)
			mirrorIssue(t, pool, startedCarrier, tc.status)
			if tc.arrange != nil {
				tc.arrange(t, pool)
			}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: root.Key, Repo: "sjawhar/legion", Number: 41,
				Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})

			mustTake(t, "the architect's close of its folded root", applyFacts(t, pool, engine)("close",
				intake.CloseRoot{Issue: root.Key, Reason: "LEGION-300 carries the proof at 4abc85b2", Carrier: startedCarrier, Branches: tc.read}))

			assertClosedByItsArchitect(t, pool, engine, root.Key, tc.posts)
			told := "dispatch://LEGION-208 was closed by its architect, folded into this issue, which carries its requirement now: LEGION-300 carries the proof at 4abc85b2"
			if got := dispatchMessages(t, pool, startedCarrier); !slices.Equal(got, []string{told}) {
				t.Fatalf("the comments the close posts on its carrier = %q, want %q", got, told)
			}
		})
	}
}

func TestAnArchitectClosesItsStartedRootThatNeverOpenedAPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read *intake.BranchesRead
	}{
		{name: "its branch holds nothing main lacks", read: branchesRead("legion/LEGION-208")},
		{name: "main holds the changes of its branch", read: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 2, InBase: true}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := startedRoot(t)

			mustTake(t, "the architect's close of a root that needs no change", applyFacts(t, pool, engine)("close",
				intake.CloseRoot{Issue: root.Key, Reason: "main's proof already holds against the new statements", Branches: tc.read}))

			assertClosedByItsArchitect(t, pool, engine, root.Key,
				"Closed by its architect after its work started, with no pull request ever opened: main's proof already holds against the new statements")
		})
	}
}

func TestAnArchitectClosesItsMergedRootWithNothingOpen(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	mirrorIssue(t, rig.pool, waitRoot, "testing", "legion")
	withdrawn := rig.seedDefect(waitRoot, "a composed example is missing")
	if _, err := rig.pool.Exec(t.Context(), `update defects set withdrawn_at = now(), withdraw_reason = 'moot' where id = $1`, withdrawn); err != nil {
		t.Fatalf("withdraw defect %d: %v", withdrawn, err)
	}

	mustTake(t, "the architect's close of its merged root", rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "its proof is on main", Generation: waitGeneration,
		Branches: branchesRead("legion/" + waitRoot)}))

	got := rig.issue(waitRoot)
	if got.Phase != phase.Done || got.Status != record.DoneStatus || got.NextChange != 0 {
		t.Fatalf("%s after the close stands in %s, status %s, next change %d; want done with no next change", waitRoot, got.Phase, got.Status, got.NextChange)
	}
	if stored := rig.stored(waitRoot); stored.Closed == nil {
		t.Fatalf("the close wait of %s = %+v, want it closed", waitRoot, stored)
	}
	if posted := closeRowReason(t, rig.pool, waitRoot); posted != "Closed by its architect after its work merged: its proof is on main" {
		t.Fatalf("the close posts %q", posted)
	}
}

func TestCloseRootOfAStartedRootNamesWhatIsInTheWay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, pool *pgxpool.Pool, root record.Issue)
		carrier string
		read    *intake.BranchesRead
		unread  bool
		code    string
		says    string
	}{
		{name: "a worker of its tree is in a turn", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			if _, err := pool.Exec(t.Context(), `update claims set state = 'working' where token = $1`,
				treeRoleToken(t, root.Key, claim.RoleImplementer)); err != nil {
				t.Fatalf("start the implementer's turn: %v", err)
			}
		}, carrier: startedCarrier, code: "CLOSE_AFTER_PHASE_STARTED",
			says: "its worker legion-legion-legion-208-implementer began a turn and is still in it"},
		{name: "a pull request of its tree is open", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
		}, carrier: startedCarrier, code: "CLOSE_AFTER_PHASE_STARTED", says: "pull request sjawhar/legion#42 is open"},
		{name: "it opened a pull request and names no carrier", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: root.Key, Repo: "sjawhar/legion", Number: 41,
				Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
		}, code: "CLOSE_AFTER_PHASE_STARTED", says: "pull request sjawhar/legion#41 of its tree was opened while none of its work merged, and the close names no carrier"},
		{name: "a person asked for it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			mirrorIssue(t, pool, root.Key, "in_progress", "legion", "person-request")
		}, carrier: startedCarrier, code: "CLOSE_AFTER_PHASE_STARTED", says: "it holds the label person-request"},
		{name: "its carrier is in icebox", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			mirrorIssue(t, pool, startedCarrier, "icebox")
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the carrier LEGION-300 is icebox in Dispatch, so it is not open"},
		{name: "its carrier is of another project", carrier: "OTHR-9", code: "CLOSE_CARRIER_INVALID", says: "the carrier OTHR-9 is not an issue of project LEGION"},
		{name: "its carrier is unknown", carrier: "LEGION-301", code: "CLOSE_CARRIER_INVALID", says: "no Dispatch copy of the carrier LEGION-301"},
		{name: "its carrier is done", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			mirrorIssue(t, pool, startedCarrier, "done")
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the carrier LEGION-300 is done in Dispatch, so it is not open"},
		{name: "its carrier is in retro", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			mirrorIssue(t, pool, startedCarrier, "retro")
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the carrier LEGION-300 is retro in Dispatch, so it is not open"},
		{name: "its carrier closed folded into it, and Dispatch's copy lags", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedClosedCarrier(t, pool)
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the daemon records the carrier LEGION-300 as done, closed or leaving the workflow"},
		{name: "its carrier left the workflow for backlog and still lingers", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			mirrorIssue(t, pool, startedCarrier, "backlog")
			seedIssue(t, pool, record.Issue{Key: startedCarrier, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: startedCarrier,
				Project: "LEGION", Title: "carrier", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "W", LastDispatchSeq: 1,
				LingerUntil: new(stepClock.Add(time.Hour))})
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the daemon records the carrier LEGION-300 as backlog, closed or leaving the workflow"},
		{name: "an open issue is blocked by it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: "LEGION-400", Project: "LEGION", Seq: 1,
					Status: record.Carry("todo"), Blockers: record.Carry([]string{root.Key})})
			})
		}, carrier: startedCarrier, code: "CLOSE_DEPENDENTS_OPEN",
			says: "LEGION-400 is blocked_by LEGION-208, and the done of LEGION-208 would start them before LEGION-300, the issue it folds into, is done, so close_root changed nothing. " +
				"Move each onto the carrier first: dispatch issue blocker add --issue <dependent> --blocked-by LEGION-300, then dispatch issue blocker remove --issue <dependent> --blocked-by LEGION-208"},
		{name: "on its next change, an open issue is blocked by it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			root.NextChange = root.Generation
			seedIssue(t, pool, root)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: "LEGION-400", Project: "LEGION", Seq: 1,
					Status: record.Carry("todo"), Blockers: record.Carry([]string{root.Key})})
			})
		}, carrier: startedCarrier, code: "CLOSE_DEPENDENTS_OPEN",
			says: "LEGION-400 is blocked_by LEGION-208"},
		{name: "an open issue of another project is blocked by it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: "OTHR-7", Project: "OTHR", Seq: 1,
					Status: record.Carry("todo"), Blockers: record.Carry([]string{root.Key})})
			})
		}, carrier: startedCarrier, code: "CLOSE_DEPENDENTS_OPEN",
			says: "OTHR-7 is blocked_by LEGION-208, and the done of LEGION-208 would start them before LEGION-300, the issue it folds into, is done"},
		{name: "its carrier is blocked by it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: startedCarrier, Project: "LEGION", Seq: 2,
					Blockers: record.Carry([]string{root.Key})})
			})
		}, carrier: startedCarrier, code: "CLOSE_DEPENDENTS_OPEN",
			says: "The carrier LEGION-300 is blocked_by LEGION-208, so close_root changed nothing. " +
				"Remove the carrier's own blocker rather than move it, since Dispatch refuses an issue blocked by itself: dispatch issue blocker remove --issue LEGION-300 --blocked-by LEGION-208; then close again"},
		{name: "its branch holds work main lacks",
			read: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 1, Head: headOne}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "its branch legion/LEGION-208 holds 1 commit its base lacks, at " + headOne + ", which the close would leave behind"},
		{name: "it folds, and its branch holds work main lacks", carrier: startedCarrier,
			read: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 3, Head: headOne}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "its branch legion/LEGION-208 holds 3 commits its base lacks, at " + headOne + ", which the close would leave behind"},
		{name: "a pull request the record does not hold is open on its branch", carrier: startedCarrier,
			read: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", OpenPullRequests: []int{43}}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "pull request #43 is open on legion/LEGION-208"},
		{name: "the close read none of its branches", carrier: startedCarrier, unread: true, code: "CLOSE_BRANCHES_UNREAD", says: "legion/LEGION-208"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := startedRoot(t)
			mirrorIssue(t, pool, startedCarrier, "in_progress")
			if tc.arrange != nil {
				tc.arrange(t, pool, root)
			}

			read := tc.read
			if read == nil && !tc.unread {
				read = branchesRead("legion/LEGION-208")
			}
			result := applyFacts(t, pool, engine)("close", intake.CloseRoot{Issue: root.Key, Reason: "folded", Carrier: tc.carrier, Branches: read})
			if result.Refusal == nil || result.Refusal.Code != tc.code || !strings.Contains(result.Refusal.Message, tc.says) {
				t.Fatalf("the close = %+v, want refused %s saying %q", result.Refusal, tc.code, tc.says)
			}
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing || got.LingerUntil != nil {
				t.Fatalf("%s after the refused close stands in %s, linger %v; want it still implementing", root.Key, got.Phase, got.LingerUntil)
			}
			assertOutboxCount(t, pool, "linger_close", 0)
		})
	}
}

func TestCloseRootOfAMergedRootIsRefusedWhileADefectOfItIsOpen(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	mirrorIssue(t, rig.pool, waitRoot, "testing", "legion")
	open := rig.seedDefect(waitRoot, "a composed example is missing")

	result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "its proof is on main", Generation: waitGeneration})
	if result.Refusal == nil || result.Refusal.Code != "CLOSE_AFTER_MERGE" || !strings.Contains(result.Refusal.Message, "its defect "+strconv.FormatInt(open, 10)+" is open") {
		t.Fatalf("the close = %+v, want refused CLOSE_AFTER_MERGE naming defect %d", result.Refusal, open)
	}
	rig.stands(waitRoot, phase.Verifying, "testing")
}
