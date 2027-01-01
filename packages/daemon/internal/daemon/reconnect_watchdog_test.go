package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
)

type fakeConnStatus struct {
	mu        sync.Mutex
	connected bool
	closed    bool
	err       error
}

func (c *fakeConnStatus) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

func (c *fakeConnStatus) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *fakeConnStatus) LastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *fakeConnStatus) set(connected bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected, c.err = connected, err
}

type watchdogRig struct {
	t    *testing.T
	conn *fakeConnStatus
	logs *syncBuffer
	stop context.CancelFunc
	done chan struct{}
}

func startWatchdog(t *testing.T, conn *fakeConnStatus) *watchdogRig {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	r := &watchdogRig{t: t, conn: conn, logs: &syncBuffer{}, stop: stop, done: make(chan struct{})}
	w := &workflowRuntime{log: jsonLogger(r.logs)}
	go func() {
		w.reconnectWatchdogWith(ctx, conn, "legion-daemon CAPTURE")
		close(r.done)
	}()
	return r
}

func (r *watchdogRig) end() {
	r.stop()
	<-r.done
}

func (r *watchdogRig) warns() []map[string]any {
	r.t.Helper()
	return loggedMessages(r.t, r.logs.String(), "NATS has not reconnected")
}

const pollsToWarn = defaultReconnectWarnEvery / defaultReconnectPollInterval

func TestReconnectWatchdogEndsWhenItsConnectionCloses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := startWatchdog(t, &fakeConnStatus{connected: true})
		time.Sleep(defaultReconnectPollInterval / 2)
		r.conn.mu.Lock()
		r.conn.connected, r.conn.closed = false, true
		r.conn.mu.Unlock()
		time.Sleep(defaultReconnectPollInterval)
		select {
		case <-r.done:
		default:
			t.Fatalf("the watchdog of a closed connection was still watching a poll after it closed; it logged:\n%s", r.logs.String())
		}
		if warns := r.warns(); len(warns) != 0 {
			t.Fatalf("the watchdog warned about a connection that closed: %v", warns)
		}
	})
}

func TestReconnectWatchdogWarnsWhileDisconnectedNotWhileConnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := startWatchdog(t, &fakeConnStatus{connected: true})
		time.Sleep(defaultReconnectPollInterval / 2)
		time.Sleep((2 * pollsToWarn) * defaultReconnectPollInterval)
		if warns := r.warns(); len(warns) != 0 {
			t.Fatalf("the watchdog warned while connected: %v", warns)
		}

		r.conn.set(false, errors.New("nats: protocol exception, INFO not received"))
		time.Sleep((1 + pollsToWarn) * defaultReconnectPollInterval)
		r.end()
		warns := r.warns()
		if len(warns) != 1 || warns[0]["level"] != "WARN" || warns[0]["connection"] != "legion-daemon CAPTURE" ||
			warns[0]["downtime"] != defaultReconnectWarnEvery.String() || warns[0]["error"] != "nats: protocol exception, INFO not received" {
			t.Fatalf("the warns after %s disconnected = %v, want one WARN naming the connection, the downtime so far and conn.LastError()", defaultReconnectWarnEvery, warns)
		}
	})
}

func TestReconnectWatchdogResetsAfterReconnecting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := startWatchdog(t, &fakeConnStatus{err: nats.ErrNoServers})
		time.Sleep(defaultReconnectPollInterval / 2)
		time.Sleep((1 + pollsToWarn) * defaultReconnectPollInterval)
		if warns := r.warns(); len(warns) != 1 || warns[0]["error"] != nats.ErrNoServers.Error() {
			t.Fatalf("the warns about the first outage = %v, want one naming %q", warns, nats.ErrNoServers)
		}

		r.conn.set(true, nil)
		time.Sleep((3 * pollsToWarn / 2) * defaultReconnectPollInterval)
		r.conn.set(false, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})
		time.Sleep(pollsToWarn * defaultReconnectPollInterval)
		if warns := r.warns(); len(warns) != 1 {
			t.Fatalf("the watchdog warned again before the second outage's own fresh warnEvery elapsed (the reset is broken): %v", warns)
		}

		time.Sleep(defaultReconnectPollInterval)
		r.end()
		warns := r.warns()
		if len(warns) != 2 || !strings.Contains(fmt.Sprint(warns[1]["error"]), "connection refused") || warns[1]["downtime"] != defaultReconnectWarnEvery.String() {
			t.Fatalf("the warns = %v, want a second naming connection refused at a downtime of %s, counted from the second disconnect alone", warns, defaultReconnectWarnEvery)
		}
	})
}

func TestReconnectWatchdogWarnsOnlyOnceDowntimeReachesWarnEvery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := startWatchdog(t, &fakeConnStatus{connected: true})
		time.Sleep(defaultReconnectPollInterval / 2)
		r.conn.set(false, errors.New("handshake failure"))
		time.Sleep(pollsToWarn * defaultReconnectPollInterval)
		if warns := r.warns(); len(warns) != 0 {
			t.Fatalf("warned before downtime reached warnEvery: %v", warns)
		}

		time.Sleep(defaultReconnectPollInterval)
		r.end()
		if warns := r.warns(); len(warns) != 1 || warns[0]["downtime"] != defaultReconnectWarnEvery.String() {
			t.Fatalf("the warns once downtime reached warnEvery = %v, want one at a downtime of %s", warns, defaultReconnectWarnEvery)
		}
	})
}
