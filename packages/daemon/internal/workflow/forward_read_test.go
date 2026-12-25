package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAForwardMergeReadRecordsTheWorkersAnswerAndMovesNothing(t *testing.T) {
	t.Parallel()
	const (
		approvedHead   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		baseSHA        = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		conflictCommit = "cccccccccccccccccccccccccccccccccccccccc"
		newestHead     = "3333333333333333333333333333333333333333"
	)
	seedApproved := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedPhase(t, pool, record.PhaseRow{
			Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: reviewClaim, Entry: 1,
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

	for _, outcome := range outcomes {
		t.Run(outcome.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			seedApproved(t, pool)
			mark := lastOutboxID(t, pool)
			pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)

			pr := recordedPR(t, pool, "LEGION-208")
			if pr.ForwardRead == nil || pr.ForwardRead.ID == "" {
				t.Fatalf("forward read after push = %+v, want a pending forward-merge read", pr.ForwardRead)
			}
			pending := pr.ForwardRead.ForwardMergeRead
			wantPending := record.ForwardMergeRead{
				ID: pending.ID, Generation: 1, Task: plan.DefaultTask, Repo: "sjawhar/legion",
				Number: 42, BaseBranch: "main", From: approvedHead, Head: forwardHead,
			}
			if pending != wantPending || pr.ForwardRead.Answer != nil || pr.ForwardRead.Clean {
				t.Fatalf("pending read = %+v, want %+v with nil answer and clean=false", pr.ForwardRead, wantPending)
			}
			if got, want := payloadsSince(t, pool, mark), []record.OutboxPayload{pending}; !reflect.DeepEqual(got, want) {
				t.Fatalf("push queued %#v, want one forward read %#v", got, want)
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
			if got := pr.ForwardRead; got == nil || !reflect.DeepEqual(*got, wantStored) {
				t.Fatalf("stored forward-merge read = %+v, want %+v", got, wantStored)
			}
			if got := pr.ForwardRead.Clean; got != outcome.wantClean {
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

			flipped := computed
			flipped.Answer = dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: !outcome.wantClean, ConflictMerges: []string{},
			}
			applyRefusingNothing(t, pool, readsAfter(5*time.Minute), flipped)
			if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got == nil || !reflect.DeepEqual(*got, wantStored) {
				t.Fatalf("replay changed stored read to %+v, want %+v", got, wantStored)
			}
			if got := payloadsSince(t, pool, mark); len(got) != 0 {
				t.Fatalf("replay queued %#v, want no outbox row", got)
			}
		})
	}

	t.Run("a newer push supersedes the pending read and rejects old answers including ABA head returns", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)

		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		first := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead

		pushedInMerging(t, pool, 4*time.Minute, forwardHead, newestHead)
		second := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead

		mark := lastOutboxID(t, pool)
		pushedInMerging(t, pool, 5*time.Minute, newestHead, forwardHead)
		third := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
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
		if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got == nil || got.ForwardMergeRead != third || got.Answer != nil {
			t.Fatalf("stale answer modified read to %+v, want third read %+v still pending", got, third)
		}
	})

	t.Run("a confirmed conflict does not disturb the pending read", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)
		pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
		pushedInMerging(t, pool, 2*time.Minute, forwardHead, conflictHead)
		pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead())
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute+conflictConfirmWait), conflictingRead())
		pr := recordedPR(t, pool, "LEGION-208")
		if pr.ConflictingHead != conflictHead {
			t.Fatalf("confirmed conflict = %q; want %q", pr.ConflictingHead, conflictHead)
		}
		if read := pr.ForwardRead; read == nil || read.ForwardMergeRead != pending || read.Answer != nil {
			t.Fatalf("a confirmed conflict left forward read %+v; want pending read %+v", read, pending)
		}
		if !forwardReadOwed(t, pool, pending) {
			t.Fatal("the confirmed conflict left the read owed by nobody")
		}
		answer := dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: conflictHead,
			ForwardMergeOnly: false, ConflictMerges: []string{conflictCommit}}
		applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: answer})
		got := recordedPR(t, pool, "LEGION-208")
		if got.ConflictingHead != pr.ConflictingHead {
			t.Fatalf("the answer changed confirmed conflict %q; want %q", got.ConflictingHead, pr.ConflictingHead)
		}
		if read := got.ForwardRead; read == nil || read.Answer == nil || !reflect.DeepEqual(*read.Answer, answer) || read.Clean {
			t.Fatalf("the answer left forward read %+v; want %+v recorded, not clean", read, answer)
		}
	})

	t.Run("no authoritative approved head records empty From and closed PR rejects computed fact", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedPhase(t, pool, record.PhaseRow{
			Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: reviewClaim, Entry: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: approvedHead, Person: true},
		})
		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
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
		if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got == nil || got.Answer != nil {
			t.Fatalf("closed-PR computed fact wrote %+v, want pending read untouched", got)
		}
	})
}

func TestAForwardReadIsClearedOnlyWhenItsStretchOfWorkEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		drop bool
	}{
		{name: "awaiting children or leave"},
		{name: "implementing", drop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
			pr := recordedPR(t, pool, "LEGION-208")
			pending := pr.ForwardRead.ForwardMergeRead
			engine := readsAfter(2 * time.Minute)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if tc.drop {
					return engine.dropForwardRead(ctx, tx, &pr)
				}
				return engine.clearForwardReads(ctx, tx, "LEGION-208", nil)
			})
			if got := recordedPR(t, pool, "LEGION-208"); got.ForwardRead != nil {
				t.Fatalf("after the clear the pull request still holds read %+v", got.ForwardRead)
			}
			if forwardReadOwed(t, pool, pending) {
				t.Fatal("a cleared observation is still owed")
			}
		})
	}
}

