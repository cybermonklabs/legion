package workflow

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func near(a, b time.Time) bool { d := a.Sub(b); return d < time.Second && d > -time.Second }

// redTeam3MoveIntoReviewer seeds c (implementer, reviewer:k) at its implementer and b on agent k,
// running when busy and done otherwise, then moves c into its reviewer with the clock fixed at at.
func redTeam3MoveIntoReviewer(t *testing.T, busy bool, at time.Time) (*pgxpool.Pool, *Engine, record.Issue, *record.PullRequest) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	b := keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskDone, place: stepPlace(1)}
	if busy {
		b.state = record.TaskRunning
	}
	seedKeyed(t, pool, root.Key, root.Generation, b,
		keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "c", "b")
	k := agentClaim(t, root.Key, "k")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2})
	seedClaimSession(t, pool, k, "ses-reviewer")
	engine.cfg.Clock = func() time.Time { return at }
	taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
	return pool, engine, root, storedPullRequest(t, pool, root.Repo, 44)
}

// Finding 1.
func TestRedTeam3AKeptApprovalYieldsToItsAuthorsNewerRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   int64
	}{
		{"the newer request was submitted before the rejoin and arrives in its join wait", 5},
		{"control: the newer request was submitted in the join wait", 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			mustTake(t, "maintainer requests changes", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
			mustTake(t, "maintainer approves", r.apply("review-3", r.review(3, "head-c", "approved", "Fixed now.")))
			f.engine.cfg.Clock = func() time.Time { return stepClock.Add(10 * time.Minute) }
			rejoinReviewerAfterInputPasses(t, r)
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/3@head-c" {
				t.Fatalf("setup: after the rejoin C's row holds %s; want the held approval approved/3@head-c", got)
			}
			newer := r.review(tc.id, "head-c", "changes_requested", "No, not yet.")
			mustTake(t, "the maintainer's newer request", r.apply(fmt.Sprintf("review-%d", tc.id), newer))
			got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision)
			pull := f.pulls["c"]
			vote := storedPullRequest(t, f.pool, pull.Repo, pull.Number).ReviewerReviews["maintainer"]
			want := fmt.Sprintf("changes_requested/%d@head-c", tc.id)
			if tc.id == 5 {
				want = "none"
				if !vote.Dismissed {
					t.Errorf("the earlier-round request did not retire the old approval: %+v", vote)
				}
			}
			if got != want || vote.Seen.ID != tc.id {
				t.Errorf("after review %d C's row holds %s and the latest review seen is %d; want %s with review %d seen", tc.id, got, vote.Seen.ID, want, tc.id)
			}
		})
	}
}

// Finding 2.
func TestRedTeam3AReviewInTheJoinWaitCountsAfterTheAgentWaitBegins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{"delivered after the join ended into an agent wait", true},
		{"control: delivered during the join wait", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "c", steps: []string{"tester"}, state: record.TaskDone, place: stepPlace(1)},
				keyedTask{id: "d", steps: []string{"reviewer:k"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"d", "m"}, state: record.TaskWaiting})
			seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
			seedTaskPRs(t, pool, root.Key, "d")
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, root.Key, "k"), StepTask: "d", StepPlace: 1})
			joinWaits(t, pool, root.Key, root.Generation, "d") // the round's join wait, since stepClock
			own := storedPullRequest(t, pool, root.Repo, 44)
			apply := applyFactsRaw(t, pool, engine)
			approval := intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: 31, State: "approved", CommitID: own.HeadSHA,
				Author: "x-reviewer", AuthorCanWrite: true, Body: "Looks right.", SubmittedAt: stepClock.Add(time.Minute)}
			if !tc.late {
				mustTake(t, "the approval in the join wait", apply("approval", approval))
			}
			engine.cfg.Clock = func() time.Time { return stepClock.Add(2 * time.Minute) }
			joinFactSpent(t, "the end of d's join", apply("task-joined:1", joinedFact(root.Key, root.Generation)))
			d := tasksOf(t, pool, engine, root.Key)["d"]
			if d.StepWait != record.StepWaitAgent || d.StepWaitSince == nil || !d.StepWaitSince.After(approval.SubmittedAt) {
				t.Fatalf("setup: after the join d waits %q since %v; want an agent wait begun after %v", d.StepWait, d.StepWaitSince, approval.SubmittedAt)
			}
			if tc.late {
				mustTake(t, "the approval in the agent wait", apply("approval", approval))
			}
			row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "d", 1)
			if got, want := decisionWords(row.Decision), "approved/31@"+own.HeadSHA; got != want {
				t.Errorf("d's reviewer row holds %s; want %s: the approval was submitted at %v, during the round's join wait (since %v)",
					got, want, approval.SubmittedAt, stepClock)
			}
		})
	}
}

