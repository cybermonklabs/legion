package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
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

// An answer Dispatch could not read is never recorded and ends nothing: the read is queued again
// after a growing wait, the approval it decides reads pending, so the merger keeps the hold it
// had, and the owner is told once, after the third such answer, however many follow (R13: "The
// approval reads pending while the comparison of a forward merge runs"). A later answer that reads
// then decides the approval as any other.
func TestAnUnreadForwardMergeReadsAgainAndHoldsTheMerge(t *testing.T) {
	t.Parallel()
	const approvedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
		Decision: &record.ReviewDecision{State: "approved", Head: approvedHead}})
	pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
	pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
	unread := dispatch.ForwardMergeAnswer{Read: false, From: approvedHead, To: forwardHead, Reason: "the conflict worker timed out"}
	var waits []time.Duration
	for answer := 1; answer <= 5; answer++ {
		at := time.Duration(10*answer) * time.Minute
		mark := lastOutboxID(t, pool)
		applyRefusingNothing(t, pool, readsAfter(at), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: unread})
		pr := recordedPR(t, pool, "LEGION-208")
		again := pr.ForwardRead
		if again == nil || again.Answer != nil || again.ID == pending.ID || again.Attempt != answer || again.From != approvedHead || again.Head != forwardHead {
			t.Fatalf("after unread answer %d the forward read = %+v, want a new read of attempt %d from %s with no answer", answer, again, answer, approvedHead)
		}
		if classify.ApprovalSetAside(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision), approvedHead) {
			t.Fatalf("after unread answer %d the approval of %s is set aside, want it pending", answer, approvedHead)
		}
		decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision
		if decision == nil || decision.EndedReason != "" {
			t.Fatalf("after unread answer %d the approval = %+v, want it standing with no end reason", answer, decision)
		}
		var queued []record.OutboxPayload
		for _, payload := range payloadsSince(t, pool, mark) {
			if _, ok := payload.(record.Notice); !ok {
				queued = append(queued, payload)
			}
		}
		if !reflect.DeepEqual(queued, []record.OutboxPayload{again.ForwardMergeRead}) {
			t.Fatalf("unread answer %d queued %#v, want only the read again", answer, queued)
		}
		var next time.Time
		if err := pool.QueryRow(t.Context(), `select next_at from outbox where kind = $1 and payload->>'id' = $2`,
			string(record.OutboxKindForwardMergeRead), again.ID).Scan(&next); err != nil {
			t.Fatalf("read the queued read's due time: %v", err)
		}
		waits = append(waits, next.Sub(firstConflictRead.Add(at)))
		pending = again.ForwardMergeRead
	}
	if want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute}; !reflect.DeepEqual(waits, want) {
		t.Fatalf("the reads waited %v before reading again, want %v", waits, want)
	}
	var told []string
	for _, notice := range reviewStuckNotices(t, pool) {
		if notice.Summary == "Dispatch could not read a forward merge" {
			told = append(told, notice.Reason)
		}
	}
	if len(told) != 1 || !strings.Contains(told[0], "Dispatch could not read 3 times") {
		t.Fatalf("the owner was told of the unread comparison %q, want once, after the third answer", told)
	}

	carries := dispatch.ForwardMergeAnswer{Read: true, From: approvedHead, To: forwardHead, ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{}}
	applyRefusingNothing(t, pool, readsAfter(time.Hour), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: carries})
	if pr := recordedPR(t, pool, "LEGION-208"); !classify.ApprovalStands(withApproval(pr, phaseRowOf(t, pool, claim.RoleReviewer).Decision), approvedHead) {
		t.Fatalf("after a carrying answer the approval of %s does not stand at %s", approvedHead, pr.HeadSHA)
	}
}

// withApproval is pr judged with decision as its approval, as the workflow judges the own pull
// request with the reviewer row's decision (liveApproval).
func withApproval(pr record.PullRequest, decision *record.ReviewDecision) record.PullRequest {
	pr.ReviewDecision = decision
	return pr
}

