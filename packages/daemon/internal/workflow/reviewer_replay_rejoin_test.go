package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func replayVotesRejoin(t *testing.T) {
	t.Run("R12", func(t *testing.T) {
		for _, after := range []bool{false, true} {
			when := "before-rejoin"
			if after {
				when = "after-rejoin"
			}
			t.Run(when, func(t *testing.T) {
				labels := []string{"submit-4", "dismiss-4"}
				replayOrders(t, labels, func(t *testing.T, order []int) {
					r := rejoinedAtItsReviewer(t, "head-c", "head-c")
					prepareReplayHeldApproval(t, r)
					other := r.review(4, "head-c", "approved", "Also fine.")
					other.Author = "another-maintainer"
					if after {
						startReplayHeldRejoin(t, r)
						// This vote belongs to the new round, so ignoring it would fail the submit-first control.
						other.SubmittedAt = stepClock.Add(11 * time.Minute)
					}
					setReplayRejoinClock(r, other.SubmittedAt)
					facts := []intake.PullRequestReview{other, dismissalOf(other)}
					for i, event := range order {
						mustTake(t, labels[event], r.apply(labels[event], facts[event]))
						if i == 0 && event == 0 {
							assertReplayOwnDecision(t, r, "approved/4@head-c", "another-maintainer")
						}
					}
					assertReplayOwnDecision(t, r, "approved/3@head-c", "maintainer")
					if !after {
						startReplayHeldRejoin(t, r)
					}
					finishReplayHeldRejoin(t, r, true)
				})
			})
		}
	})

	t.Run("R14", func(t *testing.T) {
		for _, tc := range []struct {
			name, state, head, author, want, wantAuthor string
			before                                      bool
		}{
			{"early-same-head", "approved", "head-c", "maintainer", "approved/5@head-c", "maintainer", true},
			{"late-same-head", "approved", "head-c", "maintainer", "approved/5@head-c", "maintainer", false},
			{"late-request", "changes_requested", "head-c", "maintainer", "none", "", false},
			{"late-other-head", "approved", "left-head", "maintainer", "none", "", false},
			{"late-other-author", "approved", "head-c", "another-maintainer", "approved/3@head-c", "maintainer", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, linked := replayRejoinWithLinkedPull(t)
				prepareReplayHeldApproval(t, r)
				newer := r.review(5, tc.head, tc.state, "Review 5.")
				newer.HeadSHA, newer.Author = "head-c", tc.author
				if tc.before {
					setReplayRejoinClock(r, newer.SubmittedAt)
					mustTake(t, "submit 5 before rejoin", r.apply("submit-5", newer))
					assertReplayLinkedDecision(t, r, linked, "approved/5@head-c")
					setReplayRejoinClock(r, stepClock.Add(10*time.Minute))
					rejoinReviewerAfterInputPasses(t, r)
				} else {
					startReplayHeldRejoin(t, r)
					mustTake(t, "submit 5 after rejoin", r.apply("submit-5", newer))
				}
				assertReplayOwnDecision(t, r, tc.want, tc.wantAuthor)
				assertReplayLinkedDecision(t, r, linked, "none")
			})
		}
	})

	t.Run("R15", func(t *testing.T) {
		for _, tc := range []struct {
			name, state string
			id          int64
		}{
			{"ended-round-approval", "approved", 5},
			{"ended-round-request", "changes_requested", 5},
			{"current-round-approval", "approved", 11},
		} {
			t.Run(tc.name, func(t *testing.T) {
				labels := []string{fmt.Sprintf("submit-%d", tc.id), fmt.Sprintf("dismiss-%d", tc.id)}
				replayOrders(t, labels, func(t *testing.T, order []int) {
					r := rejoinedAtItsReviewer(t, "head-c", "head-c")
					prepareReplayHeldApproval(t, r)
					startReplayHeldRejoin(t, r)
					setReplayRejoinClock(r, stepClock.Add(12*time.Minute))
					newer := r.review(tc.id, "head-c", tc.state, "A newer review.")
					facts := []intake.PullRequestReview{newer, dismissalOf(newer)}
					for _, event := range order {
						mustTake(t, labels[event], r.apply(labels[event], facts[event]))
					}
					assertReplayOwnDecision(t, r, "none", "")
					finishReplayHeldRejoin(t, r, false)
				})
			})
		}
	})

	t.Run("R16", func(t *testing.T) {
		labels := []string{"submit-5", "dismiss-3"}
		replayOrders(t, labels, func(t *testing.T, order []int) {
			r, linked := replayRejoinWithLinkedPull(t)
			held := prepareReplayHeldApproval(t, r)
			startReplayHeldRejoin(t, r)
			newer := r.review(5, "head-c", "approved", "Still fine.")
			facts := []intake.PullRequestReview{newer, dismissalOf(held)}
			for _, event := range order {
				mustTake(t, labels[event], r.apply(labels[event], facts[event]))
			}
			assertReplayOwnDecision(t, r, "approved/5@head-c", "maintainer")
			assertReplayLinkedDecision(t, r, linked, "none")
			// Retry the same delivery, then deliver the same dismissal under another key.
			if got := r.apply("dismiss-3", facts[1]); !got.Duplicate {
				t.Errorf("same dismissal delivery was not deduplicated: %+v", got)
			}
			mustTake(t, "redeliver dismissal of 3", r.apply("dismiss-3-replayed", facts[1]))
			assertReplayOwnDecision(t, r, "approved/5@head-c", "maintainer")
			assertReplayLinkedDecision(t, r, linked, "none")
		})
	})

	t.Run("R19", replayOldReviewState)
	t.Run("R20", replayNewerApprovalDuringAttestation)
	t.Run("R21", replayVerifyingReleaseCountsStoredReview)
}

