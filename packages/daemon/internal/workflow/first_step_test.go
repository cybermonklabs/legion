package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// todaysStoredSteps is the steps of a project that names no default_steps, as the walk stores
// them (stepsOfTask): today's line up to the owner's acceptance, each with the type of its role,
// the tester before the reviewer.
var todaysStoredSteps = []string{"planner/planning", "implementer/implementation", "tester/testing", "reviewer/review", "acceptance:owner/review"}

// engineRunningByDefault is returnEngine for a project whose default_steps are words
// (config.Project.RunsByDefault, which the daemon wires as Config.DefaultSteps).
func engineRunningByDefault(t *testing.T, words ...string) *Engine {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatal(err)
	}
	engine := returnEngine()
	engine.cfg.DefaultSteps = steps
	return engine
}

func TestDefaultRowsRunTheOpenedPullRequestWithoutImplementation(t *testing.T) {
	t.Parallel()
	pr := plan.MustParsePullRequest("acme/widgets#41")
	engine := engineRunningByDefault(t, "planner", "implementer", "reviewer", "acceptance:owner")
	for _, tc := range []struct {
		name   string
		opened plan.PullRequest
		roles  []string
	}{
		{"opened for a pull request", pr, []string{"planner", "reviewer", "acceptance"}},
		{"ordinary issue", plan.PullRequest{}, []string{"planner", "implementer", "reviewer", "acceptance"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, tasks, steps := engine.defaultRows(record.Issue{Key: "LEGION-208", Generation: 1, OpenedFor: tc.opened}, nil, nil, record.NameClaims{})
			var roles []string
			for _, step := range steps {
				roles = append(roles, step.Role)
			}
			if len(tasks) != 1 || tasks[0].PullRequest != tc.opened || !reflect.DeepEqual(roles, tc.roles) {
				t.Fatalf("default tasks = %+v, roles = %v; want pull request %s and roles %v", tasks, roles, tc.opened, tc.roles)
			}
		})
	}
}

func TestAnOwnerCanRunOrdinaryWorkOnAnOpenedForIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	root.OpenedFor = plan.MustParsePullRequest(root.GitHubRepo + "#41")
	seedIssue(t, pool, root)
	task := givenTask(t, "Implement another change.", "implementer", "reviewer", "acceptance:owner")
	mustTake(t, "the owner's plan", applyFactsRaw(t, pool, engine)("ordinary-plan", ownersPlan(t, root.Key, root.Generation, 1, task)))
	firstStepRaw(t, pool, engine, root.Key)
	if rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindIssueBranch)); len(rows) != 1 {
		t.Fatalf("ordinary work queued %d issue branch writes, want one", len(rows))
	}
	if rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskPullRequestRead)); len(rows) != 0 {
		t.Fatalf("ordinary work queued bindings: %+v", rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("ordinary work started %d implementers, want one", len(starts))
	}
}

func TestFirstStepChecksTheHolderOfAnImportedPullRequest(t *testing.T) {
	t.Parallel()
	const holder, incoming = "LEGION-209", "LEGION-210"
	const heldPull = "sjawhar/legion#84"
	for _, tc := range []struct {
		name     string
		pull     string
		waiting  bool
		passOver bool
	}{
		{name: "authored_holder", pull: heldPull},
		{name: "generation_zero_holder", pull: heldPull, waiting: true},
		{name: "before_passing_over_a_plan", pull: heldPull, passOver: true},
		{name: "different_pull_request", pull: "sjawhar/legion#85"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := attestationPool(t)
			engine := engineRunningByDefault(t, "implementer", "reviewer", "acceptance:owner")
			root := stepRoot(t, pool, phase.Admitted)
			apply := applyFactsRaw(t, pool, engine)
			var heldGeneration uint64
			if !tc.waiting {
				recordedAt(t, pool, holder, root.Key)
				heldGeneration = 1
			}
			task := givenTask(t, "Review the existing pull request.", "reviewer")
			task.ID, task.PullRequest = "holder", plan.MustParsePullRequest(heldPull)
			mustTake(t, "the first issue's plan", apply(planID(holder, heldGeneration, 1), ownersPlan(t, holder, heldGeneration, 1, task)))
			held := planStandingOf(t, pool, engine, holder, heldGeneration)
			if got := held.task(t); got.Task != "holder" || got.PullRequest.String() != heldPull {
				t.Fatalf("the holder's task = %+v, want holder for %s", got, heldPull)
			}

			if tc.passOver {
				// A plan given before the draw would normally be deleted when the default steps win.
				pending := ownersPlan(t, incoming, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
				pending.Plan.ArtifactID = "29507f73-eda9-4a00-b220-39e0e0a2f803"
				mustTake(t, "the imported issue's waiting plan", apply("incoming-waiting-plan", pending))
			}
			recordedAt(t, pool, incoming, root.Key)
			issue := issueOf(t, pool, engine, incoming)
			issue.OpenedFor = plan.MustParsePullRequest(tc.pull)
			seedIssue(t, pool, issue)
			if tc.passOver {
				drawnInto(t, pool, incoming, "planning", "b", "default")
			}
			pending := planStandingOf(t, pool, engine, incoming, 0).plan
			if tc.passOver && pending == nil {
				t.Fatal("the imported issue's waiting plan was not stored before the offer")
			}

			firstStepRaw(t, pool, engine, incoming)

			if tc.pull == heldPull {
				if got := planStandingOf(t, pool, engine, incoming, 0).plan; !reflect.DeepEqual(got, pending) {
					t.Fatalf("the refusal changed the waiting plan: got %+v, want %+v", got, pending)
				}
				assertFirstPlanDidNotStart(t, pool, engine, issue)
				assertOnePullRequestHolderNotice(t, pool, incoming, heldPull, holder+"/holder")
				noticeKind := string(record.OutboxKindNotice)
				notices := len(issueOutboxOf(t, pool, incoming, noticeKind))

				// A later admission pass offers the same still-admitted issue again.
				firstStepRaw(t, pool, engine, incoming)
				assertFirstPlanDidNotStart(t, pool, engine, issue)
				if got := len(issueOutboxOf(t, pool, incoming, noticeKind)); got != notices {
					t.Fatalf("the next offer changed the notice count from %d to %d", notices, got)
				}
			} else {
				now := planStandingOf(t, pool, engine, incoming, issue.Generation)
				assertDefaultPlan(t, now.plan, incoming, issue.Generation, []string{"reviewer/review", "acceptance:owner/review"})
				if got := now.task(t).PullRequest.String(); got != tc.pull {
					t.Fatalf("default binds %s, want %s", got, tc.pull)
				}
				rows := issueOutboxOf(t, pool, incoming, string(record.OutboxKindTaskPullRequestRead))
				if len(rows) != 1 {
					t.Fatalf("the imported issue queued %d pull-request reads, want one", len(rows))
				}
				var payload record.TaskPullRequestRead
				if err := json.Unmarshal(rows[0].payload, &payload); err != nil {
					t.Fatal(err)
				}
				if payload.Repo != "sjawhar/legion" || payload.Number != 85 || payload.Task != "default" ||
					payload.Generation != issue.Generation || payload.PlanVersion != 0 {
					t.Fatalf("pull-request read = %+v, want %s for default at generation %d, version 0", payload, tc.pull, issue.Generation)
				}
				apply("binding-answer", intake.TaskPullRequestReadDone{
					Issue: incoming, PullRequestObservation: pullRequestObservation("sjawhar/legion", 85, record.PullRequestOpen, "deps/other"),
					Task: payload.Task, Generation: payload.Generation, PlanVersion: payload.PlanVersion,
				})
				stillOpen(t, pool, incoming, phase.Reviewing, "the binding")
				if starts := roleStartsOf(t, pool, incoming, claim.RoleReviewer); len(starts) != 1 {
					t.Fatalf("the imported issue queued %d reviewer starts, want one", len(starts))
				}
			}
			if got := planStandingOf(t, pool, engine, holder, heldGeneration); !reflect.DeepEqual(got.plan, held.plan) ||
				!reflect.DeepEqual(got.issue, held.issue) || !reflect.DeepEqual(got.versions, held.versions) {
				t.Fatalf("the first issue's standing changed: got %+v, want %+v", got, held)
			}
		})
	}
}

