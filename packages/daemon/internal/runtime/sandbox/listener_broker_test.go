package sandbox

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func listenerBroker(o *Options) {
	o.AgentSecrets = &AgentSecrets{URL: keptBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
	o.ListenerBroker = true
}

func noEnvoyBearerSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	spec.Secrets = maps.Clone(spec.Secrets)
	delete(spec.Secrets, envoyTokenKey)
	return spec
}

func TestListenerBrokerNeedsTheExchangeIdentityAndNoBearer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		move func(*Options)
		want string
	}{
		"no exchange audience": {func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: keptBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour}
			o.ListenerBroker = true
		}, "ListenerBroker is set but AgentSecrets names no exchange audience"},
		"an Envoy bearer among the launch secrets": {func(o *Options) {
			listenerBroker(o)
			o.LaunchSecrets = []string{envoyTokenKey}
		}, "ListenerBroker is set but LaunchSecrets names ENVOY_TOKEN"},
		"control: the exchange audience and no bearer": {listenerBroker, ""},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			tc.move(&opts)
			_, err := configure(opts)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("configure = %v, want it configured", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configure = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

func TestAStartReplacesAKeptPodThatWouldHoldNoEnvoyCredential(t *testing.T) {
	t.Parallel()
	t.Run("no Envoy bearer", func(t *testing.T) {
		g := newRig(t, nil, withOptions(builtBeforeTheBroker))
		loc := g.spawn(workerSpec(t))
		holder := &podHolder{}
		r2 := restartedOver(t, g, loc, func(o *Options) {
			listenerBroker(o)
			holder.hold(o)
		})
		holder.wantReplacedOnceFree(t, g, r2, loc, noEnvoyBearerSpec(t), "it carries no exchange identity", "envoy_token_file is not set")
	})

	t.Run("control: the daemon holds the bearer", func(t *testing.T) {
		g := newRig(t, nil, withOptions(builtBeforeTheBroker))
		loc := g.spawn(workerSpec(t))
		r2 := restartedOver(t, g, loc, builtBeforeTheBroker)
		next := resumeTester(t, g, r2, loc)
		if next.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("Resume replaced the pod; this case is about the pod a launch keeps")
		}
		if start := startSent(t, g, 2); start.Files[envoyTokenKey] != "envoy-bearer" {
			t.Fatalf("the launch into the kept pod carries files %v, want the bearer as ENVOY_TOKEN", slices.Sorted(maps.Keys(start.Files)))
		}
	})
}

func TestAPodWithTheExchangeIdentityStartsWithNoEnvoyBearer(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(listenerBroker))
	spec := workerSpec(t)
	spec.Secrets = maps.Clone(spec.Secrets)
	delete(spec.Secrets, envoyTokenKey)
	loc := g.spawn(spec)
	if found := exchangeTokenVolumes(g.pod(loc.Sandbox.Name).Spec, testExchangeAudience); len(found) != 1 {
		t.Fatalf("the fresh pod projects %+v for the exchange, want its one token", found)
	}
	wantNoEnvoyBearer := func(what string, start shimwire.LauncherStart) {
		t.Helper()
		if _, carried := start.Files[envoyTokenKey]; carried {
			t.Errorf("%s carries ENVOY_TOKEN among its files", what)
		}
		if pointer, told := startEnv(start)["ENVOY_TOKEN_FILE"]; told {
			t.Errorf("%s tells its role ENVOY_TOKEN_FILE=%s, want none", what, pointer)
		}
	}
	wantNoEnvoyBearer("the launch that built its pod", lastStart(t, g, workerToken))

	r2 := restartedOver(t, g, loc, listenerBroker)
	next, err := r2.Resume(g.ctx, &loc, noEnvoyBearerSpec(t))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod; this case is about the pod a launch keeps")
	}
	wantNoEnvoyBearer("the launch that kept its pod", startSent(t, g, 2))
}
