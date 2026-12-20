package tmux

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// With no pane user, a resume of a recorded file that is there resumes that file, whether or not
// the launch's sessions directories can be resolved: the recorded path is read first, and the
// directories are resolved only when the recorded path is not there, as sessionFileOf did on main.
// Only a deployment that names a pane user resolves every directory first, for the carry that
// runs before that user's search. A deployment that names no pane user gets no new launch failure
// from a sessions directory it never needed to read.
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