func TestFirstStepRefusesToCarryAPullRequestAnotherIssueNowHolds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	const child, holder, pull = "LEGION-209", "LEGION-210", "sjawhar/legion#84"
	recordedAt(t, pool, child, root.Key)
	task := givenTask(t, "Review the existing pull request.", "reviewer")
	task.PullRequest = plan.MustParsePullRequest(pull)
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the child's first plan", apply(planID(child, 1, 1), ownersPlan(t, child, 1, 1, task)))
	leaveAs(t, pool, engine, child, "backlog")
	past := planStandingOf(t, pool, engine, child, 1)
	if got := past.task(t); past.issue.Phase != phase.Done || got.State != record.TaskLeft || got.PullRequest.String() != pull {
		t.Fatalf("the parked child's phase = %s, task = %+v; want a left task for %s", past.issue.Phase, got, pull)
	}

	recordedAt(t, pool, holder, root.Key)
	task.ID = "holder"
	next := ownersPlan(t, holder, 1, 1, task)
	next.Plan.ArtifactID = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d83"
	mustTake(t, "another issue's plan while the child is out of the workflow", apply("current-holder-plan", next))
	held := planStandingOf(t, pool, engine, holder, 1)
	if got := held.task(t); got.Task != "holder" || got.PullRequest.String() != pull {
		t.Fatalf("the new holder's task = %+v, want holder for %s", got, pull)
	}

	onStored(t, pool, engine, child, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		fact := RecordedFact(issue)
		fact.Status, fact.Seq = "todo", fact.Seq+1
		return engine.ReenterChild(ctx, tx, issue, fact)
	})
	issue := issueOf(t, pool, engine, child)
	if issue.Generation != 2 || issue.Phase != phase.Admitted {
		t.Fatalf("%s after re-entry is generation %d at %s, want generation 2 at admitted", child, issue.Generation, issue.Phase)
	}

	firstStepRaw(t, pool, engine, child)

	assertFirstPlanDidNotStart(t, pool, engine, issue)
	assertOnePullRequestHolderNotice(t, pool, child, pull, holder+"/holder")
	if got := planStandingOf(t, pool, engine, child, 1).plan; !reflect.DeepEqual(got, past.plan) {
		t.Fatalf("refusing the carry changed the old plan: got %+v, want %+v", got, past.plan)
	}
	if got := planStandingOf(t, pool, engine, holder, 1).plan; !reflect.DeepEqual(got, held.plan) {
		t.Fatalf("refusing the carry changed the holder's plan: got %+v, want %+v", got, held.plan)
	}
}

func assertFirstPlanDidNotStart(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
	t.Helper()
	now := planStandingOf(t, pool, engine, issue.Key, issue.Generation)
	if now.plan != nil || len(now.versions) != 0 {
		t.Fatalf("%s at generation %d stored plan versions %v and plan %+v; want no plan or pull-request binding",
			issue.Key, issue.Generation, now.versions, now.plan)
	}
	if now.issue.Phase != phase.Admitted || now.issue.Hold != nil {
		t.Fatalf("%s stands at %s with hold %+v, want admitted with no hold", issue.Key, now.issue.Phase, now.issue.Hold)
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindTaskPullRequestRead, record.OutboxKindIssueBranch, record.OutboxKindPlanRecord} {
		if got := issueOutboxOf(t, pool, issue.Key, string(kind)); len(got) != 0 {
			t.Fatalf("%s queued %s rows %+v, want none", issue.Key, kind, got)
		}
	}
	if starts := superviseRowsOf(t, pool, issue.Key, "start"); len(starts) != 0 {
		t.Fatalf("%s queued starts %+v, want none", issue.Key, starts)
	}
}

func assertOnePullRequestHolderNotice(t *testing.T, pool *pgxpool.Pool, key, pull, holder string) {
	t.Helper()
	count := 0
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindNotice)) {
		var notice record.Notice
		if err := json.Unmarshal(row.payload, &notice); err != nil {
			t.Fatal(err)
		}
		if notice.Role == claim.RoleArchitect && strings.Contains(notice.Reason, pull) && strings.Contains(notice.Reason, holder) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%s received %d architect notices naming %s and its holder %s, want one", key, count, pull, holder)
	}
}

func TestALiveLegacyIssueKeepsItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	const legacy = "LEGION-209"
	for _, at := range []string{"registration", "binding"} {
		t.Run(at, func(t *testing.T) {
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			task := givenTask(t, "Review the dependency update.", "reviewer")
			task.ID, task.PullRequest = "incoming", plan.MustParsePullRequest(root.GitHubRepo+"#41")
			apply := applyFactsRaw(t, pool, engine)
			give := func() intake.Result {
				return apply("incoming-plan", ownersPlan(t, root.Key, root.Generation, 1, task))
			}
			if at == "binding" {
				mustTake(t, "registration before the legacy pull request is recorded", give())
				firstStepRaw(t, pool, engine, root.Key)
			}
			recordedAt(t, pool, legacy, root.Key)
			branch := claim.IssueBranch(legacy)
			seedPR(t, pool, record.PullRequest{Issue: legacy, Repo: root.GitHubRepo, Number: 41,
				Branch: branch, Base: "main", HeadSHA: "legacy-head", State: record.PullRequestOpen, Failing: []string{}})
			wantHolder := "belongs to issue " + plan.Quoted(legacy)
			if at == "registration" {
				assertPullRequestHolderRefusal(t, give(), task.ID, task.PullRequest, wantHolder)
				if got := planStandingOf(t, pool, engine, root.Key, root.Generation).plan; got != nil {
					t.Errorf("refused registration stored a plan: %+v", got)
				}
			} else {
				mustTake(t, "the binding read", apply("binding-answer", intake.TaskPullRequestReadDone{
					Issue: root.Key, PullRequestObservation: pullRequestObservation(root.GitHubRepo, 41, record.PullRequestOpen, branch),
					Generation: root.Generation, Task: task.ID, PlanVersion: 1,
				}))
				got := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t)
				if got.Branch != "" || got.PassedHead != "" {
					t.Errorf("the task took the legacy pull request: %+v", got)
				}
				if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
					t.Errorf("reviewer starts = %+v, want none", starts)
				}
				notices := noticesOfKind(t, pool, root.Key, "pull-request-missing")
				if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, wantHolder) {
					t.Errorf("notices = %+v, want one architect notice naming the legacy issue", notices)
				}
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.store.PullRequestByNumber(ctx, tx, root.GitHubRepo, 41)
				if err == nil && (pr == nil || pr.Issue != legacy || pr.Task != "" || pr.HeadSHA != "legacy-head") {
					t.Errorf("pull request = %+v, want the legacy issue's unchanged row", pr)
				}
				return err
			})
		})
	}
}

