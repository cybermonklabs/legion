package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ownPR = "sjawhar/legion#42"

func cleanMergeState(t *testing.T, pool *pgxpool.Pool, repo string, number int) {
	t.Helper()
	if tag, err := pool.Exec(t.Context(), "update pull_requests set merge_state = 'clean' where repo = $1 and number = $2", repo, number); err != nil ||
		tag.RowsAffected() != 1 {
		t.Fatalf("record %s#%d clean: %v (%d rows)", repo, number, err, tag.RowsAffected())
	}
}

func reviewerReview(repo string, number int, head, state string, id int64) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: repo, Number: number, ID: id, State: state, CommitID: head, HeadSHA: head,
		Author: testReviewApp, Body: "review " + state, Submitted: reviewerSubmitted(head),
		SubmittedAt: time.Date(2026, 11, 17, 9, int(id), 0, 0, time.UTC)}
}

func resumeOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) string {
	t.Helper()
	var text string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, err := engine.store.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		s, err := engine.mergingScope(t.Context(), tx, *issue)
		if err != nil {
			return err
		}
		text, err = engine.ResumeTask(t.Context(), tx, s)
		return err
	})
	return text
}

func namesBoth(t *testing.T, who, text string) {
	t.Helper()
	own, linked := strings.Index(text, ownPR), strings.Index(text, linkedPR)
	if own < 0 || linked < 0 || linked < own {
		t.Fatalf("the %s's text = %q, want it to name %s, its own pull request, and after it %s, which the issue links", who, text, ownPR, linkedPR)
	}
}

// Every worker's task names each open pull request of the issue as owner/name#number, its own
// first, and the architect's acceptance notice names each, in that order, with its head after it.
func TestEachRolesTaskNamesEachOpenPullRequest(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, at phase.Phase) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, at)
		seedAt(t, pool, root, at)
		linkDeploy(t, pool, applyFacts(t, pool, engine), root.Key, "", 2, claim.IssueBranch(root.Key))
		return pool, engine, root
	}
	for _, row := range []struct {
		who string
		at  phase.Phase
	}{
		{"planner", phase.Planning},
		{"implementer", phase.Implementing},
		{"tester", phase.Testing},
		{"reviewer", phase.Reviewing},
		{"retro", phase.Retro},
		{"merger", phase.Merging},
	} {
		t.Run("the "+row.who+", resumed", func(t *testing.T) {
			t.Parallel()
			pool, engine, root := seed(t, row.at)
			namesBoth(t, "resumed "+row.who, resumeOf(t, pool, engine, root.Key))
		})
	}

	t.Run("the merger, started at the retro's completion", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t, phase.Retro)
		implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
		mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{
			Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer, Summary: "retro done", Commit: "head"}))
		namesBoth(t, "started merger", lastStart(t, pool, root.Key, claim.RoleMerger))
	})

	const linkedHeadSHA = reviewLinkedHead
	t.Run("the architect's acceptance", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedAt(t, pool, root, phase.Reviewing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
		seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, claim.IssueBranch(root.Key))
		read.HeadSHA = linkedHeadSHA
		mustSpend(t, "the read of "+linkedPR, apply("read", read))
		cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
		recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead))
		mustTake(t, "approve both launch heads", apply("complete-review", reviewCompletion(t, pool, root.Key, headOne, "pass")))
		stillOpen(t, pool, root.Key, phase.Accepting, "the review completion")
		finished := noticesOf(t, pool, root.Key, "phase-finished")
		if len(finished) == 0 {
			t.Fatalf("the move into accepting told the architect nothing, want the phase-finished notice of the reviewer's step")
		}
		reason := finished[len(finished)-1].Reason
		namesBoth(t, "architect's acceptance notice", reason)
		if !namesInOrder(reason, ownPR, headOne, linkedPR, linkedHeadSHA) {
			t.Fatalf("the architect's acceptance notice = %q, want it to name %s at %s, then %s at %s: each open pull request of the issue at its head",
				reason, ownPR, headOne, linkedPR, linkedHeadSHA)
		}
	})

	t.Run("retro after close", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t, phase.Retro)
		var taskText string
		seedRecord(t, pool, func(tx pgx.Tx) error {
			s, err := engine.mergingScope(t.Context(), tx, root)
			if err != nil {
				return err
			}
			at, err := engine.standingPart(t.Context(), tx, s, nil, taskPull{})
			if err != nil {
				return err
			}
			taskText = retroAfterCloseTask(root, at, "notifications.role.legion-legion-legion-208-architect")
			return nil
		})
		namesBoth(t, "retro after close", taskText)
	})
}

