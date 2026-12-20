package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A launch's run of the boot gate as the pane user answers the gate's refusal, which quotes the
// pi-legion manifest of the pane user's own Oh My Pi profile: a pane writes that profile, so a
// manifest whose version is a megabyte makes the refusal a megabyte. A launch fails with that
// refusal, and supervise logs a launch's failure whole ("supervise: launch failed", and
// storetext.LogWhole's parts of the rest), so the error the run of the gate answers carries at
// most paneuser.LineKept bytes of what the helper wrote, as every other value a pane chose does
// (docs/deployment.md, "Running panes as their own user").
func TestALaunchsGateRefusalCarriesABoundedPartOfWhatThePanesHelperWrote(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"
	wrote := mark + strings.Repeat("Q", 1<<20)
	pane := paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone, Error: wrote})}})
	gate := pluginGate{
		env: map[string]string{"PATH": "/usr/bin:/bin"}, workDir: t.TempDir(),
		invocation: "omp", contract: 1, timeout: time.Minute, log: quietLogger(), pane: pane,
	}

	err := gate.verifyBeforeLaunch(context.Background())

	if err == nil || !strings.Contains(err.Error(), mark) {
		t.Fatalf("the launch's run of the gate answered %v, want the refusal its helper answered", err)
	}
	if kept := strings.Count(err.Error(), "Q"); kept > paneuser.LineKept {
		t.Errorf("the gate's refusal carries %d bytes of the %d its helper wrote, want at most %d (paneuser.LineKept)", kept, len(wrote), paneuser.LineKept)
	}
}
