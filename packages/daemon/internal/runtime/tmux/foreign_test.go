package tmux

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// sandboxLocator is a locator an older daemon's pod runtime recorded: no pane of this daemon's tmux
// server runs its process.
func sandboxLocator(t *testing.T, project, issue string, role claim.Role) runtime.Locator {
	t.Helper()
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation("pod-uid-1", 3),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-" + strings.ToLower(issue), PodUID: "pod-uid-1", Container: runtime.IssuePodContainer, Generation: 3},
	}
	if err := loc.Validate(); err != nil {
		t.Fatal(err)
	}
	return loc
}

func paneSessions(f *fakeServerRuntime) string {
	return filepath.Join(f.stateDir, "home", ".omp", "agent", "sessions")
}

func opened(argvs [][]string) bool {
	return slices.ContainsFunc(argvs, func(argv []string) bool { v := verb(argv); return v == "new-window" || v == "split-window" })
}

// The tmux runtime acts on no locator another runtime recorded: each call is refused, naming the
// claim, and runs no tmux. The control is a runtime that takes the locator for one of its panes: the
// probe answers, or runs tmux.
func TestALocatorOfAnotherRuntimeIsRefusedAndRunsNoTmux(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakeServerRuntime(t, staticCredential, nil)
	loc := sandboxLocator(t, "omp", "LEGION-43", claim.RoleTester)
	want := fmt.Sprintf(`tmux runtime cannot act on a "sandbox" locator (%s)`, loc.Claim)

	if _, err := f.Probe(ctx, loc); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Probe = %v, want an error holding %q", err, want)
	}
	if err := f.Stop(ctx, loc); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Stop = %v, want an error holding %q", err, want)
	}
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSessionFile = filepath.Join(t.TempDir(), "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	writeSession(t, spec.ResumeSessionFile, time.Now())
	if _, err := f.Resume(ctx, &loc, spec); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Resume over a locator of another runtime = %v, want an error holding %q", err, want)
	}
	if len(f.argvs) != 0 {
		t.Errorf("a refused locator ran tmux: %q", f.argvs)
	}
}
