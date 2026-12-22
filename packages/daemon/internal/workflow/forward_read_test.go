package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	landed := record.MergeForwardMessage{
		Role: claim.RoleMerger, Step: record.MergeForwardLanded,
		Head: conflictHead, Landed: forwardHead, Base: "main",
		Phase: phase.Merging, Repo: "sjawhar/legion", PullRequest: 42, Why: record.ConflictMergeNext,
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
				if pr.ForwardRead != nil {
					t.Fatalf("a synchronize after upgrade recorded a forward read: %+v", pr.ForwardRead)
				}
				queued := payloadsSince(t, pool, mark)
				if len(tc.before) > 0 && (len(queued) < len(tc.before) || !reflect.DeepEqual(queued[:len(tc.before)], tc.before)) {
					t.Fatalf("push queued %#v, want the existing rows %#v first", queued, tc.before)
				}
				for _, payload := range queued {
					if _, ok := payload.(record.ForwardMergeRead); ok {
						t.Fatalf("a synchronize after upgrade queued a forward read: %#v", queued)
					}
				}
				if (pr.MergeForward != nil) != tc.asks || mergedForwardHead(pr) != tc.asks {
					t.Fatalf("merge forward %+v landed=%t, want ask=%t: the read must not create an ask",
						pr.MergeForward, mergedForwardHead(pr), tc.asks)
				}
				pending := seedPendingForwardRead(t, pool, 3*time.Minute, approvedHead)
				if !forwardReadOwed(t, pool, pending) {
					t.Fatal("pending forward-merge read is not owed by ForwardMergeReadAt")
				}

				issueBefore := storedIssue(t, pool, "LEGION-208")
				mergerBefore := phaseRowOf(t, pool, claim.RoleMerger)
				reviewerBefore := phaseRowOf(t, pool, claim.RoleReviewer)
				askBefore := pr.MergeForward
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
				if !reflect.DeepEqual(pr.MergeForward, askBefore) {
					t.Fatalf("ForwardMergeComputed changed ask to %+v, want %+v", pr.MergeForward, askBefore)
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
				if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got == nil || !reflect.DeepEqual(*got, wantStored) {
					t.Fatalf("replay changed stored read to %+v, want %+v", got, wantStored)
				}
				if got := payloadsSince(t, pool, mark); len(got) != 0 {
					t.Fatalf("replay queued %#v, want no outbox row", got)
				}
			})
		}
	}

	t.Run("a pre-upgrade read stays retired when its head returns", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)

		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		pending := seedPendingForwardRead(t, pool, 3*time.Minute, approvedHead)
		if !forwardReadOwed(t, pool, pending) {
			t.Fatal("the pre-upgrade read is not owed before the head moves")
		}

		pushedInMerging(t, pool, 4*time.Minute, forwardHead, newestHead)
		if got, owed := recordedPR(t, pool, "LEGION-208"), forwardReadOwed(t, pool, pending); got.HeadSHA != newestHead || owed {
			t.Fatalf("moving away from %s left head %s and read owed=%t, want %s and no read", forwardHead,
				got.HeadSHA, owed, newestHead)
		}

		pushedInMerging(t, pool, 5*time.Minute, newestHead, forwardHead)
		if got, owed := recordedPR(t, pool, "LEGION-208"), forwardReadOwed(t, pool, pending); got.HeadSHA != forwardHead || owed {
			t.Fatalf("returning to %s left head %s and read owed=%t, want that head with no read", forwardHead,
				got.HeadSHA, owed)
		}

		mark := lastOutboxID(t, pool)
		stale := intake.ForwardMergeComputed{
			Issue: "LEGION-208", Read: pending,
			Answer: dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: forwardHead, ForwardMergeOnly: true, ConflictMerges: []string{}},
		}
		applyRefusingNothing(t, pool, readsAfter(6*time.Minute), stale)
		if got := payloadsSince(t, pool, mark); len(got) != 0 {
			t.Fatalf("stale answer queued %#v, want no row", got)
		}
		if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got != nil {
			t.Fatalf("stale answer restored the retired read: %+v", got)
		}
	})

	t.Run("a merge-forward ask of the read's head keeps the pending read, and its answer still records", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)
		pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
		pushedInMerging(t, pool, 2*time.Minute, forwardHead, conflictHead)
		pending := seedPendingForwardRead(t, pool, 2*time.Minute, approvedHead)
		rules := &record.BaseRules{Required: []string{"ci"}}
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(rules))
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute+conflictConfirmWait), conflictingRead(rules))
		pr := recordedPR(t, pool, "LEGION-208")
		if mf := pr.MergeForward; mf == nil || mf.Head != conflictHead {
			t.Fatalf("after the ask of %s the record's merge forward is %+v, want the ask", conflictHead, mf)
		}
		if read := pr.ForwardRead; read == nil || read.ForwardMergeRead != pending || read.Answer != nil {
			t.Fatalf("after the ask of %s the record's forward read is %+v, want the pending read %+v", conflictHead, read, pending)
		}
		if !forwardReadOwed(t, pool, pending) {
			t.Fatal("the ask of the read's head left the read owed by nobody")
		}
		answer := dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: conflictHead,
			ForwardMergeOnly: false, ConflictMerges: []string{conflictCommit}}
		applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: answer})
		got := recordedPR(t, pool, "LEGION-208")
		if !reflect.DeepEqual(got.MergeForward, pr.MergeForward) {
			t.Fatalf("the answer after the ask left the record's merge forward %+v, want %+v", got.MergeForward, pr.MergeForward)
		}
		if read := got.ForwardRead; read == nil || read.Answer == nil || !reflect.DeepEqual(*read.Answer, answer) || read.Clean {
			t.Fatalf("the answer after the ask left the record's forward read %+v, want %+v recorded, not clean", read, answer)
		}
	})

	t.Run("a closed pull request rejects the answer to a pre-upgrade read without an approved head", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
		pending := seedPendingForwardRead(t, pool, 3*time.Minute, "")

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

func TestADifferentPassDoesNotDisplaceAnAnsweredForwardRead(t *testing.T) {
	t.Parallel()
	const task, old, later, head = "a", "pass-one", "pass-two", "new-head"
	w := newReturnWalk(t, planTask{id: task, steps: []string{"implementer"}, agents: []claim.Agent{"implementer"},
		state: record.TaskRunning, place: stepPlace(1)})
	w.push(task, head, false)
	mark := lastOutboxID(t, w.pool)
	read := func(from string) {
		t.Helper()
		applyInTx(t, w.pool, w.engine, func(ctx context.Context, tx pgx.Tx) error {
			return w.engine.ReadForward(ctx, tx, w.issue, storedTaskID(t, tx, w.engine.store, w.issue.Key, 1, task), from, head, record.ForwardRerun{})
		})
	}
	for _, from := range []string{old, later} {
		read(from)
		payloads := payloadsSince(t, w.pool, mark)
		var queued record.ForwardMergeRead
		for _, payload := range payloads {
			if answer, ok := payload.(record.ForwardMergeRead); ok && answer.From == from && answer.Head == head {
				queued = answer
			}
		}
		if queued.ID == "" {
			t.Fatalf("no comparison queued for %s to %s: %+v", from, head, payloads)
		}
		mustTake(t, "answer the exact comparison", w.apply("forward-"+queued.ID, intake.ForwardMergeComputed{
			Issue: w.issue.Key, Read: queued, Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "main-head",
				From: from, To: head, ForwardMergeOnly: true, ConflictMerges: []string{}},
		}))
	}
	mark = lastOutboxID(t, w.pool)
	read(old)
	for _, payload := range payloadsSince(t, w.pool, mark) {
		if another, ok := payload.(record.ForwardMergeRead); ok {
			t.Fatalf("the prior comparison from %s to %s was answered, but Legion queued it again: %+v", old, head, another)
		}
	}
}

