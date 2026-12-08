package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAForwardMergeReadRecordsTheWorkersAnswerAndMovesNothing verifies the record-only slice:
// a new head observed in merging records a pending forward-merge read keyed by the reviewer's
// approved head (Decision.Head) and queues one forward_merge_read row beside the existing rows.
// Applying intake.ForwardMergeComputed persists the resolved base commit, worker verdict/conflict
// inventory, not-read reason and Clean (true iff read=true, forward_merge_only=true and a complete,
// empty conflict_merges inventory), writes no outbox row, leaves issue/phase/worker state
// unchanged, resists replay, and fences stale/superseded/closed observations.
func TestAForwardMergeReadRecordsTheWorkersAnswerAndMovesNothing(t *testing.T) {
	t.Parallel()
	const (
		approvedHead   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		baseSHA        = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		conflictCommit = "cccccccccccccccccccccccccccccccccccccccc"
		newestHead     = "3333333333333333333333333333333333333333"
	)
	landed := record.MergeForwardMessage{
		Role: claim.RoleMerger, Step: record.MergeForwardLanded,
		Head: conflictHead, Landed: forwardHead, Base: "main",
		Phase: phase.Merging, PullRequest: 42, Why: record.ConflictMergeNext,
	}
	seedApproved := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedPhase(t, pool, record.PhaseRow{
			Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: approvedHead},
		})
	}

	outcomes := []struct {
		name      string
		answer    dispatch.ForwardMergeAnswer
		wantClean bool
	}{
		{
			name: "clean answer with complete empty inventory",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: true, ConflictMerges: []string{},
			},
			wantClean: true,
		},
		{
			name: "valid false answer with conflict inventory",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: false, ConflictMerges: []string{conflictCommit},
			},
			wantClean: false,
		},
		{
			name: "contradictory true flag with named conflicts is not clean",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: true, ConflictMerges: []string{conflictCommit},
			},
			wantClean: false,
		},
		{
			name: "read answer omitting conflict inventory is not clean",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: true, ConflictMerges: nil,
			},
			wantClean: false,
		},
		{
			name: "not read answer with reason",
			answer: dispatch.ForwardMergeAnswer{
				Read: false, Base: baseSHA, From: approvedHead, To: forwardHead,
				Reason: "the conflict worker timed out",
			},
			wantClean: false,
		},
	}

	for _, tc := range []struct {
		name   string
		seed   func(t *testing.T) *pgxpool.Pool
		before []record.OutboxPayload
		asks   bool
	}{
		{
			name: "a new head after the merger's asked merge forward",
			seed: func(t *testing.T) *pgxpool.Pool {
				pool := mergerAskedInMerging(t, "")
				seedApproved(t, pool)
				return pool
			},
			before: []record.OutboxPayload{landed},
			asks:   true,
		},
		{
			name: "a new head with no ask",
			seed: func(t *testing.T) *pgxpool.Pool {
				pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
				seedApproved(t, pool)
				return pool
			},
			asks: false,
		},
	} {
		for _, outcome := range outcomes {
			t.Run(fmt.Sprintf("%s/%s", tc.name, outcome.name), func(t *testing.T) {
				t.Parallel()
				pool := tc.seed(t)
				mark := lastOutboxID(t, pool)
				pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)

				pr := recordedPR(t, pool, "LEGION-208")
				if pr.MergeForward == nil || pr.MergeForward.Read == nil || pr.MergeForward.Read.ID == "" {
					t.Fatalf("merge forward after push = %+v, want a pending forward-merge read", pr.MergeForward)
				}
				pending := pr.MergeForward.Read.ForwardMergeRead
				wantPending := record.ForwardMergeRead{
					ID: pending.ID, Generation: 1, Repo: "sjawhar/legion",
					Number: 42, BaseBranch: "main", From: approvedHead, Head: forwardHead,
				}
				if pending != wantPending || pr.MergeForward.Read.Answer != nil || pr.MergeForward.Read.Clean {
					t.Fatalf("pending read = %+v, want %+v with nil answer and clean=false", pr.MergeForward.Read, wantPending)
				}
				if got, want := payloadsSince(t, pool, mark), append(slices.Clone(tc.before), pending); !reflect.DeepEqual(got, want) {
					t.Fatalf("push queued %#v, want existing rows plus one read %#v", got, want)
				}
				if pr.MergeForward.Asks() != tc.asks || mergedForwardHead(pr) != tc.asks {
					t.Fatalf("merge forward %+v asks=%t landed=%t, want %t: read-only container must not read as an ask",
						pr.MergeForward, pr.MergeForward.Asks(), mergedForwardHead(pr), tc.asks)
				}
				if !forwardReadOwed(t, pool, pending) {
					t.Fatal("pending forward-merge read is not owed by ForwardMergeReadAt")
				}

				issueBefore := storedIssue(t, pool, "LEGION-208")
				mergerBefore := phaseRowOf(t, pool, claim.RoleMerger)
				reviewerBefore := phaseRowOf(t, pool, claim.RoleReviewer)
				mark = lastOutboxID(t, pool)

				computed := intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: outcome.answer}
				applyRefusingNothing(t, pool, readsAfter(4*time.Minute), computed)

				if got := payloadsSince(t, pool, mark); len(got) != 0 {
					t.Fatalf("ForwardMergeComputed queued %#v, want no outbox row", got)
				}
				pr = recordedPR(t, pool, "LEGION-208")
				wantStored := record.ForwardRead{ForwardMergeRead: pending, Answer: &outcome.answer, Clean: outcome.wantClean}
				if got := pr.MergeForward.Read; got == nil || !reflect.DeepEqual(*got, wantStored) {
					t.Fatalf("stored forward-merge read = %+v, want %+v", got, wantStored)
				}
				if got := pr.MergeForward.Read.Clean; got != outcome.wantClean {
					t.Fatalf("stored Clean = %t, want %t", got, outcome.wantClean)
				}
				if got := storedIssue(t, pool, "LEGION-208"); !reflect.DeepEqual(got, issueBefore) {
					t.Fatalf("ForwardMergeComputed changed issue to %+v, want %+v", got, issueBefore)
				}
				if got := phaseRowOf(t, pool, claim.RoleMerger); !reflect.DeepEqual(got, mergerBefore) {
					t.Fatalf("ForwardMergeComputed changed merger row to %+v, want %+v", got, mergerBefore)
				}
				if got := phaseRowOf(t, pool, claim.RoleReviewer); !reflect.DeepEqual(got, reviewerBefore) {
					t.Fatalf("ForwardMergeComputed changed reviewer row to %+v, want %+v", got, reviewerBefore)
				}
				if forwardReadOwed(t, pool, pending) {
					t.Fatal("answered forward-merge read is still owed by ForwardMergeReadAt")
				}

				// Replay with an opposite answer writes nothing and enqueues nothing.
				flipped := computed
				flipped.Answer = dispatch.ForwardMergeAnswer{
					Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
					ForwardMergeOnly: !outcome.wantClean, ConflictMerges: []string{},
				}
				applyRefusingNothing(t, pool, readsAfter(5*time.Minute), flipped)
				if got := recordedPR(t, pool, "LEGION-208").MergeForward.Read; got == nil || !reflect.DeepEqual(*got, wantStored) {
					t.Fatalf("replay changed stored read to %+v, want %+v", got, wantStored)
				}
				if got := payloadsSince(t, pool, mark); len(got) != 0 {
					t.Fatalf("replay queued %#v, want no outbox row", got)
				}
			})
		}
	}

	t.Run("a newer push supersedes the pending read and rejects old answers including ABA head returns", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)

		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		first := recordedPR(t, pool, "LEGION-208").MergeForward.Read.ForwardMergeRead

		pushedInMerging(t, pool, 4*time.Minute, forwardHead, newestHead)
		second := recordedPR(t, pool, "LEGION-208").MergeForward.Read.ForwardMergeRead

		mark := lastOutboxID(t, pool)
		pushedInMerging(t, pool, 5*time.Minute, newestHead, forwardHead)
		third := recordedPR(t, pool, "LEGION-208").MergeForward.Read.ForwardMergeRead
		if third.ID == first.ID || third.Head != first.Head {
			t.Fatalf("ABA return produced %+v from first %+v, want distinct ID at same head", third, first)
		}
		if got := payloadsSince(t, pool, mark); !reflect.DeepEqual(got, []record.OutboxPayload{third}) {
			t.Fatalf("third push queued %#v, want %#v", got, []record.OutboxPayload{third})
		}
		if forwardReadOwed(t, pool, first) || forwardReadOwed(t, pool, second) || !forwardReadOwed(t, pool, third) {
			t.Fatalf("owed flags: first=%t second=%t third=%t, want false, false, true",
				forwardReadOwed(t, pool, first), forwardReadOwed(t, pool, second), forwardReadOwed(t, pool, third))
		}

		mark = lastOutboxID(t, pool)
		stale := intake.ForwardMergeComputed{
			Issue: "LEGION-208", Read: first,
			Answer: dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: forwardHead, ForwardMergeOnly: true, ConflictMerges: []string{}},
		}
		applyRefusingNothing(t, pool, readsAfter(6*time.Minute), stale)
		if got := payloadsSince(t, pool, mark); len(got) != 0 {
			t.Fatalf("stale answer queued %#v, want no row", got)
		}
		if got := recordedPR(t, pool, "LEGION-208").MergeForward.Read; got == nil || got.ForwardMergeRead != third || got.Answer != nil {
			t.Fatalf("stale answer modified read to %+v, want third read %+v still pending", got, third)
		}
	})

	// The control of this case: a new ask that drops the record's read (mergeForward's copy of
	// before.Read) fails it at the ask's record, and the answer then records nothing.
	t.Run("a merge-forward ask of the read's head keeps the pending read, and its answer still records", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)
		pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
		pushedInMerging(t, pool, 2*time.Minute, forwardHead, conflictHead)
		pending := recordedPR(t, pool, "LEGION-208").MergeForward.Read.ForwardMergeRead
		rules := &record.BaseRules{Required: []string{"ci"}}
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(rules))
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute+conflictConfirmWait), conflictingRead(rules))
		mf := recordedPR(t, pool, "LEGION-208").MergeForward
		if mf == nil || !mf.Asks() || mf.Head != conflictHead || mf.Read == nil || mf.Read.ForwardMergeRead != pending || mf.Read.Answer != nil {
			t.Fatalf("after the ask of %s the record's merge forward is %+v, want the ask beside the pending read %+v", conflictHead, mf, pending)
		}
		if !forwardReadOwed(t, pool, pending) {
			t.Fatal("the ask of the read's head left the read owed by nobody")
		}
		answer := dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: conflictHead,
			ForwardMergeOnly: false, ConflictMerges: []string{conflictCommit}}
		applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: answer})
		got := recordedPR(t, pool, "LEGION-208").MergeForward
		if !got.Asks() || got.Read == nil || got.Read.Answer == nil || !reflect.DeepEqual(*got.Read.Answer, answer) || got.Read.Clean {
			t.Fatalf("the answer after the ask left the record's merge forward %+v, want the ask kept and %+v recorded, not clean", got, answer)
		}
	})

	t.Run("no authoritative approved head records empty From and closed PR rejects computed fact", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		// Uncompleted person approval is not authoritative.
		seedPhase(t, pool, record.PhaseRow{
			Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: approvedHead, Person: true},
		})
		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		pending := recordedPR(t, pool, "LEGION-208").MergeForward.Read.ForwardMergeRead
		if pending.From != "" {
			t.Fatalf("pending.From = %q without authoritative approval, want empty", pending.From)
		}

		applyRefusingNothing(t, pool, readsAfter(4*time.Minute), closedAt(forwardHead, firstConflictRead.Add(4*time.Minute)))
		if forwardReadOwed(t, pool, pending) {
			t.Fatal("closed PR still owes forward-merge read")
		}
		mark := lastOutboxID(t, pool)
		applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.ForwardMergeComputed{
			Issue: "LEGION-208", Read: pending,
			Answer: dispatch.ForwardMergeAnswer{Read: false, To: forwardHead, Reason: "no authoritative approved head"},
		})
		if got := payloadsSince(t, pool, mark); len(got) != 0 {
			t.Fatalf("closed-PR computed fact queued %#v, want no row", got)
		}
		if got := recordedPR(t, pool, "LEGION-208").MergeForward.Read; got == nil || got.Answer != nil {
			t.Fatalf("closed-PR computed fact wrote %+v, want pending read untouched", got)
		}
	})
}

func pushedInMerging(t *testing.T, pool *pgxpool.Pool, d time.Duration, before, head string) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(d), intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: head, Before: before, Sender: "legion-merger[bot]",
	})
}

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

func forwardReadOwed(t *testing.T, pool *pgxpool.Pool, row record.ForwardMergeRead) bool {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = ForwardMergeReadAt(t.Context(), record.NewStore(), tx, "LEGION-208", row)
		return err
	})
	return pr != nil
}
