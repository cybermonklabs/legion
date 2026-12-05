package workflow

import (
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
		Author: testReviewApp, Body: reviewBody("review "+state, head),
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

// Every worker's task names each open pull request of the issue as owner/name#number, its own first
// (dispatch://INFRA-5910 D6, decision 21).
func TestEachRolesTaskNamesEachOpenPullRequest(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, at phase.Phase) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, at)
		linkDeploy(t, pool, applyFacts(t, pool, engine), root.Key, "", 2, "fix/deploy")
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
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
		mustSpend(t, "retro completes", applyFacts(t, pool, engine)("retro-done", intake.HandoffComplete{
			Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "retro done", Commit: "head"}))
		namesBoth(t, "started merger", lastStart(t, pool, root.Key, claim.RoleMerger))
	})

	const linkedHeadSHA = reviewLinkedHead
	t.Run("the architect's acceptance", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
		seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
		read.HeadSHA = linkedHeadSHA
		mustSpend(t, "the read of "+linkedPR, apply("read", read))
		cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
		mustSpend(t, "approve own", apply("approve-own", reviewerReview("sjawhar/legion", 42, headOne, "approved", 1)))
		mustSpend(t, "approve linked", apply("approve-linked", reviewerReview(deployLink.Repo, deployLink.Number, linkedHeadSHA, "approved", 2)))
		stillOpen(t, pool, root.Key, phase.Accepting, "both approvals")
		finished := noticesOf(t, pool, root.Key, "phase-finished")
		if len(finished) == 0 {
			t.Fatalf("the move into accepting told the architect nothing, want the phase-finished notice of the reviewer's step")
		}
		reason := finished[len(finished)-1].Reason
		namesBoth(t, "architect's acceptance notice", reason)
		if want := "Pull request: " + ownPR + " at " + headOne + "; " + linkedPR + " at " + linkedHeadSHA + " (linked on the issue)."; !strings.Contains(reason, want) {
			t.Fatalf("the architect's acceptance notice = %q, want it to hold %q: each open pull request of the issue at its head", reason, want)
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
			at, err := engine.standingPart(t.Context(), tx, s, nil)
			if err != nil {
				return err
			}
			pr, err := engine.store.MergePullRequestRow(t.Context(), tx, root.Key)
			if err != nil {
				return err
			}
			taskText = retroAfterCloseTask(root, at, pr, "notifications.role.legion-legion-legion-208-architect")
			return nil
		})
		namesBoth(t, "retro after close", taskText)
	})
}

const (
	reviewLinkedHead     = "6990699069906990699069906990699069906990"
	reviewLinkedHeadNext = "6991699169916991699169916991699169916991"
)

