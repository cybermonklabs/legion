package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// TestExecutorReconcile kills the driver while a tool runs, then checks that the
// replacement collects that tool's own result, without starting it a second time.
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
	})
}

// TestExecutorReconcileStoppedCalls restarts the driver after a tool has exited
// or after its process and record are lost. Neither tool may run a second time.
func TestExecutorReconcileStoppedCalls(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		t.Run("a tool that exited is collected", func(t *testing.T) {
			t.Parallel()
			r, sid, call := startToolThenKillDriver(t, m, "e2e-exited", "exited")
			r.file("work/e2e-exited-go", "")
			if m == apart {
				r.waitEvent(sid, "the executor to commit the tool result while no driver runs", event.KindToolResult, func(ev event.Event) bool {
					return ev.Author == event.AuthorExecutor && decode[event.ToolResult](t, ev).CallID == call
				})
			} else {
				testwait.Eventually(t, "the tool to exit while no driver runs", func() bool {
					rec, ok := r.record(sid, call)
					return ok && rec.State == toolwrap.StateExited
				})
			}
			r.start(r.driverRole())
			r.checkCollected(sid, call, "exited", "exited-finished")
		})
		t.Run("a call whose record is lost may have run", func(t *testing.T) {
			t.Parallel()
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
			t.Parallel()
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
	p := r.spawnCommand(id, work, r.executorArgs(id, addr, records, output))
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

func TestColdRestartRebuildsCheckpointAndTail(t *testing.T) {
	r := newRig(t, apart)
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, "warm up before restart", "").wait(t, 15*time.Second)
	checkpoint := decode[event.Checkpoint](t, r.waitEvent(sid, "the opening checkpoint", event.KindCheckpoint, nil))
	testwait.Eventually(t, "the warm-up driver's lease to go idle", func() bool {
		return r.auditHead(sid).LeaseOwner == ""
	})
	const warmupRequests = 1
	testwait.Eventually(t, "the warm-up request to be recorded", func() bool {
		return len(r.model.requests(t)) == warmupRequests
	})
	old := r.proc("driver")
	if err := old.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the old driver to be stopped before the fixture writes", func() bool {
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", old.pid()))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(status, []byte("\nState:\tT"))
	})
	epoch, err := r.log.Acquire(r.ctx, sid, "checkpoint-fixture")
	if err != nil {
		t.Fatal(err)
	}
	checkpoint.Method = event.MethodSoft
	checkpoint.WindowItems = []event.Item{event.Text(event.RoleUser, "CP-1")}
	cp := auditEvent(t, event.KindCheckpoint, checkpoint)
	if _, err := r.log.Write(r.ctx, sid, epoch, cp); err != nil {
		t.Fatal(err)
	}
	if err := r.log.Release(r.ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	wake := c.submit(t, sid, "audit-pending-wake", "audit-pending-wake")
	tail := auditEvent(t, event.KindInput, event.Input{
		DeliveryID: "audit-quiet-tail", Source: event.SourceACP,
		Items: []event.Item{event.Text(event.RoleUser, "TL-1")},
	})
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Person("e2e-owner@example.com"), tail, sessionlog.AppendOpts{})
	if err != nil || seq <= wake.Seq {
		t.Fatalf("arrange quiet tail after pending wake: seq %d after %d, error %v", seq, wake.Seq, err)
	}
	if starts := ofKind(r.events(sid), event.KindTurnStarted); len(starts) != 1 {
		t.Fatalf("wake was served before restart: %d turns", len(starts))
	}
	r.kill9("driver")
	r.start("driver")
	end := r.waitTurnEnd(sid, 2)
	if end.Code != event.CodeDone || !containsSeq(end.InputSeqs, wake.Seq) {
		t.Fatalf("restarted turn = %+v, want done and taking input %d", end, wake.Seq)
	}
	reqs := testwait.Until(t, "the restarted model request", func() ([]modelRequest, bool) {
		reqs := r.model.requests(t)
		return reqs, len(reqs) > warmupRequests
	})
	for _, marker := range []struct{ text, failure string }{
		{"CP-1", "the restarted request lacks the checkpoint marker"},
		{"TL-1", "the restarted request lacks the tail marker"},
		{"audit-pending-wake", "the restarted request lacks the pending wake input"},
	} {
		if !bytes.Contains(reqs[warmupRequests].Request, []byte(marker.text)) {
			t.Fatal(marker.failure)
		}
	}
	served := 0
	for _, e := range ofKind(r.events(sid), event.KindTurnStarted) {
		if containsSeq(decode[event.TurnStarted](t, e).InputSeqs, wake.Seq) {
			served++
		}
	}
	head := r.auditHead(sid)
	if served != 1 || len(reqs) != warmupRequests+1 || head.OpenTurn != 0 || containsSeq(head.PendingInputs, wake.Seq) {
		t.Fatalf("pending wake served by %d turn starts and %d requests, want one of each and no pending work", served, len(reqs)-warmupRequests)
	}
}