func TestAForwardMergeReadRevalidatesApprovalAndTellsTheMerger(t *testing.T) {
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
	// The merger is told of each judgement: the reviewer row says which (stands, pending or ended,
	// with its reason), and a test reads whom the daemon told, never the words (docs/testing).
	toMerger := record.RoleMessage{Role: "legion-legion-legion-208-merger"}

	// An answer that carries tells the merger the approval stands. One Dispatch read as more than a
	// merge of the base ends the approval: the merger is told no approval stands, and the work
	// changed, so the task returns to its testing step, from its merge too, and the tester and the
	// reviewer run again before the merge. One Dispatch could not read is never recorded
	// (TestAnUnreadForwardMergeReadsAgainAndHoldsTheMerge).
	outcomes := []struct {
		name    string
		answer  dispatch.ForwardMergeAnswer
		carries bool
		reason  string
		phase   phase.Phase
	}{
		{
			name: "a clean merge of the base",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{},
			},
			carries: true,
			phase:   phase.Merging,
		},
		{
			name: "a merge of the base that resolved a conflict",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				BaseMergesOnly: true, ConflictMerges: []string{conflictCommit},
			},
			carries: true,
			phase:   phase.Merging,
		},
		{
			name: "valid false answer with conflict inventory",
			answer: dispatch.ForwardMergeAnswer{
				Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
				ForwardMergeOnly: false, ConflictMerges: []string{conflictCommit},
			},
			reason: "the commits since it do more than merge main",
			phase:  phase.Testing,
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
				if pr.ForwardRead == nil || pr.ForwardRead.ID == "" {
					t.Fatalf("forward read after push = %+v, want a pending forward-merge read", pr.ForwardRead)
				}
				pending := pr.ForwardRead.ForwardMergeRead
				// seedConflictIssue stands its issue on today's plan, whose one task is
				// plan.DefaultTask, so its pull request's row and the read name that task.
				wantPending := record.ForwardMergeRead{
					ID: pending.ID, Generation: 1, Task: plan.DefaultTask, Repo: "sjawhar/legion",
					Number: 42, BaseBranch: "main", From: approvedHead, Head: forwardHead,
				}
				if pending != wantPending || pr.ForwardRead.Answer != nil {
					t.Fatalf("pending read = %+v, want %+v with nil answer", pr.ForwardRead, wantPending)
				}
				if got, want := withoutBodies(payloadsSince(t, pool, mark)), append(slices.Clone(tc.before), pending, toMerger); !reflect.DeepEqual(got, want) {
					t.Fatalf("push queued %#v, want existing rows, one read and the merger's hold %#v", got, want)
				}
				if (pr.MergeForward != nil) != tc.asks || mergedForwardHead(pr) != tc.asks {
					t.Fatalf("merge forward %+v landed=%t, want ask=%t: the read must not create an ask",
						pr.MergeForward, mergedForwardHead(pr), tc.asks)
				}
				if !forwardReadOwed(t, pool, pending) {
					t.Fatal("pending forward-merge read is not owed by ForwardMergeReadAt")
				}

				mergerBefore := phaseRowOf(t, pool, claim.RoleMerger)
				askBefore := pr.MergeForward

				mark = lastOutboxID(t, pool)

				computed := intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: outcome.answer}
				applyRefusingNothing(t, pool, readsAfter(10*time.Minute), computed)

				payloads := payloadsSince(t, pool, mark)
				var messages []record.OutboxPayload
				for _, payload := range payloads {
					if message, ok := payload.(record.RoleMessage); ok {
						messages = append(messages, message)
					} else if outcome.carries {
						t.Fatalf("a carried approval queued %#v, want only the merger's release", payloads)
					}
				}
				if got := withoutBodies(messages); !reflect.DeepEqual(got, []record.OutboxPayload{toMerger}) {
					t.Fatalf("ForwardMergeComputed told %#v, want one message to the merger", messages)
				}
				if got := issuePhase(t, pool); got != outcome.phase {
					t.Fatalf("ForwardMergeComputed left task in %s, want %s", got, outcome.phase)
				}
				pr = recordedPR(t, pool, "LEGION-208")
				wantStored := record.ForwardRead{ForwardMergeRead: pending, Answer: &outcome.answer}
				if got := pr.ForwardRead; got == nil || !reflect.DeepEqual(*got, wantStored) {
					t.Fatalf("stored forward-merge read = %+v, want %+v", got, wantStored)
				}
				if got := classify.ApprovalStands(pr, approvedHead); got != outcome.carries {
					t.Fatalf("the approval of %s stands at %s: %t, want %t", approvedHead, pr.HeadSHA, got, outcome.carries)
				}
				if !reflect.DeepEqual(pr.MergeForward, askBefore) {
					t.Fatalf("ForwardMergeComputed changed ask to %+v, want %+v", pr.MergeForward, askBefore)
				}
				if outcome.phase == phase.Merging {
					if got := phaseRowOf(t, pool, claim.RoleMerger); !reflect.DeepEqual(got, mergerBefore) {
						t.Fatalf("an answer that moved nothing changed merger row to %+v, want %+v", got, mergerBefore)
					}
				}
				// The reviewer row is the approval's one record; the pull request holds none.
				decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision
				if decision == nil || decision.Head != approvedHead || decision.MergeHold != "" && outcome.carries ||
					decision.EndedReason != outcome.reason || pr.ReviewDecision != nil {
					t.Fatalf("revalidated approval = %+v (pull request's %+v), want original head %s, ended reason %q", decision, pr.ReviewDecision, approvedHead, outcome.reason)
				}
				if forwardReadOwed(t, pool, pending) {
					t.Fatal("answered forward-merge read is still owed by ForwardMergeReadAt")
				}

				// Replay with an opposite answer writes nothing and enqueues nothing.
				flipped := computed
				flipped.Answer = dispatch.ForwardMergeAnswer{
					Read: true, Base: baseSHA, From: approvedHead, To: forwardHead,
					ForwardMergeOnly: !outcome.carries, BaseMergesOnly: !outcome.carries, ConflictMerges: []string{},
				}
				mark = lastOutboxID(t, pool)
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
		if got, want := withoutBodies(payloadsSince(t, pool, mark)), []record.OutboxPayload{third, toMerger}; !reflect.DeepEqual(got, want) {
			t.Fatalf("third push queued %#v, want %#v", got, want)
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

	t.Run("a merge-forward ask of the read's head keeps the pending read, and its answer still records", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedApproved(t, pool)
		pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
		pushedInMerging(t, pool, 2*time.Minute, forwardHead, conflictHead)
		pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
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
		if read := got.ForwardRead; read == nil || read.Answer == nil || !reflect.DeepEqual(*read.Answer, answer) || classify.ApprovalStands(got, approvedHead) {
			t.Fatalf("the answer after the ask left the record's forward read %+v, want %+v recorded, carrying no approval", read, answer)
		}
	})

	t.Run("a push with no approval behind it reads nothing, a person's approval is read, and a closed pull request refuses the answer", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
		if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got != nil || len(queuedForwardReads(t, pool)) != 0 {
			t.Fatalf("a push with no approval behind it left the forward read %+v and queued %+v, want neither", got, queuedForwardReads(t, pool))
		}
		// Who approved is the round's to weigh (pullRound): the read asks only what the commits are.
		seedPhase(t, pool, record.PhaseRow{
			Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: approvedHead, Person: true},
		})
		pushedInMerging(t, pool, 3*time.Minute, forwardHead, newestHead)
		pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
		if pending.From != approvedHead || pending.Head != newestHead {
			t.Fatalf("the read after a person's approval = %+v, want one from %s to %s", pending, approvedHead, newestHead)
		}

		applyRefusingNothing(t, pool, readsAfter(4*time.Minute), closedAt(newestHead, firstConflictRead.Add(4*time.Minute)))
		if forwardReadOwed(t, pool, pending) {
			t.Fatal("closed PR still owes forward-merge read")
		}
		mark := lastOutboxID(t, pool)
		applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.ForwardMergeComputed{
			Issue: "LEGION-208", Read: pending,
			Answer: dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: newestHead, BaseMergesOnly: true, ConflictMerges: []string{}},
		})
		if got := payloadsSince(t, pool, mark); len(got) != 0 {
			t.Fatalf("closed-PR computed fact queued %#v, want no row", got)
		}
		if got := recordedPR(t, pool, "LEGION-208").ForwardRead; got == nil || got.Answer != nil {
			t.Fatalf("closed-PR computed fact wrote %+v, want pending read untouched", got)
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

// approvedBeforeThePush is the reviewer's approval of an earlier head than conflictHead, which a
// push in merging leaves behind, so the push queues a forward read (readForwardMerge).
func approvedBeforeThePush(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
		Decision: &record.ReviewDecision{State: "approved", Head: headEarlier}})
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
		for _, withAsk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ask=%t", tc.name, withAsk), func(t *testing.T) {
				t.Parallel()
				pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
				approvedBeforeThePush(t, pool)
				pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
				pr := recordedPR(t, pool, "LEGION-208")
				pending := pr.ForwardRead.ForwardMergeRead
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

