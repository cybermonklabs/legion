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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReviewApprovalSurvivesOnlyACleanMergeOfItsBase(t *testing.T) {
	t.Parallel()
	clean := dispatch.ForwardMergeAnswer{Read: true, ForwardMergeOnly: true, ConflictMerges: []string{}}
	for _, tc := range []struct {
		name     string
		state    record.MergeState
		answer   *dispatch.ForwardMergeAnswer
		advances bool
	}{
		{name: "behind", state: record.MergeStateBehind, advances: true},
		{name: "no update required", state: record.MergeStateClean, advances: true},
		{name: "clean base merge", answer: &clean, advances: true},
		{name: "author commit", answer: &dispatch.ForwardMergeAnswer{Read: true, ConflictMerges: []string{}, BaseMergesOnly: new(false)}},
		{name: "unavailable read", answer: &dispatch.ForwardMergeAnswer{Reason: "the conflict worker could not read the new head"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const issue, repo, number = "LEGION-208", "sjawhar/legion", 42
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateUnknown)
			engine := testEngine(config.DesignGateOff, nil)
			apply := applyFacts(t, pool, engine)
			mustSpend(t, "approve original head", apply("approve", intake.PullRequestReview{
				Repo: repo, Number: number, HeadSHA: headOne, State: "approved", CommitID: headOne,
				Author: testReviewApp, Body: "ship it", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
			}))
			mustSpend(t, "review completion", complete(t, pool, engine, "complete", intake.HandoffComplete{
				Generation: 1, Issue: issue, Role: claim.RoleReviewer, Claim: reviewClaim,
				Summary: "reviewed", Commit: headOne, HandoffRecord: "review-1", HandoffVersion: 1,
			}))
			assertPhase(t, pool, phase.Reviewing)

			head := headOne
			state := tc.state
			moveHead := func() {
				head = headTwo
				mustSpend(t, "move the branch", apply("sync", intake.PullRequestSynchronized{
					Repo: repo, Number: number, HeadSHA: head, Before: headOne, Base: "main",
				}))
			}
			observe := func(answer dispatch.ForwardMergeAnswer) {
				t.Helper()
				read := recordedPR(t, pool, issue).ForwardRead
				if read == nil || read.From != headOne || read.Head != head || !forwardReadOwed(t, pool, read.ForwardMergeRead) {
					t.Fatalf("forward read = %+v; want an owed read of %s..%s", read, headOne, head)
				}
				answer.From, answer.To, answer.Base = headOne, head, headEarlier
				mustSpend(t, "record the forward read", apply("forward-read", intake.ForwardMergeComputed{
					Issue: issue, Read: read.ForwardMergeRead, Answer: answer,
				}))
			}
			if tc.answer != nil {
				state = record.MergeStateClean
				moveHead()
			}
			mustSpend(t, "read the head's merge state", apply("mergeability", intake.PullRequestMergeability{
				Repo: repo, Number: number, HeadSHA: head, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: state,
			}))
			if tc.answer != nil {
				assertPhase(t, pool, phase.Reviewing)
				if notices := reviewStuckNotices(t, pool); len(notices) != 0 {
					t.Errorf("pending read requested another review: %+v", notices)
				}
				observe(*tc.answer)
			}
			if !tc.advances {
				assertPhase(t, pool, phase.Reviewing)
				if notices := reviewStuckNotices(t, pool); len(notices) != 1 {
					t.Fatalf("review-stuck notices = %+v; want the stale approval reported once", notices)
				}
				return
			}
			assertPhase(t, pool, phase.Accepting)
			decidedAtHeadOne(t, pool, engine, "approved")
			reviewStarts := len(roleStartsOf(t, pool, issue, claim.RoleReviewer))
			if notices := reviewStuckNotices(t, pool); len(notices) != 0 {
				t.Fatalf("review-stuck notices = %+v; want none", notices)
			}
			mustSpend(t, "sign-off", apply("sign-off", rootsSignOff(t, pool, engine, issue)))
			mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{
				Issue: issue, Generation: 1, Role: claim.RoleImplementer,
				Claim: claim.Token(treeRoleToken(t, issue, claim.RoleImplementer)), Summary: "retro done", Commit: head,
			}))
			assertPhase(t, pool, phase.Merging)
			if tc.state == record.MergeStateBehind {
				if task := lastStart(t, pool, issue, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
					t.Fatalf("the merger's task = %q; want it to name the behind pull request", task)
				}
				pr := recordedPR(t, pool, issue)
				if pr.HeadSHA != headOne || pr.MergeState != record.MergeStateBehind || pr.ForwardRead != nil {
					t.Fatalf("before the merger updates the branch: head = %s, state = %s, read = %+v", pr.HeadSHA, pr.MergeState, pr.ForwardRead)
				}
				moveHead()
				mustSpend(t, "read the merge of main", apply("after-base-merge", intake.PullRequestMergeability{
					Repo: repo, Number: number, HeadSHA: head, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
				}))
				observe(clean)
				assertPhase(t, pool, phase.Merging)
			}
			pr := recordedPR(t, pool, issue)
			d := reviewerDecision(t, pool)
			if d == nil || d.State != "approved" || d.Head != headOne || !classify.ApprovalStands(pr, d.Head) {
				t.Fatalf("approval = %+v, head = %s, read = %+v; want the original approval to stand", d, pr.HeadSHA, pr.ForwardRead)
			}
			if tc.state == record.MergeStateClean && (pr.HeadSHA != headOne || pr.ForwardRead != nil) {
				t.Fatalf("an up-to-date request needed an update: head = %s, read = %+v", pr.HeadSHA, pr.ForwardRead)
			}
			mustSpend(t, "GitHub merges the pull request", apply("merged", intake.PullRequestMerged{
				Repo: repo, Number: number, HeadSHA: head, MergeSHA: headThree, Base: "main",
			}))
			pr = recordedPR(t, pool, issue)
			if pr.State != record.PullRequestMerged || pr.HeadSHA != head || pr.MergeSHA != headThree {
				t.Fatalf("recorded pull request = %s at %s, merge %s; want merged at %s", pr.State, pr.HeadSHA, pr.MergeSHA, head)
			}
			if notices := reviewStuckNotices(t, pool); len(notices) != 0 {
				t.Fatalf("another review was requested: %+v", notices)
			}
			if got := len(roleStartsOf(t, pool, issue, claim.RoleReviewer)); got != reviewStarts {
				t.Fatalf("reviewer starts = %d; want the original %d", got, reviewStarts)
			}
		})
	}
}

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
				if got, want := payloadsSince(t, pool, mark), append(slices.Clone(tc.before), pending); !reflect.DeepEqual(got, want) {
					t.Fatalf("push queued %#v, want existing rows plus one read %#v", got, want)
				}
				if (pr.MergeForward != nil) != tc.asks || mergedForwardHead(pr) != tc.asks {
					t.Fatalf("merge forward %+v landed=%t, want ask=%t: the read must not create an ask",
						pr.MergeForward, mergedForwardHead(pr), tc.asks)
				}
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
		if read := got.ForwardRead; read == nil || read.Answer == nil || !reflect.DeepEqual(*read.Answer, answer) || read.Clean {
			t.Fatalf("the answer after the ask left the record's forward read %+v, want %+v recorded, not clean", read, answer)
		}
	})

	t.Run("no authoritative approved head records empty From and closed PR rejects computed fact", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
		seedPhase(t, pool, record.PhaseRow{
			Issue: "LEGION-208", Role: claim.RoleReviewer,
			Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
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
		for _, withAsk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ask=%t", tc.name, withAsk), func(t *testing.T) {
				t.Parallel()
				pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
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

func TestASameHeadReopenKeepsTheForwardReadWithoutAnAsk(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	pushedInMerging(t, pool, time.Minute, conflictHead, forwardHead)
	before := recordedPR(t, pool, "LEGION-208")
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), closedAt(forwardHead, firstConflictRead.Add(2*time.Minute)))
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), reopensAt(forwardHead, 3*time.Minute))
	got := recordedPR(t, pool, "LEGION-208")
	if got.MergeForward != nil || !reflect.DeepEqual(got.ForwardRead, before.ForwardRead) {
		t.Fatalf("same-head reopen kept ask %+v and read %+v, want no ask and read %+v", got.MergeForward, got.ForwardRead, before.ForwardRead)
	}
	if !forwardReadOwed(t, pool, before.ForwardRead.ForwardMergeRead) {
		t.Fatal("the pending observation is not owed after its same-head reopen")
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