func reviewingWithLink(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result, record.Issue) {
	t.Helper()
	pool, engine := migratedPool(t), noCheckEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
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
			mustSpend(t, "the first approval", apply("first", first))
			stillOpen(t, pool, root.Key, phase.Reviewing, "the first approval")
			if first.Repo == deployLink.Repo {
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "the approval of "+linkedPR)
				if d := phaseRowOf(t, pool, claim.RoleReviewer).Decision; d != nil && d.State != "" {
					t.Fatalf("after the approval of %s the round's decision of %s = %+v, want none", linkedPR, ownPR, *d)
				}
			} else {
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", "the approval of "+ownPR)
			}
			mustSpend(t, "the second approval", apply("second", second))
			stillOpen(t, pool, root.Key, phase.Accepting, "both approvals")
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "both approvals")
			if d := reviewerRow(t, pool).Decision; d == nil || d.State != "approved" || d.Head != headOne {
				t.Fatalf("after both approvals the round's decision of %s = %+v, want approved at %s", ownPR, d, headOne)
			}
		})
	}

	t.Run("a request for changes on one rejects the round", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		mustSpend(t, "the approval of "+ownPR, apply("approve-own", approveOwn))
		mustSpend(t, "the request for changes on "+linkedPR, apply("changes-linked",
			reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "changes_requested", 3)))
		stillOpen(t, pool, root.Key, phase.Implementing, "changes requested on "+linkedPR)
	})

	for _, moved := range []struct {
		name string
		fact intake.Fact
	}{
		{"its head's synchronize", intake.PullRequestSynchronized{Repo: deployLink.Repo, Number: deployLink.Number, Branch: "fix/deploy",
			Before: reviewLinkedHead, HeadSHA: reviewLinkedHeadNext, Sender: "a-writer", UpdatedAt: linkedAt.Add(time.Hour)}},
		{"a push to its branch", intake.Push{Repo: deployLink.Repo, Branch: "fix/deploy", Before: reviewLinkedHead, After: reviewLinkedHeadNext,
			Pusher: "a-writer", Sender: "a-writer"}},
	} {
		t.Run("a push to the linked head takes back its decision, by "+moved.name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			mustSpend(t, "the approval of "+linkedPR, apply("approve-linked", approveLinked))
			mustSpend(t, moved.name, apply("moved", moved.fact))
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", moved.name+" of "+linkedPR)
			mustSpend(t, "the approval of "+ownPR, apply("approve-own", approveOwn))
			stillOpen(t, pool, root.Key, phase.Reviewing, "approval of own after push to linked")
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
		mustSpend(t, "the approval of "+linkedPR, apply("approve-linked", approveLinked))
		mustSpend(t, "the approval of head on "+ownPR, apply("approve-own", approveOwn))
		decisionOf(t, pool, shared.Repo, shared.Number, "approved", headOne, "the approval of head on "+ownPR)
		stillOpen(t, pool, root.Key, phase.Accepting, "both approvals with shared head")
	})

	t.Run("the merger is asked to merge each pull request whose approval stands", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := reviewingWithLink(t)
		mustSpend(t, "the approval of "+ownPR, apply("approve-own", approveOwn))
		mustSpend(t, "the approval of "+linkedPR, apply("approve-linked", approveLinked))
		mustSpend(t, "sign-off", apply("sign-off", intake.SignOff{Issue: root.Key, Generation: 1,
			By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: record.StepEntry{Place: placeOf("step", 5), Starts: 1}}))
		mustSpend(t, "retro completes", apply("retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
			Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "retro done", Commit: headOne}))
		merger := lastStart(t, pool, root.Key, claim.RoleMerger)
		namesBoth(t, "started merger", merger)
		if want := linkedPR + " (linked on the issue; an approval stands at its head, so merge it too)"; !strings.Contains(merger, want) {
			t.Fatalf("the merger's task = %q, want it to hold %q", merger, want)
		}

		late := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7001}
		mustSpend(t, "the link of acme/deploy#7001", apply("link-7001", linkEvent(t, pool, root.Key, "", 3, deployLink, late)))
		mustSpend(t, "the read of acme/deploy#7001", apply("read-7001", linkRead(root.Key, late.Repo, late.Number, record.PullRequestOpen, "fix/late")))
		resumed := resumeOf(t, pool, engine, root.Key)
		if want := "acme/deploy#7001 (linked on the issue; no approval stands at its head, so do not merge it)"; !strings.Contains(resumed, want) {
			t.Fatalf("the merger's task after the late link = %q, want it to hold %q", resumed, want)
		}
	})

	t.Run("a refused review is kept on a linked pull request and on no unlinked one", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 43,
			Branch: "legion/LEGION-208", Base: "legion/LEGION-208-ci-base", HeadSHA: "head-43", Failing: []string{}})
		refused := func(repo string, number int, head string, id int64) intake.PullRequestReview {
			return intake.PullRequestReview{Repo: repo, Number: number, ID: id, State: "approved", CommitID: head, Author: testReviewApp,
				Body: reviewBody("ship it", headTwo), SubmittedAt: time.Date(2026, 11, 17, 9, int(id), 0, 0, time.UTC)}
		}
		mustSpend(t, "the refused review of sjawhar/legion#43", apply("refused-43", refused("sjawhar/legion", 43, "head-43", 5)))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.ReviewDecision != nil {
			t.Fatalf("after the refused review of sjawhar/legion#43, which the issue does not link, it is %+v, want no decision: no round judges it", pr)
		}
		mustSpend(t, "the refused review of "+linkedPR, apply("refused-linked", refused(deployLink.Repo, deployLink.Number, reviewLinkedHead, 6)))
		if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.State != "" ||
			!strings.Contains(pr.ReviewDecision.Refused, "footer names "+headTwo) {
			t.Fatalf("after the refused review of %s it is %+v, want no decision and the refusal kept for the stuck notice", linkedPR, pr)
		}
	})

	t.Run("a settlement of the linked pull request wakes the released worker", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		linkDeploy(t, rig.pool, rig.apply, "LEGION-208", "", 2, "fix/deploy")
		rig.apply("settled-6990", intake.PullRequestChecks{Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: "head-6990", Generation: 1,
			Snapshot: "head-6990-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}})
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head-6990", "build")
	})
}

