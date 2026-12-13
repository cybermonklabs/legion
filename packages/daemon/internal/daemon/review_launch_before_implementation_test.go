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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A role the deployment defines with the type review may run before the implementer, as the
// project's default steps `critic implementer` run it. Its step reads no pull request, because
// the implementer opens the first, so its launch names no review commits. A review role's step
// after the implementer launches on its task pull request's head and that pull request's base, and
// with none recorded it is refused, as the built-in reviewer is: that step reviews what the
// implementer opened.
func TestADeploymentReviewRoleBeforeTheImplementerLaunchesWithNoPullRequest(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name     string
		words    string
		role     claim.Role
		agent    claim.Agent
		after    bool
		prepared bool
		refused  bool
	}{
		{name: "a critic before the implementer", words: "critic implementer", role: "critic", agent: "critic"},
		{name: "the built-in reviewer with no pull request", words: "critic implementer", role: claim.RoleReviewer, agent: "reviewer", refused: true},
		{name: "a critic after the implementer", words: "implementer critic", role: "critic", agent: "critic", after: true, prepared: true},
		{name: "a critic after the implementer with no pull request", words: "implementer critic", role: "critic", agent: "critic", after: true, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			cfg := config.Config{Roles: []config.Role{{Name: "critic", Type: planwords.TypeReview}}}
			steps, err := planwords.ParseSteps(tc.words)
			if err != nil {
				t.Fatal(err)
			}
			issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
				Project: "CAPTURE", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
				Steps: config.DesignGateOff.Steps(), DefaultSteps: steps, Deployment: cfg.Deployment()}, quietLogger())
			factCtx := engine.OpenFact(ctx)
			if err := store.Transact(factCtx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
					return err
				}
				return engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatalf("start the default steps %q: %v", tc.words, err)
			}
			if tc.after {
				// The implementer's step has passed, and where prepared its pull request is recorded on the task's branch.
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := records.AssignTaskBranch(ctx, tx, key, 1, "default"); err != nil {
						return err
					}
					if err := records.MoveTask(ctx, tx, key, 1, "default", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
						return err
					}
					if !tc.prepared {
						return nil
					}
					return records.PutPullRequest(ctx, tx, openOn(86, "legion/"+key, head))
				}); err != nil {
					t.Fatalf("move the task to the critic after the implementer: %v", err)
				}
			} else {
				if starts := roleStartRows(t, pool, key, "critic"); len(starts) != 1 {
					t.Fatalf("the critic's start rows = %+v, want the one the first phase wrote", starts)
				}
				if starts := roleStartRows(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
					t.Fatalf("the implementer's start rows = %+v, want none before the critic passes", starts)
				}
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				recorded, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				if recorded == nil {
					return fmt.Errorf("no record of %s", key)
				}
				if step, running := recorded.StepOfClaimAgent("critic"); !running || step.Role != "critic" || step.Task != "default" {
					return fmt.Errorf("the critic's running step = %+v, %t; want the critic's step of task default", step, running)
				}
				return nil
			}); err != nil {
				t.Fatalf("the default plan: %v", err)
			}

			w := readRuntime(pool, reviewCommitsServer(t, head, base), quietLogger())
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			builder := specs{
				project: "capture", prompts: composer, appOwners: noAppOwners,
				reviewCommits: w.reviewCommits,
				roleOf:        cfg.RoleOf, reviewsRecordedHead: cfg.Deployment().ReviewsRecordedHead,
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
					t.Fatalf("%s's launch = %q..%q, %v; want a refusal naming the missing pull request", tc.name,
						spec.ReviewBase, spec.ReviewHead, err)
				}
				return
			}
			wantHead, wantBase := "", ""
			if tc.prepared {
				wantHead, wantBase = head, base
			}
			if err != nil || spec.ReviewHead != wantHead || spec.ReviewBase != wantBase {
				t.Fatalf("the critic's launch reviews %q..%q, %v; want %q..%q", spec.ReviewBase, spec.ReviewHead, err, wantBase, wantHead)
			}
		})
	}
}