func TestExistingPullRequestCanBindAfterItsEarlierIssueReleasesIt(t *testing.T) {
	t.Parallel()
	const earlier, incoming = "LEGION-209", "LEGION-210"
	for _, scenario := range []string{"finished_native_task", "linked_only", "finished_waiting_plan"} {
		t.Run(scenario, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			apply := applyFactsRaw(t, pool, engine)
			pull := plan.MustParsePullRequest(root.GitHubRepo + "#41")
			branch := "deps/widgets"
			if scenario == "finished_waiting_plan" {
				waiting := givenTask(t, "Review the dependency update.", "reviewer")
				waiting.PullRequest = pull
				mustTake(t, "the earlier waiting plan", apply("waiting-plan", ownersPlan(t, earlier, 0, 1, waiting)))
			}
			recordedAt(t, pool, earlier, root.Key)
			if scenario == "finished_native_task" {
				native := givenTask(t, "Implement the widget.", "implementer", "reviewer")
				next := ownersPlan(t, earlier, 1, 1, native)
				next.Plan.ArtifactID = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d83"
				mustTake(t, "the earlier native task", apply("native-plan", next))
				id := planStandingOf(t, pool, engine, earlier, 1).task(t).ID
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					branch, err = engine.store.AssignTaskBranch(ctx, tx, id)
					return err
				})
			}
			if scenario != "finished_waiting_plan" {
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					if scenario == "linked_only" {
						if err := engine.store.ReplacePullRequestLinks(ctx, tx, earlier, []record.PullRequestLink{
							{Issue: earlier, Repo: root.GitHubRepo, Number: 41},
						}); err != nil {
							return err
						}
					}
					return engine.store.PutPullRequest(ctx, tx, record.PullRequest{Issue: earlier, Repo: root.GitHubRepo,
						Number: 41, Branch: branch, Base: "main", HeadSHA: "old-head", State: record.PullRequestOpen, Failing: []string{}})
				})
			}
			if scenario != "linked_only" {
				leaveAs(t, pool, engine, earlier, "backlog")
				if got := issueOf(t, pool, engine, earlier); got.Phase != phase.Done {
					t.Fatalf("the earlier issue stands at %s after parking, want done", got.Phase)
				}
			}
			recordedAt(t, pool, incoming, root.Key)
			task := givenTask(t, "Review the dependency update.", "reviewer")
			task.ID, task.PullRequest = "incoming", pull
			next := ownersPlan(t, incoming, 1, 1, task)
			next.Plan.ArtifactID = "29507f73-eda9-4a00-b220-39e0e0a2f803"
			mustTake(t, "registration after the earlier issue releases the pull request", apply("incoming-plan", next))
			firstStepRaw(t, pool, engine, incoming)
			if rows := issueOutboxOf(t, pool, incoming, string(record.OutboxKindTaskPullRequestRead)); len(rows) != 1 {
				t.Fatalf("binding reads = %+v, want one", rows)
			}

			read := pullRequestObservation(root.GitHubRepo, 41, record.PullRequestOpen, branch)
			apply("binding-answer", intake.TaskPullRequestReadDone{
				Issue: incoming, PullRequestObservation: read, Generation: 1, Task: task.ID, PlanVersion: 1,
			})

			if got := planStandingOf(t, pool, engine, incoming, 1).task(t); got.Branch != branch || got.PassedHead != "head-41" {
				t.Fatalf("task = %+v, want the pull request's branch %s at head-41", got, branch)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.store.PullRequestByNumber(ctx, tx, root.GitHubRepo, 41)
				if err == nil && (pr == nil || pr.Issue != incoming || pr.Task != task.ID) {
					t.Fatalf("pull request = %+v, want it routed to %s/%s", pr, incoming, task.ID)
				}
				return err
			})
			if got := roleStartsOf(t, pool, incoming, claim.RoleReviewer); len(got) != 1 {
				t.Fatalf("reviewer starts = %+v, want one", got)
			}
		})
	}
}

func TestAliasAuthoredPullRequestBindsAndRoutesUnderTheRecordedRepository(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	engine.cfg.RepositoryRenames = renamedLegion
	root := stepRoot(t, pool, phase.Admitted)
	const recorded, alias = "sjawhar/legion", "cybermonklabs/legion"
	if root.GitHubRepo != recorded {
		t.Fatalf("fixture issue repository = %s, want %s", root.GitHubRepo, recorded)
	}
	task := givenTask(t, "Review the dependency update.", "reviewer")
	task.PullRequest = plan.MustParsePullRequest(alias + "#41")
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the alias-authored plan", apply("alias-plan", ownersPlan(t, root.Key, root.Generation, 1, task)))
	firstStepRaw(t, pool, engine, root.Key)
	read := pullRequestObservation(alias, 41, record.PullRequestOpen, "deps/widgets")
	apply("binding-answer", intake.TaskPullRequestReadDone{
		Issue: root.Key, PullRequestObservation: read, Generation: root.Generation, Task: task.ID, PlanVersion: 1,
	})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := engine.store.PullRequestByNumber(ctx, tx, recorded, 41)
		if err != nil {
			return err
		}
		if pr == nil || pr.Task != task.ID || pr.Issue != root.Key {
			t.Fatalf("canonical pull request row = %+v, want it routed to %s/%s", pr, root.Key, task.ID)
		}
		merged := record.PullRequest{Issue: root.Key, Repo: recorded, Number: 42}
		return engine.queueOtherTaskCloses(ctx, tx, merged, root)
	})
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 {
		t.Fatalf("reviewer starts = %+v, want one", starts)
	}
	if rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskPullRequestsClose)); len(rows) != 0 {
		t.Fatalf("closing another task queued close rows for the imported pull request: %+v", rows)
	}
}

const foreignPullIssue = "OTHER-208"

func seedForeignPullIssue(t *testing.T, pool *pgxpool.Pool, repo string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: foreignPullIssue, Tree: foreignPullIssue, Project: "OTHER", Repo: repo,
		GitHubRepo: repo, DefaultBranch: "main", Title: "Foreign project's issue", Phase: phase.Admitted, Generation: 1,
		Status: "in_progress", Rank: "U"}, phase.Admitted)
}

