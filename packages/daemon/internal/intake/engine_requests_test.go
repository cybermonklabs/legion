package intake

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestSharedEngineContractRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file string
		name string
		new  func() any
	}{
		{"requests", "EngineAdmissionGrantRequest", func() any { return new(engineevent.EngineAdmissionGrantRequest) }},
		{"answers", "EngineHTTPAnswer", func() any { return new(engineevent.EngineHTTPAnswer) }},
		{"records", "EngineSnapshot", func() any { return new(engineevent.EngineSnapshot) }},
		{"records", "EngineEventsPage", func() any { return new(engineevent.EngineEventsPage) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile("../../../contracts/fixtures/engine-requests/" + tc.file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var fixtures map[string][]json.RawMessage
			if err := json.Unmarshal(raw, &fixtures); err != nil {
				t.Fatal(err)
			}
			rows := fixtures[tc.name]
			if len(rows) == 0 {
				t.Fatal("no fixtures for " + tc.name)
			}
			for _, wire := range rows {
				value := tc.new()
				decoder := json.NewDecoder(bytes.NewReader(wire))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(value); err != nil {
					t.Fatal(err)
				}
				got, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(engineFixtureJSON(t, got), engineFixtureJSON(t, wire)) {
					t.Fatalf("round trip changed the contract:\n got %s\nwant %s", got, wire)
				}
			}
		})
	}
}