func assertReplayOwnDecision(t *testing.T, r rejoinedReviewer, want, author string) {
	t.Helper()
	d := reviewerRowOf(t, r.f.pool, r.f.issue.Key, "c").Decision
	if got := decisionWords(d); got != want {
		t.Errorf("own pull request's reviewer decision = %s, want %s", got, want)
	} else if author != "" && d.Author != author {
		t.Errorf("own pull request's reviewer decision author = %q, want %q", d.Author, author)
	}
}

func assertReplayLinkedDecision(t *testing.T, r rejoinedReviewer, linked record.PullRequest, want string) {
	t.Helper()
	if got := decisionWords(storedPullRequest(t, r.f.pool, linked.Repo, linked.Number).ReviewDecision); got != want {
		t.Errorf("linked pull request #%d decision = %s, want %s", linked.Number, got, want)
	}
}

func setReplayRejoinClock(r rejoinedReviewer, now time.Time) {
	r.f.engine.cfg.Clock = func() time.Time { return now }
}

func prepareReplayHeldApproval(t *testing.T, r rejoinedReviewer) intake.PullRequestReview {
	t.Helper()
	setReplayRejoinClock(r, stepClock.Add(2*time.Minute))
	mustTake(t, "request 2 returns A", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
	f := r.f
	if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("after request 2 A is %s and C waits %q; want A implementing and C waiting for attestation", tasks["a"].State, tasks["c"].StepWait)
	}
	held := r.review(3, "head-c", "approved", "Fixed now.")
	setReplayRejoinClock(r, held.SubmittedAt)
	mustTake(t, "hold approval 3", r.apply("review-3", held))
	assertReplayOwnDecision(t, r, "approved/3@head-c", "maintainer")
	return held
}

func startReplayHeldRejoin(t *testing.T, r rejoinedReviewer) {
	t.Helper()
	setReplayRejoinClock(r, stepClock.Add(10*time.Minute))
	rejoinReviewerAfterInputPasses(t, r)
	assertReplayOwnDecision(t, r, "approved/3@head-c", "maintainer")
}

