package intake

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestEngineEventRoundTrip(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../contracts/fixtures/engine-events/events.json")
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
	for definition, rows := range fixtures {
		t.Run(definition, func(t *testing.T) {
			if len(rows) == 0 {
				t.Fatal("empty fixture set")
			}
			for i, wire := range rows {
				t.Run(strconv.Itoa(i), func(t *testing.T) {
					event := engineevent.NewEngineEvent(definition)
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
