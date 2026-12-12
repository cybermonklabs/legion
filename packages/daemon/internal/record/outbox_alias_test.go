package record

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestUnreadableCannotBecomeANonNilError(t *testing.T) {
	t.Parallel()
	if _, ok := any((*Unreadable)(nil)).(error); ok {
		t.Fatal("a nil unreadable verdict can be stored as a non-nil error")
	}
}

func TestAnAliasedOutboxFieldIsUnreadable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		kind    OutboxKind
		payload string
		path    string
	}{
		{"top-tree", OutboxKindSupervise, `{"op":"start","Tree":"LEGION-208","role":"tester"}`, "$.Tree"},
		{"top-role", OutboxKindSupervise, `{"op":"start","tree":"LEGION-208","Role":"tester"}`, "$.Role"},
		{"escaped-alias", OutboxKindSupervise, `{"op":"start","Tr\u0065e":"LEGION-208","role":"tester"}`, "$.Tree"},
		{"top-crit", OutboxKindSupervise, `{"op":"release","CRIT":[]}`, "$.CRIT"},
		{"exact-and-alias", OutboxKindSupervise, `{"op":"start","tree":"LEGION-208","TREE":"LEGION-208","role":"tester"}`, "$.TREE"},
		{"nested-gate", OutboxKindDesignGatesPublish, `{"issue":"LEGION-208","gates":[{"step":"criteria","ſtep":"spec","artifactId":"artifact-208","holds":true}]}`, "$.gates[0].ſtep"},
		{"nested-pointer", OutboxKindDispatchMessage, `{"body":"a","hook_prompts":{"Role":"tester","paragraphs":["a"]}}`, "$.hook_prompts.Role"},
		{"aliased-body", OutboxKindDispatchMessage, `{"BODY":"a"}`, "$.BODY"},
		{"alias-wrong-type", OutboxKindSupervise, `{"op":"start","Tree":5,"role":"tester"}`, "$.Tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, unreadable := DecodeOutboxPayload(OutboxRow{ID: 208, Kind: tc.kind, Issue: "LEGION-208", Payload: []byte(tc.payload)})
			if unreadable == nil || unreadable.Why != UnreadableWhy("alias") || !strings.Contains(unreadable.Detail, tc.path) {
				t.Fatalf("alias verdict = %v, want alias with path %s", unreadable, tc.path)
			}
		})
	}
	t.Run("malformed-remains-shape", func(t *testing.T) {
		_, unreadable := DecodeOutboxPayload(OutboxRow{Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: []byte(`{"op":"start","Tree":`)})
		if unreadable == nil || unreadable.Why != UnreadableShape {
			t.Fatalf("malformed verdict = %v, want shape", unreadable)
		}
	})
}

func TestCanonicalAndTrulyUnknownKeysRemainReadable(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for kind, payload := range OnePayloadOfEachKind("LEGION-208", at) {
		t.Run(string(kind), func(t *testing.T) {
			row, err := NewOutboxRow(exampleRowIssue(kind), payload, at)
			if err != nil {
				t.Fatal(err)
			}
			got, unreadable := DecodeOutboxPayload(row)
			if unreadable != nil || !reflect.DeepEqual(got, payload) {
				t.Fatalf("canonical verdict = %#v, %v; want %#v", got, unreadable, payload)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		kind    OutboxKind
		payload string
	}{
		{"unknown-object", OutboxKindSupervise, `{"op":"start","tree":"LEGION-208","role":"tester","unrelated":{"Tree":1}}`},
		{"escaped-canonical", OutboxKindSupervise, `{"op":"start","tr\u0065e":"LEGION-208","role":"tester"}`},
		{"unknown-nested", OutboxKindDesignGatesPublish, `{"issue":"LEGION-208","gates":[{"step":"spec","artifactId":"artifact-208","holds":true,"unrelated":{"Step":1}}]}`},
		{"raw-message", OutboxKindStateAdmission, `{"project":"LEGION","run":"run","admission":{"Tree":1}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, unreadable := DecodeOutboxPayload(OutboxRow{Kind: tc.kind, Issue: "LEGION-208", Payload: []byte(tc.payload)})
			if unreadable != nil {
				t.Fatalf("canonical or unrelated key refused: %v", unreadable)
			}
		})
	}
	t.Run("map-keys", func(t *testing.T) {
		payload := OnePayloadOfEachKind("LEGION-208", at)[OutboxKindHookPrompt].(HookPrompt)
		payload.Counts = map[string]int{"Role": 1}
		row, err := NewOutboxRow("LEGION-208", payload, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, unreadable := DecodeOutboxPayload(row); unreadable != nil {
			t.Fatalf("map key was treated as a struct alias: %v", unreadable)
		}
	})
}
