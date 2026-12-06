package daemon

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLastPublicExperimentDrawsSurviveAnOutageWhileLaunchesHold(t *testing.T) {
	t.Parallel()
	cfg, board := newPrivacyDaemonBoard(t, "public")
	project := cfg.Projects[cfg.Project]
	project.Memory = config.Memory{Mode: config.ExperimentOn, ConfigFiles: []string{"/pod-only/shared.yml"}}
	cfg.Projects[cfg.Project] = project
	cfg.Runtime.Kubernetes.Pod.Volumes = []corev1.Volume{{Name: "overlays", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "overlays"}}}}}
	cfg.Runtime.Kubernetes.Pod.VolumeMounts = []corev1.VolumeMount{{Name: "overlays", MountPath: "/pod-only"}}
	cfg.InitExperimentPolicy()
	cfg.RecordOverlaySharedStore(map[string]bool{"/pod-only/shared.yml": true})
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	client := dispatch.New(cfg.DispatchURL, dispatch.BearerTransport(workflowDispatchToken, http.DefaultTransport))
	gate := privacy.New(cfg.Project, client, privacy.Options{Clock: clock})
	if read := gate.Refresh(t.Context()); read.Err != nil {
		t.Fatal(read.Err)
	}
	policy := experimentPolicy(cfg, gate)
	draw := func(current func() []config.Experiment) string {
		t.Helper()
		for _, declared := range current() {
			if declared.Name != config.MemoryExperimentName {
				continue
			}
			arm, err := experiment.Draw(declared, func(uint64) (uint64, error) {
				t.Fatal("an on-mode draw read randomness")
				return 0, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			return arm
		}
		t.Fatal("the policy lost the memory experiment")
		return ""
	}
	if got := draw(policy); got != config.MemoryVariantMemory {
		t.Fatalf("public draw = %q", got)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens, o.privacyClock = &workflowTokenRecorder{}, clock
	var logs syncBuffer
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	unavailable := privacyFixture(t, "unavailable")
	board.answer.Store(&unavailable)
	clock.AwaitArmed(t, "the daemon privacy poll before aging the public answer", 1)
	clock.Advance(privacy.FreshFor + time.Second)
	if read := gate.Current(); read.Err != privacy.ErrStale {
		t.Fatalf("public answer did not become stale: %+v", read)
	}
	if got := draw(policy); got != config.MemoryVariantMemory {
		t.Fatalf("stale last-public draw changed to %q", got)
	}
	if read := gate.Refresh(t.Context()); read.Err == nil || read.Privacy.State != dispatch.PrivacyPublic {
		t.Fatalf("failed read did not retain public: %+v", read)
	}
	if got := draw(policy); got != config.MemoryVariantMemory {
		t.Fatalf("failed last-public draw changed to %q", got)
	}
	if why := gate.LaunchHold(t.Context()); why != privacy.StateUnread {
		t.Fatalf("the failed public read did not hold launches: %s", why)
	}
	issue := cfg.Project + "-81900"
	d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "held during the public outage"})
	testwait.Eventually(t, "the daemon launch to meet the failed-state gate", func() bool {
		return strings.Contains(logs.String(), "supervise: the privacy gate holds this launch")
	})
	if starts := privacyStarts(rt); starts != 0 {
		t.Fatalf("a launch escaped the failed-state gate: %d starts", starts)
	}
	unknown := privacy.New(cfg.Project, client, privacy.Options{Clock: clock})
	if got := draw(experimentPolicy(cfg, unknown)); got != "" {
		t.Fatalf("a first-unread state admitted a shared-store arm: %q", got)
	}
}
