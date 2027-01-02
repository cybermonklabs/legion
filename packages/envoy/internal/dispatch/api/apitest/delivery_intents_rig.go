//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ListenerLog struct {
	*envoytest.Envoy

	mu   sync.Mutex
	gate chan struct{}
}

func NewListenerLog(listener *envoytest.Envoy) *ListenerLog {
	l := &ListenerLog{Envoy: listener}
	listener.Before(func(ctx context.Context, _ envoytest.Call) error {
		l.mu.Lock()
		gate := l.gate
		l.mu.Unlock()
		if gate == nil {
			return nil
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return l
}

func (l *ListenerLog) Mark() int { return len(l.Each("")) }

func (l *ListenerLog) Since(mark int) []envoytest.Call { return l.Each("")[mark:] }

func (l *ListenerLog) SendsOf(message string) []envoytest.Call {
	return slices.DeleteFunc(l.Each(""), func(call envoytest.Call) bool { return !call.Sends() || call.Send.Text != message })
}

func (l *ListenerLog) AwaitSendOf(t *testing.T, message string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a send of %q to reach Envoy", message), func() (int, bool) {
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
		t.Fatal("Envoy is held already")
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