func TestExistingPullRequestReservationsStayWithinTheProject(t *testing.T) {
	t.Parallel()
	for _, hasRow := range []bool{false, true} {
		name := "unbound_foreign_plan"
		if hasRow {
			name = "foreign_pull_request_row"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			engine.cfg.Project = root.Project
			engine.store = projectScope{Store: engine.store, project: root.Project}
			pull := plan.MustParsePullRequest(root.GitHubRepo + "#41")
			seedForeignPullIssue(t, pool, root.GitHubRepo)
			owner, err := claim.NewToken("other", foreignPullIssue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			const foreignTask = "foreign-task"
			records := record.NewStore()
			seedRecord(t, pool, func(tx pgx.Tx) error {
				version := record.PlanVersion{Issue: foreignPullIssue, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
					ArtifactID: planArtifact, GivenAt: stepClock, GivenBy: owner}
				task := record.PlanTask{Issue: foreignPullIssue, Generation: 1, PlanVersion: 1, Task: foreignTask,
					State: record.TaskWaiting, BlockText: "Review the dependency update.", PullRequest: pull}
				step := record.PlanStep{Issue: foreignPullIssue, Generation: 1, Task: foreignTask,
					Position: 1, Role: "reviewer", Type: plan.TypeReview}
				if err := records.PutPlan(t.Context(), tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
					return err
				}
				if !hasRow {
					return nil
				}
				return records.PutPullRequest(t.Context(), tx, record.PullRequest{Issue: foreignPullIssue, Repo: root.GitHubRepo,
					Number: 41, Branch: "deps/foreign", Base: "main", HeadSHA: "foreign-head", State: record.PullRequestOpen, Failing: []string{}})
			})
			task := givenTask(t, "Review the dependency update.", "reviewer")
			task.PullRequest = pull
			result := applyFactsRaw(t, pool, engine)("local-plan", ownersPlan(t, root.Key, root.Generation, 1, task))
			if !hasRow {
				mustTake(t, "registration despite another project's unbound plan", result)
				return
			}
			if got := result.Refusal; got == nil || got.Code != "PLAN_REFUSED" || len(got.Reasons) != 1 ||
				got.Reasons[0].Task != task.ID || !strings.Contains(got.Reasons[0].Reason, "another project") ||
				strings.Contains(got.Reasons[0].Reason, foreignTask) || strings.Contains(got.Reasons[0].Reason, foreignPullIssue) {
				t.Fatalf("registration refusal = %+v; want a storage conflict without another project's issue or task", got)
			}
			if got := planStandingOf(t, pool, engine, root.Key, root.Generation).plan; got != nil {
				t.Fatalf("the refused registration stored %+v", got)
			}
		})
	}
}

// pullRequestAfterMiss commits another project's observation after the binder has read no row.
type pullRequestAfterMiss struct {
	record.Store
	after func()
}

func (s *pullRequestAfterMiss) PullRequestByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	pr, err := s.Store.PullRequestByNumber(ctx, tx, repo, number)
	if err == nil && pr == nil && number == 41 && s.after != nil {
		after := s.after
		s.after = nil
		after()
	}
	return pr, err
}

func seedEarlierPullRequestSlot(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) time.Time {
	t.Helper()
	before := issueRecord(t, pool, issue.Key).MovedAt
	engine.cfg.Clock = func() time.Time { return before.Add(time.Minute) }
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().BindSlot(t.Context(), tx, issue.Key, record.SlotBinding{
			Tree: issue.Tree, Generation: issue.Generation, Task: task, PullRequest: 42,
			ReviewEntry: 1, Head: "head", ApprovedAt: stepClock,
		})
	})
	return before
}

func TestTheUsualPullRequestWriterClearsTheSlotForADifferentRepository(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted) // #42 in the issue's repository holds the slot.
	seedEarlierPullRequestSlot(t, pool, engine, root, "default")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		// The new linked pull request has the same number, but not the same repository.
		return engine.putPullRequest(ctx, tx, record.PullRequest{Issue: root.Key, Repo: "acme/deps",
			Number: 42, Branch: "deps/widgets", Base: "main", HeadSHA: "linked-head",
			State: record.PullRequestOpen, Failing: []string{}})
	})
	issue := issueRecord(t, pool, root.Key)
	if issue.SlotBinding != nil || !issue.MovedAt.Equal(engine.now()) {
		t.Fatalf("new pull request left slot %+v and movement at %s; want no slot binding and movement at %s",
			issue.SlotBinding, issue.MovedAt, engine.now())
	}
}

func TestTaskPullRequestBindingDoesNotOverwriteAnotherProjectsConcurrentRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	engine.cfg.Project = root.Project
	engine.store = projectScope{Store: engine.store, project: root.Project}
	seedForeignPullIssue(t, pool, root.GitHubRepo)
	task := givenTask(t, "Review the dependency update.", "reviewer")
	task.PullRequest = plan.MustParsePullRequest(root.GitHubRepo + "#41")
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the local plan", apply("local-plan", ownersPlan(t, root.Key, root.Generation, 1, task)))
	firstStepRaw(t, pool, engine, root.Key)
	before := seedEarlierPullRequestSlot(t, pool, engine, root, task.ID)
	seeded := false
	engine.store = &pullRequestAfterMiss{Store: engine.store, after: func() {
		seedPR(t, pool, record.PullRequest{Issue: foreignPullIssue, Repo: root.GitHubRepo,
			Number: 41, Branch: "deps/foreign", Base: "main", HeadSHA: "foreign-head", State: record.PullRequestOpen, Failing: []string{}})
		seeded = true
	}}
	read := pullRequestObservation(root.GitHubRepo, 41, record.PullRequestOpen, "deps/local")
	apply("binding-answer", intake.TaskPullRequestReadDone{
		Issue: root.Key, PullRequestObservation: read, Generation: root.Generation, Task: task.ID, PlanVersion: 1,
	})
	if !seeded {
		t.Fatal("control did not commit another project's pull request between the read and write")
	}
	if got := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); got.Branch != "" || got.PassedHead != "" {
		t.Errorf("local task took another project's pull request: %+v", got)
	}
	if issue := issueRecord(t, pool, root.Key); issue.SlotBinding == nil || issue.SlotBinding.PullRequest != 42 || !issue.MovedAt.Equal(before) {
		t.Errorf("rejected insert changed the issue: slot = %+v, moved at %s (was %s)", issue.SlotBinding, issue.MovedAt, before)
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := record.NewStore().PullRequestByNumber(ctx, tx, root.GitHubRepo, 41)
		if err == nil && (pr == nil || pr.Issue != foreignPullIssue || pr.Branch != "deps/foreign" || pr.HeadSHA != "foreign-head") {
			t.Errorf("the foreign pull request changed: %+v", pr)
		}
		return err
	})
	notices := noticesOfKind(t, pool, root.Key, "pull-request-missing")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, "another project") ||
		strings.Contains(notices[0].Reason, foreignPullIssue) {
		t.Errorf("notices = %+v, want one storage conflict without another project's issue", notices)
	}
}

