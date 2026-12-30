package daemon

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnEmptySettingWithNoRecordedRunAddsNoAgentBootRequirements(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	logged := &syncBuffer{}
	cfg := config.Config{Runtime: config.Runtime{Name: "kubernetes"}}
	p := plan{project: "legion"}
	var runtimeRuns *taskwayRuns
	p.setAgentRuns = func(runs *taskwayRuns) { runtimeRuns = runs }
	if err := prepareAgentRuns(t.Context(), cfg, &p, st, slog.New(slog.NewJSONHandler(logged, nil))); err != nil {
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
	if err := prepareAgentRuns(t.Context(), cfg, &p, st, quietLogger()); err != nil {
		t.Fatal(err)
	}
	if p.agentRuns == nil || p.agentRegistry == nil || runtimeRuns == nil {
		t.Fatal("recorded living run did not activate recovery")
	}
}
