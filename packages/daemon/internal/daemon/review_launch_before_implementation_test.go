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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// launchWant is what one launch of a review-role test is due: refused for the missing pull request,
// or launched told the recorded head and base or neither, with its spec's commit policy.
type launchWant struct {
	refused, head, commits bool
}

// Before the implementer opens a pull request there is no recorded head to give a review role the
// issue's plan defines. After that step, a missing pull request is an error rather than a headless
// review. The built-in reviewer is refused a launch with no pull request in every state, and a role
// of any other type launches told no head and commits in its phase.
func TestAReviewRoleBeforeTheImplementerLaunchesWithNoPullRequest(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	unread := errors.New("the plan-role store did not answer")
	refused := launchWant{refused: true}
	headless := launchWant{}
	toldHead := launchWant{head: true}
	writer := launchWant{commits: true}
	for _, tc := range []struct {
		name                 string
		planned, next        planwords.Type
		after, prepared      bool
		reviewer, failedRead bool
		// first is what the first launch is due, and then what the launch after the plan's next
		// version is due, where next names one.
		first, then launchWant
	}{
		{name: "a plan critic before the implementer", planned: planwords.TypeReview, first: headless},
		{name: "a plan critic after the implementer without a pull request", planned: planwords.TypeReview, after: true, first: refused},
		{name: "a plan testing role after the implementer", planned: planwords.TypeTesting, after: true, first: writer},
		{name: "a plan critic before the implementer with a pull request", planned: planwords.TypeReview, prepared: true, first: toldHead},
		{name: "a plan critic after the implementer with a pull request", planned: planwords.TypeReview, after: true, prepared: true, first: toldHead},
		{name: "a plan review role becomes a testing role", planned: planwords.TypeReview, next: planwords.TypeTesting, after: true, first: refused, then: writer},
		{name: "a plan testing role becomes a review role", planned: planwords.TypeTesting, next: planwords.TypeReview, after: true, first: writer, then: refused},
		{name: "a failed plan-role read", planned: planwords.TypeReview, failedRead: true},
		{name: "the built-in reviewer before the implementer", reviewer: true, first: refused},
		{name: "the built-in reviewer after the implementer", reviewer: true, after: true, first: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			cfg := config.Config{}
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
			owner, err := claim.NewToken("capture", key, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			// The owner's plan names the critic beside the implementer and defines it, of its planned
			// type, of type review for the built-in reviewer's cases; the project's default steps
			// name Legion's roles alone, so the run starts on this plan.
			critic := tc.planned
			if critic == "" {
				critic = planwords.TypeReview
			}
			types := map[string]planwords.Type{"critic": critic, "implementer": planwords.TypeImplementation}
			planned := make([]record.PlanStep, len(steps))
			for i, step := range steps {
				planned[i] = record.PlanStep{Issue: key, Generation: 1, Task: "default", Position: i + 1, Role: step.Role, Type: types[step.Role], AgentKey: step.Key}
			}
			engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
				Steps: config.DesignGateOff.Steps(), Deployment: cfg.Deployment()}, quietLogger(), workflowtest.Core)
			factCtx := engine.OpenFact(ctx)
			if err := store.TransactScoped(factCtx, pool, "the first phase's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
					ArtifactID: "plan-artifact", GivenBy: owner, GivenAt: time.Now().UTC()}
				task := record.PlanTask{Issue: key, Generation: 1, Task: "default", PlanVersion: 1, BlockText: "Critique and implement the widget.", State: record.TaskWaiting}
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, planned)); err != nil {
					return err
				}
				if err := records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{{Issue: key, Generation: 1, PlanVersion: 1, Role: "critic", Type: critic, Prompt: "# Critic"}}); err != nil {
					return err
				}
				if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
					return err
				}
				return engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatalf("start the steps %q: %v", words, err)
			}
			position := 1
			if tc.after {
				position = 2
			}
			place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
			startCritic := func(ctx context.Context, tx pgx.Tx, task record.TaskID, typ planwords.Type) error {
				token, err := claim.NewToken("capture", key, "critic")
				if err != nil {
					return err
				}
				at := time.Now().UTC()
				_, err = records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()),
							Task: "default", Step: position, Kind: record.PlaceStep, Role: "critic",
							Type: string(typ), Agent: string(token), Generation: 1, StartedAt: &at}
					}})
				return err
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.after {
					task := storedTaskID(t, tx, records, key, 1, "default")
					// The implementer's step passed at the pull request's head: a run that takes task
					// attestations records that pass on the way to the critic's step
					// (record.Store.PassStep), as the daemon's pass of the step does.
					stored, err := records.Plan(ctx, tx, key, 1)
					if err != nil {
						return err
					}
					if stored.TaskAttestations {
						if err := records.PassStep(ctx, tx, key, 1, "default", head, true); err != nil {
							return err
						}
					}
					if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
						return err
					}
					runs, err := records.OpenRuns(ctx, tx, []string{key})
					if err != nil {
						return err
					}
					for _, run := range runs {
						if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
							return err
						}
					}
					if err := startCritic(ctx, tx, task, critic); err != nil {
						return err
					}
				}
				if tc.prepared {
					// The open review run takes the pull request of its branch on this write.
					return records.PutPullRequest(ctx, tx, openOn(86, claim.IssueBranch(key), head))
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
				reviewCommits: w.reviewCommits,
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
			launch := func(typ planwords.Type, want launchWant) {
				t.Helper()
				reads = 0
				spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: token, Project: "capture", Tree: key, Issue: key, Role: role})
				if tc.failedRead {
					if !errors.Is(err, unread) {
						t.Fatalf("the failed plan-role read gave %v, want %v", err, unread)
					}
					return
				}
				if want.refused {
					if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || !strings.Contains(err.Error(), "no pull request is recorded for "+key) {
						t.Fatalf("the %s launch = %q..%q, %v; want a refusal naming the missing pull request", typ, spec.ReviewBase, spec.ReviewHead, err)
					}
					return
				}
				wantHead, wantBase := "", ""
				if want.head {
					wantHead, wantBase = head, base
				}
				if err != nil || spec.ReviewHead != wantHead || spec.ReviewBase != wantBase {
					t.Fatalf("the %s launch reviews %q..%q, %v; want %q..%q", typ, spec.ReviewBase, spec.ReviewHead, err, wantBase, wantHead)
				}
				if !spec.PhaseCommits.Known || spec.PhaseCommits.Commits != want.commits {
					t.Fatalf("the %s launch's commit policy = %+v, want commits=%t", typ, spec.PhaseCommits, want.commits)
				}
				if tc.planned != "" && (!spec.PlanRole || reads != 1) {
					t.Fatalf("the plan's role launched with PlanRole=%t after %d reads, want true after one read", spec.PlanRole, reads)
				}
			}
			launch(tc.planned, tc.first)
			if tc.next == "" {
				return
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, key, 1, "default")
				runs, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range runs {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if err := records.StopTask(ctx, tx, task, "replace the role's type before its next launch"); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, Source: record.PlanSourceOwner,
					ArtifactID: "plan-artifact", GivenBy: owner, GivenAt: time.Now().UTC()}
				// A new version gives the task again; the writer keeps its stopped state.
				taskRow := record.PlanTask{Issue: key, Generation: 1, Task: "default", PlanVersion: version.Version,
					BlockText: "Critique and implement the widget.", State: record.TaskWaiting}
				planned[position-1].Type = tc.next
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{taskRow}, record.NameAgents(nil, nil, nil, planned)); err != nil {
					return err
				}
				if err := records.PutPlanRoles(ctx, tx, key, 1, version.Version, []record.PlanRole{{Issue: key, Generation: 1, PlanVersion: version.Version,
					Role: "critic", Type: tc.next, Prompt: "# Critic"}}); err != nil {
					return err
				}
				if err := recordtest.PutTasks(ctx, tx, records, version.GivenAt, []record.PlanTask{{Issue: key, Generation: 1,
					Task: "default", State: record.TaskRunning, Place: place}}); err != nil {
					return err
				}
				return startCritic(ctx, tx, task, tc.next)
			}); err != nil {
				t.Fatal(fmt.Errorf("replace the plan's role while no task runs: %w", err))
			}
			launch(tc.next, tc.then)
		})
	}
}