func TestLeavingTheWorkClearsAPreUpgradeForwardReadWithOrWithoutAnAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		drop bool
	}{
		{name: "awaiting children or leave"},
		{name: "implementing", drop: true},
	} {
		for _, withAsk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ask=%t", tc.name, withAsk), func(t *testing.T) {
				t.Parallel()
				pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
				pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
				pending := seedPendingForwardRead(t, pool, time.Minute, "")
				pr := recordedPR(t, pool, "LEGION-208")
				if withAsk {
					pr.MergeForward = &record.MergeForward{Head: forwardHead, Base: "main", Role: claim.RoleMerger,
						Phase: phase.Merging, Why: record.ConflictMergeNext, AskedAt: firstConflictRead}
					seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPullRequest(t.Context(), tx, pr) })
				}
				var cleared []record.PullRequest
				engine := readsAfter(2 * time.Minute)
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					if tc.drop {
						return engine.dropMergeForward(ctx, tx, &pr)
					}
					var err error
					cleared, err = engine.clearMergeForward(ctx, tx, "LEGION-208")
					return err
				})
				if !tc.drop {
					want := 0
					if withAsk {
						want = 1
					}
					if len(cleared) != want || withAsk && !reflect.DeepEqual(cleared[0], pr) {
						t.Fatalf("cleared asks = %+v, want %d ask-only records, with the original pull request %+v", cleared, want, pr)
					}
				}
				if got := recordedPR(t, pool, "LEGION-208"); got.ForwardRead != nil || got.MergeForward != nil {
					t.Fatalf("after the clear the pull request holds read %+v and ask %+v, want neither", got.ForwardRead, got.MergeForward)
				}
				if forwardReadOwed(t, pool, pending) {
					t.Fatal("a cleared observation is still owed")
				}
			})
		}
	}
}

