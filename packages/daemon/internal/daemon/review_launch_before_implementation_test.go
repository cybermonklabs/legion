package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Before the implementer opens a pull request there is no recorded head to give a custom review
// role. After that step, a missing pull request is an error rather than a headless review.
func TestADeploymentReviewRoleBeforeTheImplementerLaunchesWithNoPullRequest(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	unread := errors.New("the plan-role store did not answer")
	for _, tc := range []struct {
		name                    string
		deployed, planned, next planwords.Type
		after, prepared         bool
		reviewer, failedRead    bool
	}{
		{name: "a deployment critic before the implementer", deployed: planwords.TypeReview},
		{name: "a deployment critic after the implementer", deployed: planwords.TypeReview, after: true, prepared: true},
		{name: "a deployment critic after the implementer without a pull request", deployed: planwords.TypeReview, after: true},
		{name: "a plan critic before the implementer", planned: planwords.TypeReview},
		{name: "a plan critic after the implementer without a pull request", planned: planwords.TypeReview, after: true},
		{name: "a plan testing role after the implementer", planned: planwords.TypeTesting, after: true},
		{name: "a plan review role over a deployment testing role", deployed: planwords.TypeTesting, planned: planwords.TypeReview, after: true},
		{name: "a plan testing role over a deployment review role", deployed: planwords.TypeReview, planned: planwords.TypeTesting, after: true},
		{name: "a plan critic before the implementer with a pull request", planned: planwords.TypeReview, prepared: true},
		{name: "a plan critic after the implementer with a pull request", planned: planwords.TypeReview, after: true, prepared: true},
		{name: "a plan review role becomes a testing role", planned: planwords.TypeReview, next: planwords.TypeTesting, after: true},
		{name: "a plan testing role becomes a review role", planned: planwords.TypeTesting, next: planwords.TypeReview, after: true},
		{name: "a failed plan-role read", planned: planwords.TypeReview, failedRead: true},
		{name: "the built-in reviewer before the implementer", reviewer: true},
		{name: "the built-in reviewer after the implementer", reviewer: true, after: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			cfg := config.Config{}
			if tc.deployed != "" {
				cfg.Roles = []config.Role{{Name: "critic", Type: tc.deployed}}
			}
			words := "critic implementer"
			if tc.after {
				words = "implementer critic"
			}
			steps, err := planwords.ParseSteps(words)
			if err != nil {
				t.Fatal(err)
			}
			issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
				Project: "CAPTURE", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			deployment := cfg.Deployment()
			if tc.planned != "" {
				deployment.Roles["critic"] = planwords.RoleDef{Name: "critic", Type: tc.planned}
			}
			if _, defined := deployment.Roles["critic"]; !defined {
				deployment.Roles["critic"] = planwords.RoleDef{Name: "critic", Type: planwords.TypeReview}
			}
			engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
				Steps: config.DesignGateOff.Steps(), DefaultSteps: steps, Deployment: deployment}, quietLogger())
			factCtx := engine.OpenFact(ctx)
			if err := store.Transact(factCtx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
					return err
				}
				if tc.planned != "" {
					if err := records.PutPlanRoles(ctx, tx, key, 1, 0, []record.PlanRole{{Issue: key, Generation: 1, Role: "critic", Type: tc.planned, Prompt: "# Critic"}}); err != nil {
						return err
					}
				}
				return engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatalf("start the steps %q: %v", words, err)
			}
			position := 1
			if tc.after {
				position = 2
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.after {
					if err := records.MoveTask(ctx, tx, key, 1, "default", record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning); err != nil {
						return err
					}
				}
				if tc.prepared {
					if _, err := records.AssignTaskBranch(ctx, tx, key, 1, "default"); err != nil {
						return err
					}
					return records.PutPullRequest(ctx, tx, openOn(86, "legion/"+key, head))
				}
				return nil
			}); err != nil {
				t.Fatalf("prepare the critic's step and pull request: %v", err)
			}
			w := readRuntime(pool, reviewBasesServer(t, base, openOn(86, "legion/"+key, head)), quietLogger())
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			read := planRoleOnPool(pool)
			builder := specs{
				stateDir: t.TempDir(), project: "capture", prompts: composer, appOwners: noAppOwners,
				reviewCommits: w.reviewCommits, roleOf: cfg.RoleOf, deployment: cfg.Deployment(),
				planRole: func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
					reads++
					if tc.failedRead {
						return record.PlanRole{}, false, unread
					}
					return read(ctx, issue, role)
				},
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
				},
			}
			role := claim.Role("critic")
			if tc.reviewer {
				role = claim.RoleReviewer
			}
			token, err := claim.NewToken("capture", key, role)
			if err != nil {
				t.Fatal(err)
			}
			launch := func(typ planwords.Type) {
				t.Helper()
				reads = 0
				spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: token, Project: "capture", Tree: key, Issue: key, Role: role})
				if tc.failedRead {
					if !errors.Is(err, unread) {
						t.Fatalf("the failed plan-role read gave %v, want %v", err, unread)
					}
					return
				}
				reviews := tc.reviewer || typ == planwords.TypeReview
				if reviews && !tc.prepared && (tc.after || tc.reviewer) {
					if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || !strings.Contains(err.Error(), "no pull request is recorded for "+key) {
						t.Fatalf("the %s launch = %q..%q, %v; want a refusal naming the missing pull request", typ, spec.ReviewBase, spec.ReviewHead, err)
					}
					return
				}
				wantHead, wantBase := "", ""
				if reviews && tc.prepared {
					wantHead, wantBase = head, base
				}
				if err != nil || spec.ReviewHead != wantHead || spec.ReviewBase != wantBase {
					t.Fatalf("the %s launch reviews %q..%q, %v; want %q..%q", typ, spec.ReviewBase, spec.ReviewHead, err, wantBase, wantHead)
				}
				if !spec.PhaseCommits.Known || spec.PhaseCommits.Commits == reviews {
					t.Fatalf("the %s launch's commit policy = %+v, want commits=%t", typ, spec.PhaseCommits, !reviews)
				}
				if tc.planned != "" && (!spec.PlanRole || reads != 1) {
					t.Fatalf("the plan's role launched with PlanRole=%t after %d reads, want true after one read", spec.PlanRole, reads)
				}
			}
			typ := tc.deployed
			if tc.planned != "" {
				typ = tc.planned
			}
			launch(typ)
			if tc.next == "" {
				return
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.StopTask(ctx, tx, key, 1, "default", "replace the role's type before its next launch"); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
					ArtifactID: "plan-artifact", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now()}
				if err := records.PutPlan(ctx, tx, version, nil, nil); err != nil {
					return err
				}
				if err := records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{{Issue: key, Generation: 1, PlanVersion: 1,
					Role: "critic", Type: tc.next, Prompt: "# Critic"}}); err != nil {
					return err
				}
				return records.MoveTask(ctx, tx, key, 1, "default", record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning)
			}); err != nil {
				t.Fatal(fmt.Errorf("replace the plan's role while no task runs: %w", err))
			}
			launch(tc.next)
		})
	}
}