func TestHeldChildWaitsForStartCommit(t *testing.T) {
	for _, name := range []string{"bash", "write"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, apart)
			r.startAll()
			c := r.dial()
			sid := r.session(c)
			wait, release := r.holdAuditEvent(sid, event.KindToolStarted, "")
			c.prompt(sid, "audit-"+name, "")
			wait()
			marker := filepath.Join(r.workDir, "audit-start")
			if len(ofKind(r.events(sid), event.KindToolStarted)) != 0 {
				t.Fatal("the start record is visible while its commit is held")
			}
			records := r.records()
			if len(records) != 1 {
				t.Fatalf("the held start has %d executor records, want one", len(records))
			}
			if records[0].State != toolwrap.StateStarting {
				testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the early release to produce its marker", func() bool {
					return len(readLines(t, marker)) > 0
				})
				t.Fatal("the tool ran before its start record committed")
			}
			if len(readLines(t, marker)) != 0 {
				t.Fatal("the tool ran before its start record committed")
			}
			release()
			if end := r.waitTurnEnd(sid, 1); end.Code != event.CodeDone {
				t.Fatalf("turn after tool start commit = %s, want done", end.Code)
			}
			if got := readLines(t, marker); len(got) != 1 || got[0] != "committed" {
				t.Fatalf("%s marker after commit = %q, want [committed]", name, got)
			}
			if starts := ofKind(r.events(sid), event.KindToolStarted); len(starts) != 1 {
				t.Fatalf("%d committed starts after release, want one", len(starts))
			}
		})
	}
}

