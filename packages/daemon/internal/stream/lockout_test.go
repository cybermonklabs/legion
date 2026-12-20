package stream

import (
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const newerToken = "boot-token-newer"
const successfulStop = "worker-stream: told an older generation's connection to stop"

func generations(perToken map[string]uint64) *resolver {
	return &resolver{fn: func(token string) (claim.Token, uint64, bool, bool, error) {
		generation, known := perToken[token]
		return testClaim, generation, false, known, nil
	}}
}

func refuseNewer(t *testing.T, h *harness, token string) {
	t.Helper()
	p := dial(t, h.listener.Addr())
	p.hello(token)
	p.awaitClosed()
}

func requireOlderClose(t *testing.T, h *harness) {
	t.Helper()
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want the older generation's close", event)
	}
	if out, ok := h.listener.LockedOut(testClaim); ok {
		t.Fatalf("LockedOut = %#v after the older connection closed", out)
	}
}

func requireNewerBinds(t *testing.T, h *harness) {
	t.Helper()
	p := dial(t, h.listener.Addr())
	p.hello(newerToken)
	p.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration + 1}) {
		t.Fatalf("event = %#v, want the newer generation's hello", event)
	}
}

func TestANewerGenerationStopsTheOlderAndBindsOnItsClose(t *testing.T) {
	clock := newLockOutClock()
	h := startListener(t, harnessOptions{clock: clock, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := h.connect(testToken)
	bound := h.conn()
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	record := awaitRecord(t, h.logs, successfulStop)
	if record.Level != slog.LevelInfo {
		t.Fatalf("stop level = %s", record.Level)
	}
	requireClaimAttrs(t, record, map[string]any{"claim": testClaim, "generation": uint64(4), "boundGeneration": uint64(3)})
	clock.awaitTimers(t, 2)
	out, ok := h.listener.LockedOut(testClaim)
	if want := (LockOut{Claim: testClaim, Newer: 4, Older: 3, Since: clock.Now()}); !ok || out != want {
		t.Fatalf("LockedOut = %#v, %t, want %#v", out, ok, want)
	}
	if h.conn() != bound {
		t.Fatal("newer hello displaced the older connection")
	}
	refuseNewer(t, h, newerToken)
	if got := len(matchingRecords(h.logs, successfulStop)); got != 1 {
		t.Fatalf("successful stop count = %d, want 1", got)
	}
	older.conn.Close()
	requireOlderClose(t, h)
	// The supervisor runs the newer launch's registration deadline from this end.
	if out, _ := h.listener.LockedOut(testClaim); out != (LockOut{Claim: testClaim, Newer: 4, Ended: clock.Now()}) {
		t.Fatalf("LockedOut = %#v after the older connection closed, want the lock-out of generation 4 ended at %s", out, clock.Now())
	}
	older.awaitHangUp()
	for {
		select {
		case frame := <-older.frames:
			if frame.FrameType() == shimwire.TypeShutdown {
				t.Fatal("sent a second stop frame")
			}
		default:
			if clock.active() != 0 {
				t.Fatal("lock-out timers remain armed after close")
			}
			requireNewerBinds(t, h)
			return
		}
	}
}

func TestAHelloOfAGenerationTheClaimHasLeftIsToldToStop(t *testing.T) {
	stale := &resolver{fn: func(string) (claim.Token, uint64, bool, bool, error) { return testClaim, 2, true, true, nil }}
	h := startListener(t, harnessOptions{resolver: stale})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeShutdown)
	p.awaitHangUp()
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("stale hello registered")
	}
	if events := h.stop(); len(events) != 0 {
		t.Fatalf("stale hello emitted %#v", events)
	}
}

// The resolver answers three RPC timeouts after the hello, past the hello's read deadline. The
// test runs in a testing/synctest bubble on the in-memory listener, so the resolver's wait is on
// the bubble's clock, the clock the hello's deadline timer runs on: it ends past that deadline
// whatever the machine's load, and in no real time.
func TestAStaleHelloResolvedPastItsReadDeadlineIsStillToldToStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const rpcTimeout = 100 * time.Millisecond
		stale := &resolver{fn: func(string) (claim.Token, uint64, bool, bool, error) {
			time.Sleep(3 * rpcTimeout)
			return testClaim, 2, true, true, nil
		}}
		h := startListener(t, harnessOptions{rpcTimeout: rpcTimeout, resolver: stale, pipe: true})
		p := h.dial()
		p.hello(testToken)
		p.expect(shimwire.TypeShutdown)
		p.awaitHangUp()
	})
}

func TestAFailedStopWriteEndsOnlyTheOlderConnection(t *testing.T) {
	clock := newLockOutClock()
	alertLog := &logRecorder{}
	resolve := generations(map[string]uint64{testToken: 3, newerToken: 4})
	resolveClaim := resolve.fn
	const otherClaim claim.Token = "another-claim"
	resolve.fn = func(token string) (claim.Token, uint64, bool, bool, error) {
		if token == "unrelated" {
			return otherClaim, 7, false, true, nil
		}
		return resolveClaim(token)
	}
	h := startListener(t, harnessOptions{clock: clock, alerts: fleetalert.New(slog.New(alertLog), "acme"), listen: failAcceptedWrite(2), resolver: resolve})
	older := h.connect(testToken)
	unrelated := h.connect("unrelated")
	refuseNewer(t, h, newerToken)
	older.awaitClosed()
	// The close event is followed by a lock-out read, so a missing endLockOut cannot hide behind event delivery.
	requireOlderClose(t, h)
	record := awaitRecord(t, h.logs, "worker-stream: could not tell an older generation's connection to stop")
	if record.Level != slog.LevelWarn {
		t.Fatalf("failed stop level = %s", record.Level)
	}
	if records := matchingRecords(h.logs, successfulStop); len(records) != 0 {
		t.Fatalf("failed stop logged success: %#v", records)
	}
	clock.advance(5 * time.Minute)
	if lines := alertLog.Lines(); len(lines) != 0 {
		t.Fatalf("failed stop opened alert: %q", lines)
	}
	unrelated.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: otherClaim}) {
		t.Fatalf("unrelated connection stopped after failed stop: %#v", event)
	}
	requireNewerBinds(t, h)
}
