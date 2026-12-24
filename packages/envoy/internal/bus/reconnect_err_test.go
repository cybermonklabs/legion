package bus_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// reconnectErrClock is a clock a test moves itself, so a minute of the throttle's clock passes
// without the test waiting one. nats.go's reconnect loop reads it while the test advances it. It
// counts its reads: the throttle reads it once for each failed reconnect attempt it judges, and the
// client at each connection event (WithReconnectErrClock), so a test that holds the events still
// reads off the count how many attempts the throttle has judged.
type reconnectErrClock struct {
	mu    sync.Mutex
	now   time.Time
	reads int
}

func (c *reconnectErrClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.now
}

func (c *reconnectErrClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Reads is how many times Now has been called.
func (c *reconnectErrClock) Reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// TestAFailedReconnectAttemptLogsOneWarnAMinute holds that a broker that is down is never silent
// and never floods: the first failed reconnect attempt of an outage logs one WARN at once, naming
// how many servers the client was configured with and the attempt's error by its class, and the
// attempts that follow
// log one more per minute, not one per attempt (nats.go retries about once a second). It also
// holds that a new outage reports itself at once rather than waiting out the previous outage's
// minute, and that no line carries the client's seed. The regression it catches is the one this
// test was written for: no ReconnectErrCB set at all, so every attempt was silent.
//
// nats.go runs ReconnectErrCB for an attempt whose dial failed, and since v1.56.0 for one whose
// handshake failed after the dial (testnats.Gate says more), so the outage is made by stopping the
// server and closing the gate its address belongs to: nothing listens there, and every reconnect
// dial is refused rather than accepted and dropped.
//
// Each attempt the row waits on is one it has the client make (attempt): once the client is
// reconnecting, nats.go's ForceReconnect cuts its wait between two attempts short, so the attempt
// comes at once rather than after that wait. The server's one user provisions it first, on the
// server itself before the gate opens (testnats.ProvisionedConn). The client reads its seed from an
// environment of its own (WithEnvironment) and logs to a logger of its own (WithLogger).
func TestAFailedReconnectAttemptLogsOneWarnAMinute(t *testing.T) {
	// Not parallel: its quiet check reads every goroutine of the process (callbackLinesWritten).
	seed, public := testnats.User(t)
	srv, _ := testnats.StartNkeyAuthorizedServer(t, public)
	provisioning := testnats.Connect(t, srv.URL(), testnats.SeedOption(t, seed))
	testnats.ProvisionedConn(t, provisioning, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	provisioning.Close()
	gate := testnats.StartGate(t, srv)
	uri := gate.URL()

	logs := captureBusLogs()
	const reconnectFailed = "envoy nats reconnect attempt failed"

	clock := &reconnectErrClock{now: time.Now()}
	name := "reconnect-err-test-" + t.Name()
	client, err := bus.Connect([]string{uri}, bus.Answered(t,
		bus.WithName(name),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithReconnectErrClock(clock.Now),
		bus.WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	// A successful connect reports no failed attempt.
	if got := logs.count(name, reconnectFailed); got != 0 {
		t.Fatalf("a connected client logged %d reconnect failures, want 0", got)
	}

	awaitWarnings := func(want int) {
		t.Helper()
		waitFor(t, fmt.Sprintf("%d reconnect failures of %s", want, name), func() bool {
			return logs.count(name, reconnectFailed) >= want
		})
		if got := logs.count(name, reconnectFailed); got != want {
			t.Fatalf("%d reconnect failures logged, want %d", got, want)
		}
	}
	attempt := func() {
		t.Helper()
		waitFor(t, "the client to be reconnecting", client.Conn.IsReconnecting)
		if err := client.Conn.ForceReconnect(); err != nil {
			t.Fatalf("have the client make a reconnect attempt: %v", err)
		}
	}

	gate.Close()
	srv.Stop(t)
	attempt()
	awaitWarnings(1)

	for i := range 10 {
		clock.Advance(time.Minute)
		attempt()
		awaitWarnings(2 + i)
		if i == 4 {
			// The throttle: several more attempts add no line while the clock stands still. Each
			// attempt reads the clock once, and nats.go runs the attempts' callbacks one after
			// another on one goroutine, so once the attempt after the last of them has read the
			// clock, each of them has handed its connection's writer any line it was going to. The
			// writer writes those lines on a goroutine of its own, so the count waits until no
			// writer runs.
			const quiet = 5
			from := clock.Reads()
			for n := 1; n <= quiet+1; n++ {
				attempt()
				waitFor(t, fmt.Sprintf("attempt %d after the last line to read the throttle's clock", n), func() bool {
					return clock.Reads() >= from+n
				})
			}
			waitFor(t, "the connection's writer to have written the lines the attempts handed it", callbackLinesWritten)
			if got := logs.count(name, reconnectFailed); got != 2+i {
				t.Fatalf("%d reconnect failures logged while the clock stood still, want %d", got, 2+i)
			}
		}
	}

	// slog's JSON handler writes the record's attributes flat beside its level and message, so
	// one decode per line reads everything the assertions below need.
	type reconnectWarning struct {
		Level   string
		Msg     string
		Name    string
		Servers int
		Error   string
	}
	var warnings []reconnectWarning
	for _, line := range logs.lines() {
		if line == "" {
			continue
		}
		var record reconnectWarning
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode the bus log record %q: %v", line, err)
		}
		if record.Name == name && record.Msg == reconnectFailed {
			warnings = append(warnings, record)
		}
	}
	if len(warnings) != 11 {
		t.Fatalf("%d reconnect failures logged, want 11", len(warnings))
	}
	for i, record := range warnings {
		if record.Level != "WARN" {
			t.Errorf("reconnect failure %d logged at %v, want WARN", i, record.Level)
		}
		if record.Servers != 1 {
			t.Errorf("reconnect failure %d names %d servers, want 1", i, record.Servers)
		}
		if record.Error == "" {
			t.Errorf("reconnect failure %d carries no error", i)
		}
	}
	if bus.HoldsSeed(logs.String()) {
		t.Error("a captured log line holds an nkey seed")
	}

	srv.Start(t)
	gate.Open()
	// One attempt now that the server is back, rather than at nats.go's next. Should nats.go's own
	// attempt have reconnected first, ForceReconnect has the client reconnect once more, which
	// succeeds at once and reports no failure.
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("have the client make a reconnect attempt: %v", err)
	}
	waitFor(t, "the client to reconnect", func() bool { return client.Conn.IsConnected() })
	if got := logs.count(name, reconnectFailed); got != 11 {
		t.Fatalf("%d reconnect failures logged across a successful reconnect, want 11", got)
	}

	// The reset on ReconnectedCB: the new outage reports itself at once, without a minute of the
	// fake clock, which never passes again. The outage is made the same way the first one was,
	// and in the same order: the gate's address goes first, so no reconnect reaches a listening
	// socket, and stopping the server then drops the live connection the gate's own close would
	// have left joined, so the client's next dial is refused rather than accepted.
	gate.Close()
	srv.Stop(t)
	attempt()
	awaitWarnings(12)
}
