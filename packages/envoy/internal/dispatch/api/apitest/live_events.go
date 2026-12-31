//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func EventHead(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&head); err != nil {
		t.Fatalf("read the event log's head: %v", err)
	}
	return head
}

type FeedEvent struct {
	ID       int64                      `json:"id"`
	IssueKey *string                    `json:"issue_key"`
	Type     string                     `json:"type"`
	Payload  json.RawMessage            `json:"payload"`
	Trees    map[string]json.RawMessage `json:"trees"`
}

func RenameIssue(t *testing.T, handler http.Handler, key, title string) {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"title": title,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("rename %s to %q: status=%d body=%s", key, title, response.Code, response.Body.String())
	}
}

func SeedEvents(t *testing.T, database *store.Store, key string, count, pad int) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, issues.last_seq + value, 'decision.kept', jsonb_build_object('kind', 'session', 'id', 'seed'),
			jsonb_build_object('seq', value, 'pad', repeat('x', $3::int)), false
		from issues, generate_series(1, $2::int) as value
		where issues.key = $1
	`, key, count, pad); err != nil {
		t.Fatalf("seed %d events of %s: %v", count, key, err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set last_seq = last_seq + $2::int where key = $1`, key, count); err != nil {
		t.Fatalf("move %s's sequence past the seeded events: %v", key, err)
	}
	return EventHead(t, database)
}

const LiveFixtureEventBody = "**Ship it** on Friday."

func LiveFixtureEvent() model.Event {
	return model.Event{
		ID:        42,
		IssueKey:  new("ACME-1"),
		Project:   "ACME",
		Seq:       7,
		Type:      "comment.created",
		Actor:     model.Actor{Kind: "user", ID: "octocat@example.com"},
		Notify:    true,
		CreatedAt: time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC),
		Payload:   json.RawMessage(`{"id":"3f2b1c8e-5a44-4a1e-9c6f-0a1b2c3d4e5f","body":"` + LiveFixtureEventBody + `"}`),
	}
}

const LiveFixtureBlockID = "1f1d4c7a-0b4e-4f1f-9f2b-6d0f0c0a0b01"
