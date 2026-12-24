package workflow

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func replayVotesAuthority(t *testing.T) {
	t.Run("R11", replayAuthorityAppAdmission)
	t.Run("R11b", replayAuthorityAppRequestAcrossPush)
	t.Run("R17", replayAuthorityHeldApprovalIsOwnOnly)
	t.Run("R18", replayAuthorityCopyFences)
	t.Run("R18b", replayAuthorityCopiedRequestAcrossPush)
}

func replayAuthorityAppAdmission(t *testing.T) {
	t.Run("join-wait", func(t *testing.T) {
		replayOrders(t, []string{"App-7", "person-8"}, func(t *testing.T, order []int) {
			r := rejoinedAtItsReviewer(t, "head-a", headOne)
			f, key := r.f, r.f.issue.Key
			run := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer)
			app := r.review(7, headOne, "changes_requested", "The earlier reviewer asks for changes.")
			replayAuthorityPostApp(t, f.pool, key, &app, run.Claim, run.Entry.Entry, headOne)
			person := r.review(8, headOne, "approved", "The maintainer approves this head.")
			publish := streamPublisherWith(t, f.pool, f.engine, nil, intake.ConsumerSpec{
				Project: f.issue.Project, Repositories: []ghrepo.Repository{ghrepo.MustParse(person.Repo)},
				ReviewPermission: func(_ context.Context, f intake.PullRequestReview) (bool, error) {
					return f.Author == "maintainer", nil
				},
			})
			facts := []intake.PullRequestReview{app, person}
			want := "none"
			for _, i := range order {
				fact := facts[i]
				publish(fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d.review", fact.Number), "github", map[string]any{
					"kind": "review", "action": "submitted", "repo": fact.Repo, "number": strconv.Itoa(fact.Number),
					"parent_kind": "pr", "state": fact.State, "commit_id": fact.CommitID, "head_sha": fact.HeadSHA,
					"author": fact.Author, "body": fact.Body, "review_id": strconv.FormatInt(fact.ID, 10),
					"submitted_at": fact.SubmittedAt.Format(time.RFC3339),
				})
				if i == 1 {
					want = "approved/8@" + headOne
				}
				replayAuthorityDecision(t, "reviewer's row during the join", reviewerRowOf(t, f.pool, key, "c").Decision, want)
				assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitJoin)
			}
		})
	})

	t.Run("agent-wait", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "c")
		k := agentClaim(t, root.Key, "k")
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2})
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 2}, k,
			record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: c. Phase: reviewing. Pull request: #44."}, stepClock.Add(-time.Hour), false)
		seedClaimSession(t, pool, k, "ses-reviewer")
		own := replayAuthorityPull(t, pool, root.Repo, 44)
		own.HeadSHA = headOne
		seedPR(t, pool, own)
		app := intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: 9, State: "changes_requested",
			CommitID: headOne, HeadSHA: headOne, SubmittedAt: stepClock.Add(-time.Minute), Body: "Changes from the earlier entry."}
		replayAuthorityPostApp(t, pool, root.Key, &app, k, 1, headOne)
		taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
		apply := applyFactsRaw(t, pool, engine)
		mustTake(t, "App request while the reviewer waits for its agent", apply("waiting-app", app))
		replayAuthorityDecision(t, "reviewer's row during the agent wait", reviewerRowOf(t, pool, root.Key, "c").Decision, "none")
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitNone)
		replayAuthorityDecision(t, "reviewer's row after its agent starts", reviewerRowOf(t, pool, root.Key, "c").Decision, "none")
	})

	for _, tc := range []struct {
		name, postedHead string
		claim            claim.Token
		recorded         bool
		want             string
	}{
		{name: "wrong claim", postedHead: headOne, claim: "other-claim", recorded: true, want: "none"},
		{name: "wrong posted head", postedHead: headTwo, claim: reviewClaim, recorded: true, want: "none"},
		{name: "no submission record", want: "none"},
		{name: "matching claim, entry, and posted head", postedHead: headOne, claim: reviewClaim, recorded: true, want: "approved/10@" + headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			key := reviewRoot().Key
			run := entryOf(t, pool, key, claim.RoleReviewer)
			app := intake.PullRequestReview{Repo: reviewRoot().Repo, Number: 42, ID: 10, State: "approved",
				Author: testReviewApp, CommitID: headOne, HeadSHA: headOne, SubmittedAt: engine.now().Add(time.Minute)}
			if tc.recorded {
				replayAuthorityPostApp(t, pool, key, &app, tc.claim, run.Entry.Entry, tc.postedHead)
			}
			apply := applyFactsRaw(t, pool, engine)
			mustTake(t, tc.name, apply("app-approval", app))
			replayAuthorityDecision(t, "reviewer's row after App approval", reviewerDecision(t, pool), tc.want)
			if tc.want == "none" {
				if got := issuePhase(t, pool); got != phase.Reviewing {
					t.Errorf("App approval moved issue to %s; want reviewing", got)
				}
				if got := reviewerRow(t, pool).ReviewedHead; got != "" {
					t.Errorf("unauthorized approval moved reviewed head to %q; want no reviewed head", got)
				}
			}
		})
	}

	t.Run("comment mode ignores App dismissal", func(t *testing.T) {
		replayOrders(t, []string{"App-dismissal", "App-approval", "person-approval"}, func(t *testing.T, order []int) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.CommentReviews = true
			key := reviewRoot().Key
			app := intake.PullRequestReview{Repo: reviewRoot().Repo, Number: 42, ID: 11, State: "approved",
				CommitID: headOne, HeadSHA: headOne, SubmittedAt: engine.now().Add(2 * time.Minute)}
			replayAuthorityPostApp(t, pool, key, &app, reviewClaim, entryOf(t, pool, key, claim.RoleReviewer).Entry.Entry, headOne)
			person := writerReview(app, 42, 12, headOne, -time.Minute)
			person.Author = "maintainer"
			facts := []intake.PullRequestReview{dismissalOf(app), app, person}
			keys := []string{"App-dismissal", "App-approval", "person-approval"}
			apply := applyFactsRaw(t, pool, engine)
			want := "none"
			for _, i := range order {
				mustTake(t, keys[i], apply(keys[i], facts[i]))
				if i == 2 {
					want = "approved/12@" + headOne
				}
				replayAuthorityDecision(t, "comment-mode reviewer's row", reviewerDecision(t, pool), want)
			}
		})
	})
}

