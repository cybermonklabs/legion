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
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type launchWant struct {
	refused, head, commits bool
}

// A preliminary review can run headless; a review after implementation on a merging task needs
// its pull request.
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
		between, legacyType  bool
		reviewer, failedRead bool
		first, then          launchWant
	}{
		{name: "a plan critic before the implementer", planned: planwords.TypeReview, first: headless},
		{name: "a plan critic after the implementer without a pull request", planned: planwords.TypeReview, after: true, first: refused},
		{name: "a plan critic between implementation steps without a pull request", planned: planwords.TypeReview, after: true, between: true, first: refused},
		{name: "a plan critic after implementation with a legacy run type", planned: planwords.TypeReview, after: true, legacyType: true, first: refused},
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
			words := "critic implementer"
			if tc.after {
				words = "implementer critic"
			}
			if tc.between {
				words += " implementer"
			}
			issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
				Project: "CAPTURE", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			// The built-in reviewer cases launch a different claim from the one this plan starts.
			critic := tc.planned
			if critic == "" {
				critic = planwords.TypeReview
			}
			criticToken, err := claim.NewToken("capture", key, "critic")
			if err != nil {
				t.Fatal(err)
			}
			engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
				Steps: config.DesignGateOff.Steps(), Deployment: config.Config{}.Deployment()}, quietLogger(), workflowtest.Core)
			factCtx := engine.OpenFact(ctx)
			if err := store.TransactScoped(factCtx, pool, "the first phase's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				if err := putCriticLaunchPlan(ctx, tx, records, key, words, 1, critic); err != nil {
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
			startCritic := func(ctx context.Context, tx pgx.Tx, task record.TaskID, typ planwords.Type, entry int64) (record.Run, error) {
				at := time.Now().UTC()
				return records.StartRun(ctx, tx, task, place, record.RunStart{
					Claim: criticToken, StartedAt: at, Entry: record.RunEntry{Entry: entry},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()),
							Task: task.String(), Step: position, Kind: record.PlaceStep, Role: "critic",
							Type: string(typ), Agent: string(criticToken), Generation: 1, StartedAt: &at}
					},
				})
			}
			var firstRun record.Run
			pr := openOn(86, "", head)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, key, 1, "default")
				if tc.after {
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
				}
				if tc.prepared {
					branch, err := records.AssignTaskBranch(ctx, tx, task)
					if err != nil {
						return err
					}
					pr.Branch = branch
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						return err
					}
				}
				if tc.after {
					var err error
					runType := critic
					if tc.legacyType {
						runType = ""
					}
					firstRun, err = startCritic(ctx, tx, task, runType, 1)
					return err
				}
				return nil
			}); err != nil {
				t.Fatalf("prepare the critic's step and pull request: %v", err)
			}
			w := readRuntime(pool, reviewBasesServer(t, base, pr), quietLogger())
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
			role, token := claim.Role("critic"), criticToken
			if tc.reviewer {
				role = claim.RoleReviewer
				token, err = claim.NewToken("capture", key, role)
				if err != nil {
					t.Fatal(err)
				}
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
				task := firstRun.Ref.Task()
				if err := records.StopTask(ctx, tx, task, "replace the role's type before its next launch"); err != nil {
					return err
				}
				if _, ended, err := records.EndRun(ctx, tx, firstRun.Ref, ""); err != nil {
					return err
				} else if !ended {
					return fmt.Errorf("the critic's first run was not open when the task stopped")
				}
				if err := putCriticLaunchPlan(ctx, tx, records, key, words, 2, tc.next); err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
					return err
				}
				_, err := startCritic(ctx, tx, task, tc.next, firstRun.Entry.Entry+1)
				return err
			}); err != nil {
				t.Fatalf("replace the plan's role while the task is stopped: %v", err)
			}
			launch(tc.next, tc.then)
		})
	}
}

func putCriticLaunchPlan(ctx context.Context, tx pgx.Tx, records *record.Postgres, key, words string, version int, criticType planwords.Type) error {
	steps, err := planwords.ParseSteps(words)
	if err != nil {
		return err
	}
	owner, err := claim.NewToken("capture", key, claim.RoleArchitect)
	if err != nil {
		return err
	}
	v := record.PlanVersion{Issue: key, Generation: 1, Version: version, Source: record.PlanSourceOwner,
		ArtifactID: "plan-artifact", GivenBy: owner, GivenAt: time.Now().UTC()}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "default", PlanVersion: version,
		BlockText: "Critique and implement the widget.", State: record.TaskWaiting}
	types := map[string]planwords.Type{"critic": criticType, "implementer": planwords.TypeImplementation}
	planned := make([]record.PlanStep, len(steps))
	for i, step := range steps {
		planned[i] = record.PlanStep{Issue: key, Generation: 1, Task: task.Task, Position: i + 1,
			Role: step.Role, Type: types[step.Role], AgentKey: step.Key}
	}
	if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, planned)); err != nil {
		return err
	}
	return records.PutPlanRoles(ctx, tx, key, 1, version, []record.PlanRole{{Issue: key, Generation: 1,
		PlanVersion: version, Role: "critic", Type: criticType, Prompt: "# Critic"}})
}
