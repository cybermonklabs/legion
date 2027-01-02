package stream

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const olderSilence = 2 * time.Minute

func TestAnOlderConnectionSilentSinceItsStopFrameIsEnded(t *testing.T) {
	clock := newLockOutClock()
	alertLog := &logRecorder{}
	h := startListener(t, harnessOptions{clock: clock, alerts: fleetalert.New(slog.New(alertLog), "acme"), resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := h.connectSilent(testToken)
	bound := h.conn()
	refuseNewer(t, h, newerToken)
	clock.awaitTimers(t, 2)
	clock.advance(olderSilence - time.Second)
	if !daemonEndOpen(bound) {
		t.Fatal("older connection ended before two minutes of silence")
	}
	clock.advance(time.Second)
	if daemonEndOpen(bound) {
		t.Fatal("older connection remains open after two minutes of silence")
	}
	requireOlderClose(t, h)
	frames := older.rest(t)
	if len(frames) == 0 || frames[0].FrameType() != shimwire.TypeShutdown {
		t.Fatalf("frames = %#v, want shutdown first", frames)
	}
	for _, frame := range frames[1:] {
		if frame.FrameType() != shimwire.TypeNegotiateProtocol {
			t.Fatalf("unexpected frame after stop: %#v", frame)
		}
	}
	record := awaitRecord(t, h.logs, "worker-stream: ended an older generation's connection that sent nothing after its stop frame")
	if record.Level != slog.LevelWarn {
		t.Fatalf("silence close level = %s", record.Level)
	}
	requireClaimAttrs(t, record, map[string]any{"claim": testClaim, "generation": uint64(4), "boundGeneration": uint64(3)})
	var silent time.Duration
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "silent" {
			silent = attr.Value.Duration()
		}
		return true
	})
	if silent != 2*time.Minute {
		t.Fatalf("silent = %s, want 2m", silent)
	}
	clock.advance(5 * time.Minute)
	if lines := alertLog.Lines(); len(lines) != 0 {
		t.Fatalf("ended silent lock-out alerted: %q", lines)
	}
	requireNewerBinds(t, h)
}

func TestAnOlderConnectionThatNeverAnswersIsAskedAgainAndEnded(t *testing.T) {
	clock := newLockOutClock()
	h := startListener(t, harnessOptions{clock: clock, rpcTimeout: 100 * time.Millisecond, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := h.connect(testToken)
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	first := older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	again := older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	if first.ID == again.ID {
		t.Fatalf("retry reused request id %q", first.ID)
	}
	clock.advance(olderSilence)
	older.awaitHangUp()
	requireOlderClose(t, h)
}

func TestAStateRequestLeftUnansweredAfterAnAnsweredLineIsAskedAgain(t *testing.T) {
	h := startListener(t, harnessOptions{rpcTimeout: 100 * time.Millisecond, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := h.connect(testToken)
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	negotiation := older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	older.send(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	first := older.expect(shimwire.TypeGetState).(shimwire.GetState)
	again := older.expect(shimwire.TypeGetState).(shimwire.GetState)
	if first.ID == again.ID {
		t.Fatalf("retry reused request id %q", first.ID)
	}
}

func TestAnAnsweredStateRequestIsNotAskedAgain(t *testing.T) {
	const rpcTimeout = 100 * time.Millisecond
	h := startListener(t, harnessOptions{rpcTimeout: rpcTimeout, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := h.connect(testToken)
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	older.answerState(older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol))
	select {
	case frame := <-older.frames:
		t.Fatalf("the daemon sent %s (%#v) after its state request was answered", frame.FrameType(), frame)
	case <-time.After(5 * rpcTimeout):
	}
}

func TestAnOlderConnectionThatAnswersLateIsNotEnded(t *testing.T) {
	clock := newLockOutClock()
	alertLog := &logRecorder{}
	h := startListener(t, harnessOptions{clock: clock, alerts: fleetalert.New(slog.New(alertLog), "acme"), resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
	older := h.connect(testToken)
	bound := h.conn()
	refuseNewer(t, h, newerToken)
	older.expect(shimwire.TypeShutdown)
	asked := older.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	clock.advance(olderSilence - time.Second)
	older.answerState(asked)
	clock.advance(time.Second)
	if !daemonEndOpen(bound) {
		t.Fatal("older connection ended although it answered inside the silence window")
	}
	if _, ok := h.listener.LockedOut(testClaim); !ok {
		t.Fatal("answer ended the lock-out")
	}
	clock.advance(3 * time.Minute)
	requireAlert(t, alertLog, 1, 4, 3)
}

func TestAnOlderConnectionThatSendsAnyFrameIsNotEnded(t *testing.T) {
	for _, line := range []string{`{"type":"agent_end"}` + "\n", "not json\n"} {
		t.Run(line, func(t *testing.T) {
			clock := newLockOutClock()
			h := startListener(t, harnessOptions{clock: clock, resolver: generations(map[string]uint64{testToken: 3, newerToken: 4})})
			older := h.connect(testToken)
			bound := h.conn()
			refuseNewer(t, h, newerToken)
			older.expect(shimwire.TypeShutdown)
			older.expect(shimwire.TypeNegotiateProtocol)
			older.writeRaw(line)
			if line == "not json\n" {
				awaitRecord(t, h.logs, "worker-stream: ignoring a line that is not a JSON object")
			} else if event := h.next(); event != (TurnEnd{Claim: testClaim, Generation: 3}) {
				t.Fatalf("event = %#v, want turn end", event)
			}
			clock.advance(olderSilence)
			if !daemonEndOpen(bound) {
				t.Fatal("older connection ended although it sent a line")
			}
		})
	}
}

func daemonEndOpen(c *Conn) bool { return c.nc.SetReadDeadline(time.Time{}) == nil }

type silentPeer struct {
	conn   net.Conn
	reader *shimwire.Reader
}

func (h *harness) connectSilent(token string) *silentPeer {
	h.t.Helper()
	network, address, err := parseAddr(h.listener.Addr())
	if err != nil {
		h.t.Fatal(err)
	}
	conn, err := net.DialTimeout(network, address, wait)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { conn.Close() })
	if err := shimwire.NewWriter(conn).WriteFrame(shimwire.Hello2{BootToken: token}); err != nil {
		h.t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		h.t.Fatal(err)
	}
	p := &silentPeer{conn: conn, reader: shimwire.NewReader(conn)}
	line, err := p.reader.ReadLine()
	if err != nil {
		h.t.Fatal(err)
	}
	if frame, err := shimwire.Decode(line); err != nil || frame.FrameType() != shimwire.TypeHelloAck {
		h.t.Fatalf("hello answer = %s (%v)", line, err)
	}
	if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
		h.t.Fatalf("event = %#v, want hello", event)
	}
	return p
}
func (p *silentPeer) rest(t *testing.T) []shimwire.Frame {
	t.Helper()
	if err := p.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		t.Fatal(err)
	}
	var frames []shimwire.Frame
	for {
		line, err := p.reader.ReadLine()
		if errors.Is(err, io.EOF) {
			return frames
		}
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, frame)
	}
}
func (p *peer) answerState(asked shimwire.NegotiateProtocol) {
	p.t.Helper()
	p.send(shimwire.Response{ID: asked.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	request := p.expect(shimwire.TypeGetState).(shimwire.GetState)
	p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeGetState, Success: true, Data: mustJSON(p.t, map[string]any{"isStreaming": true})})
}
