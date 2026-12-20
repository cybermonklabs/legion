package shim_test

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// streamLines is every line of the shim's log about its daemon stream.
func streamLines(log *syncBuffer) []string {
	var lines []string
	for line := range strings.Lines(log.String()) {
		if strings.Contains(line, "[worker-shim] daemon stream ") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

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

// A daemon stream that is away for five minutes costs the pane's log the failure and then one line
// a minute that counts the failures since the first, while the shim's own pause still doubles from
// 200 ms to 5 s. The shim logged every dial, a line every 5 s for as long as the daemon was away.
func TestAStreamAwayForFiveMinutesLogsTheFailureThenALineAMinute(t *testing.T) {
	path := socketPath(t)
	clock := newClock()
	start := clock.Now()
	sh := run(t, config(t, path, newOMP(t)), clock)
	var pauses []time.Duration
	for {
		w := clock.nextAny(t, "the pause before the next dial")
		pauses = append(pauses, w.d)
		if w.at.Sub(start) > 5*time.Minute {
			break
		}
		w.elapse()
	}

	want := []time.Duration{200, 400, 800, 1600, 3200, 5000, 5000}
	for i := range want {
		want[i] *= time.Millisecond
	}
	if len(pauses) < len(want) || !slices.Equal(pauses[:len(want)], want) {
		t.Errorf("the shim paused %v between failed dials, want %v first and 5 s after", pauses, want)
	}
	failed := noListener(t, path)
	still := func(failures int) string {
		return fmt.Sprintf("[worker-shim] daemon stream %s still unavailable (%s), %d failures since %s; retrying in 5000ms",
			path, failed, failures, start.Format(time.RFC3339))
	}
	// Failed at 0, 0.2, 0.6, 1.4, 3 and 6.2 s, and every 5 s after: a line at the first failure and
	// at the 17th, 29th, 41st and 53rd, at 61.2, 121.2, 181.2 and 241.2 s.
	wantLines := []string{
		fmt.Sprintf("[worker-shim] daemon stream %s unavailable (%s); retrying in 200ms", path, failed),
		still(17), still(29), still(41), still(53),
	}
	if got := streamLines(sh.log); !slices.Equal(got, wantLines) {
		t.Errorf("five minutes of failed dials (%d) logged %d lines:\n%s\nwant at most 1 + 5:\n%s",
			len(pauses), len(got), strings.Join(got, "\n"), strings.Join(wantLines, "\n"))
	}
}

// A failure whose text differs from the one before it is logged at once, inside the minute: two
// dials find no listener, and then the daemon closes two hellos unacked. The second of each is the
// same failure again and logs nothing.
func TestAStreamFailureOfAnotherTextIsLoggedAtOnce(t *testing.T) {
	path := socketPath(t)
	clock := newClock()
	sh := run(t, config(t, path, newOMP(t)), clock)
	failed := noListener(t, path)
	clock.next(t, 200*time.Millisecond).elapse()
	last := clock.next(t, 400*time.Millisecond)
	daemon := listen(t, path)
	last.elapse()
	for _, pause := range []time.Duration{800, 1600} {
		p := daemon.accept(t)
		p.expectHello(t)
		_ = p.conn.Close()
		clock.next(t, pause*time.Millisecond).elapse()
	}
	want := []string{
		fmt.Sprintf("[worker-shim] daemon stream %s unavailable (%s); retrying in 200ms", path, failed),
		fmt.Sprintf("[worker-shim] daemon stream %s unavailable (stream closed before hello_ack: EOF); retrying in 800ms", path),
	}
	if got := streamLines(sh.log); !slices.Equal(got, want) {
		t.Errorf("the shim logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Each acknowledgement starts a new failure count and timestamp. After the first acknowledged
// connection drops and a later hello is refused, the next acknowledgement must report only those
// two failures, dated from the drop rather than from the startup failure or the refused hello.
// After that connection drops too, the third acknowledgement reports one failure, dated from the
// third drop. Each outage starts in a whole second of its own, and the refused hello a second
// after its drop, because the log line carries the time in whole seconds.
func TestAStreamAckedAfterFailuresLogsOneLineAndTheCountStartsAgain(t *testing.T) {
	path := socketPath(t)
	clock := newClock()
	start := clock.Now()
	sh := run(t, config(t, path, newOMP(t)), clock)
	failed := noListener(t, path)
	clock.next(t, 200*time.Millisecond).elapse()
	last := clock.next(t, 400*time.Millisecond)
	daemon := listen(t, path)
	last.elapse()
	p := daemon.accept(t)
	p.open(t)
	clock.Advance(10 * time.Second)
	secondOutage := clock.Now()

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
	thirdOutage := clock.Now()
	_ = p.conn.Close()
	p = daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	p.send(t, shimwire.GetState{ID: "third-redial-probe"})
	if got, ok := p.next(t).(shimwire.Response); !ok || got.ID != "third-redial-probe" {
		t.Fatalf("the shim's answer after the third acknowledgement was %#v", got)
	}
	want := []string{
		fmt.Sprintf("[worker-shim] daemon stream %s unavailable (%s); retrying in 200ms", path, failed),
		fmt.Sprintf("[worker-shim] daemon stream %s connected after 2 failures since %s", path, start.Format(time.RFC3339)),
		fmt.Sprintf("[worker-shim] daemon stream %s closed (EOF); reconnecting", path),
		fmt.Sprintf("[worker-shim] daemon stream %s unavailable (stream closed before hello_ack: EOF); retrying in 200ms", path),
		fmt.Sprintf("[worker-shim] daemon stream %s connected after 2 failures since %s", path, secondOutage.Format(time.RFC3339)),
		fmt.Sprintf("[worker-shim] daemon stream %s closed (EOF); reconnecting", path),
		fmt.Sprintf("[worker-shim] daemon stream %s connected after 1 failure since %s", path, thirdOutage.Format(time.RFC3339)),
	}
	if got := streamLines(sh.log); !slices.Equal(got, want) {
		t.Errorf("the shim logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