func TestRecoveryFollowsTheModelsNextDecision(t *testing.T) {
	for _, leg := range []struct {
		name string
		call bool
	}{{"choose", true}, {"no-call", false}} {
		t.Run(leg.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, apart)
			r.startAll()
			c := r.dial()
			sid := r.session(c)
			rule := "audit-recover-" + leg.name
			c.prompt(sid, rule, "")
			start := r.waitEvent(sid, "the old call to start", event.KindToolStarted, nil)
			oldCall := decode[event.ToolStarted](t, start).CallID
			oldMarker := filepath.Join(r.workDir, "audit-old")
			testwait.Eventually(t, "the old call to write its marker", func() bool { return len(readLines(t, oldMarker)) == 1 })
			rec, ok := r.record(sid, oldCall)
			if !ok || rec.PGID <= 0 || rec.Supervisor <= 0 {
				t.Fatalf("old call has no active record: %+v", rec)
			}
			r.kill9("driver")
			r.kill9("executor")
			killGroup(rec)
			if err := os.Remove(r.recordPath(sid, oldCall)); err != nil {
				t.Fatal(err)
			}
			r.start("executor")
			newMarker := filepath.Join(r.workDir, "audit-new")
			if leg.call {
				wait, release := r.holdAuditEvent(sid, event.KindModelReply, "2")
				r.start("driver")
				wait()
				if len(readLines(t, newMarker)) != 0 || len(ofKind(r.events(sid), event.KindToolStarted)) != 1 {
					t.Fatal("the model's chosen call started before its reply committed")
				}
				release()
				testwait.WithinPolling(t, 10*time.Second, 25*time.Millisecond, "the model's chosen call did not run", func() bool {
					return len(readLines(t, newMarker)) > 0
				})
			} else {
				r.start("driver")
			}
			end := r.waitTurnEnd(sid, 1)
			evs := r.events(sid)
			starts := ofKind(evs, event.KindToolStarted)
			_, res, ok := resultOf(t, evs, oldCall)
			if end.Code != event.CodeDone || !ok || res.Status != event.StatusMayHaveRun || len(readLines(t, oldMarker)) != 1 {
				t.Fatalf("recovery ended %s, old result %+v (found %t); want done with the old call not repeated", end.Code, res, ok)
			}
			if shown := r.shownResult(t, rule, oldCall); !shown.isError || !strings.Contains(shown.text, "may have run") {
				t.Fatalf("the model was not told the old call may have run: %+v", shown)
			}
			if !leg.call {
				if len(starts) != 1 || len(readLines(t, newMarker)) != 0 {
					t.Fatal("recovery ran a tool though the model chose none")
				}
				return
			}
			if got := readLines(t, newMarker); len(got) != 1 || got[0] != "chosen" || len(starts) != 2 {
				t.Fatalf("the model's chosen call did not run exactly once: marker %q, %d starts", got, len(starts))
			}
			newCall := decode[event.ToolStarted](t, starts[1]).CallID
			for _, e := range ofKind(evs, event.KindModelReply) {
				reply := decode[event.ModelReply](t, e)
				for _, item := range reply.Items {
					if item.CallID == newCall && newCall != oldCall && start.Seq < e.Seq && e.Seq < starts[1].Seq {
						return
					}
				}
			}
			t.Fatal("the new start did not follow a committed reply planning that call")
		})
	}
}

func TestSecondDriverTakesOver(t *testing.T) {
	r := newRig(t, apart)
	r.start("gateway")
	r.start("executor")
	first := r.startAuditDriver("audit-first")
	c := r.dial()
	sid := r.session(c)
	turn := c.prompt(sid, "audit-transfer", "")
	start := r.waitEvent(sid, "the first driver's tool to start", event.KindToolStarted, nil)
	if h := r.auditHead(sid); h.LeaseOwner != first.role || h.Epoch != start.Epoch {
		t.Fatalf("first driver did not hold the started turn: %s at epoch %d", h.LeaseOwner, h.Epoch)
	}
	second := r.startAuditDriver("audit-second")
	if first.pid() == second.pid() {
		t.Fatal("the two drivers are not separate processes")
	}
	r.kill9(first.role)
	testwait.WithinPolling(t, 12*time.Second, 25*time.Millisecond, "the second driver did not finish the session: waiting for its new lease", func() bool {
		h := r.auditHead(sid)
		return h.LeaseOwner == second.role && h.Epoch > start.Epoch
	})
	r.file("work/audit-transfer-go", "")
	end, err := turn.end(10 * time.Second)
	if err != nil || end.Code != string(event.CodeDone) || end.Turn != 1 {
		t.Fatalf("the second driver did not finish the session: %+v (%v)", end, err)
	}
	ended := ofKind(r.events(sid), event.KindTurnEnded)
	if len(ended) != 1 || ended[0].Epoch <= start.Epoch {
		t.Fatalf("want one turn end on the replacement epoch: %+v", ended)
	}
}