func replayAuthorityAppRequestAcrossPush(t *testing.T) {
	replayOrders(t, []string{"App-request", "synchronize"}, func(t *testing.T, order []int) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		key := reviewRoot().Key
		own := replayAuthorityPull(t, pool, reviewRoot().Repo, 42)
		run := entryOf(t, pool, key, claim.RoleReviewer)
		// The reviewer already read H1. A request at that head cannot claim to have read H2.
		row := reviewerRow(t, pool)
		row.ReviewedHead = headOne
		seedPhase(t, pool, row)
		app := intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: 21, State: "changes_requested",
			CommitID: headTwo, HeadSHA: headTwo, SubmittedAt: engine.now().Add(time.Minute), Body: "Fix the original change."}
		replayAuthorityPostApp(t, pool, key, &app, reviewClaim, run.Entry.Entry, headOne)
		// Retain the same reviewing entry until both notifications have been applied.
		apply := applyFactsRaw(t, pool, engine)
		mustTake(t, "the owner's stop", apply("stop",
			ownersStop(t, issueOf(t, pool, engine, key), defaultTask)))
		for _, i := range order {
			if i == 0 {
				mustTake(t, "App request", apply("App-request", app))
			} else {
				synchronizeTo(t, apply, own, "synchronize", headOne, headTwo, app.SubmittedAt.Add(time.Minute))
			}
		}
		if pr := replayAuthorityPull(t, pool, own.Repo, own.Number); pr.HeadSHA != headTwo {
			t.Fatalf("synchronize left head %q; want %q", pr.HeadSHA, headTwo)
		}
		if got := entryOf(t, pool, key, claim.RoleReviewer).Entry.Entry; got != run.Entry.Entry {
			t.Fatalf("deliveries raised reviewer entry to %d; want original entry %d", got, run.Entry.Entry)
		}
		row = reviewerRow(t, pool)
		// The pre-fix push-first order reaches this assertion with no deciding request.
		replayAuthorityDecision(t, "same-entry App request across synchronize", row.Decision, "changes_requested/21@"+headOne)
		if row.ReviewedHead != headOne {
			t.Errorf("App request moved reviewed head to %q; want it unchanged at %q", row.ReviewedHead, headOne)
		}
	})
}

