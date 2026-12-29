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
	Method, Path         string
	message, session     string
	role, IdempotencyKey string
}

func (r ListenerRequest) String() string {
	if r.Path == "/v1/messages/send" {
		return fmt.Sprintf("%s %s (message %q to session %q role %q, key %q)", r.Method, r.Path, r.message, r.session, r.role, r.IdempotencyKey)
	}
	return r.Method + " " + r.Path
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
		request := ListenerRequest{Method: r.Method, Path: r.URL.Path}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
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
			request.message, request.session, request.role, request.IdempotencyKey = send.Message, send.TargetSession, send.Role, send.IdempotencyKey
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
		if request.Path == "/v1/messages/send" && request.message == message {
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
	StrandPendingIntents(t, database, "null", posts)
	WakeTheRelay(t, database)
}

func StrandPendingIntents(t *testing.T, database *store.Store, nextAttemptAt string, posts []string) {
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

const DeliveryIntentColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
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
