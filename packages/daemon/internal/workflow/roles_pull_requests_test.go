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

func TestEachRolesTaskNamesEachOpenPullRequest(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, at phase.Phase) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, at)
		seedAt(t, pool, root, at)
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
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")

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
					if record.LookHolds(&done, &check, start.Role, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) {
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
			linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/deploy")))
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
		linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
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
