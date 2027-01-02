//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type ListenerLog struct {
	Url string

	mu       sync.Mutex
	requests []ListenerRequest
	gate     chan struct{}
}

type ListenerRequest struct {
	method, Path         string
	Message, Session     string
	Role, IdempotencyKey string
	Urgency              string
	connectedOnly        bool
	Payload              string
}

// isListenerSendPath reports whether path is one of the listener's send routes: the ordinary one
// or the search intake's guarded one.
func isListenerSendPath(path string) bool {
	return path == "/v1/messages/send" || path == "/v1/messages/send/search-v1"
}

func (r ListenerRequest) String() string {
	if isListenerSendPath(r.Path) {
		return fmt.Sprintf("%s %s (message %q to session %q role %q, key %q)", r.method, r.Path, r.Message, r.Session, r.Role, r.IdempotencyKey)
	}
	return r.method + " " + r.Path
}

func NewListenerLog(t *testing.T, upstream string) *ListenerLog {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the stand-in listener's address %q: %v", upstream, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{}
	l := &ListenerLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := ListenerRequest{method: r.Method, Path: r.URL.Path}
		if r.Method == http.MethodPost && isListenerSendPath(r.URL.Path) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read a send at the listener's front: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var send listenerwire.SendRequest
			if err := json.Unmarshal(body, &send); err != nil {
				t.Errorf("decode a send at the listener's front: %v", err)
			}
			request.Message, request.Session, request.Role, request.IdempotencyKey = send.Message, send.TargetSession, send.Role, send.IdempotencyKey
			request.connectedOnly = send.ConnectedOnly
			if send.Urgency != nil {
				request.Urgency = *send.Urgency
			}
			if send.Payload != nil {
				request.Payload = *send.Payload
			}
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		l.mu.Lock()
		l.requests = append(l.requests, request)
		gate := l.gate
		l.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	l.Url = server.URL
	return l
}

func (l *ListenerLog) Mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

func (l *ListenerLog) Since(mark int) []ListenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests[mark:])
}

func (l *ListenerLog) SendsOf(message string) []ListenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sends []ListenerRequest
	for _, request := range l.requests {
		if isListenerSendPath(request.Path) && request.Message == message {
			sends = append(sends, request)
		}
	}
	return sends
}

func (l *ListenerLog) AwaitSendOf(t *testing.T, message string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a send of %q to reach the listener", message), func() (int, bool) {
		sends := len(l.SendsOf(message))
		return sends, sends > 0
	})
}

func (l *ListenerLog) Hold(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	if l.gate != nil {
		l.mu.Unlock()
		t.Fatal("the listener's front is held already")
	}
	l.gate = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		l.gate = nil
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

func StrandIntentsOf(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	strandPendingIntents(t, database, "null", posts)
	WakeTheRelay(t, database)
}

func StrandIntentsForARetry(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	strandPendingIntents(t, database, "now() + interval '1 hour'", posts)
}

func strandPendingIntents(t *testing.T, database *store.Store, nextAttemptAt string, posts []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update delivery_intents i
		set state = 'pending', settled_at = null, last_error = null,
		    next_attempt_at = `+nextAttemptAt+`, attempt_count = 0
		where i.post_id = any($1::uuid[])
		  and (exists (
		          select 1 from comment_deliveries c
		          where i.post_kind = 'comment' and c.comment_id = i.post_id and c.target = i.target
		            and c.attempt = i.attempt and c.state = 'pending')
		       or exists (
		          select 1 from message_deliveries d
		          where i.post_kind <> 'comment' and d.message_id = i.post_id
		            and d.attempt = i.attempt and d.state = 'pending'))
	`, posts); err != nil {
		t.Fatalf("strand the delivery intents of %v: %v", posts, err)
	}
}

func RunOutboxUntil(deps outbox.Deps, atEnd func(func())) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(deps).Run(ctx)
	}()
	atEnd(func() {
		cancel()
		<-stopped
	})
}

const DeliveryIntentColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only, controller_bound,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at, last_error,
	created_at, settled_at`

func AwaitEveryIntentSettled(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the relay to settle every delivery intent", func() (int, bool) {
		var pending int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from delivery_intents where state = 'pending'`).Scan(&pending); err != nil {
			t.Fatalf("count the pending delivery intents: %v", err)
		}
		return pending, pending == 0
	})
}

func WakeTheRelay(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		select pg_notify('dispatch_delivery_intents', ''), pg_notify('dispatch_events', '')
	`); err != nil {
		t.Fatalf("wake the outbox's intent pass: %v", err)
	}
}
