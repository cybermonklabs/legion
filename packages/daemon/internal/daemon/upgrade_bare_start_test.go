package daemon

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The upgrade past 20261222232922_idle_release_removed gives each claim an uncommitted idle
// release stopped one bare start: the role's own claim, the issue's tree and its generation, no
// phase and no task. 20261222232925_claim_suspension_removed leaves that claim queued with its
// session kept. The boot's fact then starts every queued claim that owns an open step of its issue
// (workflow's startQueuedOwners), and the bare start does not hold that start back: StartFor counts
// only a queued start of the step's own phase, and the bare start names none. So the claim has two
// start rows when the outbox first runs them, and a project's resume starts the queued owners the
// same way (workflow's projectResumed). The outbox runs one lifecycle row of an issue at a time
// (record's outboxLaneFree), so the two run one after the other, in either order.
//
// Both run, and the runtime is asked for one launch of the claim: the first row brings the queued
// claim back, and the second finds it launching, a state no start's decision brings back again (the
// outbox's start executor), so it starts nothing. The control is the first row alone, which
// launches the claim once.
func TestAnUpgradesBareStartAndTheBootsStartOfOneClaimLaunchItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		bootFirst bool
	}{
		{name: "the upgrade's bare start runs first"},
		{name: "the boot's start runs first", bootFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := pg.Worker(context.Background(), pg.ClassSupervise)
			pool := isolatedOutboxPool(t)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			const key = "LEGION-1"
			implementer := mustClaimToken(t, key, claim.RoleImplementer)
			seedWorkflowTreeIn(t, st, "legion", record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
				supervise.Claim{Token: implementer, Project: "legion", Tree: key, Issue: key, Role: claim.RoleImplementer, Generation: 1,
					State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(),
					Session: "ses_implementer", SessionFile: filepath.Join(t.TempDir(), "implementer.jsonl")})
			// The upgrade's start of the role's own claim, as 20261222232922 writes it.
			records := record.NewStore()
			bare, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleImplementer, Generation: 1}, time.Now().UTC())
			if err != nil {
				t.Fatalf("build the upgrade's start: %v", err)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.Enqueue(ctx, tx, bare)
			}); err != nil {
				t.Fatalf("queue the upgrade's start: %v", err)
			}

			rt := fake.NewRuntime()
			sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				RefreshGate:    supervise.NewRefreshGate(0),
				Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
			}
			t.Cleanup(sup.stop)
			stored, err := sup.LiveClaims(ctx)
			if err != nil {
				t.Fatalf("read the live claims: %v", err)
			}
			if _, err := sup.restore(ctx, stored); err != nil {
				t.Fatalf("restore the stored claims: %v", err)
			}

			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			starts := startRowsInOrder(t, pool, key)
			if len(starts) != 2 || starts[0].Phase != "" || starts[0].RuleResume || starts[1].Phase != phase.Implementing || !starts[1].RuleResume {
				t.Fatalf("the starts of the implementer = %+v, want the upgrade's bare start and then the boot's resume of its phase: the case's own premise", starts)
			}

			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
				githubAPI: newBranchGitHub(t, nil, branchExists).url,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
				}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			order := []bareOrBootStart{starts[0], starts[1]}
			if tc.bootFirst {
				order = []bareOrBootStart{starts[1], starts[0]}
			}
			for i, start := range order {
				if err := runner.execute(ctx, start.row); err != nil {
					t.Fatalf("run start row %d (phase %q): %v", start.row.ID, start.Phase, err)
				}
				machine, found := sup.Machine(implementer)
				if !found {
					t.Fatalf("after start row %d the supervisor holds no machine of %s", start.row.ID, implementer)
				}
				machine.Wait()
				// After the first row this is the control: the instrument sees the one launch the
				// first row asks for. After the second, a launch of its own would make it two.
				if got := len(launchesOf(rt, implementer)); got != 1 {
					t.Fatalf("after %d of the two start rows the runtime was asked for %d launches of %s, want one: %v",
						i+1, got, implementer, launchesOf(rt, implementer))
				}
				if state := machine.Claim().State; state == supervise.StateQueued || state == supervise.StateFailed {
					t.Fatalf("after start row %d the implementer is %s, want it brought back", start.row.ID, state)
				}
			}
		})
	}
}

// bareOrBootStart is one supervise start row of an issue, with the phase it names and whether it
// is a resume by rule, the boot's mark (record.SuperviseRequest.RuleResume).
type bareOrBootStart struct {
	row        record.OutboxRow
	Phase      phase.Phase
	RuleResume bool
}

// startRowsInOrder is every supervise start row of issue, oldest first.
func startRowsInOrder(t *testing.T, pool *store.Pool, issue string) []bareOrBootStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []bareOrBootStart
	for rows.Next() {
		var start bareOrBootStart
		var payload []byte
		if err := rows.Scan(&start.row.ID, &payload); err != nil {
			t.Fatalf("read the start rows of %s: %v", issue, err)
		}
		start.row.Issue, start.row.Kind, start.row.Payload, start.row.NextAt = issue, record.OutboxKindSupervise, json.RawMessage(payload), time.Now()
		var request record.SuperviseRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Fatalf("decode start row %d of %s: %v", start.row.ID, issue, err)
		}
		start.Phase, start.RuleResume = request.Phase, request.RuleResume
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	return starts
}