// A same-head reopen requeues a pending read, whose outbox row may have ended while the pull
// request was closed, and keeps an answered read as it stands.
func TestASameHeadReopenRequeuesAPendingForwardRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	approvedBeforeThePush(t, pool)
	pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
	pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
	if forwardReadOwed(t, pool, pending) {
		t.Fatal("the old read is owed while the pull request is closed")
	}
	mark := lastOutboxID(t, pool)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
	got := recordedPR(t, pool, "LEGION-208")
	if got.MergeForward != nil || got.ForwardRead == nil || got.ForwardRead.Answer != nil ||
		got.ForwardRead.ID == pending.ID || got.ForwardRead.From != pending.From || got.ForwardRead.Head != pending.Head {
		t.Fatalf("same-head reopen kept ask %+v and read %+v, want no ask and a fresh pending read of %+v", got.MergeForward, got.ForwardRead, pending)
	}
	var reads []record.ForwardMergeRead
	for _, payload := range payloadsSince(t, pool, mark) {
		if read, ok := payload.(record.ForwardMergeRead); ok {
			reads = append(reads, read)
		}
	}
	if !reflect.DeepEqual(reads, []record.ForwardMergeRead{got.ForwardRead.ForwardMergeRead}) {
		t.Fatalf("same-head reopen queued reads %+v, want its new read %+v", reads, got.ForwardRead)
	}
	if forwardReadOwed(t, pool, pending) || !forwardReadOwed(t, pool, got.ForwardRead.ForwardMergeRead) {
		t.Fatal("the reopened pull request must owe only the new read")
	}
}

