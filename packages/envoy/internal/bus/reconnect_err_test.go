package bus_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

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

func (c *reconnectErrClock) Reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its quiet check reads every goroutine of the process (callbackLinesWritten).
func TestAFailedReconnectAttemptLogsOneWarnAMinute(t *testing.T) {
	seed, public := testnats.User(t)
	srv, _ := testnats.StartNkeyAuthorizedServer(t, public)
	gate := testnats.StartGate(t, srv)
	uri := gate.URL()

	logs := captureBusLogs()
	const reconnectFailed = "envoy nats reconnect attempt failed"

	clock := &reconnectErrClock{now: time.Now()}
	name := "reconnect-err-test-" + t.Name()
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t,
		bus.WithName(name),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithReconnectErrClock(clock.Now),
		bus.WithReplicas(1),
		bus.WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { client.Close() })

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
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("have the client make a reconnect attempt: %v", err)
	}
	waitFor(t, "the client to reconnect", func() bool { return client.Conn.IsConnected() })
	if got := logs.count(name, reconnectFailed); got != 11 {
		t.Fatalf("%d reconnect failures logged across a successful reconnect, want 11", got)
	}

	gate.Close()
	srv.Stop(t)
	attempt()
	awaitWarnings(12)
}
