package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testStall is a cause no producer tells: a stall notice's held delivery is the same for every
// cause (tellStall, resolveStall), so these tests drive it directly, as each producer does.
const testStall record.StallCause = "test-stall"

// stallRows is every queued stall notice of LEGION-208, oldest first.
func stallRows(t *testing.T, pool *pgxpool.Pool) []record.RoleMessage {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 and issue = 'LEGION-208' and payload ? 'stall' order by id`,
		string(record.OutboxKindRoleMessage))
	if err != nil {
		t.Fatalf("read the stall notices: %v", err)
	}
	defer rows.Close()
	var got []record.RoleMessage
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a stall notice: %v", err)
		}
		var message record.RoleMessage
		if err := json.Unmarshal(payload, &message); err != nil {
			t.Fatalf("decode a stall notice: %v", err)
		}
		got = append(got, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the stall notices: %v", err)
	}
	return got
}

// onlyStallRow is LEGION-208's one queued stall notice, failing the test when the outbox holds
// none or more.
func onlyStallRow(t *testing.T, pool *pgxpool.Pool) record.RoleMessage {
	t.Helper()
	rows := stallRows(t, pool)
	if len(rows) != 1 {
		t.Fatalf("stall notices = %+v, want one", rows)
	}
	return rows[0]
}

// tellsStall is the workflow telling LEGION-208's phase owner of detail of testStall, with body,
// at engine's clock.
func tellsStall(t *testing.T, pool *pgxpool.Pool, engine *Engine, detail, body string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return engine.tellStall(ctx, tx, *issue, testStall, detail, body)
	})
}

// resolvesStall is the workflow reading detail of testStall resolved at LEGION-208's head.
func resolvesStall(t *testing.T, pool *pgxpool.Pool, engine *Engine, detail string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return engine.resolveStall(ctx, tx, *issue, testStall, detail)
	})
}

// stallStillOwed is what the executor's fence answers for row on its next attempt: whether the
// workflow still owes the row's stall to the owner the row names.
func stallStillOwed(t *testing.T, pool *pgxpool.Pool, engine *Engine, row record.RoleMessage) bool {
	t.Helper()
	var owed bool
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, _, _, err := StallNoticeAt(ctx, engine.store, tx, "LEGION-208", *row.Stall, claim.Token(row.Role))
		owed = issue != nil
		return err
	})
	return owed
}

// stallRowDelivered is the executor delivering row to launch told of its owner's claim: under the
// fact lock the row leaves the outbox and the workflow records its delivered end.
func stallRowDelivered(t *testing.T, pool *pgxpool.Pool, engine *Engine, row record.RoleMessage, told uint64) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from outbox where kind = $1 and issue = 'LEGION-208' and payload->'stall' = $2::jsonb`,
			string(record.OutboxKindRoleMessage), row.Stall); err != nil {
			return err
		}
		return StallNoticeEnded(ctx, engine.store, tx, "LEGION-208", *row.Stall, claim.Token(row.Role), true, told, 0, engine.now())
	})
}

// A stall is told to the owner of the phase the issue stands at, the owning architect where no
// worker owns it, once for its episode however often the workflow reads it again.
func TestAStallIsToldToThePhaseOwnerOncePerEpisode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
	}{
		{phase.Admitted, claim.RoleArchitect},
		{phase.Planning, claim.RolePlanner},
		{phase.Implementing, claim.RoleImplementer},
		{phase.Testing, claim.RoleTester},
		{phase.Reviewing, claim.RoleReviewer},
		{phase.Accepting, claim.RoleArchitect},
		{phase.Retro, claim.RoleImplementer},
		{phase.Merging, claim.RoleMerger},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			t.Parallel()
			status := PhaseStatus(tc.phase)
			if tc.phase == phase.Admitted {
				status = "in_progress"
			}
			pool := seedConflictIssue(t, tc.phase, status, record.PullRequest{})
			tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
			tellsStall(t, pool, readsAfter(time.Minute), "unit", "check unit failed again")
			rows := stallRows(t, pool)
			if len(rows) != 1 || rows[0].Role != treeRoleToken(t, "LEGION-208", tc.role) || rows[0].Body != "check unit failed" {
				t.Fatalf("stall notices = %+v, want one to the %s with the first text", rows, tc.role)
			}
			stall := rows[0].Stall
			if stall.Cause != testStall || stall.Detail != "unit" || stall.Head != conflictHead || stall.Phase != tc.phase ||
				stall.Number != 42 || stall.Generation != 1 || !stall.Since.Equal(firstConflictRead) || stall.SentLaunch != 0 {
				t.Fatalf("stall delivery = %+v, want unit of %s at %s in %s since the first read", stall, testStall, conflictHead, tc.phase)
			}
			notices := recordedPR(t, pool, "LEGION-208").StallNotices
			if len(notices) != 1 || notices[0].Owner != claim.Token(rows[0].Role) || notices[0].Delivered || notices[0].Body != "check unit failed" {
				t.Fatalf("recorded stall notices = %+v, want one undelivered entry owned by the %s", notices, tc.role)
			}
		})
	}
}