// Finding 3.
func TestRedTeam3AReviewInTheJoinWaitCountsAfterTheJoinIsRequeued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{"delivered after the join was queued again", true},
		{"control: delivered before the join was queued again", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			approval := r.review(5, "head-c", "approved", "Fine by me.")
			approval.Author = "x-person"
			if !tc.late {
				mustTake(t, "the approval in the first join attempt", r.apply("review-5", approval))
			}
			f.engine.cfg.Clock = func() time.Time { return stepClock.Add(10 * time.Minute) }
			var stale intake.TaskJoined
			onTask(t, f.pool, f.engine, key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, _ := s.plan.TaskOf("c")
				inputs, ready := s.plan.JoinInputs("c")
				if !ready {
					return fmt.Errorf("task c has no passed input heads for its join")
				}
				heads := maps.Clone(inputs)
				for id := range heads {
					heads[id] = "stale-" + heads[id]
				}
				if len(heads) == 0 {
					heads = map[string]string{"a": "stale"}
				}
				stale = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: "c", Branch: row.BranchOf(key), Needs: row.Needs,
					Attempt: row.JoinAttempt, Head: "head-c", SourceHeads: heads, Inputs: maps.Clone(heads)}
				return nil
			})
			joinFactSpent(t, "the end of a join whose inputs moved", r.apply("c-join-stale", stale))
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			if c.StepWait != record.StepWaitJoin || c.JoinAttempt != r.before.JoinAttempt+1 || c.StepWaitSince == nil || !c.StepWaitSince.After(approval.SubmittedAt) {
				t.Fatalf("setup: after the requeue C waits %q at attempt %d (was %d) since %v; want the join queued again after %v",
					c.StepWait, c.JoinAttempt, r.before.JoinAttempt, c.StepWaitSince, approval.SubmittedAt)
			}
			if tc.late {
				mustTake(t, "the approval after the requeue", r.apply("review-5", approval))
			}
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/5@head-c" {
				t.Errorf("C's row holds %s; want approved/5@head-c: submitted at %v, in this round's join wait", got, approval.SubmittedAt)
			}
		})
	}
}

// Finding 4.
func TestRedTeam3APersonsReviewWithinAnswerSkewOfTheAgentWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		busy bool
	}{
		{"agent busy: the request is stamped 5s before the agent wait began", true},
		{"control: agent free: the request is stamped 5s before the entry was raised", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			began := stepClock.Add(30 * time.Minute)
			pool, engine, root, own := redTeam3MoveIntoReviewer(t, tc.busy, began)
			c := tasksOf(t, pool, engine, root.Key)["c"]
			want := record.StepWaitNone
			if tc.busy {
				want = record.StepWaitAgent
			}
			if c.Place != stepPlace(2) || c.StepWait != want {
				t.Fatalf("setup: c is at %+v waiting %q; want its reviewer waiting %q", c.Place, c.StepWait, want)
			}
			if tc.busy && (c.StepWaitSince == nil || !near(*c.StepWaitSince, began)) {
				t.Fatalf("setup: c's agent wait began at %v; want %v", c.StepWaitSince, began)
			}
			if !tc.busy {
				if entry := taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleReviewer); !near(entry.StartedAt, began) {
					t.Fatalf("setup: c's reviewer entry raised at %v; want %v", entry.StartedAt, began)
				}
			}
			request := intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: 8, State: "changes_requested", CommitID: own.HeadSHA,
				Author: "prompt-reviewer", AuthorCanWrite: true, Body: "Rename the widget.", SubmittedAt: began.Add(-5 * time.Second)}
			mustTake(t, "the request", applyFacts(t, pool, engine)("request-8", request))
			row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", 2)
			if got, want := decisionWords(row.Decision), "changes_requested/8@"+own.HeadSHA; got != want {
				t.Errorf("c's reviewer row holds %s; want %s: the request is within answerSkew (%v) of the round's start", got, want, answerSkew)
			}
		})
	}
}

