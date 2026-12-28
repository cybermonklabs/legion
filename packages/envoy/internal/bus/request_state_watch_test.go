package bus

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type statusReports struct {
	lost <-chan lossReport
	back chan struct{}
}

type lossReport struct {
	status nats.Status
	at     time.Time
}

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

func (r statusReports) reconnected() bool {
	select {
	case <-r.back:
		return true
	default:
		return false
	}
}

func (r statusReports) after(t *testing.T, answeredAt time.Time) string {
	t.Helper()
	report := testwait.Receive(t, "nats.go's report of the connection lost", r.lost)
	return fmt.Sprintf("%s after nats.go reported the connection %s", answeredAt.Sub(report.at), report.status)
}

func deadlineState(own context.Context) string {
	if own.Err() != nil {
		return "its own deadline ended"
	}
	return "its own deadline still running"
}

func contextRead(ctx context.Context) (context.Context, <-chan struct{}) {
	read := make(chan struct{})
	return readReportingContext{Context: ctx, report: sync.OnceFunc(func() { close(read) })}, read
}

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

func watchReplacement(t *testing.T, client *Client, old *nats.Conn) <-chan time.Time {
	t.Helper()
	replaced := make(chan time.Time, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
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