func TestAnExistingPullRequestIsReadBeforeItsFirstStep(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"open", "closed", "merged"} {
		t.Run(name, func(t *testing.T) {
			pool := attestationPool(t)
			engine := returnEngine()
			engine.cfg.WorkspaceDir = func(name string, _ ghrepo.Repository) string { return "/copies/" + name }
			root := stepRoot(t, pool, phase.Admitted)
			opened := plan.MustParsePullRequest(root.GitHubRepo + "#41")
			task := givenTask(t, "Review the dependency bump.", "reviewer", "acceptance:owner")
			task.PullRequest = opened
			planGiven := ownersPlan(t, root.Key, root.Generation, 1, task)
			apply := applyFactsRaw(t, pool, engine)
			mustTake(t, "the owner's plan", apply("owner-plan", planGiven))
			firstStepRaw(t, pool, engine, root.Key)
			rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskPullRequestRead))
			if len(rows) != 1 {
				t.Fatalf("binding reads = %+v, want one", rows)
			}
			var payload record.TaskPullRequestRead
			if err := json.Unmarshal(rows[0].payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Repo != root.GitHubRepo || payload.Number != 41 || payload.Task != task.ID {
				t.Fatalf("binding read = %+v, want %s for %s", payload, opened, task.ID)
			}
			noBranchWrites := func() {
				t.Helper()
				for _, kind := range []record.OutboxKind{record.OutboxKindIssueBranch, record.OutboxKindTaskBranch, record.OutboxKindTaskPullRequestsClose} {
					if got := issueOutboxOf(t, pool, root.Key, string(kind)); len(got) != 0 {
						t.Fatalf("unexpected %s rows: %+v", kind, got)
					}
				}
			}
			noBranchWrites()
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
				t.Fatalf("reviewer started before GitHub answered: %+v", starts)
			}
			if name == "closed" {
				// No step starts on this observation, so movement and slot invalidation
				// must come from publishing the new row.
				seedEarlierPullRequestSlot(t, pool, engine, root, task.ID)
			}
			read := pullRequestObservation(payload.Repo, 41, record.PullRequestState(name), "deps/widgets")
			apply("binding-answer", intake.TaskPullRequestReadDone{Issue: root.Key, PullRequestObservation: read,
				Generation: payload.Generation, Task: payload.Task, PlanVersion: payload.PlanVersion})
			noBranchWrites()
			stored := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t)
			starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if name != "open" {
				if name == "closed" {
					issue := issueRecord(t, pool, root.Key)
					if issue.SlotBinding != nil || !issue.MovedAt.Equal(engine.now()) {
						t.Errorf("new pull request left slot %+v and movement at %s; want no slot binding and movement at %s",
							issue.SlotBinding, issue.MovedAt, engine.now())
					}
				}
				if len(starts) != 0 || stored.State != record.TaskWaiting || stored.Branch != "deps/widgets" {
					t.Fatalf("%s answer: task = %+v, starts = %+v; want bound waiting task", name, stored, starts)
				}
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					pr, err := engine.store.PullRequestRowOfTask(ctx, tx, stored.ID)
					if err == nil && (pr == nil || pr.State != read.State) {
						t.Fatalf("bound pull request = %+v; want state %s", pr, read.State)
					}
					return err
				})
				var told bool
				for _, row := range issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice)) {
					var notice record.Notice
					if err := json.Unmarshal(row.payload, &notice); err != nil {
						t.Fatal(err)
					}
					told = told || notice.Role == claim.RoleArchitect && strings.Contains(notice.Reason, opened.String()) && strings.Contains(notice.Reason, name)
				}
				if !told {
					t.Fatalf("%s answer did not tell the owner why %s could not start", name, opened)
				}
				return
			}
			if stored.Branch != "deps/widgets" || stored.PassedHead != "head-41" || len(starts) != 1 {
				t.Fatalf("bound task = %+v, starts = %+v", stored, starts)
			}
			if !planStandingOf(t, pool, engine, root.Key, root.Generation).plan.TaskAttestations {
				t.Fatal("the imported pull request started without its attestation gate")
			}
			if got := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.PlanAttesters()[task.ID]; !reflect.DeepEqual(got, []record.PlanAttester{{Task: task.ID, Place: 1}}) {
				t.Fatalf("required attesters = %+v, want the task's first step", got)
			}
			start := starts[0]
			if start.Branch != "legion/LEGION-208.a" ||
				!strings.Contains(start.Task, "Working copy: branch deps/widgets, directory /copies/LEGION-208.a.") ||
				!strings.Contains(start.Task, "`legion working-copy --branch legion/LEGION-208.a --ref deps/widgets`") ||
				!strings.Contains(start.Task, "Existing pull request work.") || !strings.Contains(start.Task, "Pull request: "+opened.String()) {
				t.Fatalf("reviewer's start does not name the imported pull request and its copy: %+v", start)
			}
			replacement := givenTask(t, "Implement another change.", "implementer", "reviewer", "acceptance:owner")
			replacement.ID = "b"
			result := apply("remove-bound-task", ownersPlan(t, root.Key, root.Generation, 2, replacement))
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !result.Unspent ||
				!strings.Contains(result.Refusal.Message, "task a has implementation work (the branch deps/widgets, pull request #41") {
				t.Fatalf("removing the bound task = %+v (refusal %+v), want an unspent refusal naming its branch and pull request", result, result.Refusal)
			}
			if got := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); !reflect.DeepEqual(got, stored) {
				t.Fatalf("bound task after the refusal = %+v, want unchanged %+v", got, stored)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.store.PullRequestRowOfTask(ctx, tx, stored.ID)
				if err != nil {
					return err
				}
				if pr == nil || pr.Number != 41 || pr.Task != task.ID || pr.HeadSHA != "head-41" || pr.State != record.PullRequestOpen {
					t.Fatalf("the task's pull request = %+v", pr)
				}
				var repo string
				var number int
				if err := tx.QueryRow(ctx, `select pr_repo, pr_number from step_starts
					where issue = $1 and generation = $2 and task = $3 and kind = 'step' and place = 1`,
					root.Key, int64(root.Generation), task.ID).Scan(&repo, &number); err != nil {
					return err
				}
				if number != 41 || repo != root.GitHubRepo {
					t.Fatalf("the run's pull request = %s#%d; want %s", repo, number, opened)
				}
				return nil
			})
			noBranchWrites()
			if got := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskCopyRemove)); len(got) != 0 {
				t.Fatalf("removal queued a copy remove: %+v", got)
			}
		})
	}
}

func TestAnExistingPullRequestCanRunOnlyOwnerAcceptanceAndMerge(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	pr := plan.MustParsePullRequest(root.GitHubRepo + "#41")
	task := givenTask(t, "Accept the existing pull request.", "acceptance:owner")
	task.PullRequest = pr
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the owner's plan", apply("owner-plan", ownersPlan(t, root.Key, root.Generation, 1, task)))
	firstStepRaw(t, pool, engine, root.Key)
	read := pullRequestObservation(pr.Repo.String(), int(pr.Number), record.PullRequestOpen, "deps/widgets")
	apply("binding-answer", intake.TaskPullRequestReadDone{Issue: root.Key, PullRequestObservation: read, Generation: root.Generation, Task: task.ID, PlanVersion: 1})
	stillOpen(t, pool, root.Key, phase.Accepting, "the binding")
	mustSpend(t, "owner acceptance", apply("owner-acceptance", rootsSignOff(t, pool, engine, root.Key)))
	stillOpen(t, pool, root.Key, phase.Merging, "the owner's sign-off")
	starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger)
	if len(starts) != 1 || !strings.Contains(starts[0].Task, "Pull request: "+pr.String()) {
		t.Fatalf("merger starts = %+v, want one naming %s", starts, pr)
	}
	retros := retroStartsOf(superviseRowsOf(t, pool, root.Key, "start"))
	if len(retros) != 1 || retros[0].Branch != "legion/LEGION-208.a" || !strings.Contains(retros[0].Task, "Working copy: branch deps/widgets") ||
		!strings.Contains(retros[0].Task, "`legion working-copy --branch legion/LEGION-208.a --ref deps/widgets`") {
		t.Fatalf("the owner's retro does not name the imported work copy: %+v", retros)
	}
}

