package daemon

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAnEmptySettingWithNoRecordedRunAddsNoAgentBootRequirements(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	logged := &syncBuffer{}
	cfg := config.Config{Runtime: config.Runtime{Name: "kubernetes"}}
	p := plan{project: "legion"}
	var runtimeRuns *taskwayRuns
	p.setAgentRuns = func(runs *taskwayRuns) { runtimeRuns = runs }
	if err := prepareAgentRuns(t.Context(), cfg, &p, st, nil, slog.New(slog.NewJSONHandler(logged, nil))); err != nil {
		t.Fatal(err)
	}
	if p.agentRuns != nil || p.agentRegistry != nil || runtimeRuns != nil {
		t.Fatal("empty setting installed agent support")
	}
	if strings.Contains(logged.String(), "taskway:") {
		t.Errorf("empty setting added a log: %s", logged.String())
	}
	if err := decideAgentRuns(t.Context(), p, nil, nil, nil); err != nil {
		t.Errorf("empty setting added a boot refusal: %v", err)
	}
	if err := wireAgentReports(p.agentRuns, plainDispatch{}, nil, quietLogger()); err != nil {
		t.Errorf("empty setting needs a report sender: %v", err)
	}
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Locator: agentPodLocator(token, 1)}
	c.Locator.Sandbox.Namespace, c.Locator.Sandbox.Container = "legion-test", runtime.IssuePodContainer
	c.Locator.Incarnation = runtime.SandboxIncarnation(c.Locator.Sandbox.PodUID, 1)
	if _, err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskwayRun(t.Context(), store.TaskwayRun{Claim: token, Generation: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := prepareAgentRuns(t.Context(), cfg, &p, st, liveClaimsOf(t, st, p.project), quietLogger()); err != nil {
		t.Fatal(err)
	}
	if p.agentRuns == nil || p.agentRegistry == nil || runtimeRuns == nil {
		t.Fatal("recorded living run did not activate recovery")
	}
}

// TestABootThatRestoresAgentRunsReadsTheLiveClaimsOnce has recorded runs in its world, because a
// project that ran an agent program keeps that record at every later boot.
func TestABootThatRestoresAgentRunsReadsTheLiveClaimsOnce(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	var run previousRun
	for _, key := range []string{cfg.Project + "-1", cfg.Project + "-2"} {
		c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateReady)
		c.Locator = agentPodLocator(c.Token, c.Generation)
		c.Locator.Sandbox.Namespace, c.Locator.Sandbox.Container = "legion-test", runtime.IssuePodContainer
		c.Locator.Incarnation = runtime.SandboxIncarnation(c.Locator.Sandbox.PodUID, c.Generation)
		run.claims = append(run.claims, c)
	}
	putPreviousRun(t, cfg, run)
	st := openTestStore(t, cfg)
	for _, c := range run.claims {
		if err := st.RecordTaskwayRun(t.Context(), store.TaskwayRun{Claim: c.Token, Generation: c.Generation}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	trace := &claimsTrace{}
	o := fakeRuntime(agentProgramRuntime{Runtime: fake.NewRuntime()}, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.storeTracer = trace
	type bootResult struct {
		restored int
		sent     []tracedStatement
	}
	ready := make(chan bootResult, 1)
	o.bootSupervisor = func(s *supervisor) {
		boot := bootResult{sent: trace.since(0)}
		for _, c := range run.claims {
			if s.deps.AgentRun(c.Token, c.Generation) {
				boot.restored++
			}
		}
		ready <- boot
	}
	startDaemon(t, cfg, o)
	boot := <-ready
	if boot.restored != len(run.claims) {
		t.Fatalf("UNKNOWN: the boot restored %d of %d agent runs, so its reads show nothing about a boot that does", boot.restored, len(run.claims))
	}
	claims, runs := countReads(claimsReads(t, boot.sent), "internal/store Store.LiveClaimsTx 1"), 0
	for _, statement := range boot.sent {
		if strings.Contains(statement.SQL, "taskway_runs") {
			runs++
		}
	}
	if claims != 1 || runs != 1 {
		t.Errorf("the boot read the live claims in %d statements and their agent runs in %d, want one each", claims, runs)
	}
}