// The merge of each pull request of the set, a linked one included, opens the production check of
// that merge, naming its repository, its number and its merge commit (dispatch://INFRA-5910 D6,
// spec v14 / Verification v17). Keeping two checks side by side is INFRA-4116 part 2 (#6136). A
// merge that leaves the issue in merging opens its check with no look, since no look runs while the
// issue is in the workflow (record.WhyLookDoesNotHold), and the merge that closes the issue queues
// the first look of its own check, one the outbox runs (dispatch://INFRA-5910, the architect's
// decision of round 3, point 1).
func TestEachMergeOpensItsOwnProductionCheck(t *testing.T) {
	t.Parallel()
	ownMerge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head"}
	for _, linkedFirst := range []bool{true, false} {
		name := "the task's merge first"
		if linkedFirst {
			name = "the linked merge first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
			root := stepRoot(t, pool, phase.Merging)
			apply := applyFacts(t, pool, engine)
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")

			type step struct {
				id       string
				fact     intake.PullRequestMerged
				names    string
				other    string
				mergeSHA string
			}
			ownStep := step{"merged-42", ownMerge, ownPR + ", merge commit merge-a", linkedPR, "merge-a"}
			linkedStep := step{"merged-6990", deployMerged, linkedPR + ", merge commit merge-6990", ownPR, "merge-6990"}
			steps := []step{ownStep, linkedStep}
			if linkedFirst {
				steps = []step{linkedStep, ownStep}
			}

			for i, s := range steps {
				if i > 0 {
					clock.now = clock.now.Add(time.Minute)
				}
				mustSpend(t, s.id, apply(s.id, s.fact))
				check := productionCheck(t, pool, root.Key)
				if check == nil || !check.Open() || check.Repo != s.fact.Repo || check.Number != s.fact.Number || check.MergeSHA != s.mergeSHA {
					t.Fatalf("after %s the check of %s = %+v, want open for %s#%d at %s", s.id, root.Key, check, s.fact.Repo, s.fact.Number, s.mergeSHA)
				}
				all := lookStarts(t, pool, root.Key)
				if i < len(steps)-1 {
					stillOpen(t, pool, root.Key, phase.Merging, s.id+" with "+s.other+" open")
					for _, start := range all {
						if start.CheckOpenedAt.Equal(check.OpenedAt) {
							t.Fatalf("after %s, which leaves %s in merging, a look start of its check is queued, %+v, want none: its first look waits for the close",
								s.id, root.Key, start)
						}
					}
					if check.Looks != 0 || check.LookOpen {
						t.Fatalf("after %s, which leaves %s in merging, its check = %+v, want no look: its first look waits for the close", s.id, root.Key, check)
					}
					continue
				}
				closedDone(t, pool, root.Key, s.id+", the second merge")
				done := storedIssue(t, pool, root.Key)
				var runs []record.SuperviseRequest
				for _, start := range all {
					if record.WhyLookDoesNotHold(&done, check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) == "" {
						runs = append(runs, start)
					}
				}
				if len(runs) != 1 || runs[0].Role != claim.RoleTester {
					t.Fatalf("after %s, which closes %s, the look starts the outbox runs = %+v of %d queued, want one for tester", s.id, root.Key, runs, len(all))
				}
				if want := "Repository " + s.fact.Repo + ", pull request " + s.names + "."; !strings.Contains(runs[0].Task, want) || strings.Contains(runs[0].Task, s.other) {
					t.Fatalf("after %s the look task = %q, want %q and not %q", s.id, runs[0].Task, want, s.other)
				}
			}
		})
	}

	t.Run("the first read of a link whose pull request merged before it opens the check of that merge", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, pool, phase.Merging)
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		mustSpend(t, "the first read of "+linkedPR+", merged", apply("read-6990",
			linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/deploy")))
		oneCheckOneNotice := func(after string) {
			t.Helper()
			check := productionCheck(t, pool, root.Key)
			if check == nil || !check.Open() || check.Repo != deployLink.Repo || check.Number != deployLink.Number ||
				check.MergeSHA != deployMerged.MergeSHA {
				t.Fatalf("the check of %s after %s = %+v, want open for %s at %s", root.Key, after, check, linkedPR, deployMerged.MergeSHA)
			}
			if told := noticesOf(t, pool, root.Key, "pr-merged"); len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) {
				t.Fatalf("after %s the architect of %s holds %+v, want one pr-merged that names %s", after, root.Key, told, linkedPR)
			}
		}
		oneCheckOneNotice("the first read of the link")
		clock.now = clock.now.Add(time.Minute)
		mustSpend(t, "a repeat merge event after the read", apply("merged-6990", deployMerged))
		oneCheckOneNotice("the merge event after the read")
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" with "+ownPR+" open")
	})
}
