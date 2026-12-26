package stateevent

import (
	"encoding/json"
	"testing"
)

func TestMessageAndEventPreservePublishedBytes(t *testing.T) {
	version := int64(20261126163320)
	for _, tc := range []struct {
		name  string
		event Event
		want  string
	}{
		{
			name: "change",
			event: Event{Seq: 7, Kind: "change", Issue: "LEGION-1", Changes: []FieldChange{
				{Field: FieldPhase, Old: json.RawMessage(`"planning"`), New: json.RawMessage(`"implementing"`)},
			}},
			want: `{"seq":7,"kind":"change","issue":"LEGION-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}`,
		},
		{
			name:  "nil changes",
			event: Event{Seq: 7, Kind: "change", Issue: "LEGION-1"},
			want:  `{"seq":7,"kind":"change","issue":"LEGION-1","changes":[]}`,
		},
		{
			name:  "empty changes",
			event: Event{Seq: 7, Kind: "change", Issue: "LEGION-1", Changes: []FieldChange{}},
			want:  `{"seq":7,"kind":"change","issue":"LEGION-1","changes":[]}`,
		},
		{
			name:  "empty issue",
			event: Event{Seq: 7, Kind: "change"},
			want:  `{"seq":7,"kind":"change","issue":"","changes":[]}`,
		},
		{
			name: "change drops other event kinds",
			event: Event{Seq: 7, Kind: "change", Issue: "LEGION-1",
				Admission: json.RawMessage(`{`), Settings: json.RawMessage(`{`), SchemaVersion: &version},
			want: `{"seq":7,"kind":"change","issue":"LEGION-1","changes":[]}`,
		},
		{
			name:  "admission",
			event: Event{Seq: 7, Kind: "admission", Admission: json.RawMessage(`{"cap":0,"active":[]}`)},
			want:  `{"seq":7,"kind":"admission","admission":{"cap":0,"active":[]}}`,
		},
		{
			name:  "boot",
			event: Event{Seq: 7, Kind: "boot", Settings: json.RawMessage(`{"project":"LEGION"}`), SchemaVersion: &version},
			want:  `{"seq":7,"kind":"boot","settings":{"project":"LEGION"},"schemaVersion":20261126163320}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.event)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != tc.want {
				t.Fatalf("event bytes = %s, want %s", encoded, tc.want)
			}
			message := Message{Project: "LEGION", Run: "run", StateID: "store", FirstSeq: 7, Seq: 7,
				At: "2026-11-18T16:00:00.001000Z", Events: []json.RawMessage{encoded}}
			carried, err := json.Marshal(message)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"project":"LEGION","run":"run","stateId":"store","firstSeq":7,"seq":7,"at":"2026-11-18T16:00:00.001000Z","events":[` + tc.want + `]}`
			if string(carried) != want {
				t.Fatalf("message bytes = %s, want %s", carried, want)
			}
		})
	}
}

func TestMessagePreservesRawEventsAndSplitMarker(t *testing.T) {
	message := Message{Project: "LEGION", Run: "run", StateID: "store", FirstSeq: 1, Seq: 1,
		At: "2026-11-18T16:00:00.000001Z", More: true,
		Events: []json.RawMessage{json.RawMessage(`{"seq":1,"kind":"future","value":"line\nquote\"slash\\"}`)}}
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"project":"LEGION","run":"run","stateId":"store","firstSeq":1,"seq":1,"at":"2026-11-18T16:00:00.000001Z","more":true,"events":[{"seq":1,"kind":"future","value":"line\nquote\"slash\\"}]}`
	if string(encoded) != want {
		t.Fatalf("message bytes = %s, want %s", encoded, want)
	}
	message.Events = []json.RawMessage{json.RawMessage(`{"seq":`)}
	if _, err := json.Marshal(message); err == nil {
		t.Fatal("invalid raw event encoded successfully")
	}
}

func TestMessageRejectsInvalidChangeValues(t *testing.T) {
	event := Event{Seq: 7, Kind: "change", Issue: "LEGION-1", Changes: []FieldChange{
		{Field: FieldClaim, Role: "implementer", Old: json.RawMessage(`"starting"`), New: json.RawMessage(`{`)},
	}}
	if _, err := json.Marshal(event); err == nil {
		t.Fatal("invalid raw change value encoded successfully")
	}
}

func TestMessageWireOnlyInTurnDoesNotBecomeAStoredChange(t *testing.T) {
	change := FieldChange{Field: FieldInTurn, Role: "implementer", Old: json.RawMessage(`false`), New: json.RawMessage(`true`)}
	event := Event{Seq: 7, Kind: "change", Issue: "LEGION-1", Changes: []FieldChange{change}}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"seq":7,"kind":"change","issue":"LEGION-1","changes":[{"field":"inTurn","role":"implementer","old":false,"new":true}]}`
	if string(encoded) != want {
		t.Fatalf("event bytes = %s, want %s", encoded, want)
	}
	stored := Change{Project: "LEGION", Run: "run", Issue: "LEGION-1", Changes: []FieldChange{change}}
	if err := stored.Validate(); err == nil {
		t.Fatal("wire-only inTurn was accepted as a stored change")
	}
	stored.Changes[0] = FieldChange{Field: FieldClaim, Role: "implementer", Old: json.RawMessage(`"ready"`), New: json.RawMessage(`"working"`)}
	if err := stored.Validate(); err != nil {
		t.Fatalf("stored claim transition: %v", err)
	}
}
