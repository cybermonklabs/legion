//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var ResolvedFields = []string{"resolved_priority", "priority_from"}

func NamesOnlyResolvedFields(changed []string) bool {
	if len(changed) == 0 {
		return false
	}
	for _, field := range changed {
		if !slices.Contains(ResolvedFields, field) {
			return false
		}
	}
	return true
}

type ResolvedEventPayload struct {
	Key              string   `json:"key"`
	Title            string   `json:"title"`
	Status           string   `json:"status"`
	Priority         *int     `json:"priority"`
	ResolvedPriority *int     `json:"resolved_priority"`
	PriorityFrom     *string  `json:"priority_from"`
	Changed          []string `json:"changed"`
	Ancestors        []string `json:"ancestors"`
}

type ResolvedLogEvent struct {
	Id        int64
	Key       string
	Kind      string
	Actor     model.Actor
	Notify    bool
	CreatedAt time.Time
	Payload   ResolvedEventPayload
	Fields    map[string]json.RawMessage
}

func ResolvedLogEventsAfter(t *testing.T, database *store.Store, after int64) []ResolvedLogEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, issue_key, type, actor, notify, created_at, payload from events
		where id > $1 and type in ('issue.created', 'issue.updated', 'issue.closed')
		order by id
	`, after)
	if err != nil {
		t.Fatalf("read the issue events after %d: %v", after, err)
	}
	defer rows.Close()
	var logged []ResolvedLogEvent
	for rows.Next() {
		var event ResolvedLogEvent
		var actor, payload []byte
		if err := rows.Scan(&event.Id, &event.Key, &event.Kind, &actor, &event.Notify, &event.CreatedAt, &payload); err != nil {
			t.Fatalf("read an issue event: %v", err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the actor of event %d: %v", event.Id, err)
		}
		if err := json.Unmarshal(payload, &event.Payload); err != nil {
			t.Fatalf("decode the payload of event %d: %v", event.Id, err)
		}
		if err := json.Unmarshal(payload, &event.Fields); err != nil {
			t.Fatalf("decode the payload of event %d: %v", event.Id, err)
		}
		logged = append(logged, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issue events after %d: %v", after, err)
	}
	return logged
}

type WrittenWant struct {
	Key, From string
	Resolved  *int
	Moved     []string
}

type ResolvedEventWant struct {
	Key, From, Under string
	Resolved         *int
	Changed          []string
}

func (p *RecordingOutboxPublisher) QuietOf(t *testing.T, id int64) map[string]bool {
	t.Helper()
	p.Mu.Lock()
	defer p.Mu.Unlock()
	quiet := map[string]bool{}
	for _, item := range p.Items {
		var envelope struct {
			ID    int64 `json:"id"`
			Quiet bool  `json:"quiet"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &envelope); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
		}
		if envelope.ID == id {
			quiet[item.Topic] = envelope.Quiet
		}
	}
	return quiet
}

func PublishedDestinations(t *testing.T, database *store.Store, id int64) []string {
	t.Helper()
	var topics []string
	if err := database.Pool.QueryRow(context.Background(), `select published_destinations from event_delivery where id = $1`, id).Scan(&topics); err != nil {
		t.Fatalf("read the destinations of event %d: %v", id, err)
	}
	return topics
}
