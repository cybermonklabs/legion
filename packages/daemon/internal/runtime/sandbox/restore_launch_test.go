package sandbox

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A todo's relaunch of an issue that a move to backlog saved at its generation asks for the restore
// of that work (runtime.SpawnSpec.RestoreSavedWork). The start that the role's launcher is sent
// tells the role shimwire.RestoreSavedWorkEnv=1, which its shim reads from its own environment
// before the agent starts and its `legion working-copy` reads after. A launch into a new pod, the
// backlog's pod being gone, is told it, and so is a resume into a kept pod. A later generation that
// asks for no restore is not told it, so the restore is not carried on. A spec may not set the
// variable itself.
func TestATodosRelaunchTellsItsRoleToRestoreTheSavedWork(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	restoring := workerSpec(t)
	restoring.RestoreSavedWork = true
	loc := g.spawn(restoring)
	if got := startEnv(lastStart(t, g, workerToken))[shimwire.RestoreSavedWorkEnv]; got != "1" {
		t.Fatalf("the restoring launch into a new pod was told %s=%q, want 1", shimwire.RestoreSavedWorkEnv, got)
	}

	next := restoring
	next.Generation, next.BootToken, next.ResumeSessionFile, next.RestoreSavedWork = 2, "boot-tester-g2", resumeSession, false
	kept, err := g.r.Resume(g.ctx, &loc, next)
	if err != nil {
		t.Fatalf("Resume generation 2 with no restore: %v", err)
	}
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("generation 2 moved from pod %s to %s, want its pod kept", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
	}
	start := lastStart(t, g, workerToken)
	if value, told := startEnv(start)[shimwire.RestoreSavedWorkEnv]; start.Generation != 2 || told {
		t.Fatalf("generation %d, which asks for no restore, was told %s=%q", start.Generation, shimwire.RestoreSavedWorkEnv, value)
	}

	next.Generation, next.BootToken, next.RestoreSavedWork = 3, "boot-tester-g3", true
	third, err := g.r.Resume(g.ctx, &kept, next)
	if err != nil {
		t.Fatalf("Resume generation 3 with the restore: %v", err)
	}
	if third.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("generation 3 moved from pod %s to %s, want its pod kept", loc.Sandbox.PodUID, third.Sandbox.PodUID)
	}
	start = lastStart(t, g, workerToken)
	if got := startEnv(start)[shimwire.RestoreSavedWorkEnv]; start.Generation != 3 || got != "1" {
		t.Fatalf("the restoring resume into the kept pod, generation %d, was told %s=%q, want generation 3 told 1", start.Generation, shimwire.RestoreSavedWorkEnv, got)
	}

	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	spec.Env[shimwire.RestoreSavedWorkEnv] = "1"
	if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "Env sets "+shimwire.RestoreSavedWorkEnv) {
		t.Errorf("prepare of a spec that sets %s = %v, want a refusal naming it", shimwire.RestoreSavedWorkEnv, err)
	}
}