// Two details of one cause are two stalls: each is told, and resolving one leaves the other owed.
func TestTwoDetailsOfAStallAreToldAndResolvedApart(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
	tellsStall(t, pool, readsAfter(0), "lint", "check lint failed")
	rows := stallRows(t, pool)
	if len(rows) != 2 || rows[0].Stall.Detail != "unit" || rows[1].Stall.Detail != "lint" {
		t.Fatalf("stall notices = %+v, want one for unit and one for lint", rows)
	}
	resolvesStall(t, pool, readsAfter(time.Minute), "unit")
	if stallStillOwed(t, pool, readsAfter(time.Minute), rows[0]) {
		t.Fatal("the resolved unit stall is still owed")
	}
	if !stallStillOwed(t, pool, readsAfter(time.Minute), rows[1]) {
		t.Fatal("resolving unit ended the lint stall too")
	}
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 1 || notices[0].Detail != "lint" {
		t.Fatalf("recorded stall notices = %+v, want lint alone", notices)
	}
}

// A stall that resolves and comes back is a new episode: the old row ends undelivered and the
// owner is told again, while a row of the old episode never stands for the new one.
func TestAStallThatComesBackIsANewEpisode(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
	first := onlyStallRow(t, pool)
	stallRowDelivered(t, pool, readsAfter(time.Minute), first, 1)
	resolvesStall(t, pool, readsAfter(2*time.Minute), "unit")
	tellsStall(t, pool, readsAfter(3*time.Minute), "unit", "check unit failed on its rerun")
	rows := stallRows(t, pool)
	if len(rows) != 1 || rows[0].Body != "check unit failed on its rerun" || !rows[0].Stall.Since.Equal(firstConflictRead.Add(3*time.Minute)) {
		t.Fatalf("stall notices = %+v, want one of the new episode", rows)
	}
	if stallStillOwed(t, pool, readsAfter(3*time.Minute), first) {
		t.Fatal("a row of the first episode is owed in the second")
	}
}

// A stall nobody received follows the phase: the next phase's owner is assigned it, and the row
// to the old owner ends undelivered.
func TestAnUndeliveredStallFollowsThePhase(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.HandoffComplete{Issue: "LEGION-208", Generation: 1,
		Role: claim.RoleTester, Claim: "tester-claim", Commit: conflictHead, Verdict: "pass", Summary: "tested",
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("phase after the tester's pass = %s, want reviewing", got)
	}
	rows := stallRows(t, pool)
	if len(rows) != 2 || rows[1].Role != treeRoleToken(t, "LEGION-208", claim.RoleReviewer) || rows[1].Stall.Phase != phase.Reviewing ||
		rows[1].Body != "check unit failed" || !rows[1].Stall.Since.Equal(rows[0].Stall.Since) {
		t.Fatalf("stall notices = %+v, want the tester's row then one row of the same episode to the reviewer", rows)
	}
	if stallStillOwed(t, pool, readsAfter(time.Minute), rows[0]) {
		t.Fatal("the tester's row is still owed after the phase moved")
	}
	if !stallStillOwed(t, pool, readsAfter(time.Minute), rows[1]) {
		t.Fatal("the reviewer's row is not owed")
	}
}