func TestChildResumesOnAnotherDriver(t *testing.T) {
	r := newRig(t, apart)
	r.start("gateway")
	r.start("executor")
	c := r.dial()
	parent := r.session(c)
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(r.ctx))
	if _, err := conn.Exec(r.ctx, fmt.Sprintf(`
		create sequence audit_rejected_acquisitions;
		create function audit_parent_acquisition() returns trigger language plpgsql as $$
		begin
			if new.lease_owner = 'audit-parent-driver' and new.id <> '%s'::uuid and
			   new.lease_epoch > old.lease_epoch then
				perform nextval('audit_rejected_acquisitions');
				return null;
			end if;
			return new;
		end $$;
		create trigger audit_parent_acquisition before update on sessions
			for each row execute function audit_parent_acquisition()`, parent)); err != nil {
		t.Fatal(err)
	}
	p := r.startAuditDriver("audit-parent-driver")
	c.prompt(parent, "audit-parent", "")
	r.waitEvent(parent, "the parent to hold open a bash call", event.KindToolStarted, func(ev event.Event) bool {
		return decode[event.ToolStarted](t, ev).ExecutorID == executorID
	})
	parentEpoch := r.auditHead(parent).Epoch
	checkParent := func() {
		t.Helper()
		var live bool
		if err := conn.QueryRow(r.ctx, `select lease_owner = $2 and lease_epoch = $3
			and lease_expires_at > clock_timestamp() from sessions where id = $1`, parent, p.role, parentEpoch).Scan(&live); err != nil || !live {
			t.Fatalf("parent's initial lease %s/%d did not stay live: %v", p.role, parentEpoch, err)
		}
	}
	checkParent()
	child := r.child(parent)
	testwait.WithinPolling(t, 10*time.Second, 25*time.Millisecond, "the acquisition barrier to stop P from taking the child", func() bool {
		var blocked bool
		if err := conn.QueryRow(r.ctx, `select is_called from audit_rejected_acquisitions`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	if h := r.auditHead(child); h.Epoch != 0 {
		t.Fatalf("a driver acquired the child before C started: holder %q at epoch %d", h.LeaseOwner, h.Epoch)
	}
	original := r.startAuditDriver("audit-child-driver")
	start := r.waitEvent(child, "the child driver's bash call to start", event.KindToolStarted, nil)
	if h := r.auditHead(child); h.LeaseOwner != original.role || h.Epoch != start.Epoch {
		t.Fatalf("first child lease = %q/%d, want %q/%d", h.LeaseOwner, h.Epoch, original.role, start.Epoch)
	}
	replacement := r.startAuditDriver("audit-replacement-driver")
	r.kill9(original.role)
	testwait.WithinPolling(t, 12*time.Second, 25*time.Millisecond, "the child did not resume on the replacement driver", func() bool {
		checkParent()
		h := r.auditHead(child)
		if h.LeaseOwner == p.role {
			t.Fatal("the parent driver acquired the child")
		}
		return h.LeaseOwner == replacement.role && h.Epoch > start.Epoch
	})
	r.file("work/audit-child-go", "")
	end := r.waitEvent(child, "the child to end after takeover", event.KindSessionEnded, nil)
	if end.Epoch <= start.Epoch || decode[event.SessionEnded](t, end).Code != event.CodeDone {
		t.Fatalf("child ended without finishing on the replacement epoch: %+v", end)
	}
	checkParent()
	wake := r.waitEvent(parent, "the parent on its original lease to receive the child's end", event.KindInput, func(e event.Event) bool {
		in := decode[event.Input](t, e)
		return in.Source == event.SourceChildEnd && in.DeliveryID == event.ChildEndDeliveryID(child)
	})
	checkParent()
	r.file("work/audit-parent-go", "")
	r.waitEvent(parent, "the parent to take the delivered child end", event.KindTurnEnded, func(e event.Event) bool {
		return e.Epoch == parentEpoch && containsSeq(decode[event.TurnEnded](t, e).InputSeqs, wake.Seq)
	})
}

func auditEvent(t *testing.T, kind event.Kind, body any) event.Event {
	t.Helper()
	author := event.AuthorDriver
	if kind == event.KindInput {
		author = event.AuthorGateway
	}
	e, err := event.New(kind, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (r *rig) auditHead(sid uuid.UUID) sessionlog.Head {
	r.t.Helper()
	snap, err := r.log.Load(r.ctx, sid)
	if err != nil {
		r.t.Fatal(err)
	}
	return snap.Head
}

func (r *rig) startAuditDriver(owner string) *proc {
	r.t.Helper()
	dsn, err := url.Parse(r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("application_name", owner)
	dsn.RawQuery = query.Encode()
	file := r.file(owner+"-dsn", dsn.String()+"\n")
	p := r.spawnCommand(owner, r.workDir, append(r.args("driver"), "--owner", owner, "--postgres-dsn-file", file))
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(r.ctx))
	testwait.WithinPolling(r.t, 10*time.Second, 25*time.Millisecond, owner+" to open its database pool", func() bool {
		select {
		case <-p.exited:
			r.t.Fatalf("%s exited before startup: %v\n%s", owner, p.err, tail(p.log))
		default:
		}
		var online bool
		if err := conn.QueryRow(r.ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1)`, owner).Scan(&online); err != nil {
			r.t.Fatal(err)
		}
		return online
	})
	return p
}

func TestReplayAnswersSkippedInitialCompaction(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		for _, order := range []string{"no_prompt", "compact_first", "prompt_first"} {
			t.Run(order, func(t *testing.T) {
				const input = "answer the input queued beside the first compaction"
				r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, []string{"remote"}, []mockFields{
					compactionRule("initial-queued-input", input, mockFields{"text": "answered the queued input"}),
				})
				// Queue the inputs in the chosen order before allowing any driver to start.
				epoch, err := r.log.Acquire(r.ctx, sid, "audit-before-first-window")
				if err != nil {
					t.Fatal(err)
				}
				if order == "prompt_first" {
					c.submit(t, sid, input, "")
				}
				// A manual compaction call answers with its outcome, which cannot come while the
				// test holds the lease, so the call runs aside and the test waits for the request.
				answer := compactAside(c, sid)
				testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the committed compaction request", func() bool {
					return len(ofKind(r.events(sid), event.KindCompactRequested)) == 1
				})
				if order == "compact_first" {
					c.submit(t, sid, input, "")
				}
				if h := r.auditHead(sid); !h.CompactPending || h.CheckpointSeq != 0 || h.Epoch != epoch {
					t.Fatalf("the request was not queued before the first window: %+v", h)
				}
				if err := r.log.Release(r.ctx, sid, epoch); err != nil {
					t.Fatal(err)
				}
				open := r.waitEvent(sid, "the first opening checkpoint", event.KindCheckpoint, nil)
				if order != "no_prompt" {
					r.waitTurnEnd(sid, 1)
				}
				idle := testwait.Until(t, "the first driving lease to end", func() (sessionlog.Head, bool) {
					h := r.auditHead(sid)
					return h, h.LeaseOwner == "" || h.Epoch > open.Epoch
				})
				failed := ofKind(r.events(sid), event.KindCompactionFailed)
				if order == "prompt_first" {
					// The earlier input must be answered before the first safe boundary exists.
					evs := r.events(sid)
					requests, turns, checkpoints := ofKind(evs, event.KindCompactRequested), ofKind(evs, event.KindTurnEnded), ofKind(evs, event.KindCheckpoint)
					if idle.CompactPending || len(failed) != 0 || len(requests) != 1 || len(turns) != 1 || len(checkpoints) != 2 ||
						checkpoints[1].Seq <= turns[0].Seq {
						t.Fatalf("replay discarded an eligible compaction: head=%+v failures=%+v events=%+v", idle, failed, evs)
					}
					if cp := decode[event.Checkpoint](t, checkpoints[1]); cp.Method != event.MethodRemote || cp.RequestSeq != requests[0].Seq {
						t.Fatalf("the later checkpoint did not answer the first compaction request: %+v", cp)
					}
					requireCompactAnswer(t, answer, checkpoints[1])
					return
				}
				if idle.CompactPending || len(failed) != 1 ||
					decode[event.CompactionFailed](t, failed[0]).Reason != "nothing_to_compact" {
					t.Fatalf("replay did not settle a skipped compaction in %s: pending=%v, opening epoch=%d, current epoch=%d, failures=%+v",
						t.Name(), idle.CompactPending, open.Epoch, idle.Epoch, failed)
				}
				requireCompactAnswer(t, answer, failed[0])
				// A wake sweep may have read the pending flag just before it cleared.
				// Give that acquisition one lease period, then require a stable idle epoch.
				waitForSweep := func() {
					select {
					case <-time.After(lease + renew):
					case <-r.ctx.Done():
						t.Fatal(r.ctx.Err())
					}
				}
				waitForSweep()
				settled := r.auditHead(sid)
				if settled.LeaseOwner != "" || settled.CompactPending {
					t.Fatalf("the skipped compaction did not become idle in %s: %+v", t.Name(), settled)
				}
				waitForSweep()
				if h := r.auditHead(sid); h.Epoch != settled.Epoch || h.LeaseOwner != "" || h.CompactPending {
					t.Fatalf("the skipped compaction reacquired the lease in %s: %+v", t.Name(), h)
				}
			})
		}
	})
}

func TestRecoveryRetriesCompactionWithUnansweredInput(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		const input = "answer this input after replacing the driver"
		r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, []string{"remote"}, []mockFields{
			compactionRule("held-first-reply", input,
				mockFields{"text": "recovered answer", "signal_file": "initial-reply-started", "wait_file": "release-initial-reply"}),
		})
		c.submit(t, sid, input, "")
		testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the first request to reach the provider", func() bool {
			_, err := os.Stat(filepath.Join(r.dir, "initial-reply-started"))
			return err == nil
		})
		// A manual compaction call now answers with its outcome, which cannot come while the first
		// reply is held, so the call runs aside and the test waits for the committed request.
		answer := compactAside(c, sid)
		testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the committed compaction request", func() bool {
			return len(ofKind(r.events(sid), event.KindCompactRequested)) == 1
		})
		// The first reply cannot commit until the fixture releases it. The driver has not
		// answered the input, so there is no boundary at which it could compact yet.
		evs := r.events(sid)
		inputs, requests, starts := ofKind(evs, event.KindInput), ofKind(evs, event.KindCompactRequested), ofKind(evs, event.KindTurnStarted)
		before := r.auditHead(sid)
		if len(inputs) != 1 || len(requests) != 1 || len(starts) != 1 || len(ofKind(evs, event.KindModelReply)) != 0 ||
			inputs[0].Seq >= starts[0].Seq || starts[0].Seq >= requests[0].Seq ||
			!before.CompactPending || before.CheckpointSeq == 0 || before.Epoch != starts[0].Epoch {
			t.Fatalf("need a committed compaction request behind an unanswered first turn: head=%+v, events=%+v", before, evs)
		}
		r.kill9(r.driverRole())
		if after := r.auditHead(sid); !after.CompactPending || after.CheckpointSeq != before.CheckpointSeq {
			t.Fatalf("the killed lease settled the held compaction: %+v", after)
		}
		r.file("release-initial-reply", "continue")
		r.start(r.driverRole())
		if end := r.waitTurnEnd(sid, 1); end.Code != event.CodeDone {
			t.Fatalf("the restarted driver did not answer the input: %+v", end)
		}
		turn := r.waitEvent(sid, "the recovered turn end", event.KindTurnEnded, nil)
		if body := decode[event.TurnEnded](t, turn); len(body.InputSeqs) != 1 || body.InputSeqs[0] != inputs[0].Seq {
			t.Fatalf("the recovered turn did not answer the original input: %+v", body)
		}
		outcome := testwait.Until(t, "the pending compaction outcome", func() (event.Event, bool) {
			for _, ev := range r.events(sid) {
				if ev.Seq > before.CheckpointSeq && (ev.Kind == event.KindCheckpoint || ev.Kind == event.KindCompactionFailed) {
					return ev, true
				}
			}
			return event.Event{}, false
		})
		if outcome.Kind == event.KindCompactionFailed {
			t.Fatalf("recovery skipped an invalidated compaction in %s: %s", t.Name(), decode[event.CompactionFailed](t, outcome).Reason)
		}
		cp := decode[event.Checkpoint](t, outcome)
		if outcome.Seq <= turn.Seq || outcome.Epoch <= before.Epoch ||
			cp.Method != event.MethodRemote || cp.RequestSeq != requests[0].Seq ||
			cp.CoversToSeq < inputs[0].Seq || r.auditHead(sid).CompactPending {
			t.Fatalf("recovery did not compact the answered input: turn=%+v, checkpoint=%+v, body=%+v", turn, outcome, cp)
		}
		if m == together {
			// The killed process also served this client's connection, so the call has no answer.
			if a := testwait.Until(t, "the compaction call to end", func() (compactAnswer, bool) {
				select {
				case a := <-answer:
					return a, true
				default:
					return compactAnswer{}, false
				}
			}); a.err == nil {
				t.Fatalf("the compaction call answered %+v through a gateway the test killed", a.result)
			}
			return
		}
		requireCompactAnswer(t, answer, outcome)
	})
}

type compactAnswer struct {
	result legionacp.CompactResult
	err    error
}

// compactAside makes a remote compaction call without blocking the test. The call answers only
// with the request's outcome, so its answer arrives on the channel once that outcome commits.
func compactAside(c *client, sid uuid.UUID) <-chan compactAnswer {
	answer := make(chan compactAnswer, 1)
	go func() {
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodCompact, legionacp.CompactParams{SessionID: sid.String(), Method: "remote"})
		var result legionacp.CompactResult
		if err == nil {
			err = json.Unmarshal(raw, &result)
		}
		answer <- compactAnswer{result, err}
	}()
	return answer
}

// requireCompactAnswer requires the call's answer to name the outcome event the log holds.
func requireCompactAnswer(t *testing.T, answer <-chan compactAnswer, want event.Event) {
	t.Helper()
	a := testwait.Until(t, "the compaction call's answer", func() (compactAnswer, bool) {
		select {
		case a := <-answer:
			return a, true
		default:
			return compactAnswer{}, false
		}
	})
	if a.err != nil || a.result.Seq != want.Seq || a.result.Kind != string(want.Kind) {
		t.Fatalf("the compaction call answered %+v, %v; want %s at seq %d", a.result, a.err, want.Kind, want.Seq)
	}
}

func (r *rig) abortAuditCommit(pid int32) {
	t := r.t
	t.Helper()
	r.kill9(r.driverRole())
	db, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.WithoutCancel(r.ctx))
	var killed bool
	if err := db.QueryRow(r.ctx, `select pg_terminate_backend($1, 10000)`, pid).Scan(&killed); err != nil || !killed {
		t.Fatalf("could not abort the held compaction commit: terminated=%v, err=%v", killed, err)
	}
}

func (r *rig) holdAuditEvent(sid uuid.UUID, kind event.Kind, step string) (wait, release func()) {
	waitPID, release := r.holdAuditCommit(sid, kind, "step", step)
	return func() { waitPID() }, release
}

// holdAuditCommit uses a deferred trigger to stop a database backend inside COMMIT.
func (r *rig) holdAuditCommit(sid uuid.UUID, kind event.Kind, field, value string) (wait func() int32, release func()) {
	t := r.t
	t.Helper()
	holder, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := context.WithoutCancel(r.ctx)
	var once sync.Once
	release = func() { once.Do(func() { _ = holder.Close(cleanup) }) }
	t.Cleanup(release)
	gate := fmt.Sprintf(`
		create function audit_event_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(9156001);
			return null;
		end $$;
		create constraint trigger audit_event_commit after insert on events
			deferrable initially deferred for each row
			when (new.session_id = '%s'::uuid and new.kind = '%s'`, sid, kind)
	if value != "" {
		gate += fmt.Sprintf(" and new.body->>'%s' = '%s'", field, value)
	}
	gate += ") execute function audit_event_commit()"
	if _, err := holder.Exec(r.ctx, gate); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(r.ctx, `select pg_advisory_lock(9156001)`); err != nil {
		t.Fatal(err)
	}
	watch, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Close(cleanup) })
	return func() int32 {
		var pid int32
		testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the target event to wait inside its commit", func() bool {
			if err := watch.QueryRow(r.ctx, `select coalesce((
				select pid from pg_stat_activity where datname = current_database()
				and $1 = any(pg_blocking_pids(pid)) limit 1), 0)`, int32(holder.PgConn().PID())).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			return pid != 0
		})
		return pid
	}, release
}
