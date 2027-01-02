package model

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestStandInFrameLeavesOutOnlyWhatIsLargeAndStaysReadable(t *testing.T) {
	t.Parallel()
	const long = StandInFieldBytes + 1
	encoded := func(value any) string {
		t.Helper()
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %T: %v", value, err)
		}
		return string(text)
	}
	writer := Actor{
		Kind: "session", ID: "s9", Origin: &ActorOrigin{Host: "box", Cwd: "/work", SessionTitle: strings.Repeat("t", long)},
		Owner: new("alice"), Service: new("system:serviceaccount:agents:worker"), Project: new("PRIV"),
		Act: &ActorAct{Session: "s8", TokenName: "laptop"}, Proven: true,
	}
	named := writer
	named.Origin = nil
	event := func(kind string, payload any) map[string]any {
		return map[string]any{
			"id": 7, "seq": 3, "issue_key": "PRIV-1", "project": "PRIV", "type": kind, "actor": writer, "payload": payload,
		}
	}
	const post, attempt = "8f14e45f-ceea-467a-9c1e-000000000001", "8f14e45f-ceea-467a-9c1e-000000000002"
	body := strings.Repeat("a", long)
	message := map[string]any{
		"id": post, "body": body, "reply_body": body, "target": "session:s1", "in_reply_to": nil, "author": writer,
		"issue_key": "PRIV-1", "deliveries": []any{}, "created_at": "2026-12-29T00:00:00Z",
	}
	mention := Mention{Target: "session:s1", Delivery: "steer"}
	attempts := []CommentDelivery{{CommentID: post, Target: "session:s1", Attempt: 1, Delivery: "steer", State: DeliveryStatePending}}
	for len(encoded(attempts)) <= StandInFieldBytes {
		attempts = append(attempts, CommentDelivery{CommentID: post, Target: "session:s2", Attempt: 1, Delivery: "steer", State: DeliveryStatePending})
	}
	comment := map[string]any{
		"id": post, "body": body, "artifact_id": nil, "artifact_name": strings.Repeat("n", long), "reply_to": nil, "ask_id": nil,
		"author": writer, "issue_key": "PRIV-1", "created_at": "2026-12-29T00:00:00Z",
		"mentions": []Mention{mention, mention, mention, mention, mention}, "deliveries": attempts,
	}
	suggested := map[string]any{"suggestion": map[string]any{"replace_with": body}, "anchor": map[string]any{"quote": body}, "thread_logins": []string{body}}
	maps.Copy(suggested, comment)
	for _, tc := range []struct {
		name    string
		event   map[string]any
		mode    map[string]any
		absent  []string
		present map[string]string
	}{
		{name: "an event", event: event("message.created", message), absent: []string{"body", "reply_body", "left_out"}, present: map[string]string{"id": encoded(post), "deliveries": "[]"}},
		{
			name: "an event of an ask", event: event("ask.opened", map[string]any{"id": post, "author": writer, "anchor": map[string]any{"quote": body}}),
			absent: []string{"anchor", "left_out"},
		},
		{
			name: "a delivery of a message", event: event("message.created", message),
			mode: map[string]any{"attempt": 1, "mode": "steer"}, absent: []string{"reply_body", "left_out"},
			present: map[string]string{"id": encoded(post), "body": `""`, "body_truncated": "true", "target": `"session:s1"`, "deliveries": "[]"},
		},
		{
			name: "a delivery of a comment", event: event("comment.created", comment),
			mode:   map[string]any{"attempt": 1, "mode": "steer", "comment_id": attempt, "target": "session:s1"},
			absent: []string{"left_out"},
			present: map[string]string{
				"id": encoded(post), "body": `""`, "body_truncated": "true", "mentions": "[]",
				"deliveries": encoded(attempts[:1]), "artifact_name": encoded(strings.Repeat("n", long)),
			},
		},
		{
			name: "a delivery of a suggestion", event: event("comment.created", suggested),
			mode: map[string]any{"attempt": 1, "mode": "steer", "comment_id": attempt, "target": "session:s1"}, absent: []string{"suggestion", "anchor", "thread_logins"},
			present: map[string]string{"body": `""`, "left_out": encoded("anchor, suggestion; read the comment whole with GET /api/v1/comments/" + post)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame := encoded(tc.event)
			if tc.mode != nil {
				frame = encoded(map[string]any{"event": tc.event, "delivery": tc.mode})
			}
			if !contracts.DispatchPayloadIsEvent([]byte(frame)) {
				t.Fatalf("UNKNOWN: a host does not read the whole frame %s", frame)
			}
			small := StandInFrame(frame)
			if !contracts.DispatchPayloadIsEvent([]byte(small)) {
				t.Fatalf("a host does not read the small frame %s", small)
			}
			var read map[string]json.RawMessage
			if err := json.Unmarshal([]byte(small), &read); err != nil {
				t.Fatalf("decode %s: %v", small, err)
			}
			if tc.mode != nil {
				if got, want := string(read["delivery"]), encoded(tc.mode); got != want {
					t.Errorf("the small frame's delivery is %s, want %s", got, want)
				}
				inner := read["event"]
				read = nil
				if err := json.Unmarshal(inner, &read); err != nil {
					t.Fatalf("decode the small frame's event %s: %v", inner, err)
				}
			}
			for _, field := range []string{"id", "seq", "issue_key", "project", "type"} {
				if got, want := string(read[field]), encoded(tc.event[field]); got != want {
					t.Errorf("the small frame's %s is %s, want %s", field, got, want)
				}
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(read["payload"], &payload); err != nil {
				t.Fatalf("decode the small payload %s: %v", read["payload"], err)
			}
			for field, written := range map[string]json.RawMessage{"the event's actor": read["actor"], "the author": payload["author"]} {
				var kept Actor
				if err := json.Unmarshal(written, &kept); err != nil {
					t.Fatalf("decode %s %s: %v", field, written, err)
				}
				if !reflect.DeepEqual(kept, named) {
					t.Errorf("the small frame has %s as %s, want it without its origin and with all else: %s", field, written, encoded(named))
				}
			}
			if string(payload["payload_omitted"]) != "true" {
				t.Errorf("the small payload %s does not say that the payload is left out", read["payload"])
			}
			for _, field := range tc.absent {
				if value, ok := payload[field]; ok {
					t.Errorf("the small payload holds %s of %d bytes, want it left out", field, len(value))
				}
			}
			for field, want := range tc.present {
				if got := string(payload[field]); got != want {
					t.Errorf("the small payload's %s is %s, want %s", field, got, want)
				}
			}
		})
	}
}

