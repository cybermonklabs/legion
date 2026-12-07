package workflow

import (
	"fmt"
	"reflect"
	"slices"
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

// A head pushed to the pull request of an issue in merging is read in Git, ask or none: the push
// records the read pending on the record's merge forward, for that head over the one before it,
// and queues one forward_merge_read row beside exactly the rows the release before this one writes
// for the same push. After a merge forward the merger was asked for, that is the landed message to
// the merger, and the merger's task still says the head needs no new review. With no ask it is no
// row at all, and the merger's task says nothing of a merge forward: the read is the record's only
// member, so no reader takes it for an ask that landed. The outbox's read of the head is owed
// (ForwardMergeReadAt). What Git shows (intake.ForwardMergeComputed) is written on the read,
// ForwardClean for a clean forward merge and ForwardNeedsReview otherwise, and the fact writes no
// outbox row, so it sends no message and starts no role, and it leaves the issue's phase and
// place, the merger's phases row and the merger's task as they were; the read is then owed no
// more, and the same fact again, with the other answer, writes nothing. A read of a head the pull
// request moved past writes nothing, and only the read of the newest head is owed.
//
// The fault this catches is the engine sending the merger's message or starting the reviewer on
// the fact. Its control: forwardMergeComputed that queues the merger's MergeForwardLanded message
// fails this test at the rows the fact wrote.
func TestAForwardMergeReadRecordsItsProofAndMovesNothing(t *testing.T) {
	t.Parallel()
	const newest = "3333333333333333333333333333333333333333"
	landed := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardLanded, Head: conflictHead, Landed: forwardHead,
		Base: "main", Phase: phase.Merging, PullRequest: 42, Why: record.ConflictMergeNext}
	read := record.ForwardMergeRead{Number: 42, OldHead: conflictHead, Head: forwardHead}
	noReview := "needs no new review"
	for _, tc := range []struct {
		name string
		seed func(t *testing.T) *pgxpool.Pool
		// before is every row the release before this one writes for the push, in order.
		before []record.OutboxPayload
		// merged is whether the merger's task says the head needs no new review, as the release
		// before says it.
		merged bool
	}{
		{name: "a new head after the merger's asked merge forward", seed: func(t *testing.T) *pgxpool.Pool { return mergerAskedInMerging(t, "") },
			before: []record.OutboxPayload{landed}, merged: true},
		{name: "a new head with no ask", seed: func(t *testing.T) *pgxpool.Pool {
			return seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		}},
	} {
		for _, clean := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, clean %t", tc.name, clean), func(t *testing.T) {
				t.Parallel()
				pool := tc.seed(t)
				mark := lastOutboxID(t, pool)
				pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
				if got, want := payloadsSince(t, pool, mark), append(slices.Clone(tc.before), read); !reflect.DeepEqual(got, want) {
					t.Fatalf("the push queued %#v, want the release before's rows and one read, %#v", got, want)
				}
				pr := recordedPR(t, pool, "LEGION-208")
				if mf := pr.MergeForward; mf == nil || mf.Read == nil || *mf.Read != (record.ForwardRead{OldHead: conflictHead, Head: forwardHead}) {
					t.Fatalf("the record's merge forward after the push is %+v, want the read of %s over %s pending", mf, forwardHead, conflictHead)
				}
				if mf := pr.MergeForward; mf.Asks() != tc.merged || mergedForwardHead(pr) != tc.merged {
					t.Fatalf("the record's merge forward %+v asks %t and reads as landed at the head %t, want %t: the read is no ask", mf, mf.Asks(),
						mergedForwardHead(pr), tc.merged)
				}
				if owed := forwardReadOwed(t, pool, read); !owed {
					t.Fatal("the outbox owes no read of the pushed head")
				}
				issue, merger := storedIssue(t, pool, "LEGION-208"), phaseRowOf(t, pool, claim.RoleMerger)
				task := startReport(issue, merger, &pr)
				if strings.Contains(task, noReview) != tc.merged {
					t.Fatalf("the merger's task reads %q, want it to say %q: %t", task, noReview, tc.merged)
				}

				mark = lastOutboxID(t, pool)
				computed := intake.ForwardMergeComputed{Issue: "LEGION-208", Number: 42, OldHead: conflictHead, Head: forwardHead, Clean: clean}
				applyRefusingNothing(t, pool, readsAfter(4*time.Minute), computed)
				if got := payloadsSince(t, pool, mark); len(got) != 0 {
					t.Fatalf("Git's read of the head queued %#v, want no row: it sends no message and starts no role", got)
				}
				want := record.ForwardRead{OldHead: conflictHead, Head: forwardHead, State: record.ForwardNeedsReview}
				if clean {
					want.State = record.ForwardClean
				}
				pr = recordedPR(t, pool, "LEGION-208")
				if got := pr.MergeForward.Read; got == nil || *got != want {
					t.Fatalf("the record's read after Git's read is %+v, want %+v", got, want)
				}
				if got := storedIssue(t, pool, "LEGION-208"); !reflect.DeepEqual(got, issue) {
					t.Fatalf("Git's read of the head left the issue as %+v, want it as it was, %+v", got, issue)
				}
				if got := phaseRowOf(t, pool, claim.RoleMerger); !reflect.DeepEqual(got, merger) {
					t.Fatalf("Git's read of the head left the merger's row as %+v, want it as it was, %+v", got, merger)
				}
				if got := startReport(issue, merger, &pr); got != task {
					t.Fatalf("Git's read of the head made the merger's task read %q, want it as it was, %q", got, task)
				}
				if owed := forwardReadOwed(t, pool, read); owed {
					t.Fatal("the outbox still owes the read of the head Git read")
				}

				computed.Clean = !clean
				applyRefusingNothing(t, pool, readsAfter(5*time.Minute), computed)
				if got := recordedPR(t, pool, "LEGION-208").MergeForward.Read; got == nil || *got != want {
					t.Fatalf("a second answer for the head Git read made the record's read %+v, want %+v", got, want)
				}
				if got := payloadsSince(t, pool, mark); len(got) != 0 {
					t.Fatalf("a second answer for the head Git read queued %#v, want no row", got)
				}
			})
		}
	}

	t.Run("a read of a head the pull request moved past writes nothing", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		mark := lastOutboxID(t, pool)
		pushedInMerging(t, pool, 4*time.Minute, forwardHead, newest)
		next := record.ForwardMergeRead{Number: 42, OldHead: forwardHead, Head: newest}
		if got := payloadsSince(t, pool, mark); !reflect.DeepEqual(got, []record.OutboxPayload{next}) {
			t.Fatalf("the second push with no ask queued %#v, want its read alone, %#v", got, next)
		}
		mark = lastOutboxID(t, pool)
		applyRefusingNothing(t, pool, readsAfter(5*time.Minute),
			intake.ForwardMergeComputed{Issue: "LEGION-208", Number: 42, OldHead: conflictHead, Head: forwardHead, Clean: true})
		if got := payloadsSince(t, pool, mark); len(got) != 0 {
			t.Fatalf("the read of a head the pull request moved past queued %#v, want no row", got)
		}
		pr := recordedPR(t, pool, "LEGION-208")
		if mf := pr.MergeForward; mf == nil || mf.Asks() || mf.Read == nil || *mf.Read != (record.ForwardRead{OldHead: forwardHead, Head: newest}) {
			t.Fatalf("the record's merge forward is %+v, want the newest head's read pending and no ask", mf)
		}
		if forwardReadOwed(t, pool, read) || !forwardReadOwed(t, pool, next) {
			t.Fatalf("the outbox owes the read of %s %t and of %s %t, want the newest alone", forwardHead, forwardReadOwed(t, pool, read),
				newest, forwardReadOwed(t, pool, next))
		}
	})
}

// pushedInMerging is a synchronize of #42 from before to head, applied d after the first read,
// as a push of the merger's.
func pushedInMerging(t *testing.T, pool *pgxpool.Pool, d time.Duration, before, head string) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(d), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: head, Before: before, Sender: "legion-merger[bot]"})
}

// payloadsSince is the payload of each row queued on LEGION-208 after mark, in queue order; a row
// of another issue fails the test.
func payloadsSince(t *testing.T, pool *pgxpool.Pool, mark int64) []record.OutboxPayload {
	t.Helper()
	rows, err := queuedSince(t.Context(), pool, mark)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	payloads := []record.OutboxPayload{}
	for _, row := range rows {
		if row.issue != "LEGION-208" {
			t.Fatalf("a row of %s was queued: %#v", row.issue, row.payload)
		}
		payloads = append(payloads, row.payload)
	}
	return payloads
}

// forwardReadOwed is whether the outbox's read of row reads Git (ForwardMergeReadAt).
func forwardReadOwed(t *testing.T, pool *pgxpool.Pool, row record.ForwardMergeRead) bool {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		_, pr, err = ForwardMergeReadAt(t.Context(), record.NewStore(), tx, "LEGION-208", row)
		return err
	})
	return pr != nil
}