func replayAuthorityHeldApprovalIsOwnOnly(t *testing.T) {
	r, linked := replayRejoinWithLinkedPull(t)
	f, key := r.f, r.f.issue.Key
	prepareReplayHeldApproval(t, r)
	replayAuthorityDecision(t, "same-head copy before rejoin", replayAuthorityPull(t, f.pool, linked.Repo, linked.Number).ReviewDecision, "approved/3@head-c")
	startReplayHeldRejoin(t, r)
	replayAuthorityDecision(t, "linked decision after rejoin", replayAuthorityPull(t, f.pool, linked.Repo, linked.Number).ReviewDecision, "none")
	mustTake(t, "linked pull request is ready", r.apply("linked-ready", intake.PullRequestDraft{Repo: linked.Repo, Number: linked.Number,
		Draft: false, UpdatedAt: stepClock.Add(11 * time.Minute)}))
	joinEnds(t, f.pool, f.engine, key, "c")
	assertWaits(t, tasksOf(t, f.pool, f.engine, key), "c", stepPlace(1), record.StepWaitNone)
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	mustTake(t, "report on the new join", f.complete("c", claim.RoleReviewer, "rev-c", "", "new-join-report"))
	if got := issueAt(t, f.pool, key); got != phase.Reviewing {
		t.Errorf("the new report plus the held own approval moved the issue to %s; want reviewing until the linked pull request is approved", got)
	}
	approval := r.review(11, "head-c", "approved", "I approve the linked pull request.")
	approval.Number, approval.Author = linked.Number, "another-maintainer"
	mustTake(t, "new linked approval", r.apply("linked-approve-11", approval))
	replayAuthorityDecision(t, "new linked decision", replayAuthorityPull(t, f.pool, linked.Repo, linked.Number).ReviewDecision, "approved/11@head-c")
	// The merge gate may still wait for a head read. The review must already
	// have passed and recorded its attestation of the repaired input.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		evidence, err := record.NewStore().Attestations(t.Context(), tx, key, f.issue.Generation)
		if err != nil {
			return err
		}
		pass, ok := evidenceOf(evidence, "a", "c", 1)
		if !ok || pass.Verdict != "pass" || pass.SourceHead != "head-a" || pass.ReadHead != "head-c" {
			t.Errorf("after the linked approval, input attestation = %+v (found %t); want C's pass of head-a read at head-c", pass, ok)
		}
		return nil
	})
}

