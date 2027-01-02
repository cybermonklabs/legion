package follow

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const checks = "notifications.github.acme.app.pr.7.check.completed"

func decoded(t *testing.T, body []byte) (fields map[string]any) {
	t.Helper()
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("%s is no JSON object: %v", body, err)
	}
	return fields
}

func TestBodyOf_AMessageIsItsEnvelopeWithAKind(t *testing.T) {
	t.Parallel()
	stored := `{"event_id":"e-1","source":"github","source_event_id":"s-1","topic":"notifications.github.acme.app.push.main","dedupe_key":"d-1","issued_at":1798761600000,"payload_summary":"a push","trace_id":"t-1","github_event":"push","github_body":"{\"ref\":\"<main>\"}"}`
	for name, payload := range map[string]string{"with a payload": `{"text":"a < b"}`, "without one": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fields := decoded(t, []byte(stored))
			if payload != "" {
				fields["payload"] = payload
			}
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			envelope, err := listenerwire.DecodeEnvelope(raw)
			if err != nil {
				t.Fatal(err)
			}
			topic, eventID, body := bodyOf(&nativeclient.SessionItem{Message: &nativeclient.SessionMessage{Envelope: envelope}})
			if topic != "notifications.github.acme.app.push.main" || eventID != "e-1" {
				t.Errorf("it is %s of %s", eventID, topic)
			}
			got := decoded(t, body)
			fields["kind"], fields["payload"] = "message", payload
			delete(got, "format")
			if !maps.EqualFunc(got, fields, func(a, b any) bool { return a == b }) {
				t.Errorf("the program gets\n%v, want\n%v", got, fields)
			}
		})
	}
}

func TestBodyOf_AGapSaysSinceWhenOnlyWhereEnvoyKnowsIt(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		item nativeclient.SessionItem
		want map[string]any
	}{
		"mail was lost since a time": {
			item: nativeclient.SessionItem{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "g-1", Since: 1798761600000}}},
			want: map[string]any{"kind": "gap", "event_id": "g-1", "since": float64(1798761600000)},
		},
		"mail was lost, and nobody knows since when": {
			item: nativeclient.SessionItem{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "g-2", Since: 1798761600000, OpenStart: true}}},
			want: map[string]any{"kind": "gap", "event_id": "g-2"},
		},
		"a message that cannot be read": {
			item: nativeclient.SessionItem{Unreadable: &nativeclient.UnreadableSessionMessage{
				MessageID: "m-1", Mail: native.SessionMailCopy{FirstAt: 1798761600000, OriginSubject: "notifications.team.a"},
			}},
			want: map[string]any{"kind": "gap", "event_id": "m-1", "since": float64(1798761600000)},
		},
		"a message of which only the id can be read": {
			item: nativeclient.SessionItem{Unreadable: &nativeclient.UnreadableSessionMessage{MessageID: "m-2"}},
			want: map[string]any{"kind": "gap", "event_id": "m-2"},
		},
		"a CI event whose text cannot be had": {
			item: withoutItsText(1798761600000),
			want: map[string]any{"kind": "gap", "event_id": "c-1", "since": float64(1798761600000)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, eventID, body := bodyOf(&run.item)
			if got := decoded(t, body); !maps.Equal(got, run.want) || eventID != run.want["event_id"] {
				t.Errorf("the program gets %v under %s, want %v", got, eventID, run.want)
			}
			_, again, same := bodyOf(&run.item)
			if again != eventID || string(same) != string(body) {
				t.Errorf("the same gap is %s the next time", same)
			}
		})
	}
}

func withoutItsText(at uint64) nativeclient.SessionItem {
	return nativeclient.SessionItem{Message: &nativeclient.SessionMessage{
		Mail: native.SessionMailCopy{FirstAt: at, OriginSubject: checks}, Envelope: listenerwire.Envelope{EventID: "c-1", Topic: checks},
		CIEvent: &nativeclient.CIEvent{Reason: nativeclient.CIEventEnded},
	}}
}

func TestGapLine_SaysWhatCanBeMissing(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, run := range map[string]struct {
		item nativeclient.SessionItem
		want string
	}{
		"since a time": {
			item: nativeclient.SessionItem{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "g-1", Since: uint64(at.UnixMilli())}}},
			want: "messages may be missing since 2027-01-01T00:00:00Z: the program gets the gap g-1",
		},
		"since nobody knows when": {
			item: nativeclient.SessionItem{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "g-2", Since: uint64(at.UnixMilli()), OpenStart: true}}},
			want: "earlier messages may be missing: the program gets the gap g-2",
		},
		"a message in a newer form": {
			item: nativeclient.SessionItem{Unreadable: &nativeclient.UnreadableSessionMessage{
				MessageID: "m-1", NewerFormat: true, Mail: native.SessionMailCopy{FirstAt: uint64(at.UnixMilli()), OriginSubject: "notifications.team.a"},
			}},
			want: "a message of notifications.team.a cannot be read, since a newer Envoy wrote it: the program gets the gap m-1",
		},
		"a damaged message": {
			item: nativeclient.SessionItem{Unreadable: &nativeclient.UnreadableSessionMessage{MessageID: "m-2"}},
			want: "a message cannot be read: the program gets the gap m-2",
		},
		"a CI event without its text": {
			item: withoutItsText(uint64(at.UnixMilli())),
			want: "the text of a message of " + checks + " cannot be had: the program gets the gap c-1",
		},
		"a message": {item: *messageOf("ACME", "e-1").Mail},
	} {
		if got := gapLine(&run.item); got != run.want {
			t.Errorf("%s: %q, want %q", name, got, run.want)
		}
	}
}
