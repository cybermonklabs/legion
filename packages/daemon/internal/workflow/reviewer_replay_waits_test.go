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

func replayVotesWaits(t *testing.T) {
	t.Run("R06", replayRoundReset)
	t.Run("R07", replayEndedRequest)
	t.Run("R08", replayJoinClock)
	t.Run("R09", replayRequestSkew)
	t.Run("R10", replayAttestationDismissals)
	t.Run("R13", replayCarryClock)
}

func replayWaitReview(pr record.PullRequest, id int64, author, state string, at time.Time) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, Author: author, State: state,
		AuthorCanWrite: true, CommitID: pr.HeadSHA, Body: "Review the widget.", SubmittedAt: at}
}

func replayWaitDecision(t *testing.T, d *record.ReviewDecision, want, author string) {
	t.Helper()
	if got := decisionWords(d); got != want {
		t.Fatalf("decision = %s, want %s", got, want)
	}
	if want != "none" && (d.Author != author || !d.Person) {
		t.Fatalf("decision %s = %+v, want a person's review by %s", want, d, author)
	}
}

func replayWaitRoundStart(t *testing.T, task record.PlanTask, want time.Time) {
	t.Helper()
	if task.ReviewRoundStartedAt == nil || !task.ReviewRoundStartedAt.Equal(want) {
		t.Fatalf("%s's review round began at %v, want %v", task.Task, task.ReviewRoundStartedAt, want)
	}
}

// The reviewer is at entry 1; b will hold its agent when c next enters review.
func replayFirstReviewRound(t *testing.T, raised time.Time) (*pgxpool.Pool, *Engine, record.Issue, record.PullRequest) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "c")
	k := agentClaim(t, root.Key, "k")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 2}, k,
		record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: c. Phase: reviewing. Pull request: #44."}, raised, true)
	seedClaimSession(t, pool, k, "ses-reviewer")
	return pool, engine, root, *storedPullRequest(t, pool, root.Repo, 44)
}

func replayRoundReset(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		standing, intervening bool
		push                  bool
	}{
		{name: "current approval survives worker start"},
		{name: "push alone cannot restore either earlier vote", standing: true, push: true},
		{name: "approval heard in implementation cannot seed round two", intervening: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raised, next := stepClock.Add(-time.Hour), stepClock.Add(time.Minute)
			pool, engine, root, own := replayFirstReviewRound(t, raised)
			apply := applyFacts(t, pool, engine)
			decision := func() *record.ReviewDecision { return reviewerRowOf(t, pool, root.Key, "c").Decision }
			link := seedReviewerVoteLink(t, pool, own.Repo, true, raised)
			linkedDecision := func() *record.ReviewDecision {
				return storedPullRequest(t, pool, link.Repo, link.Number).ReviewDecision
			}
			dismissed := replayWaitReview(link, 10, "linked-writer", "approved", raised.Add(time.Minute))
			// The linked pull request enters round two with an already empty decision.
			mustTake(t, "record an earlier linked dismissal", apply("dismiss-link-10", dismissalOf(dismissed)))
			replayWaitDecision(t, linkedDecision(), "none", "")
			if tc.standing {
				other := replayWaitReview(own, 3, "other-writer", "approved", raised.Add(2*time.Minute))
				mustTake(t, "standing approval in round one", apply("approval-3", other))
				replayWaitDecision(t, decision(), "approved/3@head-c", "other-writer")
			}
			request := replayWaitReview(own, 1, "first-writer", "changes_requested", raised.Add(3*time.Minute))
			mustTake(t, "request really sends c back", apply("request-1", request))
			assertTask(t, tasksOf(t, pool, engine, root.Key), "c", record.TaskRunning, stepPlace(1))
			if tc.intervening {
				clockReads(engine, next.Add(-time.Second))
				between := replayWaitReview(own, 4, "first-writer", "approved", next.Add(-time.Second))
				mustTake(t, "approval while c implements", apply("approval-4", between))
			}
			clockReads(engine, next)
			taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"c", 2}]
			if run.Entry.Entry != 1 {
				t.Fatalf("reviewer entry during wait = %d, want round one's entry 1", run.Entry.Entry)
			}
			replayWaitDecision(t, decision(), "none", "")
			replayWaitDecision(t, linkedDecision(), "none", "")
			clockReads(engine, next.Add(time.Minute))
			if tc.push {
				synchronizeTo(t, apply, own, "push-round-2", "head-c", "head-c-2", next.Add(time.Minute))
				if pr := storedPullRequest(t, pool, own.Repo, own.Number); pr.HeadSHA != "head-c-2" {
					t.Fatalf("head after push = %q, want head-c-2", pr.HeadSHA)
				}
			}
			mustTake(t, "replay earlier own request", apply("replay-1", request))
			mustTake(t, "replay earlier linked approval", apply("replay-10", dismissed))
			replayWaitDecision(t, decision(), "none", "")
			replayWaitDecision(t, linkedDecision(), "none", "")
			if tc.push {
				assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
				return
			}
			current := replayWaitReview(own, 2, "current-writer", "approved", next.Add(time.Minute))
			mustTake(t, "approval during agent wait", apply("approval-2", current))
			replayWaitDecision(t, decision(), "approved/2@head-c", "current-writer")
			clockReads(engine, next.Add(2*time.Minute))
			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitNone)
			if run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"c", 2}]; run.Entry.Entry != 2 {
				t.Fatalf("reviewer entry after the wait = %d, want entry 2", run.Entry.Entry)
			}
			replayWaitDecision(t, decision(), "approved/2@head-c", "current-writer")
			mustTake(t, "dismiss the only current approval", apply("dismiss-2", dismissalOf(current)))
			replayWaitDecision(t, decision(), "none", "")
		})
	}
}