func TestASameHeadReopenKeepsTheForwardReadWithoutAnAsk(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
	pending := seedPendingForwardRead(t, pool, time.Minute, "")
	if !forwardReadOwed(t, pool, pending) {
		t.Fatal("the pre-upgrade read is not owed before the same-head reopen")
	}
	before := recordedPR(t, pool, "LEGION-208")
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
	if got := recordedPR(t, pool, "LEGION-208"); got.State != record.PullRequestClosed || forwardReadOwed(t, pool, pending) {
		t.Fatalf("after closing, state = %q, want closed with no read owed", got.State)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
	got := recordedPR(t, pool, "LEGION-208")
	if got.MergeForward != nil || !reflect.DeepEqual(got.ForwardRead, before.ForwardRead) {
		t.Fatalf("same-head reopen kept ask %+v and read %+v, want no ask and read %+v", got.MergeForward, got.ForwardRead, before.ForwardRead)
	}
	if !forwardReadOwed(t, pool, before.ForwardRead.ForwardMergeRead) {
		t.Fatal("the pending observation is not owed after its same-head reopen")
	}
}

// pushedInMerging applies the synchronize without inserting an observation of its own.
func pushedInMerging(t *testing.T, pool *pgxpool.Pool, d time.Duration, before, head string) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(d), intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: head, Before: before, Sender: "legion-merger[bot]", UpdatedAt: firstConflictRead.Add(d),
	})
}

// seedPendingForwardRead represents the pull request and outbox rows already written at upgrade.
func seedPendingForwardRead(t *testing.T, pool *pgxpool.Pool, d time.Duration, from string) record.ForwardMergeRead {
	t.Helper()
	pr := recordedPR(t, pool, "LEGION-208")
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: 1, Task: pr.Task, Repo: pr.Repo, Number: pr.Number,
		BaseBranch: pr.Base, From: from, Head: pr.HeadSHA}
	engine := readsAfter(d)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
		if err := engine.putPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		return engine.enqueue(ctx, tx, "LEGION-208", read)
	})
	return read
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