// An approval can arrive while GitHub still blocks a reviewed head. The core must see that
// observation without ending the review, and a later read of the same head must still reach it.
func TestImportedPullRequestObservationsReachCoreBeforeSettlement(t *testing.T) {
	t.Parallel()
	f := startImportedReview(t)
	blocked := intake.PullRequestMergeability{
		Repo: f.pull.Repo, Number: f.pull.Number, HeadSHA: f.pull.HeadSHA, Base: f.pull.Base,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, ReviewsRequested: new(0),
		HeadChecks: record.HeadChecksRunning, ReadAt: f.pull.UpdatedAt.Add(time.Minute),
	}
	f.assertObservedWithoutEnd(t, "blocked-before-report", blocked)
	f.report(t)
	f.assertReview(t, "the report alone")

	approval := f.decision("approved", f.pull.HeadSHA)
	f.assertObservedWithoutEnd(t, "approval-with-checks-running", approval)

	// This read still blocks the same approval and report. A key based only on the task,
	// report, decision and head would swallow the clean read that follows it.
	blocked.ReadAt = approval.SubmittedAt.Add(time.Minute)
	f.assertObservedWithoutEnd(t, "still-blocked", blocked)

	clean := blocked
	clean.MergeState, clean.HeadChecks = record.MergeStateClean, record.HeadChecksConcluded
	clean.ReadAt = blocked.ReadAt.Add(time.Minute)
	wrongHead := clean
	wrongHead.HeadSHA = "old-head"
	f.observe(t, "clean-wrong-head", wrongHead)
	f.assertReview(t, "a clean read of another head")
	f.observe(t, "clean-current-head", clean)
	f.assertEnd(t, "passed")
}

// Rejection does not itself imply that the reviewer reported. Even a decisive GitHub review
// must leave the step open when the report is absent or the pull request has moved since it.
func TestImportedPullRequestLateRejectionRequiresCurrentReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		report bool
		head   string
		end    string
	}{
		{name: "absent_report", head: "head-41"},
		{name: "stale_report", report: true, head: "new-head"},
		{name: "current_report", report: true, head: "head-41", end: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startImportedReview(t)
			wantReportHead := ""
			if tc.report {
				f.report(t)
				wantReportHead = f.pull.HeadSHA
			}
			if tc.head != f.pull.HeadSHA {
				f.observe(t, "github-synchronize", intake.PullRequestSynchronized{
					Repo: f.pull.Repo, Number: f.pull.Number, Branch: f.pull.Branch, Base: f.pull.Base,
					Before: f.pull.HeadSHA, HeadSHA: tc.head, UpdatedAt: f.pull.UpdatedAt.Add(time.Minute),
				})
			}
			f.assertReview(t, "before GitHub rejects the current head")
			if task := tasksOf(t, f.pool, f.engine, f.issue.Key)[f.task]; task.PassedHead != tc.head {
				t.Fatalf("the bound task holds head %q, want %q", task.PassedHead, tc.head)
			}
			decision := f.decision("changes_requested", tc.head)
			f.observe(t, "github-request-changes", decision)
			if tc.end != "" {
				f.assertEnd(t, tc.end)
				return
			}
			row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, f.task, claim.RoleReviewer)
			if row.Decision == nil || row.Decision.State != "changes_requested" || row.Decision.Head != tc.head ||
				row.HandoffCommit != wantReportHead || row.Completed() != tc.report {
				t.Fatalf("after GitHub's rejection at %q: recorded decision %+v, report head %q, completed %t; want the rejection and report head %q, completed %t",
					tc.head, row.Decision, row.HandoffCommit, row.Completed(), wantReportHead, tc.report)
			}
			f.assertReview(t, "GitHub's request for changes")
		})
	}
}

// Two kept synchronizes can describe the same head at the same time. Only their intake
// identities distinguish them, and the older-than-recording synchronize must not apply.
func TestImportedPullRequestReplayUsesEachKeptObservationIdentity(t *testing.T) {
	t.Parallel()
	f := startImportedReviewWith(t, func(f *importedReviewFixture) {
		point := func(seq uint64) intake.StreamPoint {
			return intake.StreamPoint{Created: f.pull.UpdatedAt, Seq: seq}
		}
		f.pull.StreamAt = point(2)
		for _, event := range []struct {
			seq        uint64
			source, id string
		}{
			{1, "github", "sync-before-binding"},
			{3, "github", "sync-after-binding"},
			{4, "github-read", "sync-after-binding"},
		} {
			ctx := intake.WithStreamPositionForTests(t.Context(), f.issue.Project, point(event.seq), f.pull.UpdatedAt)
			result, err := intake.ApplyFact(ctx, testpg.ForProject(f.pool), event.source, event.id, intake.PullRequestSynchronized{
				Repo: f.pull.Repo, Number: f.pull.Number, Branch: f.pull.Branch, Base: f.pull.Base,
				HeadSHA: f.pull.HeadSHA, UpdatedAt: f.pull.UpdatedAt,
			}, f.engine, admissionStub{})
			if err != nil {
				t.Fatalf("keep %s/%s: %v", event.source, event.id, err)
			}
			mustTake(t, event.id, result)
		}
	})
	f.assertReview(t, "the kept synchronizes")
	var total, fresh int
	if err := f.pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where strpos(key, 'sync-after-binding') > 0)
		from core_events where core = $1 and subject = $2 and key like 'pull_request:%'`,
		workflowcore.Name, f.issue.Key).Scan(&total, &fresh); err != nil {
		t.Fatalf("read the replay's core receipts: %v", err)
	}
	if total != 2 || fresh != 2 {
		t.Fatalf("the replay gave the core %d pull request observations (%d from after the binding read), want exactly two fresh observations", total, fresh)
	}
}

const importedReviewReport = "imported-review-report"

type importedReviewFixture struct {
	pool   *pgxpool.Pool
	engine *Engine
	issue  record.Issue
	task   string
	pull   intake.PullRequestObservation
	run    record.Run
	apply  func(string, intake.Fact) intake.Result
}

func startImportedReview(t *testing.T) importedReviewFixture {
	t.Helper()
	return startImportedReviewWith(t, nil)
}

func startImportedReviewWith(t *testing.T, beforeBinding func(*importedReviewFixture)) importedReviewFixture {
	t.Helper()
	pool, engine := attestationPool(t), returnEngine()
	issue := stepRoot(t, pool, phase.Admitted)
	task := givenTask(t, "Review the dependency bump.", "reviewer", "acceptance:owner")
	task.PullRequest = plan.MustParsePullRequest(issue.GitHubRepo + "#41")
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the owner's plan", apply("owner-plan", ownersPlan(t, issue.Key, issue.Generation, 1, task)))
	firstStepRaw(t, pool, engine, issue.Key)
	f := importedReviewFixture{pool: pool, engine: engine, issue: issue, task: task.ID,
		pull: pullRequestObservation(issue.GitHubRepo, 41, record.PullRequestOpen, "deps/widgets"), apply: apply}
	if beforeBinding != nil {
		beforeBinding(&f)
	}
	mustTake(t, "the imported pull request binding", apply("binding-answer", intake.TaskPullRequestReadDone{
		Issue: issue.Key, PullRequestObservation: f.pull, Generation: issue.Generation, Task: task.ID, PlanVersion: 1,
	}))
	deliverStart(t, pool, issue.Key, task.ID, claim.RoleReviewer)
	f.run = taskRoleRun(t, pool, engine, issue.Key, task.ID, claim.RoleReviewer)
	return f
}

func (f importedReviewFixture) report(t *testing.T) {
	t.Helper()
	mustTake(t, "the reviewer's report", f.apply("reviewer-report", intake.HandoffComplete{
		Issue: f.issue.Key, Generation: f.issue.Generation, Task: f.task, Role: claim.RoleReviewer,
		Claim: f.run.Claim, Entry: f.run.Entry.Entry, Commit: f.pull.HeadSHA, Summary: "Reviewed the dependency update.",
		HandoffRecord: importedReviewReport, HandoffVersion: 1,
	}))
}

func (f importedReviewFixture) observe(t *testing.T, id string, fact intake.Fact) {
	t.Helper()
	bootBefore(t, f.pool, f.engine)
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(f.pool), "github", id, fact, f.engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
	factLeft(t, f.pool)
	mustTake(t, id, result)
}

func (f importedReviewFixture) decision(state, head string) intake.PullRequestReview {
	return intake.PullRequestReview{
		Repo: f.pull.Repo, Number: f.pull.Number, ID: 1, State: state, CommitID: head, HeadSHA: head,
		Author: "maintainer", AuthorCanWrite: true, SubmittedAt: f.pull.UpdatedAt.Add(2 * time.Minute),
	}
}

// The real runner spends a pull request event's key even when the core emits no effects.
func (f importedReviewFixture) receipts(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from core_events where core = $1 and subject = $2`,
		workflowcore.Name, f.issue.Key).Scan(&n); err != nil {
		t.Fatalf("read the workflow core receipts of %s: %v", f.issue.Key, err)
	}
	return n
}

