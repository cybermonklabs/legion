//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type AnswersRequest struct {
	Method, Path string
	Input        map[string]any
	Answered     <-chan *httptest.ResponseRecorder
	Body         string
	Post         string
	Target       string
	Attempt      int
	Headers      http.Header
}

func AnswersGoldenAttempt(t *testing.T, entry []byte, attempt int, session string) []byte {
	t.Helper()
	var held struct {
		V1 []json.RawMessage `json:"v1_deliveries"`
	}
	if err := json.Unmarshal(entry, &held); err != nil || len(held.V1) != 1 {
		t.Fatalf("the golden entry %s holds no one attempt (%v)", entry, err)
	}
	element := held.V1[0]
	if attempt != 1 {
		element = bytes.Replace(element, []byte(`"attempt": 1,`), fmt.Appendf(nil, `"attempt": %d,`, attempt), 1)
		element = bytes.Replace(element, []byte(`"envelope-`+session+`-1"`), fmt.Appendf(nil, `"envelope-%s-%d"`, session, attempt), 1)
	}
	return EncodeReadAsBefore(t, element)
}

func AnswersGoldenAnswer(t *testing.T, entry []byte) []byte {
	t.Helper()
	var held ReadAsBeforeShape
	if err := json.Unmarshal(entry, &held); err != nil || len(held.Body) == 0 {
		t.Fatalf("the golden entry %s holds no answer (%v)", entry, err)
	}
	return EncodeReadAsBefore(t, held.Body)
}

const relaySettleNoticeChannel = "dispatch_delivery_settled"

type NoticeHub struct {
	Hub      *pglisten.Hub
	database *store.Store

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
	notices.Hub.OnConnected(func() { SignalOnce(notices.connected) })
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

func (n *NoticeHub) RunUntil(t *testing.T, atEnd func(func())) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		n.Hub.Run(ctx)
	}()
	atEnd(func() {
		cancel()
		<-stopped
	})
	testwait.Receive(t, "the notice hub's first connection", n.connected)
}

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