func TestASameHeadReopenKeepsAnAnsweredForwardRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	approvedBeforeThePush(t, pool)
	pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
	pending := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
	answer := dispatch.ForwardMergeAnswer{Read: true, Base: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		From: pending.From, To: pending.Head, BaseMergesOnly: true, ConflictMerges: []string{}}
	applyRefusingNothing(t, pool, readsAfter(90*time.Second), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending, Answer: answer})
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
	mark := lastOutboxID(t, pool)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
	got := recordedPR(t, pool, "LEGION-208")
	if got.ForwardRead == nil || got.ForwardRead.ForwardMergeRead != pending || !reflect.DeepEqual(got.ForwardRead.Answer, &answer) {
		t.Fatalf("same-head reopen read = %+v, want the answered read of %+v", got.ForwardRead, pending)
	}
	for _, payload := range payloadsSince(t, pool, mark) {
		if read, ok := payload.(record.ForwardMergeRead); ok {
			t.Fatalf("same-head reopen queued an unnecessary read %+v", read)
		}
	}
}

// In reviewing the reviewer approved conflictHead, and its round waits on GitHub's answer for that
// head. A merge of the base moves the head to forwardHead, so the round waits on the read of the
// commits since the approved head (readForwardMerge). The pull request is closed and reopened at
// forwardHead. The read's outbox row runs while the pull request is closed, finds the read owed by
// nobody and ends unanswered (the outbox's forwardMergeRead), so the reopen queues the read again,
// and Dispatch answers it that every commit merges the base. The approval then stands at
// forwardHead: the round waits on that head's checks, and once they pass, GitHub's answer for it
// ends the round and the issue moves into accepting, with nobody told the round is stuck.
func TestAReviewingRoundReopenedAtTheSameHeadDecidesOnItsRequeuedForwardRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), waitingOnTheMergeState())
	approvesAsTheReviewer(t, pool, readsAfter(0), 1, conflictHead, firstConflictRead)
	waitsQuietly(t, pool, "the approval of a head GitHub has not answered for")

	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	read := recordedPR(t, pool, "LEGION-208").ForwardRead
	if read == nil || read.Answer != nil || read.From != conflictHead || read.Head != forwardHead {
		t.Fatalf("after the merge of main the forward read is %+v, want one pending from %s to %s", read, conflictHead, forwardHead)
	}
	pending := read.ForwardMergeRead
	waitsQuietly(t, pool, "the merge of main, its read on its way")

	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
	if forwardReadOwed(t, pool, pending) {
		t.Fatal("the read is owed while the pull request is closed, want its outbox row to end unanswered")
	}
	mark := lastOutboxID(t, pool)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))

	// Dispatch answers each read the outbox queued from the reopen on and still owes.
	for _, payload := range payloadsSince(t, pool, mark) {
		if queued, ok := payload.(record.ForwardMergeRead); ok && forwardReadOwed(t, pool, queued) {
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: queued,
				Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", From: queued.From,
					To: queued.Head, BaseMergesOnly: true, ConflictMerges: []string{}}})
		}
	}
	zero := 0
	blockedRead := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: forwardHead,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, HeadChecks: record.HeadChecksConcluded,
		ReviewsRequested: &zero}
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