// The report is the gate that would use a surviving approval. R12 exercises the positive control.
func finishReplayHeldRejoin(t *testing.T, r rejoinedReviewer, pass bool) {
	t.Helper()
	f, key := r.f, r.f.issue.Key
	setReplayRejoinClock(r, stepClock.Add(13*time.Minute))
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitNone)
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
	done.HandoffRecord = "c-review-new-join"
	mustTake(t, "report on the new join", r.apply("c-review-new-join", done))
	tasks := tasksOf(t, f.pool, f.engine, key)
	c := tasks["c"]
	if pass {
		if c.State != record.TaskPassed || c.PassedHead != "head-c" {
			t.Errorf("C after its report = %s at %q, want passed at head-c on approval 3", c.State, c.PassedHead)
		}
	} else if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.PassedHead != "" || tasks["z"].State != record.TaskWaiting {
		t.Errorf("C after its report = %s at %+v, wait %q, passed head %q, Z = %s; want C still reviewing and Z waiting", c.State, c.Place, c.StepWait, c.PassedHead, tasks["z"].State)
	}
}

// Use the same return-inputs setup as rejoinedAtItsReviewer, but make C the task that merges.
// This puts the same-head draft in C's round, so the absence of a late copy is observable.
func replayRejoinWithLinkedPull(t *testing.T) (rejoinedReviewer, record.PullRequest) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	key := f.issue.Key
	r := rejoinedReviewer{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
	mustTake(t, "request 1 returns A", r.apply("review-1", r.review(1, "head-c", "changes_requested", "A fails.")))
	if tasks := tasksOf(t, f.pool, f.engine, key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("after request 1 A is %s and C waits %q; want A implementing and C waiting for attestation", tasks["a"].State, tasks["c"].StepWait)
	}
	report := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
	report.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
	mustTake(t, "C reports", r.apply("c-review", report))
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	pullA := f.pulls["a"]
	mustTake(t, "A's push of head-c", r.apply("a-push", intake.PullRequestSynchronized{
		Repo: pullA.Repo, Number: pullA.Number, Branch: pullA.Branch, Before: pullA.HeadSHA, HeadSHA: "head-c"}))
	done := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	done.Commit, done.HandoffRecord = "head-c", "a-again"
	mustTake(t, "A passes again", r.apply("a-again", done))
	r.before = tasksOf(t, f.pool, f.engine, key)["c"]
	if r.before.StepWait != record.StepWaitNone || r.before.Counts.Pass != 1 {
		t.Fatalf("C waits %q at pass %d after A passes, want a direct rejoin", r.before.StepWait, r.before.Counts.Pass)
	}
	linked := seedDismissalLink(t, f.pool, f.issue.Repo)
	linked.HeadSHA = "head-c"
	seedPR(t, f.pool, linked)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().SetPullRequestDraft(t.Context(), tx, linked.Repo, linked.Number, true, stepClock, stepClock)
		return err
	})
	return r, linked
}