func replayEndedRequest(t *testing.T) {
	for _, tc := range []struct {
		name             string
		early, alongside bool
	}{
		{name: "slow request before the move into round two", early: true},
		{name: "slow request alone in round two"},
		{name: "slow request and current approval in round two", alongside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := []string{"A1-"}
			if tc.alongside {
				labels = append(labels, "C3+")
			}
			replayOrders(t, labels, func(t *testing.T, order []int) {
				raised, next := stepClock.Add(-time.Hour), stepClock.Add(time.Minute)
				pool, engine, root, own := replayFirstReviewRound(t, raised)
				apply := applyFacts(t, pool, engine)
				slow := replayWaitReview(own, 1, "slow-writer", "changes_requested", raised.Add(time.Minute))
				reject := replayWaitReview(own, 2, "first-writer", "changes_requested", raised.Add(2*time.Minute))
				mustTake(t, "B's request ends round one", apply("B2-", reject))
				assertTask(t, tasksOf(t, pool, engine, root.Key), "c", record.TaskRunning, stepPlace(1))
				if tc.early {
					mustTake(t, "A arrives before the implementation is ready", apply("A1-", slow))
				}
				clockReads(engine, next)
				taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
				clockReads(engine, next.Add(time.Minute))
				decision := func() *record.ReviewDecision { return reviewerRowOf(t, pool, root.Key, "c").Decision }
				replayWaitDecision(t, decision(), "none", "")
				approval := replayWaitReview(own, 3, "current-writer", "approved", next.Add(time.Minute))
				facts := []intake.PullRequestReview{slow, approval}
				if !tc.early {
					for _, i := range order {
						mustTake(t, labels[i], apply(labels[i], facts[i]))
						assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
					}
				}
				if tc.alongside {
					replayWaitDecision(t, decision(), "approved/3@head-c", "current-writer")
					mustTake(t, "dismiss the current approval", apply("D3", dismissalOf(approval)))
				}
				replayWaitDecision(t, decision(), "none", "")
				assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			})
		})
	}
}

// Replay the same join event with stale input heads so the engine actually queues another attempt.
func replayRequeueJoin(t *testing.T, r rejoinedReviewer, at time.Time) record.PlanTask {
	t.Helper()
	f, key := r.f, r.f.issue.Key
	clockReads(f.engine, at)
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
	joinFactSpent(t, "stale join result", r.apply("requeue-join", stale))
	tasks := tasksOf(t, f.pool, f.engine, key)
	assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitJoin)
	if c := tasks["c"]; c.JoinAttempt != r.before.JoinAttempt+1 || c.StepWaitSince == nil || !c.StepWaitSince.Equal(at) {
		t.Fatalf("requeued join: attempt = %d, wait since %v; want attempt %d at %v", c.JoinAttempt, c.StepWaitSince, r.before.JoinAttempt+1, at)
	}
	return tasks["c"]
}

