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

// Each acknowledgement starts a new failure count and timestamp. After the first acknowledged
// connection drops and a later hello is refused, the next acknowledgement must report only those
// two failures, dated from the drop rather than from the startup failure or the refused hello.
// After that connection drops too, the third acknowledgement reports one failure, dated from that
// drop. Each outage starts in a whole second of its own, and the refused hello a second after its
// drop, because the log line carries the time in whole seconds.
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