func replayOldReviewState(t *testing.T) {
	for _, release := range []string{"dismiss-exact-request", "start-next-round"} {
		t.Run(release, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := waitEngine()
			clock := stepClock
			engine.cfg.Clock = func() time.Time { return clock }
			root := stepRoot(t, pool, phase.Reviewing)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)})
			seedTaskPRs(t, pool, root.Key, "c")
			k := agentClaim(t, root.Key, "k")
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2})
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 2}, k,
				record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: c. Phase: reviewing. Pull request: #44."}, clock, true)
			seedClaimSession(t, pool, k, "ses-reviewer")
			linked := seedReviewerVoteLink(t, pool, root.Repo, true, clock.Add(-time.Hour))
			// Write the old daemon's on-disk state, not the current store's review model. The
			// displayed request has no author, and dismissal 200 has no author or timestamp.
			seedRecord(t, pool, func(tx pgx.Tx) error {
				tag, err := tx.Exec(t.Context(), `update pull_requests
					set review_decision = jsonb_build_object('state', 'changes_requested', 'head', $3::text, 'reviewId', 100, 'person', true),
					    dismissed_review_ids = array[200]::bigint[]
					where lower(repo) = lower($1) and number = $2`, linked.Repo, linked.Number, linked.HeadSHA)
				if err == nil && tag.RowsAffected() != 1 {
					return fmt.Errorf("seed legacy review on pull request #%d: updated %d rows", linked.Number, tag.RowsAffected())
				}
				return err
			})
			assertLinked := func(want string) {
				t.Helper()
				d := storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision
				if got := decisionWords(d); got != want {
					t.Errorf("old linked pull request's decision = %s, want %s", got, want)
				} else if d != nil && d.ReviewID == 100 && d.Author != "" {
					t.Errorf("old request acquired author %q without an attributed submission", d.Author)
				}
			}
			apply := applyFactsRaw(t, pool, engine)
			review := func(id int64, state, author string, at time.Time) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: linked.Repo, Number: linked.Number, ID: id, State: state,
					Author: author, AuthorCanWrite: true, HeadSHA: linked.HeadSHA, CommitID: linked.HeadSHA, SubmittedAt: at, Body: "Review."}
			}
			clock = stepClock.Add(time.Minute)
			approval := review(300, "approved", "maintainer", clock)
			mustTake(t, "first review after upgrade", apply("approve-300", approval))
			assertLinked("changes_requested/100@" + linked.HeadSHA)
			if release == "dismiss-exact-request" {
				// Remove the competing approval so it cannot mask a resurrected request 200.
				mustTake(t, "dismiss approval 300", apply("dismiss-300", dismissalOf(approval)))
				assertLinked("changes_requested/100@" + linked.HeadSHA)
				req := review(100, "changes_requested", "original-maintainer", stepClock)
				mustTake(t, "dismiss the unattributed request by ID", apply("dismiss-100", dismissalOf(req)))
			} else {
				clock = stepClock.Add(10 * time.Minute)
				taskMoves(t, pool, engine, root.Key, "c", TriggerReviewRejected, "A new round is needed.")
				assertTask(t, tasksOf(t, pool, engine, root.Key), "c", record.TaskRunning, stepPlace(1))
				clock = stepClock.Add(11 * time.Minute)
				taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
				assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitNone)
			}
			assertLinked("none")
			if release == "dismiss-exact-request" {
				clock = stepClock.Add(2 * time.Minute)
				oldRequest := review(200, "changes_requested", "other-maintainer", clock)
				mustTake(t, "deliver submission of dismissed review 200", apply("submit-200", oldRequest))
				assertLinked("none")
			}
			clock = clock.Add(time.Minute)
			mustTake(t, "an unrelated review still counts", apply("approve-201", review(201, "approved", "other-maintainer", clock)))
			assertLinked("approved/201@" + linked.HeadSHA)
		})
	}
}

func TestRT6RetainedDismissedRequestHidesTheSameAuthorsNewerApproval(t *testing.T) {
	t.Parallel()
	replayNewerApprovalDuringAttestation(t)
}

func replayNewerApprovalDuringAttestation(t *testing.T) {
	labels := []string{"approve-3", "dismiss-2"}
	replayOrders(t, labels, func(t *testing.T, order []int) {
		r := rejoinedAtItsReviewer(t, "head-c", "head-c")
		request := r.review(2, "head-c", "changes_requested", "Again.")
		mustTake(t, "request 2 returns A", r.apply("review-2", request))
		f := r.f
		assertWaits(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "c", stepPlace(1), record.StepWaitAttestation)
		events := []intake.PullRequestReview{r.review(3, "head-c", "approved", "Looks good."), dismissalOf(request)}
		for _, i := range order {
			mustTake(t, labels[i], r.apply(labels[i], events[i]))
		}
		assertReplayOwnDecision(t, r, "approved/3@head-c", "maintainer")
		startReplayHeldRejoin(t, r)
		finishReplayHeldRejoin(t, r, true)
	})
}

func TestRT6VerifyingReleaseCountsStoredReview(t *testing.T) {
	t.Parallel()
	replayVerifyingReleaseCountsStoredReview(t)
}

