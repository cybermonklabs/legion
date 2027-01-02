package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheSweepEndsNoWorkerForItsSilence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const issue = "LEGION-512"
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	silent := time.Now().Add(-50 * time.Hour)
	seedWorkflowTree(t, dsn, "legion", record.Issue{
		Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: issue,
		Title: "A long quiet turn", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, supervise.Claim{
		Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateWorking, Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl",
		PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(token),
		LastTurnStart: silent, LastTurnEnd: silent.Add(-time.Hour),
	})
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.PutClaimStep(ctx, token, supervise.StepRecord{At: silent, TurnStartedAt: silent, Tool: "bash",
		CallID: "toolu_quiet", StartedAt: silent}); err != nil {
		t.Fatalf("record the worker's last step: %v", err)
	}
	rt := fake.NewRuntime()
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(ctx)
	if err != nil {
		t.Fatalf("read the seeded claim: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the seeded claim: %v", err)
	}
	s := &supervision{cfg: config.Config{Project: "legion"}, log: quietLogger(),
		plan:    plan{clock: stillClock{}, project: "legion", orphanSweep: time.Hour},
		runtime: rt, supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}

	for range 3 {
		s.sweepOnce(ctx)
	}

	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the quiet worker is not supervised")
	}
	testwait.Returns(t, "the worker's machine's decisions in flight to end", m.Wait)
	if c := m.Claim(); c.State != supervise.StateWorking || c.Generation != 1 || c.Session != "ses_implementer" {
		t.Fatalf("after the sweeps the worker is %s at generation %d on %q, want it working at generation 1 on ses_implementer",
			c.State, c.Generation, c.Session)
	}
	for _, method := range []string{"Stop", "Resume", "Spawn"} {
		if calls := rt.CallsOf(method); len(calls) != 0 {
			t.Fatalf("the sweeps asked the runtime %d times to %s the worker 50 hours after its last step, want never", len(calls), method)
		}
	}
}