func (f importedReviewFixture) assertObservedWithoutEnd(t *testing.T, id string, fact intake.Fact) {
	t.Helper()
	before := f.receipts(t)
	f.observe(t, id, fact)
	f.assertReview(t, id)
	if got := f.receipts(t) - before; got != 1 {
		t.Errorf("%s produced %d workflow core receipts, want 1", id, got)
	}
}

func (f importedReviewFixture) assertReview(t *testing.T, after string) {
	t.Helper()
	stillOpen(t, f.pool, f.issue.Key, phase.Reviewing, after)
	_, end := runOf(stepWrites(t, f.pool, f.issue.Key), "step", 1)
	if isEnd(end) {
		t.Fatalf("after %s, the review ended as %q, want it still open", after, resultOf(end))
	}
}

func (f importedReviewFixture) assertEnd(t *testing.T, want string) {
	t.Helper()
	stillOpen(t, f.pool, f.issue.Key, phase.Accepting, "GitHub settled the reported review")
	_, end := runOf(stepWrites(t, f.pool, f.issue.Key), "step", 1)
	if resultOf(end) != want || end.Report == nil || *end.Report != importedReviewReport {
		t.Fatalf("the review ended as %q with report %v, want %q with %s", resultOf(end), end.Report, want, importedReviewReport)
	}
}

// assertDefaultPlan fails unless key's run at generation holds the plan of the default steps
// alone: version 0 of the source default, with no document and no giver, and one task,
// default, whose block text says so and whose steps are steps, run by default.
func assertDefaultPlan(t *testing.T, stored *record.StoredPlan, key string, generation uint64, steps []string) {
	t.Helper()
	if stored == nil {
		t.Fatalf("%s at generation %d holds no plan rows, want the default steps", key, generation)
	}
	if v := stored.Version; v.Issue != key || v.Generation != generation || v.Version != 0 || v.Source != record.PlanSourceDefault ||
		v.ArtifactID != "" || v.GivenBy != "" {
		t.Fatalf("the version in force of %s = %+v, want version 0 of the source default with no document and no giver", key, v)
	}
	if len(stored.Tasks) != 1 {
		t.Fatalf("the tasks of %s = %+v, want the one task default", key, stored.Tasks)
	}
	if task := stored.Tasks[0]; task.Task != plan.DefaultTask || task.PlanVersion != 0 || task.BlockText != "The project's default steps." ||
		!task.StepsByDefault {
		t.Fatalf("the one task of %s = %+v, want default of version 0, its text the project's default steps, run by default", key, task)
	}
	if got := stepsOfTask(stored, plan.DefaultTask); !reflect.DeepEqual(got, steps) {
		t.Fatalf("the steps of default = %v, want %v", got, steps)
	}
}

// An issue whose owner gives no plan stores the project's default steps at the start of its work
// (StartFirstPhase's gateOpened): one version 0 of the source default, one task default, the
// project's default_steps, and the first of them running, which is planning for a project that
// names none and implementing for `default_steps: [implementer, reviewer]`, whose run starts no
// planner. An owner's plan whose one block names no steps stores the project's default steps under
// the block's id, and the first step writes no default plan beside it.
func TestAnIssueWithNoPlanStoresTheDefaultSteps(t *testing.T) {
	t.Parallel()
	t.Run("a project that names no default_steps stores today's line and starts planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		now := planStandingOf(t, pool, engine, root.Key, root.Generation)
		assertDefaultPlan(t, now.plan, root.Key, root.Generation, todaysStoredSteps)
		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 1 {
			t.Fatalf("the planner's starts = %+v, want one", planners)
		}
	})

	t.Run("default_steps implementer reviewer starts implementing, and no planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		steps := []string{"implementer/implementation", "reviewer/review"}
		assertDefaultPlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation, steps)
		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, steps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none: the project's default steps name no planner", planners)
		}
		if implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(implementers) != 1 || implementers[0].Phase != phase.Implementing {
			t.Fatalf("the implementer's starts = %+v, want one, of implementing", implementers)
		}
	})

	t.Run("an owner's block that names no steps stores the project's default steps under its id", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget."))))

		firstStep(t, pool, engine, root.Key)

		now := planStandingOf(t, pool, engine, root.Key, root.Generation)
		if task := now.task(t); task.Task != "a" || !task.StepsByDefault {
			t.Fatalf("the one task = %+v, want a, whose block named no steps", task)
		}
		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v: the owner's task on the project's default steps, and no default plan", root.Key, got, want)
		}
	})
}

