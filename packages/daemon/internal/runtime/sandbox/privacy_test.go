package sandbox

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestEverySandboxCreateOfTheRuntimeTakesTheGate(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"role", "controller", "cache", "probe"} {
		t.Run(kind, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			if kind == "controller" {
				spec = controllerSpec(t)
			}
			l, err := g.r.prepare(spec)
			if err != nil {
				t.Fatal(err)
			}
			since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			reader := &placementStateReader{state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}}
			g.r.privacy = privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
			g.r.privacy.Refresh(g.ctx)
			create := func() error {
				switch kind {
				case "role", "controller":
					_, err := g.r.createSandbox(g.ctx, l)
					return err
				case "cache":
					_, err := g.r.ensureCacheSandbox(g.ctx, CacheSandboxName(testProject, workerSpec(t).Repository), workerSpec(t).Repository)
					return err
				case "probe":
					_, outcome, created := g.r.createProbe(g.ctx, "held-probe", testImage, func() (*unstructured.Unstructured, error) {
						return encodeProbe(g.r.probeManifest("held-probe", ImageProbe{}, time.Time{}))
					}, time.Second)
					if !created {
						return fmt.Errorf("probe create: %+v", outcome)
					}
				}
				return nil
			}
			if err := create(); err == nil || !strings.Contains(err.Error(), string(privacy.StoreFencePending)) {
				t.Fatalf("create = %v, want the current store fence hold", err)
			}
			list, err := g.r.sandboxClient().List(g.ctx, metav1.ListOptions{})
			if err != nil || len(list.Items) != 0 {
				t.Fatalf("held create left Sandboxes: %v, %v", list, err)
			}
			reader.mu.Lock()
			reader.state = dispatch.Privacy{State: dispatch.PrivacyPublic}
			reader.mu.Unlock()
			g.r.privacy.Refresh(g.ctx)
			if err := create(); err != nil {
				t.Fatalf("public create = %v", err)
			}
			list, err = g.r.sandboxClient().List(g.ctx, metav1.ListOptions{})
			if err != nil || len(list.Items) != 1 {
				t.Fatalf("public create left Sandboxes: %v, %v", list, err)
			}
		})
	}
}

func TestPrivateSpecPreservesThePublicSpecExceptForTheEnvoyBearer(t *testing.T) {
	t.Parallel()
	spec := runtime.SpawnSpec{
		Secrets:  map[string]string{"ENVOY_TOKEN": "shared", "ENVOY_TOKEN_FILE": "/shared", "NATS_NKEY_SEED": "seed", "PRIVATE_NAME_RULES": "keep"},
		Env:      map[string]string{"ENVOY_TOKEN": "shared", "ENVOY_TOKEN_FILE": "/shared", "NATS_NKEY_SEED_FILE": "/seed", "OTEL_RESOURCE_ATTRIBUTES": "public", "LEGION_SLACK_CHANNELS": "channels"},
		Variants: []runtime.Variant{{Name: "shared"}},
	}
	filtered := privateSpec(spec)
	if !reflect.DeepEqual(filtered.Secrets, map[string]string{"NATS_NKEY_SEED": "seed", "PRIVATE_NAME_RULES": "keep"}) ||
		!reflect.DeepEqual(filtered.Env, map[string]string{"NATS_NKEY_SEED_FILE": "/seed", "OTEL_RESOURCE_ATTRIBUTES": "public", "LEGION_SLACK_CHANNELS": "channels"}) ||
		!reflect.DeepEqual(filtered.Variants, spec.Variants) {
		t.Fatalf("private spawn spec = %+v", filtered)
	}
	if len(spec.Secrets) != 4 || len(spec.Env) != 5 {
		t.Fatal("private filtering mutated a public spawn spec")
	}
}

type placementStateReader struct {
	mu    sync.Mutex
	state dispatch.Privacy
}

func (r *placementStateReader) ProjectPrivacy(context.Context, string) (dispatch.Privacy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state, nil
}

func TestEveryPodMakingGateChecksTheCurrentFenceEpoch(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reader := &placementStateReader{state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}}
	gate := privacy.New("ACME", reader, privacy.Options{PrivateLoginConfigured: true})
	gate.Refresh(context.Background())
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Privacy = gate
		o.PlacementLock = &sync.RWMutex{}
		o.PrivateSessionDSNClass = "project-private-login"
	}))
	if release, err := g.r.podMakingGate(g.ctx, privacy.LoginPrivate); err == nil {
		release()
		t.Fatal("a private create was permitted before the store fence")
	}
	reader.mu.Lock()
	reader.state.Confirmations = []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since.Add(-time.Second), ConfirmedAt: since}}
	reader.mu.Unlock()
	gate.Refresh(g.ctx)
	if release, err := g.r.podMakingGate(g.ctx, privacy.LoginPrivate); err == nil {
		release()
		t.Fatal("an earlier fence opened the current closing")
	}
	reader.mu.Lock()
	reader.state.Confirmations[0].ClosingSince = since
	reader.mu.Unlock()
	gate.Refresh(g.ctx)
	release, err := g.r.podMakingGate(g.ctx, privacy.LoginPrivate)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if release, err := g.r.podMakingGate(g.ctx, privacy.LoginPublic); err == nil {
		release()
		t.Fatal("a public template reused private readiness")
	}
}