func replayJoinToAgent(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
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
	joinWaits(t, pool, root.Key, root.Generation, "d")
	return pool, engine, root
}

func replayJoinClock(t *testing.T) {
	for _, mode := range []string{"requeue join", "join ends into agent wait"} {
		t.Run(mode, func(t *testing.T) {
			for cut, name := range []string{"all after", "one before", "two before", "all before"} {
				t.Run(name, func(t *testing.T) {
					labels := []string{"A5+", "B6+", "D6"}
					replayOrders(t, labels, func(t *testing.T, order []int) {
						var pool *pgxpool.Pool
						var engine *Engine
						var key, task string
						var apply func(string, intake.Fact) intake.Result
						var advance func()
						var own record.PullRequest
						before, after := stepClock.Add(7*time.Minute), stepClock.Add(10*time.Minute)
						wantWait := record.StepWaitJoin
						roundStart := stepClock
						if mode == "requeue join" {
							r := rejoinedAtItsReviewer(t, "head-a", "head-c")
							roundStart = rejoinedFixtureStart
							pool, engine, key, task = r.f.pool, r.f.engine, r.f.issue.Key, "c"
							own, apply = r.f.pulls[task], r.apply
							advance = func() { replayRequeueJoin(t, r, after) }
						} else {
							p, e, root := replayJoinToAgent(t)
							pool, engine, key, task = p, e, root.Key, "d"
							own = *storedPullRequest(t, pool, root.Repo, 44)
							apply = applyFactsRaw(t, pool, engine)
							advance = func() {
								clockReads(engine, after)
								joinFactSpent(t, "join ends", apply("task-joined:1", joinedFact(key, root.Generation)))
							}
							wantWait = record.StepWaitAgent
						}
						tasks := tasksOf(t, pool, engine, key)
						assertWaits(t, tasks, task, stepPlace(1), record.StepWaitJoin)
						replayWaitRoundStart(t, tasks[task], roundStart)
						a := replayWaitReview(own, 5, "first-writer", "approved", stepClock.Add(5*time.Minute))
						b := replayWaitReview(own, 6, "second-writer", "approved", stepClock.Add(6*time.Minute))
						facts := []intake.PullRequestReview{a, b, dismissalOf(b)}
						clockReads(engine, before)
						for _, i := range order[:cut] {
							mustTake(t, labels[i], apply(labels[i], facts[i]))
						}
						advance()
						tasks = tasksOf(t, pool, engine, key)
						assertWaits(t, tasks, task, stepPlace(1), wantWait)
						if at := tasks[task].StepWaitSince; at == nil || !at.After(b.SubmittedAt) {
							t.Fatalf("new wait began at %v, want it later than both reviews", at)
						}
						replayWaitRoundStart(t, tasks[task], roundStart)
						for _, i := range order[cut:] {
							mustTake(t, labels[i], apply(labels[i], facts[i]))
						}
						replayWaitDecision(t, reviewerRowOf(t, pool, key, task).Decision, "approved/5@"+own.HeadSHA, "first-writer")
						mustTake(t, "dismiss A to expose any surviving B", apply("D5", dismissalOf(a)))
						replayWaitDecision(t, reviewerRowOf(t, pool, key, task).Decision, "none", "")
						assertWaits(t, tasksOf(t, pool, engine, key), task, stepPlace(1), wantWait)
					})
				})
			}
		})
	}
}

