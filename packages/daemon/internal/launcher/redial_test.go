package launcher

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// redialStart is when each redial rig's fake clock starts, which the lines that count failures
// name as the first failure's time.
var redialStart = time.Date(2026, 12, 19, 15, 10, 20, 0, time.UTC)

// redialRig is one role's manager serving its daemon connections (serveUntil) against a daemon
// end the case answers, on a fake clock that moves only when the case moves it, so the pauses
// between connections pass at once and the case reads each pause serveUntil asked for.
type redialRig struct {
	t      *testing.T
	end    *daemonEnd
	clock  *clocktest.Fake
	stderr *logtest.Buffer
}

func newRedialRig(t *testing.T) *redialRig {
	t.Helper()
	token := ownToken("launcher-token")
	end := listenForLauncher(t, token)
	r := &redialRig{t: t, end: end, clock: clocktest.New(redialStart), stderr: &logtest.Buffer{}}
	managers, err := newManagers(Config{Connect: "tcp://" + end.Addr().String(), Token: token, Sandbox: "legion-legion-legion-208",
		Role: "tester", PodUID: "pod-1", PrivateDir: shortTempDir(t), Stderr: r.stderr, StopGrace: time.Second}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	m.clock = r.clock
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		end.codeReturned(m.serveUntil(ctx, end.Addr().String()))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(cleanupBeforeDeadline(t)):
			t.Errorf("serveUntil did not return after its context ended; the role's log:\n%s", r.stderr.String())
		}
	})
	return r
}

// refuse takes the launcher's next connection up to its hello and closes it unanswered, as a
// daemon that refuses the role does.
func (r *redialRig) refuse() {
	r.t.Helper()
	_ = acceptRole(r.t, r.end).conn.Close()
}

// pause is the pause serveUntil armed once its last connection ended, which the clock has not
// passed yet.
func (r *redialRig) pause() time.Duration {
	r.t.Helper()
	armed := r.clock.AwaitArmed(r.t, "serveUntil's pause before it dials again", 1)
	if len(armed) != 1 {
		r.t.Fatalf("serveUntil armed %v, want one pause", armed)
	}
	return armed[0].Sub(r.clock.Now())
}

// lines is every line of the role's log.
func (r *redialRig) lines() []string {
	var lines []string
	for line := range strings.Lines(r.stderr.String()) {
		lines = append(lines, strings.TrimSuffix(line, "\n"))
	}
	return lines
}

// A daemon that refuses a role's every connection for five minutes costs the role's log the
// failure and then one line a minute that counts the failures since the first, and the pause
// before each dial doubles from a second to 30 s. Each pod's roles dialled and logged once a second
// while their daemon was down, a line a second for each role of each pod.
func TestARoleRefusedForFiveMinutesLogsTheFailureThenALineAMinute(t *testing.T) {
	t.Parallel()
	r := newRedialRig(t)
	var pauses []time.Duration
	for {
		r.refuse()
		pause := r.pause()
		pauses = append(pauses, pause)
		if r.clock.Now().Add(pause).Sub(redialStart) > 5*time.Minute {
			break
		}
		r.clock.Advance(pause)
	}

	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i := range want {
		want[i] *= time.Second
	}
	if len(pauses) < len(want) || !slices.Equal(pauses[:len(want)], want) {
		t.Errorf("serveUntil paused %v between refused connections, want %v first and 30 s after", pauses, want)
	}
	const failed = "launcher: daemon connection: hello acknowledgement: EOF"
	still := func(failures int) string {
		return fmt.Sprintf("%s; still failing, %d failures since %s; reconnecting", failed, failures, redialStart.Format(time.RFC3339))
	}
	// Refused at 0, 1, 3, 7, 15 and 31 s, and every 30 s from 61 s: a line at the first failure
	// and at the 7th, 9th, 11th and 13th, at 61, 121, 181 and 241 s.
	wantLines := []string{failed + "; reconnecting", still(7), still(9), still(11), still(13)}
	if got := r.lines(); !slices.Equal(got, wantLines) {
		t.Errorf("five minutes of refused connections (%d) logged %d lines:\n%s\nwant at most 1 + 5:\n%s",
			len(pauses), len(got), strings.Join(got, "\n"), strings.Join(wantLines, "\n"))
	}
}

// A failure whose text differs from the one before it is logged at once, inside the minute: the
// daemon end closes the role's first two hellos unanswered and then answers two with a frame that is
// no acknowledgement. The second of each is the same failure again and logs nothing.
func TestAFailureOfAnotherTextIsLoggedAtOnce(t *testing.T) {
	t.Parallel()
	r := newRedialRig(t)
	r.refuse()
	r.clock.Advance(r.pause())
	r.refuse()
	r.clock.Advance(r.pause())
	notAnAck := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	acceptRole(t, r.end).send(notAnAck)
	r.clock.Advance(r.pause())
	acceptRole(t, r.end).send(notAnAck)
	if at := r.clock.Now().Add(r.pause()).Sub(redialStart); at >= time.Minute {
		t.Fatalf("the case reached %s of the role's clock, past the minute it reads inside", at)
	}
	want := []string{
		"launcher: daemon connection: hello acknowledgement: EOF; reconnecting",
		"launcher: daemon connection: hello acknowledgement: got shimwire.LauncherStop, want launcher_hello_ack; reconnecting",
	}
	if got := r.lines(); !slices.Equal(got, want) {
		t.Errorf("the role logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A connection the daemon accepts after failures logs one line, the one that names the daemon it
// reached, and starts the count again: the pause after that connection ends is a second, and the
// one after the next refusal two.
func TestAConnectionAfterFailuresLogsOneLineAndThePausesStartAgainAtASecond(t *testing.T) {
	t.Parallel()
	r := newRedialRig(t)
	var pauses []time.Duration
	for range 3 {
		r.refuse()
		pause := r.pause()
		pauses = append(pauses, pause)
		r.clock.Advance(pause)
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(pauses, want) {
		t.Errorf("serveUntil paused %v after three refusals, want %v", pauses, want)
	}
	before := len(r.lines())
	conn := acceptRole(t, r.end)
	conn.acknowledge()
	if got := r.lines()[before:]; len(got) != 1 || !strings.HasPrefix(got[0], "launcher: connected to the daemon at "+r.end.Addr().String()+" as launcher ") {
		t.Errorf("the accepted connection logged %q, want the one line that names the daemon it reached", got)
	}

	_ = conn.conn.Close()
	if pause := r.pause(); pause != time.Second {
		t.Errorf("serveUntil paused %s after the accepted connection ended, want 1s", pause)
	}
	r.clock.Advance(time.Second)
	r.refuse()
	if pause := r.pause(); pause != 2*time.Second {
		t.Errorf("serveUntil paused %s after the first refusal since the accepted connection, want 2s", pause)
	}
	want := []string{
		"launcher: daemon connection: read command: EOF; reconnecting",
		"launcher: daemon connection: hello acknowledgement: EOF; reconnecting",
	}
	if got := r.lines()[before+1:]; !slices.Equal(got, want) {
		t.Errorf("after the accepted connection the role logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
