//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const relaySettleNoticeChannel = "dispatch_delivery_settled"

type NoticeHub struct {
	Hub       *pglisten.Hub
	database  *store.Store
	stopWaker func()

	mu        sync.Mutex
	pid       uint32
	redial    chan struct{}
	redialing chan struct{}
	lost      chan struct{}
	connected chan struct{}
}

func NewNoticeHub(database *store.Store) *NoticeHub {
	notices := &NoticeHub{
		database:  database,
		redialing: make(chan struct{}, 1), lost: make(chan struct{}, 1), connected: make(chan struct{}, 1),
	}
	notices.Hub = &pglisten.Hub{Owner: "dispatch-test-notices", Dial: notices.Dial}
	notices.Hub.Wake(relaySettleNoticeChannel)
	notices.Hub.OnDisconnected(func() { SignalOnce(notices.lost) })
	return notices
}

func SignalOnce(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (n *NoticeHub) Dial(ctx context.Context) (*pgx.Conn, error) {
	n.mu.Lock()
	gate := n.redial
	n.mu.Unlock()
	if gate != nil {
		SignalOnce(n.redialing)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	conn, err := n.database.Pool.Dedicated(ctx, "dispatch-test-notices")
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.pid = conn.PgConn().PID()
	n.mu.Unlock()
	return conn, nil
}

func (n *NoticeHub) Run(t *testing.T) {
	t.Helper()
	n.RunUntil(t, func(f func()) { testcleanup.Add(t, f) })
}

// RunUntil runs the hub, and beside it the events.LogWaker that wakes the hub's readers of the event
// log as in a server, until atEnd's functions run. The hub also listens on events.EventsChannel where
// it has a reader of it, so a test can wake that reader by a notification.
func (n *NoticeHub) RunUntil(t *testing.T, atEnd func(func())) {
	t.Helper()
	n.Hub.OnConnected(func() { SignalOnce(n.connected) })
	pool, err := n.database.Pool.EventWakes()
	if err != nil {
		t.Fatalf("open the pool of the notice hub's log waker: %v", err)
	}
	waker := events.NewLogWaker(pool)
	waker.Readers = func() { n.Hub.Signal(events.EventsChannel) }
	atEnd(runLoop(n.Hub.Run))
	n.stopWaker = runLoop(waker.Run)
	atEnd(n.stopWaker)
	testwait.Receive(t, "the notice hub's first connection", n.connected)
}

func runLoop(loop func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		loop(ctx)
	}()
	return func() {
		cancel()
		<-stopped
	}
}

// StopWaker stops the log waker of Run, so that after it only a notification, or a new connection of
// the hub, makes a reader of the event log look.
func (n *NoticeHub) StopWaker() { n.stopWaker() }

func (n *NoticeHub) Drop(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	n.mu.Lock()
	n.redial = gate
	pid := n.pid
	n.mu.Unlock()
	if _, err := n.database.Pool.Exec(context.Background(), `select pg_terminate_backend($1::int)`, int64(pid)); err != nil {
		t.Fatalf("end the notice hub's connection (backend %d): %v", pid, err)
	}
	testwait.Receive(t, "the notice hub to lose its connection", n.lost)
	testwait.Receive(t, "the notice hub to wait to redial", n.redialing)
	release := sync.OnceFunc(func() {
		n.mu.Lock()
		n.redial = nil
		n.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return func() {
		release()
		testwait.Receive(t, "the notice hub's new connection", n.connected)
	}
}
