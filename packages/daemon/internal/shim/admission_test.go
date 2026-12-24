//go:build linux

package shim_test

import (
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func newAdmissionHarness(t *testing.T) (*peer, func(closed, busy bool)) {
	t.Helper()
	o := newOMP(t)
	d := listen(t, socketPath(t))
	launcher, worker := net.Pipe()
	t.Cleanup(func() { _ = launcher.Close() })
	cfg := config(t, d.path, o)
	cfg.Admission = worker
	run(t, cfg, newClock())
	p := d.accept(t)
	p.open(t)

	_ = launcher.SetDeadline(time.Now().Add(5 * time.Second))
	sequence := uint64(0)
	admission := func(closed, busy bool) {
		t.Helper()
		sequence++
		got := exchangeAdmission(t, launcher, sequence, closed).Result
		if got.Error != "" || got.Closed != closed || (closed && got.Turn != busy) {
			t.Fatalf("admission = %#v, want closed=%t turn=%t", got, closed, busy)
		}
	}
	return p, admission
}

func exchangeAdmission(t *testing.T, launcher net.Conn, sequence uint64, closed bool) shimwire.WorkerAdmissionResult {
	t.Helper()
	req := shimwire.WorkerAdmission{Sequence: sequence, Request: shimwire.LauncherAdmission{TransitionID: "save", Closed: closed}}
	if err := json.NewEncoder(launcher).Encode(req); err != nil {
		t.Fatal(err)
	}
	line, err := shimwire.NewReader(launcher).ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	var reply shimwire.WorkerAdmissionResult
	if err := json.Unmarshal(line, &reply); err != nil || reply.Sequence != sequence {
		t.Fatalf("admission reply = %#v (%v), want sequence %d", reply, err, sequence)
	}
	return reply
}

func TestClosedAdmissionHoldsPromptUntilOpened(t *testing.T) {
	t.Parallel()
	p, admission := newAdmissionHarness(t)
	admission(true, false)
	p.send(t, shimwire.Prompt{ID: "held", Message: fakePromptTurnRuns})
	// The state read goes through the same stdin stream, so its answer proves
	// the shim has already taken the prompt off the daemon connection.
	p.sendLine(t, `{"type":"get_state","id":"barrier"}`)
	if got, ok := p.next(t).(shimwire.Response); !ok || got.ID != "barrier" {
		t.Fatalf("before opening admission got %#v, want the state read's response (not the held prompt)", got)
	}
	admission(false, false)
	if got, ok := p.next(t).(shimwire.Response); !ok || got.ID != "held" {
		t.Fatalf("after opening admission got %#v, want the held prompt's response", got)
	}
	p.expect(t, shimwire.AgentStart{})
	p.expect(t, shimwire.AgentEnd{})
	if got, ok := p.next(t).(shimwire.PromptResult); !ok || got.ID != "held" || !got.AgentInvoked {
		t.Fatalf("held prompt result = %#v, want a completed turn", got)
	}
	admission(true, false)
}

func TestClosedAdmissionHoldsHandoffAndCountsItUntilItsResponse(t *testing.T) {
	t.Parallel()
	p, admission := newAdmissionHarness(t)
	admission(true, false)
	p.send(t, shimwire.Handoff{ID: "held", CustomInstructions: "save the last turn"})
	p.send(t, shimwire.GetState{ID: "barrier"})
	frame := p.next(t)
	if got, ok := frame.(shimwire.Response); !ok || got.ID != "barrier" {
		t.Fatalf("before reopening got %#v, want the state response (not the handoff's start)", frame)
	}
	admission(false, false)
	p.expectRaw(t, "fake_handoff_started")
	admission(true, true)
	p.sendLine(t, `{"type":"fake_finish_handoff","id":"held"}`)
	p.expect(t, shimwire.Response{ID: "held", Command: shimwire.TypeHandoff, Success: true})
	admission(true, false)
}

func TestStartupExemptionsExcludeHarnessWork(t *testing.T) {
	t.Parallel()
	d := listen(t, socketPath(t))
	launcher, worker := net.Pipe()
	t.Cleanup(func() { _ = launcher.Close() })
	const harness = `
sleep 20 </dev/null >/dev/null 2>&1 &
work=$!
trap 'kill "$work"; wait "$work"; exit' TERM
printf '{"type":"ready","harness":%s,"work":%s}\n' "$$" "$work"
wait "$work"
`
	run(t, shim.Config{
		Network: "unix", Address: d.path, BootToken: bootToken, Admission: worker,
		Argv: []string{"sh", "-c", harness}, Env: os.Environ(), Grace: grace,
	}, newClock())
	p := d.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	ready := p.expectRaw(t, "ready")
	var pids struct{ Harness, Work int }
	if err := json.Unmarshal(ready.JSON, &pids); err != nil || pids.Harness <= 0 || pids.Work <= 0 {
		t.Fatalf("harness did not report its own PID and the work PID: %q (%v)", ready.JSON, err)
	}

	_ = launcher.SetDeadline(time.Now().Add(5 * time.Second))
	got := exchangeAdmission(t, launcher, 1, true)
	if got.Result.Error != "" {
		t.Fatalf("close admission: %s", got.Result.Error)
	}
	if _, found := got.IdleProcs[pids.Work]; found {
		t.Fatalf("startup work PID %d was exempt from background checks", pids.Work)
	}
	if _, found := got.IdleProcs[pids.Harness]; !found {
		t.Fatalf("harness PID %d was not exempt from background checks", pids.Harness)
	}
}