const (
	reviewLinkedHead     = "6990699069906990699069906990699069906990"
	reviewLinkedHeadNext = "6991699169916991699169916991699169916991"
)

func reviewLinkRead(head string) record.AttestationPull {
	return record.AttestationPull{Repo: deployLink.Repo, Number: deployLink.Number, Head: head}
}

func recordReviewLaunch(t *testing.T, pool *pgxpool.Pool, key string, linked ...record.AttestationPull) {
	t.Helper()
	pulls, err := json.Marshal(append([]record.AttestationPull{{Repo: "sjawhar/legion", Number: 42, Head: headOne}}, linked...))
	if err != nil {
		t.Fatal(err)
	}
	tag, err := pool.Exec(t.Context(), `update step_starts
		set attestation_pulls = $2, entry = greatest(entry, 1), entry_task = coalesce(nullif(entry_task, ''), 'Review the launch heads.')
		where issue = $1 and role = 'reviewer' and run = 'open' and generation = (select generation from issues where key = $1)`, key, pulls)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the review launch of %s: %d rows, %v", key, tag.RowsAffected(), err)
	}
}

func TestAReviewRunWithoutAttestedInputsKeepsItsLaunchHeads(t *testing.T) {
	t.Parallel()
	for _, delivered := range []bool{true, false} {
		t.Run(fmt.Sprintf("delivered=%t", delivered), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, reviewRoot(), phase.Testing)
			const key = "LEGION-208"
			root := issueRecord(t, pool, key)
			seedPR(t, pool, record.PullRequest{Issue: key, Repo: root.Repo, Number: 42, State: record.PullRequestOpen,
				Branch: claim.IssueBranch(key), Base: root.DefaultBranch, HeadSHA: headOne, Failing: []string{}})
			engine := noCheckEngine()
			apply := applyFacts(t, pool, engine)
			mustSpend(t, "link the other pull request", apply("linked", linkEvent(t, pool, key, "", 2, deployLink)))
			read := linkRead(key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, claim.IssueBranch(key))
			read.HeadSHA = reviewLinkedHead
			mustSpend(t, "read the linked head", apply("read-linked", read))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				stored, err := engine.store.Plan(t.Context(), tx, key, root.Generation)
				if err != nil || stored == nil || stored.TaskAttestations {
					t.Fatalf("launch fixture must have a plan without attested inputs: %v, %v", stored, err)
				}
				return nil
			})
			if delivered {
				_, apply = entersRoundOne(t, pool)
			} else {
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					task := storedTaskID(t, tx, engine.store, key, root.Generation, "default")
					if err := engine.store.MoveTask(ctx, tx, task, stepPlace(4), record.TaskRunning); err != nil {
						return err
					}
					return engine.StartStepRecord(ctx, tx, *root)
				})
			}
			var run record.Run
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var found bool
				var err error
				run, found, err = engine.store.LatestRun(t.Context(), tx, key, placeOf("step", 4))
				if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Starts() == 0 {
					t.Fatalf("start did not open a counted reviewer run: %v, found=%t, mark=%v, %v", run.Ref, found, run.Mark, err)
				}
				return nil
			})
			want := []record.AttestationPull{{Repo: root.Repo, Number: 42, Head: headOne}, reviewLinkRead(reviewLinkedHead)}
			if !slices.Equal(run.AttestationPulls, want) {
				t.Fatalf("the new review run read %+v, want %+v", run.AttestationPulls, want)
			}
			if delivered {
				for _, read := range want {
					if !strings.Contains(run.Entry.Task, fmt.Sprintf("%s#%d at %s", read.Repo, read.Number, read.Head)) {
						t.Fatalf("the reviewer was not given %s#%d at %s: %q", read.Repo, read.Number, read.Head, run.Entry.Task)
					}
				}
				cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
				mustTake(t, "approve the launch heads", apply("review-complete", reviewCompletionOfRun(key, run, headOne, "pass")))
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "the review completion")
				stillOpen(t, pool, key, phase.Accepting, "the newly started review is complete")
			}
		})
	}
}