func replayAuthorityCopyFences(t *testing.T) {
	t.Run("same head", func(t *testing.T) {
		for _, pulls := range []struct{ source, target int }{{42, 43}, {43, 42}} {
			t.Run(fmt.Sprintf("source-%d", pulls.source), func(t *testing.T) {
				for _, dismissInWindow := range []bool{false, true} {
					name := "dismiss after all submissions"
					keys := []string{"A-direct-50", "A-source-100", "B-direct-75"}
					if dismissInWindow {
						name = "permute dismissal with submissions"
						keys = append(keys, "dismiss-100")
					}
					t.Run(name, func(t *testing.T) {
						replayOrders(t, keys, func(t *testing.T, order []int) {
							_, _, base, pool := dismissalFixture(t, false, false)
							seedDismissalLink(t, pool, base.Repo)
							a := writerReview(base, pulls.source, 100, headOne, 2*time.Minute)
							older := writerReview(base, pulls.target, 50, headOne, 0)
							b := writerReview(base, pulls.target, 75, headOne, time.Minute)
							b.Author = "another-maintainer"
							apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
							facts := []intake.PullRequestReview{older, a, b, dismissalOf(a)}
							checkBoth := func(when, want string) {
								t.Helper()
								replayAuthorityDecision(t, when+": own", reviewerDecision(t, pool), want)
								replayAuthorityDecision(t, when+": linked", replayAuthorityPull(t, pool, base.Repo, 43).ReviewDecision, want)
							}
							for _, i := range order {
								mustTake(t, keys[i], apply(keys[i], facts[i]))
							}
							if !dismissInWindow {
								checkBoth("newer same-head approval selected", "approved/100@"+headOne)
								mustTake(t, "dismiss A's source", apply("dismiss-100", dismissalOf(a)))
							}
							checkBoth("A's copies are gone; B still counts", "approved/75@"+headOne)
							mustTake(t, "dismiss B's direct approval", apply("dismiss-75", dismissalOf(b)))
							checkBoth("A's older direct approval does not return", "none")
						})
					})
				}
			})
		}
	})

	t.Run("moved head", func(t *testing.T) {
		for _, tc := range []struct {
			name, wantSource string
			dismiss          bool
		}{
			{name: "source still approved", wantSource: "approved/100@" + headOne},
			{name: "source dismissed", wantSource: "none", dismiss: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				keys := []string{"A-source-100", "synchronize", "A-direct-50-on-new-head"}
				if tc.dismiss {
					keys = append(keys, "dismiss-100")
				}
				replayOrders(t, keys, func(t *testing.T, order []int) {
					_, _, base, pool := dismissalFixture(t, false, false)
					linked := seedDismissalLink(t, pool, base.Repo)
					a := writerReview(base, base.Number, 100, headOne, 2*time.Minute)
					direct := writerReview(base, linked.Number, 50, headTwo, time.Minute)
					facts := []intake.PullRequestReview{a, {}, direct, dismissalOf(a)}
					apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
					for _, i := range order {
						if i == 1 {
							synchronizeTo(t, apply, linked, keys[i], headOne, headTwo, base.SubmittedAt.Add(30*time.Second))
							continue
						}
						mustTake(t, keys[i], apply(keys[i], facts[i]))
					}
					pr := replayAuthorityPull(t, pool, linked.Repo, linked.Number)
					if pr.HeadSHA != headTwo {
						t.Fatalf("linked head = %q; want %q", pr.HeadSHA, headTwo)
					}
					replayAuthorityDecision(t, "source's original-head decision", reviewerDecision(t, pool), tc.wantSource)
					replayAuthorityDecision(t, "same author's direct approval of the new head", pr.ReviewDecision, "approved/50@"+headTwo)
					// A later delivery can show a changed pull request head, but
					// the original review's commit and ID still describe H1.
					a.HeadSHA = headTwo
					mustTake(t, "redeliver the old review with a new head_sha", apply("redeliver-100", a))
					replayAuthorityDecision(t, "source after redelivery", reviewerDecision(t, pool), tc.wantSource)
					replayAuthorityDecision(t, "linked after redelivery", replayAuthorityPull(t, pool, linked.Repo, linked.Number).ReviewDecision, "approved/50@"+headTwo)
				})
			})
		}
	})
}

