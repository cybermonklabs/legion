package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An unnamed link's approval must not decide a task's review through a shared head.
// The control gives the same link to an earlier run, whose name still counts.
func TestOnlyRunNamedLinksDecideAReviewAtASharedHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		named bool
	}{
		{"no run names the link", false},
		{"an earlier run names the link", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Reviewing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
					state: record.TaskRunning, place: stepPlace(2)},
				atMerge("b", record.TaskRunning))
			seedTaskPRs(t, pool, root.Key, "a", "b")
			own := storedPullRequest(t, pool, root.Repo, 44)
			if own == nil || own.Branch == "" || own.HeadSHA == "" {
				t.Fatalf("premise: task a's pull request is %+v, want an assigned branch and head", own)
			}
			own.Base = root.DefaultBranch
			seedPR(t, pool, *own)
			reviewer := seedReleasedAgent(t, pool, root.Key, claim.RoleReviewer, "reviewer")
			run := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				reviewer, record.RunEntry{Entry: 1, Task: "Review the pull request."}, stepClock, true)
			if !run.PullRequest.Names(root.Repo, 44) {
				t.Fatalf("premise: the review run names %+v, want %s#44", run.PullRequest, root.Repo)
			}
			linked := seedOpenPlanLink(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 46,
				Branch: own.Branch, Base: "release", HeadSHA: own.HeadSHA})
			if row.named {
				seedEarlierPlanLinkRun(t, pool, root, linked)
			}
			onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if s.roundAt() != phase.Reviewing {
					t.Fatalf("premise: task a's round stands in %s, want reviewing", s.roundAt())
				}
				roundPR, err := engine.scopePullRequestRow(ctx, tx, s)
				if err != nil {
					return err
				}
				if roundPR == nil || roundPR.Number != own.Number {
					t.Fatalf("premise: the review run reads %+v, want its own pull request #%d", roundPR, own.Number)
				}
				named, planned, err := engine.store.PlanRunPullRequests(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				namesLink := slices.ContainsFunc(named, func(pr record.RunPullRequest) bool { return pr.Names(linked.Repo, linked.Number) })
				if !planned || namesLink != row.named {
					t.Fatalf("premise: plan present = %t, run names = %+v; want a plan with the link named = %t", planned, named, row.named)
				}
				if _, err := engine.review(ctx, tx, intake.PullRequestReview{Repo: linked.Repo, Number: linked.Number,
					ID: 1, State: "approved", HeadSHA: linked.HeadSHA, CommitID: linked.HeadSHA,
					Author: "maintainer", AuthorCanWrite: true, SubmittedAt: stepClock.Add(time.Minute)}); err != nil {
					return err
				}
				phaseRow, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				decision := phaseRow.Decision
				if row.named {
					if decision == nil || decision.State != "approved" || decision.Head != own.HeadSHA ||
						decision.PullRequest == nil || decision.PullRequest.Number != own.Number {
						t.Errorf("the run-named link left task a's decision at %+v, want approval for #%d at %s", decision, own.Number, own.HeadSHA)
					}
				} else if decision != nil {
					t.Errorf("the unnamed linked pull request decided task a's round through its shared head: %+v", decision)
				}
				return nil
			})
		})
	}
}

// An unnamed link's merge must not open a production check and hold the linger, even when a
// stored snapshot names it. The controls put the same link in a run or use the default workflow.
func TestOnlyRunNamedLinkedMergesCanHoldAnOwnersPlanLinger(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                     string
		planned, named, snapshot bool
		waits                    bool
	}{
		{"no run names the link", true, false, false, false},
		{"an earlier run names the link", true, true, false, true},
		{"the snapshot alone names the link", true, false, true, false},
		{"the snapshot and an earlier run name the link", true, true, true, true},
		{"no owner's plan", false, false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
			root := stepRoot(t, pool, phase.Merging)
			if row.planned {
				seedTasks(t, pool, root.Key, root.Generation, atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning))
			} else {
				seedAt(t, pool, root, phase.Merging)
			}
			root = storedIssue(t, pool, root.Key)
			if root.Phase != phase.Merging {
				t.Fatalf("premise: issue stands in %s, want merging", root.Phase)
			}
			linked := seedOpenPlanLink(t, pool, record.PullRequest{Issue: root.Key, Repo: deployLink.Repo, Number: deployLink.Number,
				Branch: "fix/deploy", Base: "main", HeadSHA: "head-deploy"})
			if row.named {
				seedEarlierPlanLinkRun(t, pool, root, linked)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if err := openCheckOfMerge(ctx, tx, engine, root); err != nil {
					return err
				}
				open, err := engine.checksTheLingerWaitsOn(ctx, tx, root.Tree)
				if err != nil {
					return err
				}
				if len(open) != 0 {
					t.Fatalf("premise: the open link left %d check(s) holding the linger, want none before it merges", len(open))
				}
				return nil
			})
			linked.State, linked.MergeSHA, linked.MergedAt = record.PullRequestMerged, "merge-deploy", stepClock
			seedPR(t, pool, linked)
			if row.snapshot {
				root.Merge = linked.MergeSnapshot()
				seedIssue(t, pool, root)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if err := openCheckOfMerge(ctx, tx, engine, root); err != nil {
					return err
				}
				open, err := engine.checksTheLingerWaitsOn(ctx, tx, root.Tree)
				if err != nil {
					return err
				}
				if row.waits {
					if len(open) != 1 || open[0].Repo != linked.Repo || open[0].Number != linked.Number || open[0].MergeSHA != linked.MergeSHA {
						t.Errorf("the linger waits for %+v, want only the check of %s#%d at %s", open, linked.Repo, linked.Number, linked.MergeSHA)
					}
				} else if len(open) != 0 {
					t.Errorf("the unnamed link's merge opened a check that holds the linger: %+v", open)
				}
				return nil
			})
		})
	}
}

func seedOpenPlanLink(t *testing.T, pool *pgxpool.Pool, pr record.PullRequest) record.PullRequest {
	t.Helper()
	pr.State, pr.Failing = record.PullRequestOpen, []string{}
	seedPR(t, pool, pr)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, pr.Issue,
			[]record.PullRequestLink{{Issue: pr.Issue, Repo: pr.Repo, Number: pr.Number}})
	})
	stored := storedPullRequest(t, pool, pr.Repo, pr.Number)
	if stored == nil || !stored.Linked || stored.State != record.PullRequestOpen {
		t.Fatalf("premise: %s#%d is %+v, want the open linked pull request", pr.Repo, pr.Number, stored)
	}
	return pr
}

func seedEarlierPlanLinkRun(t *testing.T, pool *pgxpool.Pool, issue record.Issue, pr record.PullRequest) {
	t.Helper()
	token := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	started := stepClock.Add(-time.Minute)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		task := storedTaskID(t, tx, records, issue.Key, issue.Generation, "a")
		run, err := records.StartRun(ctx, tx, task, stepPlace(1), record.RunStart{
			Claim: token, StartedAt: started, PullRequestRead: true, PullRequest: &pr,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()), Task: "a", Step: 1,
					Kind: record.PlaceStep, Agent: string(token), Generation: issue.Generation, StartedAt: &started}
			},
		})
		if err != nil {
			return err
		}
		if !run.PullRequest.Names(pr.Repo, pr.Number) {
			t.Fatalf("premise: the earlier run names %+v, want %s#%d", run.PullRequest, pr.Repo, pr.Number)
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	})
}
