package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheValueIsInNoReadOfTheEvent(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "PRIV")
	var cutoff int64
	if err := rig.database.Pool.QueryRow(ctx, `
		update outbox_message_id_state
		set event_cutoff = (select coalesce(max(id), 0) from events), cutoff_at = now()
		where id
		returning event_cutoff
	`).Scan(&cutoff); err != nil {
		t.Fatalf("record the fixture's cutoff before the event exists: %v", err)
	}
	client := rig.dial(t, withBearer("agent-token"))
	start := subscribeEvents(t, client, "privacy-live", nil)

	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written, err := rig.served.deps.Events.Append(ctx, tx, model.Event{
		IssueKey: &issue,
		Type:     "test.privacy",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload:  map[string]any{"marker": "public event payload", "number": 17},
	})
	if err != nil {
		t.Fatalf("append the event through the server's broker: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	rig.served.deps.Events.Publish(written)
	if written.ID <= start || written.ID <= cutoff || written.Seq <= 0 || written.CreatedAt.IsZero() {
		t.Fatalf("the committed event has id=%d seq=%d created_at=%s after subscription cursor %d and cutoff %d", written.ID, written.Seq, written.CreatedAt, start, cutoff)
	}

	var value string
	var valueBytes []byte
	if err := rig.database.Pool.QueryRow(ctx, `
		select message_id_value::text, uuid_send(message_id_value)
		from event_message_ids where event_id = $1
	`, written.ID).Scan(&value, &valueBytes); err != nil {
		t.Fatalf("read event %d's private value from its test database: %v", written.ID, err)
	}
	if len(value) != 36 || value == "00000000-0000-0000-0000-000000000000" || len(valueBytes) != 16 {
		t.Fatal("the broker's committed event has no nonzero UUID value to keep private")
	}

	assertPrivate := func(surface string, data []byte) {
		t.Helper()
		if bytes.Contains(data, []byte(value)) || bytes.Contains(data, valueBytes) {
			t.Errorf("%s exposes event %d's stored message ID value", surface, written.ID)
		}
	}
	assertEvent := func(surface string, data []byte) {
		t.Helper()
		var got struct {
			ID         int64   `json:"id"`
			IssueKey   *string `json:"issue_key"`
			ArtifactID *string `json:"artifact_id"`
			Project    string  `json:"project"`
			Seq        int     `json:"seq"`
			Type       string  `json:"type"`
			Actor      struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
			Notify    bool      `json:"notify"`
			CreatedAt time.Time `json:"created_at"`
			Payload   struct {
				Marker string `json:"marker"`
				Number int    `json:"number"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("decode %s's event: %v", surface, err)
		}
		if got.ID != written.ID || got.IssueKey == nil || *got.IssueKey != issue || got.ArtifactID != nil ||
			got.Project != "PRIV" || got.Seq != written.Seq || got.Type != "test.privacy" ||
			got.Actor.Kind != "user" || got.Actor.ID != "alice" || !got.Notify ||
			!got.CreatedAt.Equal(written.CreatedAt) || got.Payload.Marker != "public event payload" || got.Payload.Number != 17 {
			t.Fatalf("%s does not carry committed event %d with its owner, sequence, actor, time and payload: %+v", surface, written.ID, got)
		}
	}

	encoded, err := json.Marshal(written)
	if err != nil {
		t.Fatalf("marshal the broker's model.Event: %v", err)
	}
	assertPrivate("model.Event JSON", encoded)
	assertEvent("model.Event JSON", encoded)

	readFrame := func(client *socketClient, sub string) {
		t.Helper()
		for {
			arrived := horizontest.WaitInProcess(t, "event "+strconv.FormatInt(written.ID, 10)+" on "+sub, client.arrival(), rig.database)
			if arrived.ended {
				t.Fatalf("the socket ended before event %d reached %s: %v", written.ID, sub, arrived.err)
			}
			assertPrivate("/ws/live "+sub+" frame", arrived.data)
			frame, ok := decodeSocketFrame(t, arrived.data).(LiveEventFrame)
			if !ok || frame.Sub != sub {
				t.Fatalf("the frame on %s is not its event frame: %s", sub, arrived.data)
			}
			var event struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				t.Fatalf("decode the event on %s: %v", sub, err)
			}
			if frame.ID != strconv.FormatInt(event.ID, 10) {
				t.Fatalf("%s's frame id %q does not identify its event %d", sub, frame.ID, event.ID)
			}
			if event.ID < written.ID {
				continue
			}
			assertEvent("/ws/live "+sub, frame.Event)
			return
		}
	}
	readFrame(client, "privacy-live")

	target := fmt.Sprintf("/api/v1/events/log?after=%d&limit=1", written.ID-1)
	body := awaitHorizonRead(t, rig.database, target+" containing the committed event", func() []byte {
		response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		assertPrivate("GET /api/v1/events/log response", response.Body.Bytes())
		return response.Body.Bytes()
	}, func(data []byte) bool {
		var rows []struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(data, &rows); err != nil {
			t.Fatalf("decode the event log's response: %v", err)
		}
		return len(rows) == 1 && rows[0].ID == written.ID
	}, func(data []byte) string { return string(data) })
	var logged []json.RawMessage
	if err := json.Unmarshal(body, &logged); err != nil {
		t.Fatalf("decode the event log's stored event: %v", err)
	}
	assertEvent("GET /api/v1/events/log", logged[0])

	replay := rig.dial(t, withBearer("agent-token"))
	after := written.ID - 1
	if start := subscribeEventsStart(t, replay, "privacy-replay", &after); start.Since != strconv.FormatInt(after, 10) || !start.ReplayComplete {
		t.Fatalf("the replay starts at %+v, want a complete replay after %d", start, after)
	}
	readFrame(replay, "privacy-replay")
}
