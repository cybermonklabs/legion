package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// assertStopExceptionFixtureShape verifies that raw has the same outer and inner
// JSON field names and value types as the captured stop-exception fixture, with
// source "envoy", reason "delivery_failed" and non-empty event ids.
func assertStopExceptionFixtureShape(t *testing.T, raw []byte) deliveryExceptionPayload {
	t.Helper()
	fixturePath := filepath.Join("testdata", "stop-exceptions", "delivery-failed.json")
	fixtureBytes, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read stop-exception fixture %s: %v", fixturePath, err)
	}
	var wantOuter, gotOuter map[string]any
	if err := json.Unmarshal(fixtureBytes, &wantOuter); err != nil {
		t.Fatalf("decode stop-exception fixture %s: %v", fixturePath, err)
	}
	if err := json.Unmarshal(raw, &gotOuter); err != nil {
		t.Fatalf("decode published stop exception: %v\nraw: %s", err, raw)
	}
	assertJSONShapeMatches(t, "stop exception envelope", wantOuter, gotOuter)

	source, _ := gotOuter["source"].(string)
	eventID, _ := gotOuter["event_id"].(string)
	if source != "envoy" || strings.TrimSpace(eventID) == "" {
		t.Fatalf("stop exception envelope has source=%q event_id=%q, want source=\"envoy\" and non-empty event_id: %s", source, eventID, raw)
	}

	wantPayloadRaw, _ := wantOuter["payload"].(string)
	gotPayloadRaw, _ := gotOuter["payload"].(string)
	var wantInner, gotInner map[string]any
	if err := json.Unmarshal([]byte(wantPayloadRaw), &wantInner); err != nil {
		t.Fatalf("decode fixture payload: %v", err)
	}
	if err := json.Unmarshal([]byte(gotPayloadRaw), &gotInner); err != nil {
		t.Fatalf("decode published exception payload: %v\npayload: %s", err, gotPayloadRaw)
	}
	assertJSONShapeMatches(t, "stop exception payload", wantInner, gotInner)

	var decoded deliveryExceptionPayload
	if err := json.Unmarshal([]byte(gotPayloadRaw), &decoded); err != nil {
		t.Fatalf("decode deliveryExceptionPayload: %v", err)
	}
	if decoded.Reason != "delivery_failed" || strings.TrimSpace(decoded.EventID) == "" {
		t.Fatalf("stop exception payload has reason=%q event_id=%q, want reason=\"delivery_failed\" and non-empty event_id: %s", decoded.Reason, decoded.EventID, gotPayloadRaw)
	}
	return decoded
}

func assertJSONShapeMatches(t *testing.T, label string, want, got map[string]any) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("%s has %d fields (%v), want %d fields (%v)", label, len(got), mapKeys(got), len(want), mapKeys(want))
	}
	for k, wv := range want {
		gv, ok := got[k]
		if !ok {
			t.Fatalf("%s is missing field %q (got keys %v)", label, k, mapKeys(got))
		}
		if reflect.TypeOf(wv) != reflect.TypeOf(gv) {
			t.Fatalf("%s field %q has type %T, want %T", label, k, gv, wv)
		}
	}
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
