package shim_test

import (
	"net"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// noListener is the error a dial of path meets while nothing listens there, as the shim's own dial
// meets it.
func noListener(t *testing.T, path string) string {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("a dial of %s found a listener", path)
	}
	return err.Error()
}

// Each acknowledgement starts the failure count again: after the startup failure and the
// connection the daemon acknowledges, the stream that drops and the hello the daemon then refuses
// are followed by the first pause, 200 ms, not the next one the count before the acknowledgement
// had reached. The shim keeps serving each acknowledged connection after it.
func TestAStreamAckedAfterFailuresStartsThePausesAgain(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	clock := newClock()
	run(t, config(t, path, newOMP(t)), clock)
	noListener(t, path)
	clock.next(t, 200*time.Millisecond).elapse()
	last := clock.next(t, 400*time.Millisecond)
	daemon := listen(t, path)
	last.elapse()
	p := daemon.accept(t)
	p.open(t)
	clock.Advance(10 * time.Second)

	_ = p.conn.Close()
	p = daemon.accept(t)
	p.expectHello(t)
	clock.idle(t)
	clock.Advance(time.Second)
	_ = p.conn.Close()
	clock.next(t, 200*time.Millisecond).elapse()
	p = daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	p.send(t, shimwire.GetState{ID: "redial-probe"})
	if got, ok := p.next(t).(shimwire.Response); !ok || got.ID != "redial-probe" {
		t.Fatalf("the shim's answer after the second acknowledgement was %#v", got)
	}
	clock.Advance(5 * time.Second)
	_ = p.conn.Close()
	p = daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	p.send(t, shimwire.GetState{ID: "third-redial-probe"})
	if got, ok := p.next(t).(shimwire.Response); !ok || got.ID != "third-redial-probe" {
		t.Fatalf("the shim's answer after the third acknowledgement was %#v", got)
	}
}
