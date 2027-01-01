//go:build testhooks

package apitest

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type CollaboratorsListenerKind int

const (
	_ CollaboratorsListenerKind = iota
	ListenerFailing
	ListenerHolding
)

func InsertEventRow(t *testing.T, database *store.Store, key, eventType, actorJSON, payloadJSON string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, last_seq, $2, $3::jsonb, $4::jsonb, false, $5 from next
	`, key, eventType, actorJSON, payloadJSON, at); err != nil {
		t.Fatalf("insert a %s event on %s: %v", eventType, key, err)
	}
}

func WantStatus(t *testing.T, what string, response *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
	return response
}
