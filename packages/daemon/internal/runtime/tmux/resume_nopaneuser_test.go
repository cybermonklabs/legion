package tmux

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestAResumeWithNoPaneUserOfARecordedFileThatIsThereNeedsNoSessionsDirectory(t *testing.T) {
	t.Parallel()
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.Launchers = map[runtime.Backend]Launcher{runtime.BackendOmp: unresolvedSessions{NewOmpLauncher(nil, "omp")}}
	})
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSessionFile = filepath.Join(t.TempDir(), "sessions", resumeFolder, name)
	writeSession(t, spec.ResumeSessionFile, time.Now())

	if _, err := f.Resume(context.Background(), nil, spec); err != nil {
		t.Fatalf("Resume of the recorded file %s, which is there, = %v; want it resumed with no sessions directory resolved", spec.ResumeSessionFile, err)
	}
	if command := openedCommand(f); !strings.Contains(command, "--resume="+spec.ResumeSessionFile) {
		t.Errorf("the pane's command = %q, want it to resume the recorded file %s", command, spec.ResumeSessionFile)
	}
}