func reviewingWithLink(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result, record.Issue) {
	t.Helper()
	pool, engine := migratedPool(t), noCheckEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedAt(t, pool, root, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, claim.IssueBranch(root.Key))
	read.HeadSHA = reviewLinkedHead
	mustSpend(t, "the read of "+linkedPR, apply("read", read))
	cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
	return pool, engine, apply, root
}

func decisionOf(t *testing.T, pool *pgxpool.Pool, repo string, number int, state, head, after string) {
	t.Helper()
	pr := storedPullRequest(t, pool, repo, number)
	switch {
	case pr == nil:
		t.Fatalf("after %s the record holds no %s#%d", after, repo, number)
	case state == "" && pr.ReviewDecision != nil && pr.ReviewDecision.State != "":
		t.Fatalf("after %s %s#%d holds the decision %+v, want none", after, repo, number, *pr.ReviewDecision)
	case state != "" && (pr.ReviewDecision == nil || pr.ReviewDecision.State != state || pr.ReviewDecision.Head != head):
		t.Fatalf("after %s %s#%d holds the decision %+v, want %s at %s", after, repo, number, pr.ReviewDecision, state, head)
	}
}

// Each open pull request of a review round is reviewed at its own head, and the merger is asked to
// merge each whose review allows it (dispatch://INFRA-5910 D6, Verification v16 c-roles).
func TestEachOpenPullRequestIsReviewedAndMerged(t *testing.T) {
	t.Parallel()
	approveOwn := reviewerReview("sjawhar/legion", 42, headOne, "approved", 1)
	approveLinked := reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "approved", 2)

	for _, order := range [][]intake.PullRequestReview{{approveOwn, approveLinked}, {approveLinked, approveOwn}} {
		first, second := order[0], order[1]
		t.Run("each head has its own decision, approved first "+prName(first.Repo, first.Number), func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead))
			for _, review := range []intake.PullRequestReview{first, second} {
				mustSpend(t, "the GitHub approval", apply(prName(review.Repo, review.Number), review))
				stillOpen(t, pool, root.Key, phase.Reviewing, "the GitHub approval")
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", "the GitHub approval")
				if d := phaseRowOf(t, pool, claim.RoleReviewer).Decision; d != nil && d.State != "" {
					t.Fatalf("a GitHub approval wrote the own decision: %+v", d)
				}
			}
			mustTake(t, "approve both launch heads", apply("complete-review", reviewCompletion(t, pool, root.Key, headOne, "pass")))
			stillOpen(t, pool, root.Key, phase.Accepting, "the review completion")
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "the review completion")
			if d := reviewerRow(t, pool).Decision; d == nil || d.State != "approved" || d.Head != headOne {
				t.Fatalf("after both approvals the round's decision of %s = %+v, want approved at %s", ownPR, d, headOne)
			}
		})
	}

	t.Run("a completion requesting changes rejects the round and fails each read head", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead))
		mustTake(t, "changes at both launch heads", apply("changes", reviewCompletion(t, pool, root.Key, headOne, "fail")))
		decisionOf(t, pool, deployLink.Repo, deployLink.Number, "changes_requested", reviewLinkedHead, "the review completion")
		stillOpen(t, pool, root.Key, phase.Implementing, "the reviewer requested changes")
	})

	for _, moved := range []struct {
		name string
		fact intake.Fact
	}{
		{"its head's synchronize", intake.PullRequestSynchronized{Repo: deployLink.Repo, Number: deployLink.Number, Branch: claim.IssueBranch("LEGION-208"),
			Before: reviewLinkedHead, HeadSHA: reviewLinkedHeadNext, Sender: "a-writer", UpdatedAt: linkedAt.Add(time.Hour)}},
		{"a push to its branch", intake.Push{Repo: deployLink.Repo, Branch: claim.IssueBranch("LEGION-208"), Before: reviewLinkedHead, After: reviewLinkedHeadNext,
			Pusher: "a-writer", Sender: "a-writer"}},
	} {
		t.Run("a push to the linked head takes back its decision, by "+moved.name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead))
			mustSpend(t, "hold the own merge state", apply("own-behind", intake.PullRequestMergeability{Repo: root.Repo, Number: 42,
				HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind, ReadAt: linkedAt.Add(time.Minute)}))
			mustTake(t, "approve both launch heads", apply("complete-review", reviewCompletion(t, pool, root.Key, headOne, "pass")))
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "the review completion")
			mustSpend(t, moved.name, apply("moved", moved.fact))
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", moved.name+" of "+linkedPR)
			mustSpend(t, "clear the own merge state", apply("own-clean", intake.PullRequestMergeability{Repo: root.Repo, Number: 42,
				HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: linkedAt.Add(2 * time.Minute)}))
			stillOpen(t, pool, root.Key, phase.Reviewing, "the changed linked head still waits")
		})
	}

	t.Run("a head two pull requests share is one review of each", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		shared := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
		mustSpend(t, "the link of #43", apply("link-43", linkEvent(t, pool, root.Key, "", 3, deployLink, shared)))
		read := linkRead(root.Key, shared.Repo, shared.Number, record.PullRequestOpen, "legion/LEGION-208")
		read.HeadSHA, read.Base = headOne, "legion/LEGION-208-ci-base"
		mustSpend(t, "the read of #43", apply("read-43", read))
		cleanMergeState(t, pool, shared.Repo, shared.Number)
		recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead), record.AttestationPull{Repo: shared.Repo, Number: shared.Number, Head: headOne})
		mustTake(t, "approve all launch heads", apply("complete-review", reviewCompletion(t, pool, root.Key, headOne, "pass")))
		decisionOf(t, pool, shared.Repo, shared.Number, "approved", headOne, "the review completion")
		stillOpen(t, pool, root.Key, phase.Accepting, "the review completion with a shared head")
	})

	t.Run("the merger is asked to merge each pull request whose approval stands", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := reviewingWithLink(t)
		recordReviewLaunch(t, pool, root.Key, reviewLinkRead(reviewLinkedHead))
		mustTake(t, "approve both launch heads", apply("complete-review", reviewCompletion(t, pool, root.Key, headOne, "pass")))
		mustSpend(t, "sign-off", apply("sign-off", intake.SignOff{Issue: root.Key, Generation: 1,
			By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: record.StepEntry{Place: placeOf("step", 5), Starts: 1}}))
		mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
			Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "retro done", Commit: headOne}))
		merger := lastStart(t, pool, root.Key, claim.RoleMerger)
		namesBoth(t, "started merger", merger)
		if want := linkedPR + " (linked on the issue; an approval stands at its head, so merge it too)"; !strings.Contains(merger, want) {
			t.Fatalf("the merger's task = %q, want it to hold %q", merger, want)
		}

		late := intake.PullRequestLink{Repo: "acme/infra", Number: 7001}
		mustSpend(t, "the link of acme/infra#7001", apply("link-7001", linkEvent(t, pool, root.Key, "", 3, deployLink, late)))
		mustSpend(t, "the read of acme/infra#7001", apply("read-7001", linkRead(root.Key, late.Repo, late.Number, record.PullRequestOpen, claim.IssueBranch(root.Key))))
		resumed := resumeOf(t, pool, engine, root.Key)
		if want := "acme/infra#7001 (linked on the issue; no approval stands at its head, so do not merge it)"; !strings.Contains(resumed, want) {
			t.Fatalf("the merger's task after the late link = %q, want it to hold %q", resumed, want)
		}
	})

	t.Run("an out-of-date GitHub review decides neither a linked nor an unlinked pull request", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 43,
			Branch: "legion/LEGION-208", Base: "legion/LEGION-208-ci-base", HeadSHA: "head-43", Failing: []string{}})
		refused := func(repo string, number int, head string, id int64) intake.PullRequestReview {
			return intake.PullRequestReview{Repo: repo, Number: number, ID: id, State: "approved", CommitID: head, Author: testReviewApp,
				Body: "ship it", Submitted: reviewerSubmitted(headTwo), SubmittedAt: time.Date(2026, 11, 17, 9, int(id), 0, 0, time.UTC)}
		}
		mustSpend(t, "the refused review of sjawhar/legion#43", apply("refused-43", refused("sjawhar/legion", 43, "head-43", 5)))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.ReviewDecision != nil {
			t.Fatalf("after the refused review of sjawhar/legion#43, which the issue does not link, it is %+v, want no decision: no round judges it", pr)
		}
		mustSpend(t, "the refused review of "+linkedPR, apply("refused-linked", refused(deployLink.Repo, deployLink.Number, reviewLinkedHead, 6)))
		decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", "the out-of-date GitHub review")
		stillOpen(t, pool, root.Key, phase.Reviewing, "GitHub reviews decide nothing")
	})

	t.Run("a settlement of the linked pull request wakes the released worker", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		linkDeploy(t, rig.pool, rig.apply, "LEGION-208", "", 2, claim.IssueBranch("LEGION-208"))
		rig.apply("settled-6990", intake.PullRequestChecks{Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: "head-6990", Generation: 1,
			Snapshot: "head-6990-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}})
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head-6990", "build")
	})
}

