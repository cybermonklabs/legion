package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// coreKeySpent says whether the workflow core's runner spent key on issue (core_events).
func coreKeySpent(t *testing.T, pool *store.Pool, issue, key string) bool {
	t.Helper()
	var spent bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from core_events where core = $1 and subject = $2 and key = $3)`,
		workflowcore.Name, issue, key).Scan(&spent); err != nil {
		t.Fatalf("read whether the workflow core spent %s on %s: %v", key, issue, err)
	}
	return spent
}

// coreRuntime is the workflow runtime of the daemon of project LEGION over pool, holding engine and
// the core's runner over it as openWorkflow builds it (workflowCore), and nothing else. engine keeps
// the door to the core it was built with (workflowtest.Core), which applies the same core in its
// fact's transaction; the runtime's runner applies the boot, the owed deliveries and the points.
func coreRuntime(t *testing.T, pool *store.Pool, engine *workflow.Engine) *workflowRuntime {
	w := &workflowRuntime{pool: pool, records: record.NewStore(), engine: engine, handlers: []intake.Handler{engine},
		tokens: outboxTokens{}, projectID: "legion", dispatchProject: "LEGION", stateDir: t.TempDir(), log: quietLogger()}
	w.workflowCore(nil, engine)
	return w
}

// tellCoreNothing is the owedDelivered of an outbox a test builds by hand with no runtime of its
// own: it tells the workflow core nothing of an owed start the outbox delivered or is done with,
// so the core keeps owing it. A test that needs the core told builds the outbox over a runtime
// (workflowRuntime.newOutbox, coreRuntime) or gives it the runtime's owedTaskDelivered.
func tellCoreNothing(context.Context, string, core.EffectID, time.Time) error { return nil }

// errNoCorePoint is refuseCorePoint's answer: the core_point row is retried on its backoff.
var errNoCorePoint = errors.New("no workflow core takes the point this outbox was given")

// refuseCorePoint is the corePoint of an outbox a test builds by hand with no runtime of its own:
// it refuses every core_point row (errNoCorePoint), so the row runs again on its backoff. A test
// that delivers points gives the outbox the runtime's deliverCorePoint.
func refuseCorePoint(context.Context, string, record.CorePoint) error { return errNoCorePoint }

// The start of a task the workflow core owed tells the core that the task reached its claim: the
// outbox the daemon builds (workflowRuntime.newOutbox) applies the core's delivery of the effect
// the start names (record.SuperviseRequest.OwedEffect) under its key (workflowcore.DeliveredKey).
// The planner's completion through the runner owes the implementer's task, and its carrier writes
// the start that names the effect. A claim whose session runs is given that task, and the core is
// told. A start that names no effect tells the core nothing, and neither does a start the claim
// keeps an earlier task over: a failed claim holding the task of no entry is retried with that task,
// so it was never given this one.
func TestAStartOfATaskTheWorkflowCoreOwedTellsTheCoreItReachedItsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		claim   func(t *testing.T, rig oneStartRig)
		noOwe   bool
		told    bool
		because string
	}{
		{name: "a claim whose session runs is given the task", told: true, because: "the claim was given the task the core owed",
			claim: func(t *testing.T, rig oneStartRig) {
				if _, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
					Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1,
					Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}, ""); err != nil {
					t.Fatalf("create the implementer claim: %v", err)
				}
			}},
		{name: "a start that names no owed effect", noOwe: true, because: "the start carries out no effect of the core",
			claim: func(t *testing.T, rig oneStartRig) {
				if _, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
					Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1,
					Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}, ""); err != nil {
					t.Fatalf("create the implementer claim: %v", err)
				}
			}},
		{name: "a failed claim that keeps the task of an earlier entry", because: "the claim is retried with the task it kept, not given this one",
			claim: func(t *testing.T, rig oneStartRig) {
				machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
					Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
				if err != nil {
					t.Fatalf("create the implementer claim: %v", err)
				}
				if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: rig.token, Task: "Continue the earlier work.", ID: "outbox:40",
					Phase: phase.Implementing, Generation: 1}); err != nil {
					t.Fatalf("give the implementer the task of no entry: %v", err)
				}
				failed := fake.SpawnResult{Err: errors.New("pane launch failed")}
				rig.rt.ScriptSpawn(failed, failed)
				_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: rig.token})
				if got := machine.Claim(); got.State != supervise.StateFailed || got.Pending == nil || got.Pending.ID != "outbox:40" {
					t.Fatalf("the claim before the start = %+v, want it failed holding the earlier task: the case's own premise", got)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOneStartRig(t)
			start := theOneStartRow(t, rig.pool, rig.issue.Key)
			decoded, err := record.DecodeOutboxPayload(start.row)
			request, ok := decoded.(record.SuperviseRequest)
			if err != nil || !ok || request.OwedEffect == 0 || request.Entry == 0 {
				t.Fatalf("the implementer's start names owed effect %d and entry %d (%v); want both: the case's own premise", request.OwedEffect, request.Entry, err)
			}
			owed := core.EffectID(request.OwedEffect)
			if tc.noOwe {
				// A start that owes nothing carries no owed effect and no obligation of one: the
				// obligation and its generation name the owe, and the decoder refuses either without
				// the owed effect it matches (record's validateOutboxPayload).
				request.OwedEffect, request.Obligation, request.ObligationGeneration = 0, nil, 0
				payload, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				start.row.Payload = payload
			}
			tc.claim(t, rig)
			out := coreRuntime(t, rig.pool, rig.engine).newOutbox(nil, rig.sup, nil, nil, false)
			out.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + rig.issue.Key}, nil
			}}

			if err := out.execute(ctx, start.row); err != nil {
				t.Fatalf("run the start row: %v", err)
			}
			if machine, found := rig.sup.Machine(rig.token); found {
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			}
			if told := coreKeySpent(t, rig.pool, rig.issue.Key, workflowcore.DeliveredKey(owed)); told != tc.told {
				t.Fatalf("the core was told the delivery of effect %d: %v, want %v: %s", owed, told, tc.told, tc.because)
			}
		})
	}
}

// The core owed A's start before A's attempt ended. The same claim now holds B's delivery.
// Finishing A's obsolete outbox row must close A's owe, without giving the claim A's task or
// replacing its delivery for B. The receipt is of a dropped row, not a report of B's delivery.
func TestADroppedStartClosesOnlyTheCancelledPlanTasksOwe(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newOneStartRig(t)
	start := theOneStartRow(t, rig.pool, rig.issue.Key)
	decoded, err := record.DecodeOutboxPayload(start.row)
	a, ok := decoded.(record.SuperviseRequest)
	if err != nil || !ok || a.OwedEffect == 0 || a.Entry == 0 || a.PlanTask == "" ||
		a.Role != claim.RoleImplementer || a.Phase != phase.Implementing || a.Claim != "" && a.Claim != rig.token {
		t.Fatalf("the start produced by the core is %+v (%v), want a named, owed implementer start on %s", decoded, err, rig.token)
	}
	owed := core.EffectID(a.OwedEffect)
	stillOwed := func() bool {
		t.Helper()
		var found bool
		if err := rig.pool.QueryRow(ctx, `select exists (
			select 1 from core_effects where core = $1 and subject = $2 and id = $3)`,
			workflowcore.Name, rig.issue.Key, int64(owed)).Scan(&found); err != nil {
			t.Fatalf("read whether effect %d is still owed: %v", owed, err)
		}
		return found
	}
	if !stillOwed() || coreKeySpent(t, rig.pool, rig.issue.Key, workflowcore.DeliveredKey(owed)) {
		t.Fatalf("before cancellation the core does not owe effect %d without a delivery receipt", owed)
	}

	issue := rig.issue
	issue.Phase = phase.Implementing
	const bText = "The replacement task B."
	b := supervise.Delivery{ID: "outbox:82", PlanTask: "b", Entry: a.Entry + 1, Task: bText,
		Phase: a.Phase, Generation: a.Generation, QueuedAt: time.Now().UTC()}
	seedSharedClaimRuns(t, rig.pool, issue, rig.token, a.PlanTask,
		record.RunEntry{Entry: a.Entry, Task: a.Task}, record.RunEntry{Entry: b.Entry, Task: b.Task}, a.Task, b.Task)
	cancelSharedClaimTask(t, rig.pool, issue, rig.token, a.PlanTask, a.Entry, b.Entry)
	if !stillOwed() {
		t.Fatalf("test setup removed effect %d before the outbox could settle it", owed)
	}
	w := coreRuntime(t, rig.pool, rig.engine)
	rig.sup.deps.StepStands = w.stepStands
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: a.Role, State: supervise.StateReady, Generation: 1, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl",
		GivenEntry: b.Entry, Pending: &b}, "")
	if err != nil {
		t.Fatalf("create the shared implementer with B's delivery: %v", err)
	}
	conn := fake.NewConn()
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, conn)
	out := w.newOutbox(nil, rig.sup, nil, nil, false)

	if err := out.execute(ctx, start.row); err != nil {
		t.Fatalf("finish the cancelled task's owed start: %v", err)
	}
	machine.Wait()
	if !coreKeySpent(t, rig.pool, issue.Key, workflowcore.DeliveredKey(owed)) || stillOwed() {
		t.Errorf("finishing the cancelled task's row did not settle its exact owed effect %d", owed)
	}
	got := machine.Claim()
	if got.Pending == nil || got.Pending.ID != b.ID || got.Pending.PlanTask != b.PlanTask ||
		got.Pending.Task != b.Task || got.Pending.Entry != b.Entry {
		t.Fatalf("after the obsolete row, the shared claim holds %+v, want B's original delivery %+v", got.Pending, b)
	}
	if len(conn.Prompts()) != 0 {
		t.Fatalf("the cancelled start sent %+v, want no prompt", conn.Prompts())
	}
	if err := machine.Handle(ctx, supervise.StreamHello{Claim: rig.token, Generation: got.Generation}); err != nil {
		t.Fatalf("connect the shared claim to send B's delivery: %v", err)
	}
	machine.Wait()
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != b.ID || !strings.Contains(prompts[0].Message, bText) {
		t.Fatalf("the shared claim received %+v, want only B's delivery %s", prompts, b.ID)
	}
}

// A boot writes nothing to the workflow core's record of the events it applied (core_events) for
// the issues of its project that owe the core no work: two boots over one store, each by a runtime
// of its own as a daemon started again builds it, leave the record as they found it, however many
// issues the runner holds a state of (core_subjects). The control is the count itself: the delivery
// of an owed task to one of the same issues after the boots is one row more, so a count blind to
// the rows a boot would write fails it.
func TestABootWritesNothingToTheWorkflowCoreOfAnIssueThatOwesNoWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issues := []string{"LEGION-208", "LEGION-209"}
	for _, key := range issues {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
		if _, err := pool.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, 0, 0)`, workflowcore.Name, key); err != nil {
			t.Fatalf("keep a workflow core state of %s: %v", key, err)
		}
	}
	applied := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from core_events where core = $1`, workflowcore.Name).Scan(&n); err != nil {
			t.Fatalf("count the events the workflow core applied: %v", err)
		}
		return n
	}
	started := func() *workflowRuntime {
		return coreRuntime(t, pool, workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core))
	}

	for boot := int64(1); boot <= 2; boot++ {
		before := applied()
		if err := started().booted(ctx, boot); err != nil {
			t.Fatalf("boot %d: %v", boot, err)
		}
		if wrote := applied() - before; wrote != 0 {
			t.Errorf("boot %d wrote %d rows to the workflow core's record of %d issues that owe it no work; want none", boot, wrote, len(issues))
		}
	}

	const owed = core.EffectID(9)
	before := applied()
	if err := started().owedTaskDelivered(ctx, issues[0], owed, time.Now()); err != nil {
		t.Fatalf("tell the core of %s of the delivery of effect %d: %v", issues[0], owed, err)
	}
	if wrote := applied() - before; wrote != 1 {
		t.Fatalf("the delivery of effect %d to %s wrote %d rows to the workflow core's record; want 1, the row the count must see", owed, issues[0], wrote)
	}
}

// The boot applies nothing to the workflow core: the core takes no event that says the runner
// started again, so the boot spends no key of the workflow core under the key of its fact
// (workflowRuntime.booted, bootFact), and the state the runner keeps of each issue (core_subjects),
// its runner time and its last minted id, stands as it stood before the boot. Both issues, one of the
// daemon's project and one of another project on the same database, hold such a state and a record
// the core loads.
func TestTheBootAppliesNothingToTheWorkflowCore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	kept := []struct {
		issue       record.Issue
		now, minted int64
	}{
		{record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: "LEGION-208", Title: "own", Phase: phase.Planning, Generation: 1, Status: "in_progress"}, 1_000, 3},
		{record.Issue{Key: "OTHER-7", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "OTHER",
			Tree: "OTHER-7", Title: "other", Phase: phase.Planning, Generation: 1, Status: "in_progress"}, 2_000, 5},
	}
	for _, k := range kept {
		putOutboxIssue(t, pool, records, k.issue)
		if _, err := pool.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, $3, $4)`,
			workflowcore.Name, k.issue.Key, k.now, k.minted); err != nil {
			t.Fatalf("keep a workflow core state of %s: %v", k.issue.Key, err)
		}
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := coreRuntime(t, pool, engine)

	const boot = 42
	if err := w.booted(ctx, boot); err != nil {
		t.Fatalf("boot: %v", err)
	}
	_, key := w.bootFact(boot)
	if key != fmt.Sprintf("boot:LEGION:%d", boot) {
		t.Fatalf("the boot's key = %q, want the boot's own fact's", key)
	}
	var spent int
	if err := pool.QueryRow(ctx, `select count(*) from core_events where core = $1 and key = $2`, workflowcore.Name, key).Scan(&spent); err != nil {
		t.Fatalf("count the workflow core's events under %s: %v", key, err)
	}
	if spent != 0 {
		t.Errorf("the workflow core spent the boot's key %s on %d issues; want none: the boot applies nothing to the core", key, spent)
	}
	for _, k := range kept {
		var now, minted int64
		if err := pool.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2`,
			workflowcore.Name, k.issue.Key).Scan(&now, &minted); err != nil {
			t.Fatalf("read the workflow core state of %s: %v", k.issue.Key, err)
		}
		if now != k.now || minted != k.minted {
			t.Errorf("after the boot the workflow core state of %s stands at runner time %d with minted id %d; want %d and %d as before the boot",
				k.issue.Key, now, minted, k.now, k.minted)
		}
	}
}

// A point of an obligation of the daemon's project that fell due while the daemon was down fires
// at the outbox's first sweep after its boot (outbox.Run, which wakes every lane with a row; the
// point's core_point row runs on its lane), within the runner's allowance of ten seconds of the
// outbox's start (decision D7 of INFRA-3570's plan for the runner's due times): the planner's
// completion owed the implementer a task that reached no one by its work point, so the owner's
// notice is queued once. A due point of an
// issue of another project on the same database is left to that project's daemon: its row stays
// and its key is spent by nobody. The daemon's one clock, its runner's and its outbox's, stands
// three minutes on, past the work point (two minutes, the deliver bound) and short of the
// alert point, as a daemon down that long boots. The outbox holds every other row (hold), so
// only the points run.
func TestTheOutboxsFirstSweepFiresTheDuePointsOfItsProjectsObligations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	const other = "OTHER-7"
	putOutboxIssue(t, rig.pool, record.NewStore(), record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "OTHER", Tree: other, Title: "other", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	if _, err := rig.pool.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ($1, 'OTHER', '{}')`, workflowcore.Name); err != nil {
		t.Fatalf("keep the obligation table of project OTHER: %v", err)
	}
	enqueueOutbox(t, rig.pool, record.NewStore(), mustOutboxRow(t, other, record.CorePoint{Core: workflowcore.Name, Project: "OTHER", ID: 1, Due: 1,
		Obligation: record.ObligationRef{Kind: "step", Subject: other + "/default/1/implementer/1", Episode: 1}, Point: "work"}, time.UnixMilli(1)))
	ownerNotices := func() int {
		var n int
		if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
			rig.issue.Key, string(record.OutboxKindNotice), string(record.CoreObligationOwnerNotice)).Scan(&n); err != nil {
			t.Fatalf("count the owner notices of %s: %v", rig.issue.Key, err)
		}
		return n
	}
	if n := ownerNotices(); n != 0 {
		t.Fatalf("owner notices of %s before the boot = %d, want none: the case's own premise", rig.issue.Key, n)
	}
	w := coreRuntime(t, rig.pool, rig.engine)
	clock := clocktest.New(time.Now().Add(3 * time.Minute))
	w.now = clock.Now
	w.runner.WithClock(clock)
	if err := w.booted(ctx, 42); err != nil {
		t.Fatalf("boot: %v", err)
	}
	out := w.newOutbox(nil, rig.sup, nil, nil, false)
	out.hold = func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindCorePoint }
	running, stop := context.WithCancel(ctx)
	ran := make(chan struct{})
	started := time.Now()
	go func() { out.Run(running); close(ran) }()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the outbox's run to return", ran) })

	told := testwait.Until(t, "the outbox's first sweep to run the work point", func() (time.Time, bool) { return time.Now(), ownerNotices() > 0 })
	if after := told.Sub(started); after > 10*time.Second {
		t.Fatalf("the outbox told the owner of %s %s after it started; want within the runner's allowance of 10s", rig.issue.Key, after)
	}
	stop()
	testwait.Receive(t, "the outbox's run to return after its stop", ran)
	if n := ownerNotices(); n != 1 {
		t.Fatalf("owner notices of %s after the outbox's first sweep = %d, want the one its work point owes", rig.issue.Key, n)
	}
	var left int
	if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'core_point' and issue = $1`, other).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 || coreKeySpent(t, rig.pool, other, "point:OTHER:1") {
		t.Fatalf("the outbox left %d points of %s, and spent its point's key: %v; want its point left whole for the daemon of project OTHER",
			left, other, coreKeySpent(t, rig.pool, other, "point:OTHER:1"))
	}
}

// The daemon's own completion route decides through the workflow core's runner
// (api.Options.Completions, openWorkflow's runner): the planner's completion, posted to the daemon
// as its plugin posts it, moves the issue on, and the runner spends the completion's event key on
// the issue.
func TestTheDaemonsCompletionRouteAppliesThroughTheWorkflowCore(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	var keys []string
	rows, err := r.st.Pool().Query(context.Background(), `select key from core_events where core = $1 and subject = $2 order by key`, workflowcore.Name, r.key)
	if err != nil {
		t.Fatalf("read the keys the workflow core spent on %s: %v", r.key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if strings.HasPrefix(key, "handoff:") {
			return
		}
	}
	t.Fatalf("the workflow core of %s spent %v, want the planner's completion's event key (handoff:…)", r.key, keys)
}