// Finding 5.
func TestRedTeam3AReviewAppReviewDecidesNothingDuringAJoinWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		byApp bool
		want  string
	}{
		{"the reviewer's own App request at the old entry arrives in the join wait", true, "none"},
		{"control: a person's request in the join wait decides", false, "changes_requested/7@head-c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.StepWait != record.StepWaitJoin {
				t.Fatalf("setup: C waits %q; want its join", c.StepWait)
			}
			var review intake.PullRequestReview
			if tc.byApp {
				review = joinWaitReviewersOwn(t, f.pool, f.engine, key, "c", f.pulls["c"], 6, "changes_requested", "head-c")
			} else {
				review = r.review(7, "head-c", "changes_requested", "Rename it.")
				review.Author = "x-person"
			}
			mustTake(t, "the request in the join wait", r.apply("join-wait-request", review))
			after := tasksOf(t, f.pool, f.engine, key)
			got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision)
			t.Logf("after the request: C's row %s; A = %s; C waits %q", got, after["a"].State, after["c"].StepWait)
			if got != tc.want {
				t.Errorf("C's row holds %s; want %s: no reviewer entry was raised since the rejoin, so an App review is of the ended round", got, tc.want)
			}
		})
	}
}

// Finding 6.
func TestRedTeam3AReviewOfAnEndedRoundInTheAttestationWaitOfARejoinedRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{"the slow approval arrives in the attestation wait the rejoined round entered", true},
		{"control: the slow approval arrives in that round's join wait", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			mustTake(t, "maintainer requests changes", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
			mustTake(t, "maintainer approves", r.apply("review-3", r.review(3, "head-c", "approved", "Fixed now.")))
			rejoined := stepClock.Add(10 * time.Minute)
			f.engine.cfg.Clock = func() time.Time { return rejoined }
			rejoinReviewerAfterInputPasses(t, r)
			slow := r.review(4, "head-c", "approved", "Fine.") // submitted at +4m, in the round the rejoin ended
			slow.Author = "slow-reviewer"
			if !tc.late {
				mustTake(t, "slow approval in the join wait", r.apply("slow-4", slow))
			}
			mustTake(t, "maintainer requests changes in the join wait", r.apply("review-11", r.review(11, "head-c", "changes_requested", "Not yet.")))
			if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.StepWait != record.StepWaitAttestation {
				t.Fatalf("setup: after review 11 C waits %q; want its attestation", c.StepWait)
			}
			approval := r.review(12, "head-c", "approved", "Now fine.")
			mustTake(t, "maintainer approves again", r.apply("review-12", approval))
			if tc.late {
				mustTake(t, "slow approval in the attestation wait", r.apply("slow-4", slow))
			}
			mustTake(t, "GitHub dismisses review 12", r.apply("review-12-dismissed", dismissalOf(approval)))
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "none" {
				t.Errorf("C's row holds %s; want none: review 4 was submitted at %v, in the round the rejoin at %v ended", got, slow.SubmittedAt, rejoined)
			}
		})
	}
}

// Finding 7.
func TestRedTeam3APersonsRequestInTheAgentWaitDeliveredAfterTheStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{"delivered after the agent freed and the reviewer started", true},
		{"control: delivered during the agent wait", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			began := stepClock.Add(30 * time.Minute)
			pool, engine, root, own := redTeam3MoveIntoReviewer(t, true, began)
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			request := intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: 9, State: "changes_requested", CommitID: own.HeadSHA,
				Author: "late-reviewer", AuthorCanWrite: true, Body: "Rename the widget.", SubmittedAt: began.Add(time.Minute)}
			if tc.late {
				engine.cfg.Clock = func() time.Time { return began.Add(5 * time.Minute) }
				taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
				c := tasksOf(t, pool, engine, root.Key)["c"]
				entry := taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleReviewer)
				if c.Place != stepPlace(2) || c.StepWait != record.StepWaitNone || !entry.StartedAt.After(request.SubmittedAt.Add(answerSkew)) {
					t.Fatalf("setup: c at %+v waits %q, entry raised %v; want its reviewer started after %v", c.Place, c.StepWait, entry.StartedAt, request.SubmittedAt)
				}
			}
			mustTake(t, "the request submitted in the agent wait", applyFacts(t, pool, engine)("request-9", request))
			row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", 2)
			if got, want := decisionWords(row.Decision), "changes_requested/9@"+own.HeadSHA; got != want {
				t.Errorf("c's reviewer row holds %s; want %s: submitted at %v, during the round's agent wait (since %v)", got, want, request.SubmittedAt, began)
			}
		})
	}
}