func TestSameHeadReviewUsesOriginRoundMembership(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		own       bool
		draft     bool
		state     string
		wantOwn   string
		wantPhase phase.Phase
	}{
		{"excluded linked draft requests changes", false, true, "changes_requested", "", phase.Reviewing},
		{"excluded linked draft approves", false, true, "approved", "", phase.Reviewing},
		{"included ready link", false, false, "changes_requested", "changes_requested", phase.Implementing},
		{"task own linked draft", true, true, "changes_requested", "changes_requested", phase.Implementing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewClaim})
			sharedAt := linkedAt.Add(time.Minute)
			mustSpend(t, "the linked pull request reaches the shared head", apply("shared-head", intake.PullRequestSynchronized{
				Repo: deployLink.Repo, Number: deployLink.Number, Branch: claim.IssueBranch(root.Key), Before: reviewLinkedHead,
				HeadSHA: headOne, UpdatedAt: sharedAt}))
			review := reviewerReview(deployLink.Repo, deployLink.Number, headOne, row.state, 3)
			if row.own {
				mustSpend(t, "the task's own pull request is also linked", apply("own-also-linked",
					linkEvent(t, pool, root.Key, "", 3, deployLink, intake.PullRequestLink{Repo: root.Repo, Number: 42})))
				review.Repo, review.Number = root.Repo, 42
			}
			review.SubmittedAt = sharedAt.Add(time.Minute)
			if row.draft {
				mustSpend(t, "the origin becomes draft after the review was submitted", apply("origin-draft", intake.PullRequestDraft{
					Repo: review.Repo, Number: review.Number, HeadSHA: headOne, Draft: true,
					UpdatedAt: review.SubmittedAt.Add(time.Minute)}))
			}
			origin := storedPullRequest(t, pool, review.Repo, review.Number)
			if origin == nil || origin.HeadSHA != headOne || origin.Draft != row.draft {
				t.Fatalf("before the delayed review the origin is %+v, want head %s and draft %t", origin, headOne, row.draft)
			}
			if row.own && !origin.Linked {
				t.Fatal("the task's own draft is not linked")
			}
			stillOpen(t, pool, root.Key, phase.Reviewing, "before the delayed review")
			if d := reviewerRow(t, pool).Decision; d != nil {
				t.Fatalf("before the delayed review the own decision is %+v, want none", d)
			}

			mustSpend(t, "the delayed GitHub review", apply("delayed-review", review))
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", "the delayed GitHub review")
			if d := reviewerRow(t, pool).Decision; d != nil {
				t.Fatalf("the delayed GitHub review changed the own decision to %+v", d)
			}
			if !row.own && row.draft {
				recordReviewLaunch(t, pool, root.Key)
			} else {
				recordReviewLaunch(t, pool, root.Key, reviewLinkRead(headOne))
				mustTake(t, "changes at the launch heads", apply("complete-review", reviewCompletion(t, pool, root.Key, headOne, "fail")))
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, row.state, headOne, "the review completion")
			}
			d := reviewerRow(t, pool).Decision
			if row.wantOwn == "" {
				if d != nil {
					t.Errorf("the excluded draft changed the own decision to %+v, want none", d)
				}
			} else if d == nil || d.State != row.wantOwn || d.Head != headOne {
				t.Errorf("after the review completion the own decision is %+v, want %s at %s", d, row.wantOwn, headOne)
			}
			stillOpen(t, pool, root.Key, row.wantPhase, "the review round")
		})
	}
}

