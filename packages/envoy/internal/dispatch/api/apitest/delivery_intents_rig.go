//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