func TestR4ACarriedRunKeepsItsReviewRoundClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		carry bool
	}{
		{"carry after requeuing the join", true},
		{"control without a carry", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			approval := r.review(5, "head-c", "approved", "Fine by me.")
			approval.Author = "x-person"
			f.engine.cfg.Clock = func() time.Time { return stepClock.Add(10 * time.Minute) }

			var stale intake.TaskJoined
			onTask(t, f.pool, f.engine, key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, _ := s.plan.TaskOf("c")
				inputs, ready := s.plan.JoinInputs("c")
				if !ready || len(inputs) == 0 {
					return fmt.Errorf("task c has no passed input heads for its join")
				}
				heads := maps.Clone(inputs)
				for id := range heads {
					heads[id] = "stale-" + heads[id]
				}
				stale = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: "c", Branch: row.BranchOf(key), Needs: row.Needs,
					Attempt: row.JoinAttempt, Head: "head-c", SourceHeads: heads, Inputs: maps.Clone(heads)}
				return nil
			})
			joinFactSpent(t, "the end of a join whose inputs moved", r.apply("c-join-stale", stale))
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			if c.StepWait != record.StepWaitJoin || c.JoinAttempt != r.before.JoinAttempt+1 || c.StepWaitSince == nil || !c.StepWaitSince.After(approval.SubmittedAt) {
				t.Fatalf("setup: C waits %q at attempt %d (was %d) since %v; want the join requeued after %v",
					c.StepWait, c.JoinAttempt, r.before.JoinAttempt, c.StepWaitSince, approval.SubmittedAt)
			}
			if tc.carry {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					if err := record.NewStore().CarryPlan(t.Context(), tx, key, 1, 2, true); err != nil {
						return err
					}
					_, err := tx.Exec(t.Context(), "update issues set generation = 2, tree_generation = 2 where key = $1", key)
					return err
				})
				carried := tasksOf(t, f.pool, f.engine, key)["c"]
				if carried.StepWait != record.StepWaitJoin || carried.Place != c.Place {
					t.Fatalf("setup: the carry left C at %+v waiting %q; want it where it stood, waiting for its join", carried.Place, carried.StepWait)
				}
				t.Logf("carried round start %v (before carry %v); wait start %v", carried.ReviewRoundStartedAt, c.ReviewRoundStartedAt, carried.StepWaitSince)
			}
			mustTake(t, "the approval after the requeue", r.apply("review-5", approval))
			got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision)
			t.Logf("C's row holds %s", got)
			if got != "approved/5@head-c" {
				t.Errorf("C's row holds %s; want approved/5@head-c: submitted at %v, in this round's join wait", got, approval.SubmittedAt)
			}
		})
	}
}

func TestR4KeptApprovalAndItsAuthorsNewerApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{"delivered during the new join wait", true},
		{"control delivered before the rejoin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			mustTake(t, "maintainer requests changes", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
			mustTake(t, "maintainer approves", r.apply("review-3", r.review(3, "head-c", "approved", "Fixed now.")))
			again := r.review(5, "head-c", "approved", "Still fine.")
			if !tc.late {
				mustTake(t, "the maintainer's second approval", r.apply("review-5", again))
			}
			f.engine.cfg.Clock = func() time.Time { return stepClock.Add(10 * time.Minute) }
			rejoinReviewerAfterInputPasses(t, r)
			if tc.late {
				if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "approved/3@head-c" {
					t.Fatalf("setup: after the rejoin C's row holds %s; want the held approval approved/3@head-c", got)
				}
				mustTake(t, "the maintainer's second approval", r.apply("review-5", again))
			}
			got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision)
			pull := f.pulls["c"]
			vote := storedPullRequest(t, f.pool, pull.Repo, pull.Number).ReviewerReviews["maintainer"]
			t.Logf("C's row holds %s; maintainer's vote %s dismissed=%t seen=%d", got, decisionWords(vote.Decision), vote.Dismissed, vote.Seen.ID)
			if got != "approved/5@head-c" || decisionWords(vote.Decision) != got || vote.Dismissed || vote.Seen.ID != 5 {
				t.Errorf("after the second approval C's row holds %s and the maintainer's vote is %+v; want approved/5@head-c with review 5 seen", got, vote)
			}
		})
	}
}