// Each merge of the issue's set, a linked one of a second repository included, opens its own
// production check, which names its pull request's repository, its number and its merge commit,
// and a later check replaces no earlier one. In one row the linked merge follows the task's own,
// so GitHub made it last and it is the merge snapshot; in the other the task's own follows the
// linked one and is the snapshot. Each merge here is made by GitHub at the moment the daemon hears
// it. A merge that leaves the issue in merging opens no check, since no look runs while the issue
// is in the workflow (record.WhyLookDoesNotHold), and the read of the checks after the close's
// move into verifying opens both checks and queues the first look of each, one the outbox runs. A
// person's done on such a root after both merges, before any read of its checks, is the root's
// leave at done (leave), and that leave opens both checks as well.
//
// The faults it catches: an opening of the snapshot's check alone (openCheckAtRead on Issue.Merge),
// under which the merge GitHub made first, the task's own in one row and the linked one in the
// other, is never checked; and a root's leave at done that opens the check of one merge of its run
// alone, under which the other merge is never checked (the last row).
func TestEachMergeOpensItsOwnProductionCheck(t *testing.T) {
	t.Parallel()
	ownMerge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head"}
	for _, linkedFirst := range []bool{true, false} {
		name := "the linked merge after the task's own, so the linked one is the snapshot"
		if linkedFirst {
			name = "the task's own merge after the linked one, so the own is the snapshot"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			apply := applyFacts(t, pool, engine)
			linkDeploy(t, pool, apply, root.Key, "", 2, claim.IssueBranch(root.Key))

			type step struct {
				id    string
				fact  intake.PullRequestMerged
				names string
				other string
			}
			ownStep := step{"merged-42", ownMerge, ownPR + ", merge commit merge-a", linkedPR}
			linkedStep := step{"merged-6990", deployMerged, linkedPR + ", merge commit merge-6990", ownPR}
			steps := []step{ownStep, linkedStep}
			if linkedFirst {
				steps = []step{linkedStep, ownStep}
			}

			for i := range steps {
				if i > 0 {
					clock.now = clock.now.Add(time.Minute)
				}
				steps[i].fact.MergedAt = clock.now
				s := steps[i]
				mustSpend(t, s.id, apply(s.id, s.fact))
				if i == 0 {
					stillOpen(t, pool, root.Key, phase.Merging, s.id+" with "+s.other+" open")
					if check, all := productionCheck(t, pool, root.Key), lookStarts(t, pool, root.Key); check != nil || len(all) > 0 {
						t.Fatalf("after %s, which leaves %s in merging, its check = %+v and %d look start(s) are queued, want none while it runs",
							s.id, root.Key, check, len(all))
					}
				}
			}
			last := steps[len(steps)-1]
			closedDone(t, pool, root.Key, last.id+", the second merge")
			if got := storedIssue(t, pool, root.Key).Merge; got.Repo != last.fact.Repo || got.Number != last.fact.Number || got.SHA != last.fact.MergeSHA {
				t.Fatalf("premise: after %s the merge snapshot of %s = %+v, want %s#%d at %s, made last", last.id, root.Key, got, last.fact.Repo,
					last.fact.Number, last.fact.MergeSHA)
			}
			readTheChecks(t, pool, apply, root.Key)

			merges := make([]record.Merge, 0, len(steps))
			for _, s := range steps {
				merges = append(merges, record.Merge{Repo: s.fact.Repo, Number: s.fact.Number, SHA: s.fact.MergeSHA})
			}
			checks := checkOfEachMerge(t, pool, root.Key, "the read of the checks after both merges", merges...)
			done := storedIssue(t, pool, root.Key)
			all := lookStarts(t, pool, root.Key)
			for at, s := range steps {
				check := checks[at]
				if !check.Open() || check.Generation != done.Generation {
					t.Fatalf("after both merges the check of %s = %+v, want it open at generation %d: no later check replaces it", s.id, check, done.Generation)
				}
				var runs []record.SuperviseRequest
				for _, start := range all {
					if record.WhyLookDoesNotHold(&done, &check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) == "" {
						runs = append(runs, start)
					}
				}
				if len(runs) != 1 || runs[0].Role != claim.RoleTester {
					t.Fatalf("after both merges the look starts the outbox runs for the check of %s = %+v of %d queued, want one for tester", s.id, runs, len(all))
				}
				if want := "Repository " + s.fact.Repo + ", pull request " + s.names + "."; !strings.Contains(runs[0].Task, want) || strings.Contains(runs[0].Task, s.other) {
					t.Fatalf("the look task of the check of %s = %q, want %q and not %q", s.id, runs[0].Task, want, s.other)
				}
			}
		})
	}

	t.Run("the first read of a link whose pull request merged before it tells the architect once and opens no check while the issue runs", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		mustSpend(t, "the first read of "+linkedPR+", merged", apply("read-6990",
			linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestMerged, claim.IssueBranch(root.Key))))
		noCheckOneNotice := func(after string) {
			t.Helper()
			if check := productionCheck(t, pool, root.Key); check != nil {
				t.Fatalf("the check of %s after %s = %+v, want none while %s runs", root.Key, after, check, root.Key)
			}
			if told := noticesOf(t, pool, root.Key, "pr-merged"); len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) {
				t.Fatalf("after %s the architect of %s holds %+v, want one pr-merged that names %s", after, root.Key, told, linkedPR)
			}
		}
		noCheckOneNotice("the first read of the link")
		clock.now = clock.now.Add(time.Minute)
		mustSpend(t, "a repeat merge event after the read", apply("merged-6990", deployMerged))
		noCheckOneNotice("the merge event after the read")
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" with "+ownPR+" open")
	})

	t.Run("a person's done on the root after both merges opens the check of each", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, root.Key, "", 2, claim.IssueBranch(root.Key))
		own, linked := ownMerge, deployMerged
		own.MergedAt = clock.now
		mustSpend(t, "merged-42", apply("merged-42", own))
		clock.now = clock.now.Add(time.Minute)
		linked.MergedAt = clock.now
		mustSpend(t, "merged-6990", apply("merged-6990", linked))
		closedDone(t, pool, root.Key, "merged-6990, the second merge")
		if check := productionCheck(t, pool, root.Key); check != nil {
			t.Fatalf("premise: before the person's done the check of %s = %+v, want none: nothing read its checks", root.Key, check)
		}

		done := linksOf(root.Key, 3, record.DoneStatus, deployLink)
		done.Type = "issue.closed"
		mustSpend(t, "a person's done on "+root.Key, apply("done-"+root.Key, done))
		if got := storedIssue(t, pool, root.Key); got.Phase != phase.Done {
			t.Fatalf("premise: after a person's done %s stands in %s at %s, want done", root.Key, got.Phase, got.Status)
		}
		after := "a person's done on " + root.Key + " after both merges"
		checks := checkOfEachMerge(t, pool, root.Key, after,
			record.Merge{Repo: own.Repo, Number: own.Number, SHA: own.MergeSHA},
			record.Merge{Repo: linked.Repo, Number: linked.Number, SHA: linked.MergeSHA})
		for _, check := range checks {
			if !check.Open() {
				t.Fatalf("after %s the check of %s#%d = %+v, want it open", after, check.Repo, check.Number, check)
			}
		}
	})
}

