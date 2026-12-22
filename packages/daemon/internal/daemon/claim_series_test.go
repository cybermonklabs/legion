package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestLivePluginContractGaugesAfterSupervisorRestore(t *testing.T) {
	t.Parallel()
	reg := metrics.New("LEGION", metrics.BuildInfo{}, metrics.Sets{Roles: []string{"tester"}, ClaimStates: []string{"ready"}})
	ctx := metrics.With(context.Background(), reg)
	st := &outboxClaimStore{}
	sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: newWaveClock(), Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		RefreshGate:    supervise.NewRefreshGate(0),
		PluginContract: 275,
	}
	t.Cleanup(sup.stop)
	var claims []supervise.Claim
	for i, version := range []int{190, 200} {
		issue := []string{"LEGION-1", "LEGION-2"}[i]
		token, err := claim.NewToken("legion", issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
			Generation: 1, State: supervise.StateReady, PluginContract: version,
			Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: "pod/1", Sandbox: &runtime.SandboxLocator{PodUID: "pod"}}}
		if err := st.PutClaim(ctx, supervise.StoredClaim(c)); err != nil {
			t.Fatal(err)
		}
		stored, ok, err := st.ReadClaim(ctx, token)
		if err != nil || !ok {
			t.Fatalf("read claim: %v, present %v", err, ok)
		}
		claims = append(claims, stored)
	}
	if _, err := sup.restore(ctx, claims); err != nil {
		t.Fatal(err)
	}
	close(sup.restored)
	<-sup.restored
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{`legion_live_claim_plugin_contract_min{project="LEGION"} 190`, `legion_live_claim_plugin_contract_max{project="LEGION"} 200`} {
		if !strings.Contains(w.Body.String(), sample) {
			t.Errorf("missing %q", sample)
		}
	}
}

func TestLivePluginContractGaugesAfterBoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-1"
	architect, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	locator := func(token claim.Token) *runtime.Locator {
		return &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: "pod/1",
			Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "pod", Container: "roles", Generation: 1}}
	}
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: issue, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: architect, Project: project, Tree: issue, Issue: issue, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateReady, Session: "ses_architect", SessionFile: filepath.Join(cfg.StateDir, "architect.jsonl"), PluginContract: 190, Locator: locator(architect)},
		supervise.Claim{Token: implementer, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Session: "ses_implementer", SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"), PluginContract: 200, Locator: locator(implementer)},
	)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.checkLaunch = func(context.Context, supervise.Claim) error { return treelifecycle.ErrCleanupReserved }
	d := startDaemon(t, cfg, o)
	testwait.Eventually(t, "the restored claims' plugin contract gauges", func() bool {
		status, body := d.request(http.MethodGet, "/metrics", nil, false)
		return status == http.StatusOK &&
			strings.Contains(string(body), fmt.Sprintf("legion_live_claim_plugin_contract_min{project=%q} 190", cfg.Project)) &&
			strings.Contains(string(body), fmt.Sprintf("legion_live_claim_plugin_contract_max{project=%q} 200", cfg.Project))
	})
}
