package supervise

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type engineSpecFixture func(context.Context, Claim, runtime.SessionStart) (runtime.SpawnSpec, error)

func (f engineSpecFixture) EngineSpawnSpec(ctx context.Context, c Claim, start runtime.SessionStart) (runtime.SpawnSpec, error) {
	return f(ctx, c, start)
}

func TestLaunchSelectsTheTypedEngineSpecSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		mode       string
		withSource bool
	}{
		{"A2 uses its own source", "a2", true},
		{"A2 cannot fall back to A1", "a2", false},
		{"A1 needs no engine source", "a1", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			start := runtime.SessionStart{Mode: row.mode, RuntimeHandle: "rh_fixture"}
			h.m.deps.PrepareEngineLaunch = func(context.Context, Claim) (runtime.SessionStart, error) { return start, nil }
			if row.withSource {
				h.m.deps.EngineSpecs = engineSpecFixture(func(_ context.Context, c Claim, got runtime.SessionStart) (runtime.SpawnSpec, error) {
					if got != start || c.Token != rootToken {
						t.Fatalf("engine spec got claim %q and start %+v", c.Token, got)
					}
					return runtime.SpawnSpec{Env: map[string]string{"FIXTURE": "engine"}}, nil
				})
			}
			spec, err := h.m.spawnSpec(t.Context(), "boot", false)
			if row.mode == "a2" && !row.withSource {
				if err == nil || !strings.Contains(err.Error(), "no A2 launch builder") {
					t.Fatalf("A2 without a source got %+v, %v", spec.Session, err)
				}
			} else if err != nil || spec.Claim != rootToken || spec.BootToken != "boot" {
				t.Fatalf("launch spec identity was not filled: claim=%q, boot=%q, error=%v", spec.Claim, spec.BootToken, err)
			}
			if row.mode == "a2" {
				if len(h.specs.claims) != 0 {
					t.Fatalf("A2 used the A1 source %d times", len(h.specs.claims))
				}
				if row.withSource && (spec.Session != start || spec.PhaseCommits.Known || spec.Env["FIXTURE"] != "engine") {
					t.Fatalf("A2 start was lost or read the legacy phase: %+v", spec.Session)
				}
			} else if len(h.specs.claims) != 1 || !spec.PhaseCommits.Known {
				t.Fatal("A1 did not use its phase-aware launch source")
			}
		})
	}
}