// A stall a launch received stays with that owner: the phase moving on assigns nobody else, and a
// later launch of the owner is told once more while the stall stands.
func TestADeliveredStallIsToldToEachLaterLaunchOfItsOwner(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
	stallRowDelivered(t, pool, readsAfter(time.Minute), onlyStallRow(t, pool), 1)
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 1 || !notices[0].Delivered || notices[0].SentLaunch != 1 {
		t.Fatalf("recorded stall notices = %+v, want one delivered at launch 1", notices)
	}
	tellsStall(t, pool, readsAfter(2*time.Minute), "unit", "check unit failed")
	if rows := stallRows(t, pool); len(rows) != 0 {
		t.Fatalf("stall notices after another read of a delivered stall = %+v, want none", rows)
	}

	ready := intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Launch: 2}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), ready, ready)
	rows := stallRows(t, pool)
	if len(rows) != 1 || rows[0].Role != treeRoleToken(t, "LEGION-208", claim.RoleTester) || rows[0].Stall.SentLaunch != 2 {
		t.Fatalf("stall notices after launch 2 = %+v, want one to the tester sent at launch 2", rows)
	}
	stallRowDelivered(t, pool, readsAfter(4*time.Minute), rows[0], 2)
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), ready)
	if rows := stallRows(t, pool); len(rows) != 0 {
		t.Fatalf("stall notices after launch 2 was told = %+v, want none", rows)
	}

	applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.HandoffComplete{Issue: "LEGION-208", Generation: 1,
		Role: claim.RoleTester, Claim: "tester-claim", Commit: conflictHead, Verdict: "pass", Summary: "tested",
		HandoffRecord: "test-1", HandoffVersion: 1})
	if rows := stallRows(t, pool); len(rows) != 0 {
		t.Fatalf("stall notices after the phase moved past the owner that received it = %+v, want none", rows)
	}
}

// A row that ended undelivered, its owner's claim failed or retired, leaves the stall owed: the
// replacement's first launch of that role is sent it, where an ordinary role message would be gone.
func TestAStallWhoseRowEndedUndeliveredIsSentToTheNextLaunch(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
	row := onlyStallRow(t, pool)
	ended := readsAfter(time.Minute)
	applyInTx(t, pool, ended, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from outbox where kind = $1 and issue = 'LEGION-208' and payload ? 'stall'`,
			string(record.OutboxKindRoleMessage)); err != nil {
			return err
		}
		return StallNoticeEnded(ctx, ended.store, tx, "LEGION-208", *row.Stall, claim.Token(row.Role), false, 0, 0, ended.now())
	})
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 1 || notices[0].Delivered {
		t.Fatalf("recorded stall notices after an undelivered end = %+v, want the stall still owed", notices)
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Launch: 1})
	if again := onlyStallRow(t, pool); again.Body != row.Body || again.Stall.SentLaunch != 1 || !again.Stall.Since.Equal(row.Stall.Since) {
		t.Fatalf("stall notice at the next launch = %+v, want the same episode sent at launch 1", again)
	}
}

// A stall is of its head and of the pull request's open life: a new head and a close each end
// every entry, and the queued row with it.
func TestANewHeadOrACloseEndsEveryStall(t *testing.T) {
	t.Parallel()
	t.Run("a new head", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
		row := onlyStallRow(t, pool)
		applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead})
		if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
			t.Fatalf("recorded stall notices after the head moved = %+v, want none", notices)
		}
		if stallStillOwed(t, pool, readsAfter(time.Minute), row) {
			t.Fatal("the old head's stall is still owed")
		}
	})
	t.Run("a close", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		tellsStall(t, pool, readsAfter(0), "unit", "check unit failed")
		row := onlyStallRow(t, pool)
		applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42,
			HeadSHA: conflictHead, UpdatedAt: firstConflictRead.Add(time.Minute)})
		if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
			t.Fatalf("recorded stall notices after the close = %+v, want none", notices)
		}
		if stallStillOwed(t, pool, readsAfter(time.Minute), row) {
			t.Fatal("the closed pull request's stall is still owed")
		}
	})
}
