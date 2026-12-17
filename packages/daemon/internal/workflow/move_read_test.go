package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// withApproval is pr with decision as the approval the merge judges it by.
func withApproval(pr record.PullRequest, decision *record.ReviewDecision) record.PullRequest {
	pr.ReviewDecision = decision
	return pr
}

// After a move of the head in merging, the merger is told the merge waits on the move's judgement.
// A forward merge of main lets the merge go ahead, and the merger is told the approval stands; any other
// move is a reset: the approval is set to no when the judgement arrives, the merger is told no
// approval stands, and the work changed, so the task returns to its testing step, from its merge too.
// The judgement is a fact of the move's commits, so a second, opposite judgement of the same move
// changes nothing. The merge-forward ask stays as it was.
func TestAMoveJudgementRevalidatesTheApprovalAndTellsTheMerger(t *testing.T) {
	t.Parallel()
	const approvedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	landed := record.MergeForwardMessage{
		Role: claim.RoleMerger, Step: record.MergeForwardLanded,
		Head: conflictHead, Landed: forwardHead, Base: "main",
		Phase: phase.Merging, Repo: "sjawhar/legion", PullRequest: 42, Why: record.ConflictMergeNext,
	}
	// seedApproved records the reviewer's approval of the head the pull request stands at.
	seedApproved := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: seededClaim(t, claim.RoleReviewer), Entry: 1, Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
	}
	// The merger is told of each judgement: the reviewer row says which, and a test reads whom the
	// daemon told, never the words (docs/testing).
	toMerger := record.RoleMessage{Role: "legion-legion-legion-208-merger"}
	outcomes := []struct {
		name    string
		forward bool
		reason  string
		phase   phase.Phase
	}{
		{name: "a merge of the base", forward: true, phase: phase.Merging},
		{name: "a plain commit", reason: resetNotForward(forwardHead), phase: phase.Testing},
	}
	for _, tc := range []struct {
		name   string
		seed   func(t *testing.T) *pgxpool.Pool
		before []record.OutboxPayload
		asks   bool
	}{
		{name: "a new head after the merger's asked merge forward", seed: func(t *testing.T) *pgxpool.Pool {
			pool := mergerAskedInMerging(t, "")
			seedApproved(t, pool)
			return pool
		}, before: []record.OutboxPayload{landed}, asks: true},
		{name: "a new head with no ask", seed: func(t *testing.T) *pgxpool.Pool {
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			seedApproved(t, pool)
			return pool
		}},
	} {
		for _, outcome := range outcomes {
			t.Run(fmt.Sprintf("%s/%s", tc.name, outcome.name), func(t *testing.T) {
				t.Parallel()
				pool := tc.seed(t)
				mark := lastOutboxID(t, pool)
				pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)

				pr := recordedPR(t, pool, "LEGION-208")
				if want := []record.MoveRead{{Before: conflictHead, SHA: forwardHead}}; !reflect.DeepEqual(pr.MoveReads, want) {
					t.Fatalf("move reads after the push = %+v, want %+v owed", pr.MoveReads, want)
				}
				if got, want := withoutBodies(payloadsSince(t, pool, mark)), append(slices.Clone(tc.before), toMerger); !reflect.DeepEqual(got, want) {
					t.Fatalf("the push queued %#v, want the rows before and the merger's hold %#v", got, want)
				}
				if (pr.MergeForward != nil) != tc.asks || mergedForwardHead(pr) != tc.asks {
					t.Fatalf("merge forward %+v landed=%t, want ask=%t: a move read never creates an ask", pr.MergeForward, mergedForwardHead(pr), tc.asks)
				}
				mergerBefore := phaseRowOf(t, pool, claim.RoleMerger)
				askBefore := pr.MergeForward
				mark = lastOutboxID(t, pool)

				applyRefusingNothing(t, pool, readsAfter(10*time.Minute), moveJudged(outcome.forward, [2]string{conflictHead, forwardHead}))
				var messages []record.OutboxPayload
				for _, payload := range payloadsSince(t, pool, mark) {
					if message, ok := payload.(record.RoleMessage); ok {
						messages = append(messages, message)
					} else if outcome.forward {
						t.Fatalf("a judgement that kept the approval queued %#v, want only the merger's release", payload)
					}
				}
				if got := withoutBodies(messages); !reflect.DeepEqual(got, []record.OutboxPayload{toMerger}) {
					t.Fatalf("the judgement told %#v, want one message to the merger", messages)
				}
				if got := issuePhase(t, pool); got != outcome.phase {
					t.Fatalf("the judgement left the task in %s, want %s", got, outcome.phase)
				}
				pr = recordedPR(t, pool, "LEGION-208")
				if len(pr.MoveReads) != 1 || pr.MoveReads[0].Forward == nil || *pr.MoveReads[0].Forward != outcome.forward {
					t.Fatalf("stored move reads = %+v, want the move judged forward=%t", pr.MoveReads, outcome.forward)
				}
				if got := classify.ApprovalStands(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision)); got != outcome.forward {
					t.Fatalf("the approval stands at %s: %t, want %t", pr.HeadSHA, got, outcome.forward)
				}
				if !reflect.DeepEqual(pr.MergeForward, askBefore) {
					t.Fatalf("the judgement changed the ask to %+v, want %+v", pr.MergeForward, askBefore)
				}
				if outcome.phase == phase.Merging {
					if got := phaseRowOf(t, pool, claim.RoleMerger); !reflect.DeepEqual(got, mergerBefore) {
						t.Fatalf("a judgement that moved nothing changed the merger row to %+v, want %+v", got, mergerBefore)
					}
				}
				// The reviewer row is the approval's one record; the pull request holds none.
				decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision
				if decision == nil || decision.Head != conflictHead || decision.EndedReason != outcome.reason || pr.ReviewDecision != nil {
					t.Fatalf("revalidated approval = %+v (pull request's %+v), want the review's head %s, reset reason %q",
						decision, pr.ReviewDecision, conflictHead, outcome.reason)
				}

				mark = lastOutboxID(t, pool)
				applyRefusingNothing(t, pool, readsAfter(11*time.Minute), moveJudged(!outcome.forward, [2]string{conflictHead, forwardHead}))
				if got := recordedPR(t, pool, "LEGION-208").MoveReads; !reflect.DeepEqual(got, pr.MoveReads) {
					t.Fatalf("an opposite judgement changed the move reads to %+v, want %+v", got, pr.MoveReads)
				}
				if got := payloadsSince(t, pool, mark); len(got) != 0 {
					t.Fatalf("an opposite judgement queued %#v, want no outbox row", got)
				}
			})
		}
	}

	t.Run("a move with no approval behind it is owed nothing, and a person's approval owes the next move", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
		if got := recordedPR(t, pool, "LEGION-208").MoveReads; len(got) != 0 {
			t.Fatalf("a move with no approval behind it owes %+v, want nothing", got)
		}
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: forwardHead, Person: true}})
		pushedInMerging(t, pool, 3*time.Minute, forwardHead, approvedHead)
		if got, want := recordedPR(t, pool, "LEGION-208").MoveReads, []record.MoveRead{{Before: forwardHead, SHA: approvedHead}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the move after a person's approval owes %+v, want %+v", got, want)
		}
	})
}

