package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// An idle review role that the deployment or the issue's plan defines can be relaunched before
// there is a pull request. The built-in reviewer still requires one, and neither rule depends on
// whether the issue has plan rows.
func TestAnIdleReviewRoleLaunchesWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name       string
		words      string
		moved      bool
		unrecorded bool
		unplanned  bool
		role       claim.Role
		agent      claim.Agent
		refused    bool
		planned    planwords.Type
		prepared   bool
	}{
		{name: "the idle critic", words: "critic implementer", moved: true, role: "critic", agent: "critic"},
		{name: "the built-in reviewer", words: "critic implementer", moved: true, role: claim.RoleReviewer, agent: "reviewer", refused: true},
		{name: "an idle critic after the implementer", words: "implementer critic", role: "critic", agent: "critic"},
		{name: "a critic of an unrecorded issue", unrecorded: true, role: "critic", agent: "critic"},
		{name: "a critic of an issue with no plan rows", unplanned: true, role: "critic", agent: "critic"},
		{name: "the built-in reviewer of an issue with no plan rows", unplanned: true, role: claim.RoleReviewer, agent: "reviewer", refused: true},
		{name: "the built-in reviewer of an unrecorded issue", unrecorded: true, role: claim.RoleReviewer, agent: "reviewer", refused: true},
		{name: "the plan's idle critic before the implementer", words: "critic implementer", moved: true, role: "critic", agent: "critic", planned: planwords.TypeReview},
		{name: "the plan's idle critic after the implementer", words: "implementer critic", role: "critic", agent: "critic", planned: planwords.TypeReview},
		{name: "the plan's idle testing role", words: "implementer critic", role: "critic", agent: "critic", planned: planwords.TypeTesting},
		{name: "the plan's idle critic with a pull request", words: "critic implementer", moved: true, role: "critic", agent: "critic", planned: planwords.TypeReview, prepared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			cfg := config.Config{Roles: []config.Role{{Name: "critic", Type: planwords.TypeReview}}}
			if tc.unplanned {
				// This case models a record from before plans were stored. seedIssueAt would
				// create today's default plan for an implementing issue, so write the issue's
				// standing directly and check that no plan exists.
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
						Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
					if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Implementing}); err != nil {
						return err
					}
					planned, err := records.HasPlan(ctx, tx, key, 1)
					if err != nil {
						return err
					}
					if planned {
						return fmt.Errorf("the no-plan-rows fixture holds a plan")
					}
					return nil
				}); err != nil {
					t.Fatalf("prepare the recorded issue with no plan rows: %v", err)
				}
			} else if !tc.unrecorded {
				standAtTheImplementer(t, pool, records, cfg, key, tc.words, tc.moved)
			}
			if tc.planned != "" {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutPlanRoles(ctx, tx, key, 1, 0, []record.PlanRole{{Issue: key, Generation: 1,
						Role: "critic", Type: tc.planned, Prompt: "# Critic"}})
				}); err != nil {
					t.Fatal(err)
				}
				cfg.Roles = nil
			}
			if tc.prepared {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "default")); err != nil {
						return err
					}
					return records.PutPullRequest(ctx, tx, openOn(86, "legion/"+key, head), record.PullRequestWritePut)
				}); err != nil {
					t.Fatal(err)
				}
			}
			w := readRuntime(pool, reviewBasesServer(t, base, openOn(86, "legion/"+key, head)), quietLogger())
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			builder := specs{
				stateDir: t.TempDir(), project: "capture", prompts: composer, appOwners: noAppOwners,
				reviewCommits: w.reviewCommits, planRole: planRoleOnPool(pool),
				roleOf: cfg.RoleOf,
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
				},
			}
			token, err := claim.AgentToken("capture", key, tc.agent)
			if err != nil {
				t.Fatal(err)
			}
			spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: token, Project: "capture", Tree: key, Issue: key, Role: tc.role})
			if tc.refused {
				if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || !strings.Contains(err.Error(), "no pull request is recorded for "+key) {
					t.Fatalf("%s's launch = %q..%q, %v; want the missing-pull-request refusal", tc.name, spec.ReviewBase, spec.ReviewHead, err)
				}
				return
			}
			wantHead, wantBase := "", ""
			if tc.prepared {
				wantHead, wantBase = head, base
			}
			if err != nil || spec.ReviewHead != wantHead || spec.ReviewBase != wantBase {
				t.Fatalf("the idle critic's relaunch reviews %q..%q, %v; want %q..%q", spec.ReviewBase, spec.ReviewHead, err, wantBase, wantHead)
			}
			reviews := tc.planned == planwords.TypeReview || tc.planned == ""
			if !spec.PhaseCommits.Known || spec.PhaseCommits.Commits == reviews {
				t.Fatalf("the idle critic's commit policy = %+v, want commits=%t", spec.PhaseCommits, !reviews)
			}
		})
	}
}

// standAtTheImplementer starts issue key on the default steps words and stands its task at the
// implementer's running step, moving it there where moved, with no pull request recorded.
func standAtTheImplementer(t *testing.T, pool *store.Pool, records *record.Postgres, cfg config.Config, key, words string, moved bool) {
	t.Helper()
	ctx := context.Background()
	steps, err := planwords.ParseSteps(words)
	if err != nil {
		t.Fatal(err)
	}
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: "CAPTURE", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
		Steps: config.DesignGateOff.Steps(), DefaultSteps: steps, Deployment: cfg.Deployment()}, quietLogger(), workflowtest.Core)
	factCtx := engine.OpenFact(ctx)
	if err := store.TransactScoped(factCtx, pool, "the first phase's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the default steps %q: %v", words, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if moved {
			issue.Phase = phase.Implementing
			if _, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing); err != nil {
				return err
			}
		}
		recorded, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		criticToken, err := claim.AgentToken("capture", key, "critic")
		if err != nil {
			return err
		}
		criticRun, found, err := records.RunOfClaim(ctx, tx, key, recorded.Generation, criticToken)
		if err != nil {
			return err
		}
		if found && criticRun.Mark == record.RunOpen {
			return fmt.Errorf("the critic has an open run while the implementer runs: %+v", criticRun)
		}
		implementer, err := claim.AgentToken("capture", key, "implementer")
		if err != nil {
			return err
		}
		run, found, err := records.RunOfClaim(ctx, tx, key, recorded.Generation, implementer)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen || run.Role != claim.RoleImplementer {
			return fmt.Errorf("the implementer's run = %+v, found %t", run, found)
		}
		pr, err := records.MergePullRequestRow(ctx, tx, key)
		if err != nil {
			return err
		}
		if pr != nil {
			return fmt.Errorf("a pull request is recorded before the implementer opened one: %+v", *pr)
		}
		return nil
	}); err != nil {
		t.Fatalf("stand the task at the implementer's step: %v", err)
	}
}