func TestAnEventWithoutThePreviousAnswerKeepsTheRest(t *testing.T) {
	t.Parallel()
	const event = `{"id":7,"payload":{"answer":{"text":"Left."},"id":"a1","previous_answer":{"text":"Right."}},"type":"ask.answered"}`
	const want = `{"id":7,"payload":{"answer":{"text":"Left."},"id":"a1"},"type":"ask.answered"}`
	if got := WithoutPreviousAnswer(event); got != want {
		t.Errorf("the event is %s, want %s", got, want)
	}
}

// TestAStandInBoundsWhatItKeepsWhole has each field that a stand-in keeps whole and that no limit of
// Dispatch's holds for every row, at the bound and one byte past it.
func TestAStandInBoundsWhatItKeepsWhole(t *testing.T) {
	t.Parallel()
	encoded := func(value any) string {
		t.Helper()
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %T: %v", value, err)
		}
		return string(text)
	}
	text := func(bytes int) any { return strings.Repeat("n", bytes-len(`""`)) }
	list := func(bytes int) any { return []any{text(bytes - len(`[]`))} }
	writer := func(token any) any {
		return map[string]any{
			"kind": "session", "id": "s9", "project": "PRIV", "proven": true,
			"act": map[string]any{"session": "s8", "scopes": []any{"person"}, "token_name": token},
		}
	}
	short := strings.Repeat("n", StandInFieldBytes) + "…"
	longWriter := func(bytes int) any { return writer(text(bytes - len(encoded(writer(""))) + len(`""`))) }
	for _, tc := range []struct {
		field string
		of    func(bytes int) any
		past  any
	}{
		{"artifact_name", text, short},
		{"target", text, short},
		{"ask_sessions", list, nil},
		{"named_targets", list, nil},
		{"author", longWriter, writer(short)},
		{"actor", longWriter, writer(short)},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			for _, row := range []struct {
				name   string
				stored any
				want   any
			}{
				{"at the bound", tc.of(StandInWholeFieldBytes), tc.of(StandInWholeFieldBytes)},
				{"past the bound", tc.of(StandInWholeFieldBytes + 1), tc.past},
			} {
				event := map[string]any{"id": 7, "actor": writer("laptop"), "payload": map[string]any{"id": "c1"}}
				held := event["payload"].(map[string]any)
				if tc.field == "actor" {
					held = event
				}
				held[tc.field] = row.stored
				var small map[string]any
				if err := json.Unmarshal([]byte(StandInFrame(encoded(event))), &small); err != nil {
					t.Fatalf("%s: decode the small frame: %v", row.name, err)
				}
				read := small
				if tc.field != "actor" {
					read, _ = small["payload"].(map[string]any)
				}
				got, present := read[tc.field]
				if present != (row.want != nil) || !reflect.DeepEqual(got, row.want) {
					t.Errorf("%s: the small frame has %s as %.400s, want %.400s", row.name, tc.field, encoded(got), encoded(row.want))
				}
			}
		})
	}
}
