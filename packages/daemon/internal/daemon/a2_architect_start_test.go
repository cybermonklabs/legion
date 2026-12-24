package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestAnA2RootsArchitectIsStartedOnceAndNoPassSendsItsWorkAgain(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	root := r.waitingRoot()
	root.Engine = dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 1}
	r.put(root)
	r.admitPass()
	if held := architectStartCount(t, r.pool, mainPathRoot); held != 1 {
		t.Fatalf("admission wrote %d architect start rows of the A2 root %s, want its one first start", held, mainPathRoot)
	}
	r.runStarts()
	pending := r.machine().Claim().Pending
	if pending == nil || !strings.Contains(pending.Task, "custody of "+mainPathRoot+" in A2") {
		t.Fatalf("the A2 architect's first turn = %#v, want its custody task", pending)
	}
	r.bringUp()
	r.takeTheTask()
	r.recordClaim()
	registerProjectController(t, r.pool, mainPathProject)
	for range 4 {
		r.admitPass()
	}
	if held := architectStartCount(t, r.pool, mainPathRoot); held != 0 {
		t.Fatalf("four more passes wrote %d architect start rows of the A2 root %s, want none: its first turn is sent once", held, mainPathRoot)
	}
}