func TestEveryGitHubDraftObservationUpdatesTheLinkedRow(t *testing.T) {
	t.Parallel()
	at := linkedAt.Add(time.Minute)
	for _, source := range []string{"opened", "synchronize", "unchanged link read"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			repo, number, head := deployLink.Repo, deployLink.Number, reviewLinkedHead
			branch := claim.IssueBranch(root.Key)
			var fact intake.Fact
			switch source {
			case "opened":
				repo, number, head = "acme/infra", 7001, reviewLinkedHeadNext
				mustSpend(t, "a new link", apply("new-link", linkEvent(t, pool, root.Key, "", 3, deployLink,
					intake.PullRequestLink{Repo: repo, Number: number})))
				fact = intake.PullRequestOpened{Repo: repo, Number: number, Branch: branch, HeadSHA: head,
					Base: "main", Draft: new(true), UpdatedAt: at}
			case "synchronize":
				fact = intake.PullRequestSynchronized{Repo: repo, Number: number, Branch: branch,
					HeadSHA: head, Draft: new(true), UpdatedAt: at}
			case "unchanged link read":
				read := linkRead(root.Key, repo, number, record.PullRequestOpen, branch)
				read.HeadSHA, read.Draft, read.UpdatedAt = head, true, at
				fact = read
			}
			mustSpend(t, source, apply("draft-observed", fact))
			mustSpend(t, "an older ready observation", apply("older-ready", intake.PullRequestDraft{Repo: repo, Number: number,
				HeadSHA: head, UpdatedAt: linkedAt}))
			if source == "synchronize" {
				mustSpend(t, "a listener with no draft field", apply("unknown-draft", intake.PullRequestSynchronized{Repo: repo,
					Number: number, Branch: branch, HeadSHA: head, UpdatedAt: at.Add(time.Minute)}))
			}
			pr := storedPullRequest(t, pool, repo, number)
			if pr == nil || !pr.Draft || !pr.DraftAt.Equal(at) {
				t.Fatalf("after %s the linked row is %+v, want draft at %s despite the older ready and absent flag", source, pr, at)
			}
		})
	}
}
