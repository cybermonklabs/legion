//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AwaitPublished(t *testing.T, database *store.Store, id string) {
	t.Helper()
	testwait.Until(t, "the outbox to publish the events of "+id, func() (int, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from event_delivery where (payload->>'id' = $1 or payload->>'comment_id' = $1) and published_at is null`, id).Scan(&unpublished); err != nil {
			t.Fatalf("read the unpublished events of %s: %v", id, err)
		}
		return unpublished, unpublished == 0
	})
}

func SetStopped(t *testing.T, stream *agentstream.Memory, session string, ids ...string) {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	body, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": ids})
	if err != nil {
		t.Fatal(err)
	}
	stream.SetInterrupt(session, body)
}
