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
// the workflow core wired over it as openWorkflow wires it (wireCore), and nothing else.
func coreRuntime(t *testing.T, pool *store.Pool, engine *workflow.Engine) *workflowRuntime {
	w := &workflowRuntime{pool: pool, records: record.NewStore(), engine: engine, handlers: []intake.Handler{engine},
		tokens: outboxTokens{}, projectID: "legion", dispatchProject: "LEGION", stateDir: t.TempDir(), log: quietLogger()}
	w.wireCore()
	return w
}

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
				if _, _, err := rig.sup.Create(ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
					Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1,
					Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}, ""); err != nil {
					t.Fatalf("create the implementer claim: %v", err)
				}
			}},
		{name: "a start that names no owed effect", noOwe: true, because: "the start carries out no effect of the core",
			claim: func(t *testing.T, rig oneStartRig) {
				if _, _, err := rig.sup.Create(ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
					Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1,
					Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}, ""); err != nil {
					t.Fatalf("create the implementer claim: %v", err)
				}
			}},
		{name: "a failed claim that keeps the task of an earlier entry", because: "the claim is retried with the task it kept, not given this one",
			claim: func(t *testing.T, rig oneStartRig) {
				machine, _, err := rig.sup.Create(ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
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
				machine.Wait()
			}
			if told := coreKeySpent(t, rig.pool, rig.issue.Key, workflowcore.DeliveredKey(owed)); told != tc.told {
				t.Fatalf("the core was told the delivery of effect %d: %v, want %v: %s", owed, told, tc.told, tc.because)
			}
		})
	}
}

// The boot tells the workflow core's state of each issue of the daemon's project that the runner
// restarted, under the key of the boot's fact (workflowRuntime.booted, restartCore), and leaves the
// issues of another project on the same database to that project's daemon. Both issues hold a state
// the runner keeps (core_subjects) and a record the core loads.
func TestTheBootTellsTheWorkflowCoreOfEachIssueOfItsProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const own, other = "LEGION-208", "OTHER-7"
	for _, issue := range []record.Issue{
		{Key: own, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: own,
			Title: "own", Phase: phase.Planning, Generation: 1, Status: "in_progress"},
		{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "OTHER", Tree: other,
			Title: "other", Phase: phase.Planning, Generation: 1, Status: "in_progress"},
	} {
		putOutboxIssue(t, pool, records, issue)
		if _, err := pool.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, 0, 0)`, workflowcore.Name, issue.Key); err != nil {
			t.Fatalf("keep a workflow core state of %s: %v", issue.Key, err)
		}
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	w := coreRuntime(t, pool, engine)

	const boot = 42
	if err := w.booted(ctx, boot); err != nil {
		t.Fatalf("boot: %v", err)
	}
	_, key := w.bootFact(boot)
	if key != fmt.Sprintf("boot:LEGION:%d", boot) {
		t.Fatalf("the boot's key = %q, want the boot's own fact's", key)
	}
	if !coreKeySpent(t, pool, own, key) {
		t.Fatalf("the workflow core of %s did not spend %s, want the boot's restart applied to it", own, key)
	}
	if coreKeySpent(t, pool, other, key) {
		t.Fatalf("the workflow core of %s spent %s, want nothing: it is an issue of another project's daemon", other, key)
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
		t.Fatalf("keep the outage row of project OTHER: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into core_issue_tables (core, project, issue, state) values ($1, 'OTHER', $2, '{}')`, workflowcore.Name, other); err != nil {
		t.Fatalf("keep the obligation table of %s: %v", other, err)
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
	t.Cleanup(func() { stop(); <-ran })

	told := testwait.Until(t, "the outbox's first sweep to run the work point", func() (time.Time, bool) { return time.Now(), ownerNotices() > 0 })
	if after := told.Sub(started); after > 10*time.Second {
		t.Fatalf("the outbox told the owner of %s %s after it started; want within the runner's allowance of 10s", rig.issue.Key, after)
	}
	stop()
	<-ran
	if n := ownerNotices(); n != 1 {
		t.Fatalf("owner notices of %s after the outbox's first sweep = %d, want the one its work point owes", rig.issue.Key, n)
	}
	var left int
	if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'core_point' and issue = $1`, other).Scan(&left); err != nil {
		t.Fatal(err)
	}
	otherKey := "point:OTHER:step:1:work:" + other + "/default/1/implementer/1"
	if left != 1 || coreKeySpent(t, rig.pool, other, otherKey) {
		t.Fatalf("the outbox left %d points of %s, and spent its point's key: %v; want its point left whole for the daemon of project OTHER",
			left, other, coreKeySpent(t, rig.pool, other, otherKey))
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
