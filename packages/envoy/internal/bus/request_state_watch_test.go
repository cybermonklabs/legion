package bus

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// statusReports is what nats.go reports of one connection to a status listener a cell registers
// before its event (watchStatus), as a goroutine blocked on that listener reads it: lost, its first
// report of the connection lost (reconnecting, disconnected or closed), and back, closed at its
// first report of the connection connected after that. nats.go sends each report from inside its
// own status change, before it runs a callback of it, so a report the connection's callbacks have
// not heard of yet still comes, and back says the reconnect came before whatever reads it
// afterwards.
type statusReports struct {
	lost <-chan lossReport
	back chan struct{}
}

// lossReport is nats.go's first report of a connection lost (watchStatus): the status it reported,
// and when the goroutine blocked on the listener read it.
type lossReport struct {
	status nats.Status
	at     time.Time
}

// watchStatus registers a status listener on conn and starts the goroutine that reads it
// (statusReports). The listener is removed at the test's end.
func watchStatus(t *testing.T, conn *nats.Conn) statusReports {
	t.Helper()
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED, nats.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	lost := make(chan lossReport, 1)
	back := make(chan struct{})
	go func() {
		dropped := false
		for status := range reports {
			switch {
			case status == nats.CONNECTED:
				if dropped {
					close(back)
					return
				}
			case !dropped:
				dropped = true
				lost <- lossReport{status: status, at: time.Now()}
			}
		}
	}()
	return statusReports{lost: lost, back: back}
}

// reconnected reports whether nats.go has reported the connection back.
func (r statusReports) reconnected() bool {
	select {
	case <-r.back:
		return true
	default:
		return false
	}
}

// after says how long after nats.go's report of the connection lost answeredAt was, negative when
// the answer was read first, and what nats.go reported. It fails the test when nats.go reported no
// loss by the test's deadline.
func (r statusReports) after(t *testing.T, answeredAt time.Time) string {
	t.Helper()
	report := testwait.Receive(t, "nats.go's report of the connection lost", r.lost)
	return fmt.Sprintf("%s after nats.go reported the connection %s", answeredAt.Sub(report.at), report.status)
}

// deadlineState says, for a failure line, whether own, a request's own deadline, had ended.
func deadlineState(own context.Context) string {
	if own.Err() != nil {
		return "its own deadline ended"
	}
	return "its own deadline still running"
}

// contextRead is ctx, and a channel closed the first time anything reads it: its deadline, its
// end, its error or a value. A request reads its context before it does anything else, so the
// close says the request has begun.
func contextRead(ctx context.Context) (context.Context, <-chan struct{}) {
	read := make(chan struct{})
	return readReportingContext{Context: ctx, report: sync.OnceFunc(func() { close(read) })}, read
}

// readReportingContext is contextRead's context.
type readReportingContext struct {
	context.Context
	report func()
}

func (c readReportingContext) Deadline() (time.Time, bool) {
	c.report()
	return c.Context.Deadline()
}

func (c readReportingContext) Done() <-chan struct{} {
	c.report()
	return c.Context.Done()
}

func (c readReportingContext) Err() error {
	c.report()
	return c.Context.Err()
}

func (c readReportingContext) Value(key any) any {
	c.report()
	return c.Context.Value(key)
}

// watchReplacement returns where the time comes at which the client reports, by a connection event
// (ConnectionChanged), a connection connected and installed in place of old.
func watchReplacement(t *testing.T, client *Client, old *nats.Conn) <-chan time.Time {
	t.Helper()
	replaced := make(chan time.Time, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			// The channel is taken before the connection is read, so an install between the two
			// closes it.
			changed := client.ConnectionChanged()
			if conn := client.ConnectedConn(); conn != nil && conn != old {
				replaced <- time.Now()
				return
			}
			select {
			case <-changed:
			case <-done:
				return
			}
		}
	}()
	return replaced
}