// withoutBodies is payloads with each role message's words left out, so a test reads whom the
// daemon told and in what order, never the words it wrote (docs/testing).
func withoutBodies(payloads []record.OutboxPayload) []record.OutboxPayload {
	out := make([]record.OutboxPayload, len(payloads))
	for i, payload := range payloads {
		if message, ok := payload.(record.RoleMessage); ok {
			message.Body = ""
			payload = message
		}
		out[i] = payload
	}
	return out
}

// approvedBeforeThePush is the reviewer's approval of conflictHead, which a push in merging moves
// from, so the push owes the move's judgement (oweMoveRead).
func approvedBeforeThePush(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
		Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
}

// The move reads go when their stretch of work ends: a move into implementing drops them with the
// ask (dropMergeForward), and a move into awaiting children or out of the workflow clears them
// (clearMergeForward), which returns only the pull requests that held an ask.
func TestTheMoveReadsAreClearedOnlyWhenTheirStretchOfWorkEnds(t *testing.T) {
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
				approvedBeforeThePush(t, pool)
				pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
				pr := recordedPR(t, pool, "LEGION-208")
				if len(pr.MoveReads) != 1 {
					t.Fatalf("after the push the move reads are %+v, want one owed", pr.MoveReads)
				}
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
				if got := recordedPR(t, pool, "LEGION-208"); len(got.MoveReads) != 0 || got.MergeForward != nil {
					t.Fatalf("after the clear the pull request holds move reads %+v and ask %+v, want neither", got.MoveReads, got.MergeForward)
				}
			})
		}
	}
}

