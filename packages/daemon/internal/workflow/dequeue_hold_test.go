package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge hold keeps the issue's merger and its pull request: a dequeue GitHub reports while the
// issue is held from merging is read and told to the merger as one in merging is
// (dispatch://INFRA-6565 R4 gap 9), since the hold is no move out of merging. An issue held from
// another phase is not merging, and its dequeue reads nothing. Two dequeues of one head are two
// reads, and each read that finds no merge is a message of its own.
func TestADequeueDuringAMergeHoldReachesTheMerger(t *testing.T) {
	t.Parallel()
	dequeued := intake.PullRequestDequeued{Repo: "sjawhar/legion", Number: 42, HeadSHA: conflictHead}
	for _, tc := range []struct {
		name  string
		from  phase.Phase
		reads int
	}{
		{"held from merging", phase.Merging, 1},
		{"held from testing", phase.Testing, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, tc.from, PhaseStatus(tc.from), record.PullRequest{})
			holdFrom(t, pool, "LEGION-208", tc.from)
			applyRefusingNothing(t, pool, readsAfter(time.Minute), dequeued)
			if got := rowsOfKind(t, pool, record.OutboxKindMergeQueueRead); got != tc.reads {
				t.Fatalf("merge-queue reads after the dequeue = %d, want %d", got, tc.reads)
			}
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.MergeQueueReadDone{Issue: "LEGION-208", Number: 42, Head: conflictHead})
			if got := rowsOfKind(t, pool, record.OutboxKindMergeQueueRemoval); got != tc.reads {
				t.Fatalf("merge-queue removal messages after the read = %d, want %d", got, tc.reads)
			}
		})
	}
	t.Run("two dequeues of one head while held", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "merging", record.PullRequest{})
		holdFrom(t, pool, "LEGION-208", phase.Merging)
		applyRefusingNothing(t, pool, readsAfter(time.Minute), dequeued)
		applyRefusingNothing(t, pool, readsAfter(2*time.Minute), dequeued)
		if got := rowsOfKind(t, pool, record.OutboxKindMergeQueueRead); got != 2 {
			t.Fatalf("merge-queue reads after two dequeues = %d, want 2", got)
		}
	})
}

// A dequeue message no launch heard, its merger's claim failed or retired, stays owed to the merger
// as a held stall notice: the next launch of the merger is sent it, a delivery to that launch ends
// it, and a second dequeue of the same head is a second notice. It is the merger's alone, so a move
// out of merging ends it rather than handing it to the next phase's owner.
func TestAnUndeliveredDequeueStaysOwedToTheNextMerger(t *testing.T) {
	t.Parallel()
	undelivered := func(row int64) intake.MergeQueueRemovalUndelivered {
		return intake.MergeQueueRemovalUndelivered{Issue: "LEGION-208", Number: 42, Head: conflictHead, Row: row, Body: "pull request #42 left the merge queue"}
	}
	t.Run("the next launch is told, once", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "merging", record.PullRequest{})
		applyRefusingNothing(t, pool, readsAfter(time.Minute), undelivered(7), undelivered(9))
		rows := stallRows(t, pool)
		if len(rows) != 2 || rows[0].Stall.Cause != record.StallDequeued || rows[0].Role != treeRoleToken(t, "LEGION-208", claim.RoleMerger) ||
			rows[0].Body != "pull request #42 left the merge queue" || rows[0].Stall.Detail == rows[1].Stall.Detail {
			t.Fatalf("stall notices = %+v, want two dequeues owed to the merger", rows)
		}
		first := rows[0]
		applyInTx(t, pool, readsAfter(2*time.Minute), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from outbox where kind = $1 and issue = 'LEGION-208'`, string(record.OutboxKindRoleMessage)); err != nil {
				return err
			}
			engine := readsAfter(2 * time.Minute)
			for _, row := range rows {
				if err := StallNoticeEnded(ctx, engine.store, tx, "LEGION-208", *row.Stall, claim.Token(row.Role), false, 0, 0, engine.now()); err != nil {
					return err
				}
			}
			return nil
		})
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleMerger, Launch: 2})
		if rows := stallRows(t, pool); len(rows) != 2 || rows[0].Stall.SentLaunch != 2 {
			t.Fatalf("stall notices at the next launch = %+v, want both sent at launch 2", rows)
		}
		stallRowDelivered(t, pool, readsAfter(4*time.Minute), onlyOf(t, stallRows(t, pool), first.Stall.Detail), 2)
		for _, n := range recordedPR(t, pool, "LEGION-208").StallNotices {
			if n.Detail == first.Stall.Detail {
				t.Fatalf("the delivered dequeue %s is still on the record: %+v", first.Stall.Detail, n)
			}
		}
	})
	t.Run("a move out of merging ends it", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "merging", record.PullRequest{})
		applyRefusingNothing(t, pool, readsAfter(time.Minute), undelivered(7))
		applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger,
			To: phase.Implementing, Reason: "the head needs work"})
		if got := issuePhase(t, pool); got != phase.Implementing {
			t.Fatalf("phase after the backward move = %s, want implementing", got)
		}
		if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
			t.Fatalf("stall notices after the move out of merging = %+v, want none", notices)
		}
		for _, row := range stallRows(t, pool) {
			if row.Role != treeRoleToken(t, "LEGION-208", claim.RoleMerger) {
				t.Fatalf("the dequeue went to %s after the move, want nobody but the merger", row.Role)
			}
		}
	})
}

// onlyOf is the one stall notice of rows whose detail is detail.
func onlyOf(t *testing.T, rows []record.RoleMessage, detail string) record.RoleMessage {
	t.Helper()
	for _, row := range rows {
		if row.Stall.Detail == detail {
			return row
		}
	}
	t.Fatalf("no stall notice of detail %s in %+v", detail, rows)
	return record.RoleMessage{}
}