// An approval that ended in place before the merge, by a dismissal in accepting, is still read
// forward from at the next merge of the base: a read is queued from its head, and while it is on
// its way the task stays where it stands. An answer that the merge only merged the base moves no
// work back and brings no approval back (R13); one that it did more than merge the base is a change
// of the work, which returns the task to testing.
func TestAnApprovalThatEndedInPlaceIsReadForwardAtTheNextMergeOfTheBase(t *testing.T) {
	t.Parallel()
	const approvedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name    string
		carries bool
		want    phase.Phase
	}{
		{name: "a merge of the base that only merges it", carries: true, want: phase.Accepting},
		{name: "a merge that also changed other code", want: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Accepting, "needs_review", settledGreen("lint"))
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
				Decision: &record.ReviewDecision{State: "approved", Head: approvedHead, Base: "main", ReviewID: 11}})
			applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "dismissed"})
			if got := phaseRowOf(t, pool, claim.RoleReviewer).Decision; got == nil || got.EndedReason == "" {
				t.Fatalf("after the dismissal the approval is %+v, want it ended in place", got)
			}
			pushedInMerging(t, pool, 2*time.Minute, conflictHead, forwardHead)
			read := recordedPR(t, pool, "LEGION-208").ForwardRead
			if read == nil || read.From != approvedHead || read.Head != forwardHead || read.Answer != nil {
				t.Fatalf("after the merge of the base the forward read is %+v, want one pending from the ended approval's head %s", read, approvedHead)
			}
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("with the read on its way the task is in %s, want accepting", got)
			}
			answer := dispatch.ForwardMergeAnswer{Read: true, From: approvedHead, To: forwardHead, ForwardMergeOnly: tc.carries, BaseMergesOnly: tc.carries, ConflictMerges: []string{}}
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: read.ForwardMergeRead, Answer: answer})
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the answer the task is in %s, want %s", got, tc.want)
			}
			if got := phaseRowOf(t, pool, claim.RoleReviewer).Decision; tc.carries && (got == nil || got.EndedReason == "") {
				t.Fatalf("a carrying answer brought the ended approval back: %+v", got)
			}
		})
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
