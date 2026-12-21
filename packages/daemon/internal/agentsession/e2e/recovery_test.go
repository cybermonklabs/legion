package e2e

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testport"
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

func TestAnExecutorThatIsGoneEndsItsCalls(t *testing.T) {
	removeRecords := func(r *rig) {
		if err := os.RemoveAll(r.recordDir); err != nil {
			r.t.Fatal(err)
		}
	}
	crash := func(r *rig) {
		r.kill9("executor")
		for _, rec := range r.records() {
			killGroup(rec)
		}
	}
	for _, leg := range []struct {
		name string
		lose func(*rig, *client, uuid.UUID, func())
	}{
		{"restarted_without_records", func(r *rig, _ *client, _ uuid.UUID, restart func()) {
			crash(r)
			removeRecords(r)
			restart()
		}},
		{"replaced_by_a_new_id", func(r *rig, c *client, sid uuid.UUID, _ func()) {
			const replacement = "e2e-exec-2"
			work := r.startReplacementExecutor(replacement)
			if _, err := c.conn.CallExtension(c.ctx, legionacp.MethodWorkspace, legionacp.WorkspaceParams{
				SessionID: sid.String(), Reason: legionacp.WorkspacePause,
				Workspace: &legionacp.WorkspaceRef{ExecutorID: replacement, Dir: work},
			}); err != nil {
				r.t.Fatal(err)
			}
			crash(r)
			if err := r.log.RemoveExecutor(r.ctx, executorID); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"records_removed_while_running", func(r *rig, _ *client, _ uuid.UUID, restart func()) {
			ex := r.proc("executor")
			removeRecords(r)
			select {
			case <-ex.exited:
			case <-time.After(5 * time.Second):
				r.t.Fatal("the executor kept running without its records")
			}
			restart()
		}},
	} {
		t.Run(leg.name, func(t *testing.T) {
			r := newRig(t, apart)
			startExecutor, runReply := r.executorWithRunReply()
			startExecutor()
			r.start("driver")
			r.start("gateway")
			c := r.dial()
			sid := r.session(c)
			c.prompt(sid, "e2e-lost: run the command.", "")
			start := r.waitEvent(sid, "the tool to start", event.KindToolStarted, nil)
			call := decode[event.ToolStarted](t, start).CallID
			rec := testwait.Until(t, "the tool's record to say running", func() (toolwrap.Record, bool) {
				rec, ok := r.record(sid, call)
				return rec, ok && rec.State == toolwrap.StateRunning
			})
			if leg.name == "records_removed_while_running" {
				t.Cleanup(func() { killGroup(rec) })
			}
			testwait.Receive(t, "the executor's successful Run reply", runReply)
			leg.lose(r, c, sid, startExecutor)
			var evs []event.Event
			if !testwait.Holds(10*time.Second, 25*time.Millisecond, func() bool {
				evs = r.events(sid)
				_, _, hasResult := resultOf(t, evs, call)
				return hasResult && len(ofKind(evs, event.KindTurnEnded)) > 0
			}) {
				t.Fatal("the call never ended")
			}
			ev, result, _ := resultOf(t, evs, call)
			end := ofKind(evs, event.KindTurnEnded)[0]
			if result.Status != event.StatusMayHaveRun || ev.Author != event.AuthorDriver ||
				ev.Epoch != start.Epoch || end.Epoch != start.Epoch || decode[event.TurnEnded](t, end).Code != event.CodeDone {
				t.Fatalf("call ended %s by %s at epoch %d, turn ended %+v at epoch %d; want may_have_run and done at original epoch %d",
					result.Status, ev.Author, ev.Epoch, decode[event.TurnEnded](t, end), end.Epoch, start.Epoch)
			}
			if n := len(ofKind(evs, event.KindToolStarted)); n != 1 {
				t.Fatalf("the log holds %d tool_started, want one", n)
			}
		})
	}
}

// Buffer the Run reply before the crash so the driver can finish reading it after the executor
// dies. The running record alone can appear before the executor has sent that reply.
func (r *rig) executorWithRunReply() (start func(), replied <-chan struct{}) {
	r.t.Helper()
	runReply := make(chan struct{}, 1)
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: r.executorAddr})
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.URL.Path != "/run" || resp.StatusCode != http.StatusOK {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		select {
		case runReply <- struct{}{}:
		default:
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	r.t.Cleanup(server.Close)
	return func() {
		args := append(r.args("executor"), "--executor-url", server.URL)
		p := r.spawnCommand("executor", r.workDir, args)
		r.waitListening(p, r.executorAddr)
	}, runReply
}

func (r *rig) startReplacementExecutor(id string) string {
	r.t.Helper()
	work, records, output := r.mkdir(id+"-work"), r.mkdir(id+"-records"), r.mkdir(id+"-output")
	addr := net.JoinHostPort(testport.LoopbackIP().String(), "0")
	p := r.spawnCommand(id, work, r.executorArgs(id, addr, records, output, work))
	row := testwait.Until(r.t, "the replacement executor to register", func() (sessionlog.Executor, bool) {
		select {
		case <-p.exited:
			r.t.Fatalf("%s exited before it registered (%v):\n%s", id, p.err, tail(p.log))
		default:
		}
		row, err := r.log.ResolveExecutor(r.ctx, id)
		if err != nil && !errors.Is(err, sessionlog.ErrNoExecutor) {
			r.t.Fatal(err)
		}
		return row, err == nil
	})
	r.waitListening(p, strings.TrimPrefix(row.URL, "http://"))
	return work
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
