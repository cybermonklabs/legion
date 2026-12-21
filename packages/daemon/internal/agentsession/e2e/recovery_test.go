package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestExecutorReconcile kills the driver with SIGKILL while a turn's tool runs, and starts it
// again. A tool still running is attached and its result collected; one that exited while no
// driver ran is collected; one whose executor record was deleted, after its executor and toolwrap
// were killed too, is shown to the model as a call that may have run. No tool runs twice: each
// writes one line to a file outside the harness when it starts.
//
// Control (c-recovery): a driver that ignores the executor's answer to Reconcile reports the
// running tool as one that may have run, and the attach case fails.
func TestExecutorReconcile(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		t.Run("a running tool is attached", func(t *testing.T) {
			r, sid, call := startToolThenKillDriver(t, m, "e2e-long", "long")
			if rec, ok := r.record(sid, call); !ok || rec.State != toolwrap.StateRunning {
				t.Fatalf("the tool's record is %+v, want it running while no driver runs", rec)
			}
			r.start(r.driverRole())
			r.checkCollected(sid, call, "long", "long-finished")
		})
		t.Run("a tool that exited is collected", func(t *testing.T) {
			r, sid, call := startToolThenKillDriver(t, m, "e2e-exited", "exited")
			testwait.Eventually(t, "the tool to exit while no driver runs", func() bool {
				rec, ok := r.record(sid, call)
				return ok && rec.State == toolwrap.StateExited
			})
			r.start(r.driverRole())
			r.checkCollected(sid, call, "exited", "exited-finished")
		})
		t.Run("a call whose record is lost may have run", func(t *testing.T) {
			r, sid, call := startToolThenKillDriver(t, m, "e2e-lost", "lost")
			if m == apart {
				r.kill9("executor")
			}
			rec, ok := r.record(sid, call)
			if !ok || rec.PGID == 0 {
				t.Fatalf("the tool's record is %+v, want its process group", rec)
			}
			killGroup(rec)
			testwait.Eventually(t, "the tool's toolwrap and process group to go", func() bool {
				return errors.Is(syscall.Kill(-rec.PGID, 0), syscall.ESRCH) && errors.Is(syscall.Kill(rec.Supervisor, 0), syscall.ESRCH)
			})
			if err := os.Remove(r.recordPath(sid, call)); err != nil {
				t.Fatal(err)
			}
			if m == apart {
				r.start("executor")
			}
			r.start(r.driverRole())
			end := r.waitTurnEnd(sid, 1)
			if end.Code != event.CodeDone {
				t.Fatalf("the turn ended %s, want done", end.Code)
			}
			evs := r.events(sid)
			ev, res, ok := resultOf(t, evs, call)
			if !ok || res.Status != event.StatusMayHaveRun || ev.Author != event.AuthorDriver {
				t.Fatalf("the call's result is %+v by %s, want may_have_run by the driver", res, ev.Author)
			}
			if n := len(ofKind(evs, event.KindToolStarted)); n != 1 {
				t.Errorf("the log holds %d tool_started, want one: the call must not run again", n)
			}
			if marks := readLines(t, filepath.Join(r.workDir, "e2e-lost.marks")); len(marks) != 1 {
				t.Errorf("the tool started %d times, want once", len(marks))
			}
			shown := r.shownResult(t, "lost", call)
			if !shown.isError || !strings.Contains(shown.text, "may have run") {
				t.Errorf("the model read the call's result as %+v, want an error saying it may have run", shown)
			}
		})
	})
}

// startToolThenKillDriver starts a rig, prompts a session with prompt, waits until the tool of the
// call the model makes has written its start mark to e2e-<rule>.marks, and kills the driver with
// SIGKILL. It answers the rig, the session and the call.
func startToolThenKillDriver(t *testing.T, m mode, prompt, rule string) (*rig, uuid.UUID, string) {
	t.Helper()
	r := newRig(t, m)
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, prompt+": run the command.", "")
	started := r.waitEvent(sid, "the tool to start", event.KindToolStarted, nil)
	call := decode[event.ToolStarted](t, started).CallID
	testwait.Eventually(t, "the tool to write its start mark", func() bool {
		return len(readLines(t, filepath.Join(r.workDir, "e2e-"+rule+".marks"))) == 1
	})
	r.kill9(r.driverRole())
	return r, sid, call
}

// checkCollected checks that the call's own result, with want in its output, ended the turn, that
// the tool started once, and that the model read that result.
func (r *rig) checkCollected(sid uuid.UUID, call, rule, want string) {
	t := r.t
	t.Helper()
	end := r.waitTurnEnd(sid, 1)
	if end.Code != event.CodeDone {
		t.Fatalf("the turn ended %s, want done", end.Code)
	}
	evs := r.events(sid)
	ev, res, ok := resultOf(t, evs, call)
	if !ok || res.Status != event.StatusOK || ev.Author != event.AuthorExecutor || !strings.Contains(resultText(res), want) {
		t.Fatalf("the call's result is %+v by %s, want the tool's own result holding %q", res, ev.Author, want)
	}
	if n := len(ofKind(evs, event.KindToolStarted)); n != 1 {
		t.Errorf("the log holds %d tool_started, want one", n)
	}
	if marks := readLines(t, filepath.Join(r.workDir, "e2e-"+rule+".marks")); len(marks) != 1 {
		t.Errorf("the tool started %d times, want once", len(marks))
	}
	if shown := r.shownResult(t, rule, call); shown.isError || !strings.Contains(shown.text, want) {
		t.Errorf("the model read the call's result as %+v, want the tool's output", shown)
	}
}

// shownResult is the result of call as the model read it in the request that followed it.
func (r *rig) shownResult(t *testing.T, rule, call string) toolResultBlock {
	t.Helper()
	for _, req := range r.model.forRule(t, rule) {
		for _, res := range req.toolResults() {
			if res.call == call {
				return res
			}
		}
	}
	t.Fatalf("no request the model got shows the result of %s", call)
	return toolResultBlock{}
}