// An owner's plan starts its first step: `implementer reviewer` given while the root stands
// at admitted starts implementing at its first step, and no planner claim starts. A plan the owner
// gave at generation 0 for a child the daemon had not recorded is carried to the child's
// generation when its first step starts (StartFirstPhase), each task from its start, and the child
// walks it; the rows at generation 0 stay. Where the first step passes over an earlier owner's
// plan of the child's own generation and carries the owner's plan of generation 0, the log line
// and the notice name the plan it runs: the carried one. The twin: a child whose owner gave no
// plan runs the default steps, from planning.
func TestAnOwnersPlanStartsItsFirstStep(t *testing.T) {
	t.Parallel()
	const notTaken = "workflow: a plan of an earlier owner is not taken"

	t.Run("a plan given at admitted starts its first step, and no planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

		firstStep(t, pool, engine, root.Key)

		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := planStandingOf(t, pool, engine, root.Key, root.Generation).versions; !reflect.DeepEqual(got, []string{"1 owner"}) {
			t.Fatalf("the versions of %s = %v, want the owner's alone", root.Key, got)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none", planners)
		}
		if implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(implementers) != 1 || implementers[0].Phase != phase.Implementing {
			t.Fatalf("the implementer's starts = %+v, want one, of implementing", implementers)
		}
	})

	t.Run("a plan given at generation 0 for a child is carried to its generation", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 1),
			ownersPlan(t, "LEGION-209", 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		logged.Reset()

		firstStep(t, pool, engine, "LEGION-209")

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-209 after its first step stands at %+v, want %+v, the owner's plan carried from generation 0", got, want)
		}
		if got := planRowsOf(t, pool, "LEGION-209"); got != [3]int{2, 2, 4} {
			t.Fatalf("the plan rows of LEGION-209 = %v, want the plan at generation 0 and its copy at generation 1", got)
		}
		if planners := roleStartsOf(t, pool, "LEGION-209", claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none", planners)
		}
		if strings.Contains(logged.String(), notTaken) || len(noticesOf(t, pool, "LEGION-209", "plan-not-taken")) != 0 {
			t.Fatalf("the carry of the owner's plan logged or told a plan not taken:\n%s", logged.String())
		}
		// The child's architect is told the phase the child starts, its plan's first step.
		started := []record.Notice{{Kind: "child-status", Role: claim.RoleArchitect,
			Reason: "LEGION-209 starts implementing under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership}}
		if got := noticesOf(t, pool, "LEGION-209", "child-status"); !reflect.DeepEqual(got, started) {
			t.Fatalf("the child-status notices = %+v, want %+v", got, started)
		}
	})

	t.Run("a plan passed over at the child's generation names the carried plan it runs", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		earlier, owner := architectOf(t), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		mustTake(t, "the earlier owner's version 1", applyFacts(t, pool, engine)(planID("LEGION-209", 1, 1),
			ownersPlan(t, "LEGION-209", 1, 1, givenTask(t, "Build the widget.", "implementer", "tester"))))
		recordedAt(t, pool, "LEGION-209", "LEGION-209")
		given := ownersPlan(t, "LEGION-209", 0, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		given.GivenBy = owner
		mustTake(t, "the owner's version 2 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 2), given))
		logged.Reset()

		firstStep(t, pool, engine, "LEGION-209")

		assertWalksAt(t, pool, engine, "LEGION-209", phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := stepsOfTask(planStandingOf(t, pool, engine, "LEGION-209", 1).plan, "a"); !reflect.DeepEqual(got, []string{"implementer/implementation", "reviewer/review"}) {
			t.Fatalf("the steps LEGION-209 walks = %v, want the owner's, carried", got)
		}
		runs := "version 2 of document " + planArtifact + ", given by " + string(owner)
		if line := `msg="` + notTaken + `" issue=LEGION-209 generation=1 version=1 document=` + planArtifact + " giver=" + string(earlier) + ` runs="` + runs + `"`; strings.Count(logged.String(), notTaken) != 1 || !strings.Contains(logged.String(), line) {
			t.Fatalf("the log =\n%s\nwant the one line %s", logged.String(), line)
		}
		want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of LEGION-209 took no plan of an earlier owner: version 1 of document " +
			planArtifact + ", given by " + string(earlier) + ". It runs " + runs + ". To run a plan it did not take, give it again with register_plan as your own."}}
		if got := noticesOf(t, pool, "LEGION-209", "plan-not-taken"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan-not-taken notices = %+v, want %+v", got, want)
		}
	})

	t.Run("the twin: a child whose owner gave no plan runs the default steps from planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, "LEGION-209", "LEGION-208")

		firstStep(t, pool, engine, "LEGION-209")

		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-209 after its first step stands at %+v, want %+v", got, want)
		}
		started := []record.Notice{{Kind: "child-status", Role: claim.RoleArchitect,
			Reason: "LEGION-209 starts planning under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership}}
		if got := noticesOf(t, pool, "LEGION-209", "child-status"); !reflect.DeepEqual(got, started) {
			t.Fatalf("the child-status notices = %+v, want %+v", got, started)
		}
	})
}

// An issue admitted in this release that its owner gave no plan holds the rows of the task
// default from its first step, so a plan its owner gives later is judged as a later version over
// them, never with the text of an issue that started its work before Legion took plans: a version
// that replaces default is refused while default runs, and still once the owner stopped it, since
// default holds implementation work (its branch, the issue's pull request and the run of its step
// 1) whose removal needs a recorded disposition; a version that keeps default and gives it new
// steps is taken once it is stopped, and default starts again at its first step. The twin: an issue
// that started its work before the release, with no plan rows, is refused with that earlier
// release's text.
func TestAnIssueOfThisReleaseJudgesALaterPlanAsALaterVersion(t *testing.T) {
	t.Parallel()
	t.Run("the default task's work refuses its removal, running or stopped, and the stopped default takes new steps", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		firstStep(t, pool, engine, key)
		id, version1 := planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		refused := intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved(plan.DefaultTask,
			[]string{"the branch " + claim.IssueBranch(key), "pull request #42", "a run of step 1"})})

		before := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, version1), refused, before)

		if result := apply("stop", ownersStop(t, root, plan.DefaultTask)); result.Refusal != nil {
			t.Fatalf("the owner's stop of default was refused: %+v", result.Refusal)
		}
		stopped := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, version1), refused, stopped)

		kept := givenTask(t, "Build the widget.", "implementer", "reviewer")
		kept.ID = plan.DefaultTask
		mustTake(t, "version 2, which keeps default with new steps", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, kept)))

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default", "2 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, key, gen); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after version 2 stands at %+v, want %+v", key, got, want)
		}
	})

	t.Run("the twin: an issue recorded past admitted with no plan rows is refused with StartedBeforePlans", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		// An issue that left the workflow before Legion took plans stands at done (OwnState
		// IssueDone) with no plan rows; its generation is still refused StartedBeforePlans.
		root := stepRoot(t, pool, phase.Done)
		seedAt(t, pool, root, phase.Done)
		before := planStandingOf(t, pool, engine, root.Key, root.Generation)
		id := planID(root.Key, root.Generation, 1)
		assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id,
			applyFacts(t, pool, engine)(id, ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))),
			intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans(root.Key)}), before)
	})
}