func TestASameHeadReopenKeepsTheForwardReadWithoutAnAsk(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
	before := recordedPR(t, pool, "LEGION-208")
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
	got := recordedPR(t, pool, "LEGION-208")
	if !reflect.DeepEqual(got.ForwardRead, before.ForwardRead) {
		t.Fatalf("same-head reopen kept read %+v, want %+v", got.ForwardRead, before.ForwardRead)
	}
	if !forwardReadOwed(t, pool, before.ForwardRead.ForwardMergeRead) {
		t.Fatal("the pending observation is not owed after its same-head reopen")
	}
}

func TestReviewResumesAnUnansweredBaseMergeReadAfterReopen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		consumed, answered bool
	}{
		{name: "closed worker is about to finish the old read"},
		{name: "closed worker already finished the old read", consumed: true},
		{name: "keep a clean answer already recorded", answered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Reviewing, "needs_review", settledGreen("lint"))
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Entry: 1,
				Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
			pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
			before := recordedPR(t, pool, "LEGION-208").ForwardRead
			if before == nil || !forwardReadOwed(t, pool, before.ForwardMergeRead) {
				t.Fatalf("the reviewed branch push did not queue a read: %+v", before)
			}
			answer := func(read record.ForwardMergeRead, at time.Duration) {
				t.Helper()
				applyRefusingNothing(t, pool, readsAfter(at), intake.ForwardMergeComputed{
					Issue: "LEGION-208", Read: read,
					Answer: dispatch.ForwardMergeAnswer{Read: true, Base: headEarlier, From: read.From, To: read.Head,
						ForwardMergeOnly: true, ConflictMerges: []string{}},
				})
			}
			if tc.answered {
				answer(before.ForwardMergeRead, 90*time.Second)
				before = recordedPR(t, pool, "LEGION-208").ForwardRead
			}
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
			if forwardReadOwed(t, pool, before.ForwardMergeRead) {
				t.Fatal("the old read is still owed while the pull request is closed")
			}
			consume := func() {
				t.Helper()
				tag, err := pool.Exec(t.Context(), `delete from outbox where issue = 'LEGION-208' and kind = 'forward_merge_read'
					and payload->>'id' = $1`, before.ID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("finish the old observation: %v, %v", tag, err)
				}
			}
			if tc.consumed || tc.answered {
				consume()
			}
			mark := lastOutboxID(t, pool)
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
			if !tc.consumed && !tc.answered {
				consume()
			}
			after := recordedPR(t, pool, "LEGION-208").ForwardRead
			if tc.answered {
				if !reflect.DeepEqual(after, before) || !classify.ApprovalStands(recordedPR(t, pool, "LEGION-208"), conflictHead) {
					t.Fatalf("reopened read = %+v, want the recorded proof %+v and approval to stand", after, before)
				}
				for _, payload := range payloadsSince(t, pool, mark) {
					if _, ok := payload.(record.ForwardMergeRead); ok {
						t.Fatal("an answered observation was queued again")
					}
				}
				return
			}
			if after == nil || after.ID == before.ID || after.From != before.From || after.Head != before.Head || after.Answer != nil {
				t.Fatalf("reopened read = %+v, want renewed observation of %s..%s after retiring %s", after, before.From, before.Head, before.ID)
			}
			if !forwardReadOwed(t, pool, after.ForwardMergeRead) {
				t.Fatal("the renewed read is not owed")
			}
			for _, payload := range payloadsSince(t, pool, mark) {
				if row, ok := payload.(record.ForwardMergeRead); ok && row == after.ForwardMergeRead {
					answer(row, 4*time.Minute)
					if pr := recordedPR(t, pool, "LEGION-208"); !classify.ApprovalStands(pr, conflictHead) {
						t.Fatalf("the clean read after reopen did not restore the approval: %+v", pr.ForwardRead)
					}
					return
				}
			}
			t.Fatal("the renewed read was not queued")
		})
	}
}

func TestAReviewBaseMergeReadCanFinishAfterTheOwnerStopsTheTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	pool := plannedConflictIssue(t, phase.Reviewing, settledGreen("lint"), "implementer", "reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: reviewClaim, Entry: 1,
		Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
	pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
	before := recordedPR(t, pool, issue).ForwardRead
	if before == nil || !forwardReadOwed(t, pool, before.ForwardMergeRead) {
		t.Fatalf("the reviewed branch push did not queue a read: %+v", before)
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), ownersStop(t, storedIssue(t, pool, issue), "a"))
	assertStoppedReview := func() {
		t.Helper()
		got := storedIssue(t, pool, issue)
		if got.Phase != phase.Held || got.Hold == nil || got.Hold.Reason != record.HoldTaskStopped || got.Hold.From != phase.Reviewing {
			t.Fatalf("issue now stands in %s, hold %+v; want the owner's stop from reviewing", got.Phase, got.Hold)
		}
	}
	assertStoppedReview()
	if !forwardReadOwed(t, pool, before.ForwardMergeRead) {
		t.Fatal("holding the review discarded the only pending read of the base merge")
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ForwardMergeComputed{
		Issue: issue, Read: before.ForwardMergeRead,
		Answer: dispatch.ForwardMergeAnswer{Read: true, Base: headEarlier, From: conflictHead, To: forwardHead,
			ForwardMergeOnly: true, ConflictMerges: []string{}},
	})
	assertStoppedReview()
	if pr := recordedPR(t, pool, issue); !classify.ApprovalStands(pr, conflictHead) {
		t.Fatalf("the held review did not record the clean answer: %+v", pr.ForwardRead)
	}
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
