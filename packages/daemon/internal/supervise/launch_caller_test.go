package supervise

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// callerKinds is the caller kind of each context a launch handed its spec builder and its runtime
// (githubrate.CallerOf), by the step that was handed it.
type callerKinds struct {
	mu    sync.Mutex
	steps map[string][]string
}

func (k *callerKinds) add(step string, ctx context.Context) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.steps == nil {
		k.steps = map[string][]string{}
	}
	k.steps[step] = append(k.steps[step], githubrate.CallerOf(ctx))
}

func (k *callerKinds) of(step string) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.steps[step]...)
}

// kindSpecs is a spec builder that notes the caller kind of each build's context.
type kindSpecs struct {
	Specs
	kinds *callerKinds
}

func (s kindSpecs) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	s.kinds.add("spec", ctx)
	return s.Specs.SpawnSpec(ctx, c)
}

// A launch builds its spec and starts its process on a context tagged with the launch's caller
// kind (LaunchCaller): the daemon's spec builder reads a reviewer's base from GitHub and the role
// file, and the runtime mints the role's credentials, so every GitHub call a launch makes counts
// under launch unless a read inside it names a narrower kind (role_file), and none under other.
func TestALaunchCountsItsGitHubCallsUnderTheLaunchKind(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	h := newBareHarness(t)
	h.token = c.Token
	kinds := &callerKinds{}
	h.deps.Specs = kindSpecs{Specs: h.specs, kinds: kinds}
	h.rt.OnSpawn = func(ctx context.Context) error {
		kinds.add("spawn", ctx)
		return nil
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)

	h.launch()
	for _, step := range []string{"spec", "spawn"} {
		got := kinds.of(step)
		if len(got) == 0 {
			t.Fatalf("the launch handed its %s no context", step)
		}
		for _, kind := range got {
			if kind != LaunchCaller {
				t.Fatalf("the launch's %s ran under the caller kinds %q, want each %q", step, got, LaunchCaller)
			}
		}
	}
}
