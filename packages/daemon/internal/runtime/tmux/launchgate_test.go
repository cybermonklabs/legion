package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The launch gate runs first of every launch, Spawn's and Resume's alike, and a launch it refuses
// starts nothing: no tmux command runs, no file of the claim's is written — its secrets, its
// system prompt, its gh bundle — a resume searches for no session, and the launch's error carries
// the gate's whole reason. Once the gate passes, the same launch opens its pane.
func TestALaunchItsGateRefusesStartsNothing(t *testing.T) {
	t.Parallel()
	const refusal = "boot gate: pi-legion 1.57.0 is installed but not loaded by omp (disabled or unregistered): run OMP_PROFILE=gate omp plugin list"
	var refuses atomic.Bool
	var ran atomic.Int32
	refuses.Store(true)
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.LaunchGate = func(context.Context) error {
			ran.Add(1)
			if refuses.Load() {
				return errors.New(refusal)
			}
			return nil
		}
	})
	spec := f.spec(t, claim.RoleTester)

	if _, err := f.Spawn(context.Background(), spec); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("the spawn the gate refused answered %v, want an error carrying the gate's reason %q", err, refusal)
	}
	resume := spec
	resume.ResumeSessionFile = filepath.Join(t.TempDir(), "recorded.jsonl")
	if _, err := f.Resume(context.Background(), nil, resume); err == nil || !strings.Contains(err.Error(), refusal) || errors.Is(err, runtime.ErrSessionFileMissing) {
		t.Fatalf("the resume the gate refused answered %v, want an error carrying the gate's reason %q, before any search for its session", err, refusal)
	}
	if n := ran.Load(); n != 2 {
		t.Errorf("the gate ran %d times for two launches, want once for each", n)
	}
	if len(f.argvs) != 0 {
		t.Errorf("a launch the gate refused ran tmux: %q", f.argvs)
	}
	if entries, err := os.ReadDir(runtime.SecretsDir(f.stateDir)); err == nil && len(entries) > 0 {
		t.Errorf("a launch the gate refused wrote %d entries under %s", len(entries), runtime.SecretsDir(f.stateDir))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	refuses.Store(false)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("the spawn the gate let through: %v", err)
	}
	if pairs := f.pairs(t); len(pairs) == 0 {
		t.Errorf("the spawn the gate let through opened no window")
	}
}
