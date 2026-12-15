package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
// the workflow core's runner over it as openWorkflow builds them, and nothing else.
func coreRuntime(t *testing.T, pool *store.Pool, engine *workflow.Engine) *workflowRuntime {
	return &workflowRuntime{pool: pool, records: record.NewStore(), engine: engine, handlers: []intake.Handler{engine},
		runner: workflowcore.Runner(pool, workflowcore.New(record.NewStore(), engine)).WithClock(engine),
		tokens: outboxTokens{}, projectID: "legion", dispatchProject: "LEGION", stateDir: t.TempDir(), log: quietLogger()}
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
