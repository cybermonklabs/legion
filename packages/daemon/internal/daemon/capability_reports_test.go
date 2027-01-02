package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func supervisorOf(t *testing.T, claims ...supervise.Claim) *supervisor {
	t.Helper()
	return supervisorOn(t, supervise.Deps{}, claims...)
}

func supervisorOn(t *testing.T, on supervise.Deps, claims ...supervise.Claim) *supervisor {
	t.Helper()
	deps := supervise.Deps{
		Clock:          on.Clock,
		Runtime:        on.Runtime,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	all := make([]*supervise.Machine, 0, len(claims))
	for _, c := range claims {
		m, err := supervise.NewMachine(context.Background(), deps, c)
		if err != nil {
			t.Fatalf("build the machine of %s: %v", c.Token, err)
		}
		all = append(all, m)
	}
	sup := &supervisor{}
	sup.all.Store(&all)
	return sup
}

func TestDeploymentWithoutASupervisorRendersNoSession(t *testing.T) {
	t.Parallel()
	s := &supervision{cfg: config.Config{Runtime: config.Runtime{Name: "tmux"}}, log: quietLogger(), refreshGate: supervise.NewRefreshGate(0)}
	if d := s.deployment(); d.Sessions != nil {
		t.Fatalf("deployment sessions = %+v, want none", d.Sessions)
	}
}

type redactionBranch struct {
	Row        string `json:"row"`
	Upstream   string `json:"upstream"`
	Credential string `json:"credential"`
	Redacted   string `json:"redacted"`
}

func redactionBranches(t *testing.T) []redactionBranch {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "capability-redaction.json"))
	if err != nil {
		t.Fatalf("read the redaction fixture: %v", err)
	}
	var fixture struct {
		Branches []redactionBranch `json:"branches"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the redaction fixture: %v", err)
	}
	return fixture.Branches
}

func wantStateRedacted(t *testing.T, d *daemon, issue string, branches []redactionBranch) {
	t.Helper()
	body := d.stateBody()
	for _, branch := range branches {
		if bytes.Contains(body, []byte(branch.Credential)) {
			t.Errorf("the state carries the credential %q of the %s row: %s", branch.Credential, branch.Row, body)
		}
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	view := state.Issues[issue].Architect
	if view == nil || view.Capabilities == nil {
		t.Fatalf("the state shows the architect as %+v, want its capability report", view)
	}
	for _, branch := range branches {
		if want := (api.CapabilityGap{Name: branch.Row, Detail: branch.Redacted}); !slices.Contains(view.Capabilities.Open, want) {
			t.Errorf("the claim's view is open on %+v, want %+v", view.Capabilities.Open, want)
		}
		i := slices.IndexFunc(state.Capabilities, func(row api.CapabilityState) bool { return row.Name == branch.Row })
		if i < 0 || state.Capabilities[i].Status != capabilities.StatusOpen || !strings.HasSuffix(state.Capabilities[i].Detail, ": "+branch.Redacted) {
			t.Errorf("the deployment's rows are %+v, want %s open on %q", state.Capabilities, branch.Row, branch.Redacted)
		}
	}
}

func TestStateShowsAStoredReportRedactedAfterARestart(t *testing.T) {
	t.Parallel()
	branches := redactionBranches(t)
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	spawn := architect()
	token := d.spawn(spawn)
	admitIssue(t, cfg, spawn.Issue, claim.RoleArchitect, token)
	readyClaim(t, d, rt, token)
	ready := d.claim(token)
	d.stop()
	rebindHeldPorts(t, &cfg)

	raw := capabilities.Report{
		Claim: token, Generation: ready.Generation, Locator: *ready.Locator,
		MeasuredAt: time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC), ReportedAt: time.Date(2026, 10, 11, 9, 0, 1, 0, time.UTC),
		ElapsedMs: 900,
	}
	for _, branch := range branches {
		raw.Rows = append(raw.Rows, capabilities.Row{Name: capabilities.Name(branch.Row), Detail: branch.Upstream})
	}
	st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if err := st.PutCapabilityReport(context.Background(), raw); err != nil {
		t.Fatalf("store the raw report: %v", err)
	}

	restarted := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	if after := restarted.claim(token); !claimHeldIn(after, supervise.StateReady, restarted.stored(token)) || !reflect.DeepEqual(after.Locator, ready.Locator) {
		t.Fatalf("after the restart the claim is %+v, want it re-adopted as %+v", after, ready)
	}
	wantStateRedacted(t, restarted, spawn.Issue, branches)
}
