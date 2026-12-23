//go:build linux

package shim_test

import (
	"net"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestClosedAdmissionHoldsPromptUntilOpened(t *testing.T) {
	t.Parallel()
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
	w, r := shimwire.NewWriter(launcher), shimwire.NewReader(launcher)
	admission := func(closed, busy bool) {
		t.Helper()
		if err := w.WriteFrame(shimwire.LauncherAdmission{TransitionID: "save", Closed: closed}); err != nil {
			t.Fatal(err)
		}
		line, err := r.ReadLine()
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if got, ok := frame.(shimwire.LauncherAdmissionResult); err != nil || !ok || got.Error != "" || got.Closed != closed || (closed && got.Turn != busy) {
			t.Fatalf("admission = %#v (%v), want closed=%t turn=%t", frame, err, closed, busy)
		}
	}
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