func replayAuthorityCopiedRequestAcrossPush(t *testing.T) {
	replayOrders(t, []string{"source-request", "synchronize-target"}, func(t *testing.T, order []int) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		engine := testEngine(config.DesignGateRootIssues, nil)
		key := reviewRoot().Key
		own := replayAuthorityPull(t, pool, reviewRoot().Repo, 42)
		linked := seedDismissalLink(t, pool, own.Repo)
		mustTake(t, "reviewer's report", complete(t, pool, engine, "review-report", intake.HandoffComplete{
			Generation: 1, Issue: key, Role: claim.RoleReviewer, Claim: reviewClaim,
			Commit: headOne, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1,
		}))
		apply := applyFactsRaw(t, pool, engine)
		mustTake(t, "the owner's stop", apply("stop",
			ownersStop(t, issueOf(t, pool, engine, key), defaultTask)))
		request := intake.PullRequestReview{Repo: own.Repo, Number: own.Number, ID: 31, State: "changes_requested",
			CommitID: headOne, HeadSHA: headOne, Author: "maintainer", AuthorCanWrite: true,
			SubmittedAt: engine.now().Add(time.Minute), Body: "Changes still required on the source."}
		for step, i := range order {
			if i == 0 {
				mustTake(t, "source request", apply("source-request", request))
				if step == 0 {
					replayAuthorityDecision(t, "copy while both heads are H1", replayAuthorityPull(t, pool, linked.Repo, linked.Number).ReviewDecision, "changes_requested/31@"+headOne)
				}
			} else {
				synchronizeTo(t, apply, linked, "synchronize-target", headOne, headTwo, request.SubmittedAt.Add(time.Minute))
			}
		}
		pr := replayAuthorityPull(t, pool, linked.Repo, linked.Number)
		if pr.HeadSHA != headTwo || issuePhase(t, pool) != phase.Held {
			t.Fatalf("replay left linked head %q and issue %s; want %q and held before release", pr.HeadSHA, issuePhase(t, pool), headTwo)
		}
		// The pre-fix request-first order reaches this assertion with request 31 still copied.
		replayAuthorityDecision(t, "copy on the moved target", pr.ReviewDecision, "none")
		replayAuthorityDecision(t, "source's own request", reviewerDecision(t, pool), "changes_requested/31@"+headOne)
		stopped := issueOf(t, pool, engine, key)
		mustTake(t, "a person's todo ends the stop", apply("todo", intake.DispatchIssue{
			Key: key, ResolvedRepo: stopped.Repo, Seq: stopped.LastDispatchSeq + 1, Type: "issue.updated",
			Status: "todo", Title: stopped.Title, Rank: stopped.Rank}))
		// Main's 71281fa0950 removed retry-from-hold; todo restarts the task at its first step.
		if got := issuePhase(t, pool); got != phase.Planning {
			t.Errorf("the owner's stop left the issue in %s after todo; want planning", got)
		}
	})
}

// Post the App's recorded submission separately; the review fact must look it up by review ID.
func replayAuthorityPostApp(t *testing.T, pool *pgxpool.Pool, key string, fact *intake.PullRequestReview, owner claim.Token, entry int64, head string) {
	t.Helper()
	fact.Author, fact.AuthorCanWrite = testReviewApp, false
	event := record.ReviewApprove
	if fact.State == "changes_requested" {
		event = record.ReviewRequestChanges
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutSubmittedReview(t.Context(), tx, record.SubmittedReview{
			Request: fmt.Sprintf("%064x", fact.ID), Issue: key, Repo: fact.Repo, Number: fact.Number,
			Head: head, Event: event, Claim: owner, Entry: entry, ReviewID: fact.ID,
			SubmittedAt: fact.SubmittedAt, RecordedAt: fact.SubmittedAt.Add(-time.Second),
		})
	})
}

func replayAuthorityPull(t *testing.T, pool *pgxpool.Pool, repo string, number int) record.PullRequest {
	t.Helper()
	pr := storedPullRequest(t, pool, repo, number)
	if pr == nil {
		t.Fatalf("no recorded pull request %s#%d", repo, number)
	}
	return *pr
}

func replayAuthorityDecision(t *testing.T, where string, d *record.ReviewDecision, want string) {
	t.Helper()
	if got := decisionWords(d); got != want {
		t.Errorf("%s: decision = %s; want %s", where, got, want)
	}
}
