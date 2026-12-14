package sandbox

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
)

func TestEverySandboxRunningPatchTakesTheGate(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"role", "controller", "cache"} {
		t.Run(kind, func(t *testing.T) {
			reader := &placementStateReader{state: dispatch.Privacy{State: dispatch.PrivacyPublic}}
			gate := privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
			gate.Refresh(t.Context())
			g := newRig(t, nil, withOptions(func(o *Options) { o.Privacy = gate; o.PrivateSessionDSNClass = "project-private-login" }))
			closeProject := func() {
				since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				reader.mu.Lock()
				reader.state = dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}
				reader.mu.Unlock()
				gate.Refresh(g.ctx)
			}
			before := len(g.writes())
			var err error
			if kind == "cache" {
				repo := workerSpec(t).Repository
				s, createErr := g.r.ensureCacheSandbox(g.ctx, CacheSandboxName(testProject, repo), repo)
				if createErr != nil {
					t.Fatal(createErr)
				}
				s, err = g.r.suspend(g.ctx, s)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.r.awaitPodGone(g.ctx, s, true); err != nil {
					t.Fatal(err)
				}
				before = len(g.writes())
				closeProject()
				err = g.r.reconcileCachePod(g.ctx, s, repo)
			} else {
				g.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					closeProject()
					return false, nil, nil
				})
				spec := workerSpec(t)
				if kind == "controller" {
					spec = controllerSpec(t)
				}
				_, err = g.r.Spawn(g.ctx, spec)
			}
			if err == nil || !strings.Contains(err.Error(), string(privacy.StoreFencePending)) {
				t.Fatalf("Running attempt = %v, want current store-fence hold", err)
			}
			for _, write := range g.writes()[before:] {
				if write.resource != "sandboxes" || write.verb != "patch" {
					continue
				}
				var ops []jsonPatchOp
				if err := json.Unmarshal([]byte(write.patch), &ops); err != nil {
					t.Fatal(err)
				}
				for _, op := range ops {
					if op.Path == "/spec/operatingMode" && op.Value == modeRunning {
						t.Fatal("held Sandbox was patched Running")
					}
				}
			}
		})
	}
}