func replayVerifyingReleaseCountsStoredReview(t *testing.T) {
	r := rejoinedAtItsReviewer(t, "head-c", "head-c")
	f, key := r.f, r.f.issue.Key
	mustTake(t, "request 2 returns A", r.apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitAttestation)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		stored, err := f.engine.store.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		z, _ := stored.TaskOf("z")
		if err := f.engine.store.MoveTask(ctx, tx, z.ID, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update issues set issue_state = 'verifying' where key = $1`, key)
		return err
	})
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	report := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	report.Commit, report.HandoffRecord = "head-c", "a-third"
	report.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's repair passes", r.apply("a-third", report))
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitVerifying)
	mustTake(t, "approval 3 arrives while verifying", r.apply("review-3", r.review(3, "head-c", "approved", "Looks good.")))
	assertReplayOwnDecision(t, r, "changes_requested/2@head-c", "maintainer")
	setReplayRejoinClock(r, stepClock.Add(10*time.Minute))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set issue_state = '' where key = $1`, key); err != nil {
			return err
		}
		return f.engine.coreEvents.Settle(ctx, tx, key, "verification-completed")
	})
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitNone)
	assertReplayOwnDecision(t, r, "approved/3@head-c", "maintainer")
	finishReplayHeldRejoin(t, r, true)
}

func TestRT6RoundStartExcludesClosedLinks(t *testing.T) {
	t.Parallel()
	for _, state := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestClosed, record.PullRequestMerged} {
		t.Run(string(state), func(t *testing.T) {
			_, _, base, pool := dismissalFixture(t, false, false)
			engine := testEngine(config.DesignGateRootIssues, nil)
			own := storedPullRequest(t, pool, base.Repo, base.Number)
			linked := seedDismissalLink(t, pool, base.Repo)
			linked.State = state
			seedPR(t, pool, linked)
			issue := issueOf(t, pool, engine, own.Issue)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := engine.store.UpsertReviewFact(ctx, tx, record.ReviewFact{
					Repo: linked.Repo, Number: linked.Number, ReviewID: 7, Author: "maintainer", State: "approved",
					Head: headOne, CanWrite: true, SubmittedAt: engine.now(), RecordedAt: engine.now(),
				}); err != nil {
					return err
				}
				return engine.startReviewRound(ctx, tx, issue, "default", readPull(own), false)
			})
			want := "none"
			if state == record.PullRequestOpen {
				want = "approved/7@" + headOne
			}
			replayAuthorityDecision(t, "the new round's own decision", reviewerDecision(t, pool), want)
		})
	}
}

func TestRT6LegacyReviewProvenance(t *testing.T) {
	t.Parallel()
	t.Run("app", func(t *testing.T) {
		_, _, base, pool := dismissalFixture(t, false, false)
		own := storedPullRequest(t, pool, base.Repo, base.Number)
		seedPhase(t, pool, record.PhaseRow{Issue: own.Issue, Role: claim.RoleReviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: headOne, ReviewID: 10, ToldStuckHead: headOne}})
		engine := testEngine(config.DesignGateRootIssues, nil)
		recountLegacyFixture(t, pool, engine, *own)
		got := reviewerDecision(t, pool)
		if got == nil || got.Person || got.ToldStuckHead != headOne || got.ReviewID != 10 {
			t.Errorf("adopted App decision = %+v, want the same App approval and notice mark", got)
		}
	})
	t.Run("unattributed", func(t *testing.T) {
		_, _, base, pool := dismissalFixture(t, false, false)
		own := storedPullRequest(t, pool, base.Repo, base.Number)
		linked := seedDismissalLink(t, pool, base.Repo)
		linked.ReviewDecision = &record.ReviewDecision{State: "approved", Head: headOne, ReviewID: 20, Person: true}
		seedPR(t, pool, linked)
		seedPhase(t, pool, record.PhaseRow{Issue: own.Issue, Role: claim.RoleReviewer,
			Decision: &record.ReviewDecision{State: "changes_requested", Head: headOne, ReviewID: 10, Person: true}})
		engine := testEngine(config.DesignGateRootIssues, nil)
		recountLegacyFixture(t, pool, engine, *own)
		replayAuthorityDecision(t, "the own request", reviewerDecision(t, pool), "changes_requested/10@"+headOne)
	})
}

func recountLegacyFixture(t *testing.T, pool *pgxpool.Pool, engine *Engine, own record.PullRequest) {
	t.Helper()
	issue := issueOf(t, pool, engine, own.Issue)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.scopeOf(ctx, tx, issue, "default")
		if err != nil {
			return err
		}
		return engine.recountScopedReviews(ctx, tx, s, false)
	})
}
