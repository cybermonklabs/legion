package intake

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeEngineEventFixtures(t *testing.T) {
	t.Parallel()
	fixtures := engineEventFixtures(t)
	read := 0
	for definition, rows := range fixtures {
		name, ok := strings.CutSuffix(definition, ".engine")
		if !ok {
			continue
		}
		t.Run(name, func(t *testing.T) {
			if len(rows) == 0 {
				t.Fatal("no fixture rows")
			}
			for _, wire := range rows {
				got, err := DecodeEngineEvent(wire)
				if err != nil {
					t.Fatal(err)
				}
				if got.Type != name || got.Value == nil {
					t.Fatalf("decoded %s as %#v", definition, got)
				}
				encoded, err := json.Marshal(got.Value)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(engineFixtureJSON(t, wire), engineFixtureJSON(t, encoded)) {
					t.Fatalf("typed decode changed the contract:\n got %s\nwant %s", encoded, wire)
				}
				read++
			}
		})
	}
	if read == 0 {
		t.Fatal("no engine fixtures decoded")
	}
}

func TestDecodeEngineEventIdentity(t *testing.T) {
	t.Parallel()
	rows := engineEventFixtures(t)["issue.status_changed.engine"]
	if len(rows) == 0 {
		t.Fatal("no status fixture")
	}
	for _, tc := range []struct {
		name  string
		field string
		value json.RawMessage
	}{
		{name: "missing run epoch", field: "run_epoch"},
		{name: "unknown mode", field: "mode", value: json.RawMessage(`"a3"`)},
		{name: "valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var row map[string]json.RawMessage
			if err := json.Unmarshal(rows[0], &row); err != nil {
				t.Fatal(err)
			}
			if tc.field != "" {
				if tc.value == nil {
					delete(row, tc.field)
				} else {
					row[tc.field] = tc.value
				}
			}
			wire, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeEngineEvent(wire)
			if tc.field != "" {
				if err == nil || !strings.Contains(err.Error(), tc.field) {
					t.Fatalf("mutated %s: got %v, want a decode error naming %s", tc.field, err, tc.field)
				}
				return
			}
			if err != nil || got.IssueKey == "" || got.RunEpoch < 1 || got.Mode == "" || got.Revision < 1 {
				t.Fatalf("valid event: got %+v, %v", got, err)
			}
		})
	}
}

func engineEventFixtures(t *testing.T) map[string][]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/engine-events/events.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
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
