package engineevent

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"testing"
)

func TestEngineEventRoundTrip(t *testing.T) {
	t.Parallel()
	for definition, rows := range readEngineFixtures(t) {
		t.Run(definition, func(t *testing.T) {
			if len(rows) == 0 {
				t.Fatal("empty fixture set")
			}
			for i, wire := range rows {
				t.Run(strconv.Itoa(i), func(t *testing.T) {
					event := NewEngineEvent(definition)
					if event == nil {
						t.Fatalf("no Go type for %s", definition)
					}
					reader := json.NewDecoder(bytes.NewReader(wire))
					reader.DisallowUnknownFields()
					if err := reader.Decode(event); err != nil {
						t.Fatal(err)
					}
					got, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(engineFixtureJSON(t, got), engineFixtureJSON(t, wire)) {
						t.Fatalf("round trip changed the event:\n got %s\nwant %s", got, wire)
					}
				})
			}
		})
	}
}

func TestEngineEventWorkDecisionResult(t *testing.T) {
	t.Parallel()
	for _, wire := range readEngineFixtures(t)["request.answered.engine"] {
		var event RequestAnsweredEngine
		if err := json.Unmarshal(wire, &event); err != nil {
			t.Fatal(err)
		}
		if event.Payload.RequestKind != "work_decision" || event.Payload.Answer != "committed" {
			continue
		}
		var result EngineRequestWorkDecisionResult
		reader := json.NewDecoder(bytes.NewReader(event.Payload.Result))
		reader.DisallowUnknownFields()
		if err := reader.Decode(&result); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(engineFixtureJSON(t, got), engineFixtureJSON(t, event.Payload.Result)) {
			t.Fatalf("decision result round trip changed the payload:\n got %s\nwant %s", got, event.Payload.Result)
		}
		return
	}
	t.Fatal("no committed work decision fixture")
}

func readEngineFixtures(t *testing.T) map[string][]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/fixtures/engine-events/events.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("no engine event fixtures")
	}
	return fixtures
}

func engineFixtureJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}