func replayRequestSkew(t *testing.T) {
	for _, tc := range []struct {
		name              string
		busy, startBefore bool
		delta             time.Duration
		id                int64
	}{
		{name: "minus 5 seconds, busy agent", busy: true, delta: -5 * time.Second, id: 8},
		{name: "minus 5 seconds, free agent", delta: -5 * time.Second, id: 8},
		{name: "submitted and delivered during agent wait", busy: true, delta: time.Minute, id: 9},
		{name: "submitted during wait, delivered after reviewer entry", busy: true, startBefore: true, delta: time.Minute, id: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			began := stepClock.Add(30 * time.Minute)
			pool, engine, root, own := redTeam3MoveIntoReviewer(t, tc.busy, began)
			wait := record.StepWaitNone
			if tc.busy {
				wait = record.StepWaitAgent
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertWaits(t, tasks, "c", stepPlace(2), wait)
			replayWaitRoundStart(t, tasks["c"], began)
			clockReads(engine, began.Add(2*time.Minute))
			if tc.startBefore {
				clockReads(engine, began.Add(5*time.Minute))
				taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
				wait = record.StepWaitNone
				entry := taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleReviewer)
				if !entry.StartedAt.Equal(began.Add(5 * time.Minute)) {
					t.Fatalf("reviewer entry raised at %v, want five minutes after the round began", entry.StartedAt)
				}
			}
			apply := applyFacts(t, pool, engine)
			outside := replayWaitReview(*own, 7, "outside-writer", "changes_requested", began.Add(-11*time.Second))
			mustTake(t, "request stamped 11 seconds before the round", apply("request-7", outside))
			replayWaitDecision(t, reviewerRowOf(t, pool, root.Key, "c").Decision, "none", "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), wait)
			inside := replayWaitReview(*own, tc.id, "current-writer", "changes_requested", began.Add(tc.delta))
			mustTake(t, "request eligible for this round", apply("current-request", inside))
			replayWaitDecision(t, reviewerRowOf(t, pool, root.Key, "c").Decision,
				fmt.Sprintf("changes_requested/%d@head-c", tc.id), "current-writer")
		})
	}
}

func replayAttestationDismissals(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		held, dismiss, slowBeforeWait bool
	}{
		{name: "dismiss the request that returned inputs", dismiss: true},
		{name: "dismiss held approval", held: true, dismiss: true},
		{name: "old approval delivered in join before attestation", held: true, dismiss: true, slowBeforeWait: true},
		{name: "undismissed held approval passes at the report", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := []string{}
			if !tc.slowBeforeWait {
				labels = append(labels, "late approval 4")
			}
			if tc.dismiss {
				labels = append(labels, "dismissal")
			}
			replayOrders(t, labels, func(t *testing.T, order []int) {
				r := rejoinedAtItsReviewer(t, "head-a", "head-c")
				f, key := r.f, r.f.issue.Key
				decision := func() *record.ReviewDecision { return reviewerRowOf(t, f.pool, key, "c").Decision }
				clockReads(f.engine, stepClock.Add(3*time.Minute))
				mustTake(t, "return the inputs before the next rejoin", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
				mustTake(t, "hold approval before the next rejoin", r.apply("review-3", r.review(3, "head-c", "approved", "Fixed now.")))
				rejoined := stepClock.Add(10 * time.Minute)
				clockReads(f.engine, rejoined)
				rejoinReviewerAfterInputPasses(t, r)
				late := r.review(4, "head-c", "approved", "Fine.")
				late.Author = "slow-writer"
				if tc.slowBeforeWait {
					mustTake(t, "ended-round approval in the join wait", r.apply("late approval 4", late))
					replayWaitDecision(t, decision(), "approved/3@head-c", "maintainer")
				}
				clockReads(f.engine, stepClock.Add(12*time.Minute))
				request := r.review(11, "head-c", "changes_requested", "Not yet.")
				mustTake(t, "request 11 returns the inputs", r.apply("review-11", request))
				tasks := tasksOf(t, f.pool, f.engine, key)
				assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
				assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitAttestation)
				replayWaitDecision(t, decision(), "changes_requested/11@head-c", "maintainer")
				target := request
				if tc.held {
					target = r.review(12, "head-c", "approved", "Now fine.")
					mustTake(t, "hold approval in attestation wait", r.apply("review-12", target))
					replayWaitDecision(t, decision(), "approved/12@head-c", "maintainer")
				}
				for _, i := range order {
					label := labels[i]
					fact := late
					if label == "dismissal" {
						fact = dismissalOf(target)
					}
					mustTake(t, label, r.apply(label, fact))
				}
				tasks = tasksOf(t, f.pool, f.engine, key)
				assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitAttestation)
				replayWaitRoundStart(t, tasks["c"], rejoined)
				if !tc.held {
					// The displayed request is the reason A was sent back, not a standing vote.
					replayWaitDecision(t, decision(), "changes_requested/11@head-c", "maintainer")
					mustTake(t, "owner ends the attestation wait", r.apply("stop-c", ownersStop(t, f.issue, "c")))
					if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.StepWait == record.StepWaitAttestation {
						t.Fatalf("c still waits for attestation after stop: %+v", c)
					}
					replayWaitDecision(t, decision(), "none", "")
					return
				}
				if tc.dismiss {
					replayWaitDecision(t, decision(), "none", "")
				} else {
					replayWaitDecision(t, decision(), "approved/12@head-c", "maintainer")
				}
				clockReads(f.engine, stepClock.Add(20*time.Minute))
				deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
				repair := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
				repair.Commit, repair.HandoffRecord = "head-a", "a-fourth"
				repair.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
				mustTake(t, "A passes again", r.apply("a-fourth", repair))
				assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitJoin)
				joinEnds(t, f.pool, f.engine, key, "c")
				deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
				report := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
				report.Commit, report.HandoffRecord = "head-c", "c-review-current-join"
				report.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
				mustTake(t, "reviewer reports on the current join", r.apply("c-review-current-join", report))
				final := tasksOf(t, f.pool, f.engine, key)
				if tc.dismiss {
					assertWaits(t, final, "c", stepPlace(1), record.StepWaitNone)
					assertTask(t, final, "z", record.TaskWaiting, record.TaskPlace{})
					replayWaitDecision(t, decision(), "none", "")
				} else if c := final["c"]; c.State != record.TaskPassed || c.PassedHead != "head-c" {
					t.Fatalf("c = state %s, passed head %q; want passed at head-c", c.State, c.PassedHead)
				}
			})
		})
	}
}

