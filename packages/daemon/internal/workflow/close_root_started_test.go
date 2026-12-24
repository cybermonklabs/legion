package workflow

import (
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

func seedCarrierMerge(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: startedCarrier, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: startedCarrier,
		Project: "LEGION", Title: "carrier", Phase: phase.Done, Generation: 1, Status: record.DoneStatus, Rank: "W", LastDispatchSeq: 1})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, startedCarrier, record.Merge{Number: 50, Head: headTwo, SHA: waitLaterMerge,
			Base: "main", Repo: "sjawhar/legion"})
		return err
	})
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
		{name: "a done carrier whose own merge holds the work", status: "done", arrange: seedCarrierMerge, read: branchesRead("legion/LEGION-208"),
			posts: "Closed by its architect after its work started, folded into dispatch://LEGION-300: LEGION-300 carries the proof at 4abc85b2"},
		{name: "an open carrier of a branch that holds work main lacks", status: "in_progress",
			read: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 3, Head: headOne}}},
			posts: "Closed by its architect after its work started, folded into dispatch://LEGION-300 (its branch legion/LEGION-208 holds 3 commits its base lacks, at " +
				headOne + "): LEGION-300 carries the proof at 4abc85b2"},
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
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the carrier LEGION-300 is in icebox"},
		{name: "its carrier is of another project", carrier: "OTHR-9", code: "CLOSE_CARRIER_INVALID", says: "the carrier OTHR-9 is not an issue of project LEGION"},
		{name: "its carrier is unknown", carrier: "LEGION-301", code: "CLOSE_CARRIER_INVALID", says: "no Dispatch copy of the carrier LEGION-301"},
		{name: "its done carrier records no merge of its own", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			mirrorIssue(t, pool, startedCarrier, "done")
		}, carrier: startedCarrier, code: "CLOSE_CARRIER_INVALID", says: "the carrier LEGION-300 is done, and the daemon records no merge of its own"},
		{name: "an open issue is blocked by it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: "LEGION-400", Project: "LEGION", Seq: 1,
					Status: record.Carry("todo"), Blockers: record.Carry([]string{root.Key})})
			})
		}, carrier: startedCarrier, code: "CLOSE_AFTER_PHASE_STARTED",
			says: "LEGION-400 is blocked_by it, and its done would start them before LEGION-300 merges the work, so close_root changed nothing. " +
				"Move each onto the carrier first: dispatch issue blocker add --issue <dependent> --blocked-by LEGION-300, then dispatch issue blocker remove --issue <dependent> --blocked-by LEGION-208"},
		{name: "on its next change, an open issue is blocked by it", arrange: func(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
			root.NextChange = root.Generation
			seedIssue(t, pool, root)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: "LEGION-400", Project: "LEGION", Seq: 1,
					Status: record.Carry("todo"), Blockers: record.Carry([]string{root.Key})})
			})
		}, carrier: startedCarrier, code: "CLOSE_AFTER_MERGE",
			says: "LEGION-400 is blocked_by it, and its done would start them before LEGION-300 merges the work"},
		{name: "its branch holds work main lacks and nobody carries it",
			read: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 1, Head: headOne}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "its branch legion/LEGION-208 holds 1 commit its base lacks, at " + headOne + ", and nobody carries that work"},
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

func TestCloseRootTakesADoneCarrierOnlyWhereItsOwnMergeMerged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		pull   record.BlockerPull
		refuse bool
	}{
		{name: "its merge started and failed, as where it folded into this root", refuse: true,
			pull: record.BlockerPull{State: record.PullRequestClosed, ClosedAt: stepClock.Add(-time.Minute)}},
		{name: "control: its merge merged",
			pull: record.BlockerPull{State: record.PullRequestMerged, MergedAt: stepClock.Add(-time.Minute), ClosedAt: stepClock.Add(-time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := startedRoot(t)
			engine.store = record.NewStoreWithBlockerMerges("LEGION", time.Hour, func() time.Time { return stepClock })
			mirrorIssue(t, pool, startedCarrier, record.DoneStatus)
			pull := tc.pull
			pull.Repo, pull.HeadRepo, pull.Number, pull.Attributed = "sjawhar/legion", "sjawhar/legion", 51, true
			pull.Branch, pull.Base, pull.DefaultBranch, pull.CreatedAt = claim.IssueBranch(startedCarrier), "main", "main", stepClock.Add(-time.Hour)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.PutBlockerMergeReads(t.Context(), tx, []record.BlockerMerge{{
					Issue: startedCarrier, ReadAt: stepClock, Known: true, Repo: "sjawhar/legion", LegionRun: true, LocalGeneration: 1, GenerationObserved: true,
					CreatedAt: stepClock.Add(-2 * time.Hour),
					Plans:     []record.BlockerPlan{{Generation: 1, MadeAt: stepClock.Add(-2 * time.Hour), Merging: []string{"proof"}, NeedsKnown: true}},
					Merges:    []record.BlockerTaskMerge{{Generation: 1, Task: "proof", Repo: "sjawhar/legion", Number: 51, StartedAt: stepClock.Add(-30 * time.Minute)}},
					Pulls:     []record.BlockerPull{pull},
				}})
			})

			result := applyFacts(t, pool, engine)("close", intake.CloseRoot{Issue: root.Key, Reason: "LEGION-300 carries the proof",
				Carrier: startedCarrier, Branches: branchesRead("legion/LEGION-208")})
			if !tc.refuse {
				mustTake(t, "the close into a done carrier whose merge merged", result)
				assertClosedByItsArchitect(t, pool, engine, root.Key,
					"Closed by its architect after its work started, folded into dispatch://LEGION-300: LEGION-300 carries the proof")
				return
			}
			const says = "the carrier LEGION-300 is done, and the daemon records no merge of its own"
			if result.Refusal == nil || result.Refusal.Code != "CLOSE_CARRIER_INVALID" || !strings.Contains(result.Refusal.Message, says) {
				t.Fatalf("the close = %+v, want refused CLOSE_CARRIER_INVALID saying %q", result.Refusal, says)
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