// A pull request closed and reopened at the same head keeps its move reads: a move still owed is
// still owed, and the merge-state read the reopen asks for judges it; a judged move stays judged.
func TestASameHeadReopenKeepsTheMoveReads(t *testing.T) {
	t.Parallel()
	for _, judged := range []bool{false, true} {
		t.Run(fmt.Sprintf("judged=%t", judged), func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			approvedBeforeThePush(t, pool)
			pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
			if judged {
				applyRefusingNothing(t, pool, readsAfter(90*time.Second), moveJudged(true, [2]string{conflictHead, forwardHead}))
			}
			want := recordedPR(t, pool, "LEGION-208").MoveReads
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
			if got := recordedPR(t, pool, "LEGION-208"); got.MergeForward != nil || !reflect.DeepEqual(got.MoveReads, want) {
				t.Fatalf("the same-head reopen left ask %+v and move reads %+v, want no ask and %+v", got.MergeForward, got.MoveReads, want)
			}
		})
	}
}

// In reviewing the reviewer approved conflictHead, and its round waits on GitHub's answer for that
// head. A merge of main moves the head to forwardHead, so the round waits on the move's
// judgement. The merge-state read of forwardHead judges the move a forward merge of main and answers
// `blocked` before the head's checks settled, so the round waits on those checks; once they pass,
// GitHub's answer for the head ends the round and the issue moves into accepting, with nobody told
// the round is stuck.
func TestAReviewingRoundEndsOnTheReadThatJudgesTheMoveAndAnswersTheNewHead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), waitingOnTheMergeState())
	approvesAsTheReviewer(t, pool, readsAfter(0), 1, conflictHead, firstConflictRead)
	waitsQuietly(t, pool, "the approval of a head GitHub has not answered for")

	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	if got, want := recordedPR(t, pool, "LEGION-208").MoveReads, []record.MoveRead{{Before: conflictHead, SHA: forwardHead}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the merge of main the move reads are %+v, want %+v owed", got, want)
	}
	waitsQuietly(t, pool, "the merge of main, its judgement owed")

	zero := 0
	blockedRead := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: forwardHead,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, HeadChecks: record.HeadChecksConcluded,
		ReviewsRequested: &zero, Moves: moveJudged(true, [2]string{conflictHead, forwardHead}).Moves}
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), blockedRead)
	waitsQuietly(t, pool, "GitHub's answer for the new head before its checks settled")
	applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: forwardHead, Generation: 1, Snapshot: "settled-" + forwardHead,
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2, Conclusion: record.RunSucceeded}}, Failing: []string{}, Cancelled: []string{}})
	applyRefusingNothing(t, pool, readsAfter(7*time.Minute), blockedRead)
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after GitHub answered %s with its checks concluded the issue is in %s, want accepting: the approval of %s stands there",
			forwardHead, got, conflictHead)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("the architect was told %+v, want nothing: the round ended on the approval", told)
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