func replayCarryClock(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cut   int
		carry bool
	}{
		{name: "approval before retry and carry", cut: 0, carry: true},
		{name: "approval after retry and before carry", cut: 1, carry: true},
		{name: "approval after retry and carry", cut: 2, carry: true},
		{name: "approval after retry without carry", cut: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, key := r.f, r.f.issue.Key
			approval := r.review(5, "head-c", "approved", "Fine by me.")
			approval.Author = "carry-writer"
			replayWaitRoundStart(t, r.before, rejoinedFixtureStart)
			send := func() {
				mustTake(t, "approval in the carried round", r.apply("approval-5", approval))
				replayWaitDecision(t, reviewerRowOf(t, f.pool, key, "c").Decision, "approved/5@head-c", "carry-writer")
			}
			if tc.cut == 0 {
				clockReads(f.engine, stepClock.Add(6*time.Minute))
				send()
			}
			retry := stepClock.Add(10 * time.Minute)
			c := replayRequeueJoin(t, r, retry)
			replayWaitRoundStart(t, c, rejoinedFixtureStart)
			if tc.cut == 1 {
				send()
			}
			if tc.carry {
				clockReads(f.engine, stepClock.Add(15*time.Minute))
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					if err := record.NewStore().CarryPlan(t.Context(), tx, key, 1, 2, true); err != nil {
						return err
					}
					_, err := tx.Exec(t.Context(), "update issues set generation = 2, tree_generation = 2 where key = $1", key)
					return err
				})
				if issue := issueRecord(t, f.pool, key); issue.Generation != 2 {
					t.Fatalf("active generation = %d, want 2", issue.Generation)
				}
			}
			tasks := tasksOf(t, f.pool, f.engine, key)
			assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitJoin)
			replayWaitRoundStart(t, tasks["c"], rejoinedFixtureStart)
			if at := tasks["c"].StepWaitSince; at == nil || !at.Equal(retry) {
				t.Fatalf("join wait began at %v, want it to keep the retry time %v", at, retry)
			}
			if tc.cut == 2 {
				send()
			}
			replayWaitDecision(t, reviewerRowOf(t, f.pool, key, "c").Decision, "approved/5@head-c", "carry-writer")
		})
	}
	t.Run("fresh run does not count approval 5", func(t *testing.T) {
		began := stepClock.Add(15 * time.Minute)
		pool, engine, root, own := redTeam3MoveIntoReviewer(t, true, began)
		apply := applyFacts(t, pool, engine)
		approval := replayWaitReview(*own, 5, "carry-writer", "approved", stepClock.Add(5*time.Minute))
		mustTake(t, "approval belongs to no round of the fresh run", apply("approval-5", approval))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "c", stepPlace(2), record.StepWaitAgent)
		replayWaitRoundStart(t, tasks["c"], began)
		replayWaitDecision(t, reviewerRowOf(t, pool, root.Key, "c").Decision, "none", "")
	})
}
