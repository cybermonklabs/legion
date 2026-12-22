package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The supervisor asks whether each claim's run still holds its queued task at a joined step.
// A task the tester already reported must be dropped while the reviewer's task still holds; a
// start that brings the tester back remains held to the join's phase and generation alone.
// Judging both tasks by the issue's phase alone would resend the tester's reported work.
func TestPhaseHoldsDropsATaskOfAJoinsStepThatReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-208"
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "a join", Phase: phase.Testing, Generation: 2, Status: "testing", Rank: "00000", LastDispatchSeq: 1}
	v := record.PlanVersion{Issue: key, Generation: 2, Version: 0, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: 2, Task: planwords.DefaultTask, BlockText: "The project's default steps.", StepsByDefault: true,
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
	steps := []record.PlanStep{
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 1, Role: "implementer", Type: planwords.TypeImplementation, Agent: "implementer"},
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 2, Role: "tester", Type: planwords.TypeTesting, Agent: "tester"},
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 3, Role: "reviewer", Type: planwords.TypeReview, Agent: "reviewer", Together: true},
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 4, Role: "acceptance", Type: planwords.TypeReview, AgentKey: "owner"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	putOutboxIssue(t, pool, records, issue)
	// Each joined step has its own run, even though the task stands at the join's first place.
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, records, key, 2, planwords.DefaultTask)
		for _, item := range []struct {
			place int
			role  claim.Role
		}{{2, claim.RoleTester}, {3, claim.RoleReviewer}} {
			place := record.TaskPlace{Kind: record.PlaceStep, Position: item.place}
			old, found, err := records.LatestRun(ctx, tx, key, place.StepPlace(planwords.DefaultTask))
			if err != nil {
				return err
			}
			if found && old.Mark == record.RunOpen {
				if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
					return err
				}
			}
			at := time.Now().UTC()
			token := mustClaimToken(t, key, item.role)
			if _, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at,
				Entry: record.RunEntry{Entry: 1}, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: planwords.DefaultTask, Step: item.place, Kind: record.PlaceStep,
						Role: string(item.role), Agent: string(token), Generation: 2, StartedAt: &at}
				}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("start both joined steps: %v", err)
	}
	holds := (&workflowRuntime{pool: pool, records: records}).stepStands
	ask := func(role claim.Role, id string) bool {
		t.Helper()
		got, err := holds(ctx, supervise.Claim{Issue: key, Role: role, Token: mustClaimToken(t, key, role)},
			supervise.Delivery{ID: id, Phase: phase.Testing, Generation: 2})
		if err != nil {
			t.Fatalf("stepStands of %s's delivery %q: %v", role, id, err)
		}
		return got
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if !ask(role, "task") {
			t.Fatalf("%s's task for testing = dropped while both steps of the join run, want it to hold", role)
		}
	}

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.SeedJoinReports(ctx, tx, key, 2, planwords.DefaultTask, []int{2}, 0)
	}); err != nil {
		t.Fatalf("take the tester's report: %v", err)
	}
	if ask(claim.RoleTester, "task") {
		t.Fatal("the tester's task for testing holds after its step reported, want it dropped: the issue stays in testing for the reviewer")
	}
	if !ask(claim.RoleReviewer, "task") {
		t.Fatal("the reviewer's task for testing is dropped after the tester reported, want it to hold: its step still runs")
	}
	if !ask(claim.RoleTester, "") {
		t.Fatal("a start that brings the tester back for testing is dropped after its step reported, want it judged by the phase alone")
	}
	// The outbox applies the same exception only to a work-free start, before it reaches the
	// supervisor. A start carrying the already-reported task must not replay that work.
	for _, tc := range []struct {
		name    string
		payload record.SuperviseRequest
		want    bool
	}{
		{"bring back only", record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 2, PlanTask: planwords.DefaultTask}, true},
		{"reported work", record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 2, PlanTask: planwords.DefaultTask, Task: "Test the change."}, false},
		{"numbered work", record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 2, PlanTask: planwords.DefaultTask, Entry: 1}, false},
		{"news", record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 2, PlanTask: planwords.DefaultTask, News: true}, false},
		{"another generation", record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 1, PlanTask: planwords.DefaultTask}, false},
	} {
		t.Run("outbox/"+tc.name, func(t *testing.T) {
			var got bool
			err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = outboxStartStands(ctx, tx, records, key, mustClaimToken(t, key, claim.RoleTester), tc.payload)
				return err
			})
			if err != nil || got != tc.want {
				t.Fatalf("outbox fence = %t, %v; want %t", got, err, tc.want)
			}
		})
	}
	// Exercise the complete outbox-to-supervisor path as well: reported work is not delivered,
	// but a subsequent work-free start can bring the same claim back.
	openTree(t, pool, "LEGION", key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = holds
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		gatedSteps: config.DesignGateOff.Steps(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	start := func(id int64, task string) {
		t.Helper()
		row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester,
			Phase: phase.Testing, Generation: 2, PlanTask: planwords.DefaultTask, Task: task}, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		row.ID = id
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("execute start %d: %v", id, err)
		}
	}
	token := mustClaimToken(t, key, claim.RoleTester)
	start(91, "Test the change again.")
	if machine, found := sup.Machine(token); found {
		t.Fatalf("reported work created a machine: %+v", machine.Claim())
	}
	start(92, "")
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("work-free start did not bring back the reported tester")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("work-free start made %d spawns, want one", len(calls))
	}
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("work-free start queued a task: %+v", pending)
	}
	tester := supervise.Claim{Issue: key, Role: claim.RoleTester, Token: mustClaimToken(t, key, claim.RoleTester)}
	for _, tc := range []struct {
		name     string
		delivery supervise.Delivery
	}{
		{"another generation", supervise.Delivery{Phase: phase.Testing, Generation: 1}},
		{"another phase", supervise.Delivery{Phase: phase.Reviewing, Generation: 2}},
		{"another task", supervise.Delivery{Phase: phase.Testing, Generation: 2, PlanTask: "other"}},
		{"another role", supervise.Delivery{Phase: phase.Testing, Generation: 2, Role: claim.RoleReviewer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := holds(ctx, tester, tc.delivery)
			if err != nil || got {
				t.Fatalf("reported tester's start with %s = %t, %v; want false", tc.name, got, err)
			}
		})
	}
	// A later plan edit does not rewrite the role the join's lead run stored at its start.
	if _, err := pool.Exec(ctx, `update plan_steps set role = 'implementer'
		where issue = $1 and generation = 2 and task = $2 and position = 2`, key, planwords.DefaultTask); err != nil {
		t.Fatalf("change the lead's planned role: %v", err)
	}
	if !ask(claim.RoleTester, "") {
		t.Fatal("the reported tester's start was dropped after its plan role changed, although its run still names testing")
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.HoldTask(ctx, tx, storedTaskID(t, tx, records, key, 2, planwords.DefaultTask), "")
	}); err != nil {
		t.Fatalf("hold the joined task: %v", err)
	}
	if ask(claim.RoleTester, "") {
		t.Fatal("a start of the reported tester holds while its task is held")
	}
}
