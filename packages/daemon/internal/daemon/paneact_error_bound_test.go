package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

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
