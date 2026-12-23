package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestFlowTargetTakesEffectAtBoot(t *testing.T) {
	t.Parallel()
	const project, first, waiting = "FP", "FP-1", "FP-2"
	natsURL := workflowNATS(t)
	clock := newWaveClock()
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	file := filepath.Join(t.TempDir(), "legion.yaml")
	writeTarget := func(target int) {
		t.Helper()
		body := fmt.Sprintf(`project: FP
state_dir: %q
postgres_dsn: %q
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: ./dispatch-token
projects:
  FP:
    flow_target_hours:
      %s: %d
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key: implement-test-key
  review:
    app_id: "2"
    private_key: review-test-key
nats_urls: [%q]
`, cfg.StateDir, cfg.PostgresDSN, liveRepo, target, natsURL)
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loadTarget := func() map[string]config.Project {
		t.Helper()
		loaded, err := config.Load(file, func(string) string { return "" })
		if err != nil {
			t.Fatalf("load the changed legion.yaml: %v", err)
		}
		return loaded.Projects
	}
	writeTarget(24)
	cfg.Projects = loadTarget()
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: clock}
	r.boot()
	r.move(1, "todo", 2)
	r.waitSlot(first)
	fixture := loadFlowEnvelopes(t)
	r.publishPull(fixture, "pr-1-opened", true)
	r.publishPull(fixture, "pr-1-closed", true)
	r.move(2, "todo", 2)
	waitingBefore := func(stage string) {
		t.Helper()
		state, _ := settled(t, r.d, stage+" records "+waiting, func(state api.State) bool {
			return holdsSlot(state, waiting) || state.Issues[waiting].WaitingLine != nil
		})
		if holdsSlot(state, waiting) || state.Issues[waiting].WaitingLine == nil {
			t.Fatalf("%s: got %s admitted, want it waiting at flow limit 1", stage, waiting)
		}
		wantFlowTargetReading(t, state, liveRepo, 24, 1)
	}
	waitingBefore("first boot")
	writeTarget(48)
	waitingBefore("edited file before restart")
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.cfg.Projects = loadTarget()
	r.boot()
	r.waitSlot(waiting)
	state := r.state()
	wantFlowTargetReading(t, state, liveRepo, 48, 2)
}

func wantFlowTargetReading(t *testing.T, state api.State, repo string, target, limit int) {
	t.Helper()
	data, err := json.Marshal(state.Admission.Flow)
	if err != nil {
		t.Fatal(err)
	}
	var flow struct {
		Repositories []struct {
			Repo        string
			TargetHours json.RawMessage
			Limit       *int
		}
	}
	if err := json.Unmarshal(data, &flow); err != nil {
		t.Fatal(err)
	}
	for _, r := range flow.Repositories {
		if r.Repo != repo {
			continue
		}
		if string(r.TargetHours) != fmt.Sprint(target) && string(r.TargetHours) != fmt.Sprintf(`%q`, fmt.Sprint(target)) || r.Limit == nil || *r.Limit != limit {
			t.Fatalf("%s flow reading: got %s, want T=%d and limit=%d", repo, data, target, limit)
		}
		return
	}
	t.Fatalf("%s flow reading: got no repository in %s, want T=%d and limit=%d", repo, data, target, limit)
}
