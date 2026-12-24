package engineevent

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func readFixtures(t *testing.T, path string) map[string][]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/fixtures/" + path)
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatalf("%s holds no fixtures", path)
	}
	return fixtures
}

func newContractValue(name string) any {
	if payload := NewEventPayload(name); payload != nil {
		return payload
	}
	switch name {
	case "EngineWorkDecisionRequest":
		return new(EngineWorkDecisionRequest)
	case "EngineDeliverySetRequest":
		return new(EngineDeliverySetRequest)
	case "EngineProtectedBasesRequest":
		return new(EngineProtectedBasesRequest)
	case "EngineReportFields":
		return new(EngineReportFields)
	case "EngineAttemptFields":
		return new(EngineAttemptFields)
	case "EngineRequestAnswer":
		return new(EngineRequestAnswer)
	case "EngineWorkRecord":
		return new(EngineWorkRecord)
	case "EngineRuntimeHandle":
		return new(EngineRuntimeHandle)
	}
	return nil
}

func comparableJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestEveryContractFixtureValidatesAndRoundTrips(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"engine-events/events.json", "engine-requests/requests.json",
		"engine-requests/answers.json", "engine-requests/records.json",
	} {
		for name, rows := range readFixtures(t, path) {
			t.Run(name, func(t *testing.T) {
				validate, err := Validator(name)
				if err != nil {
					t.Fatal(err)
				}
				for i, wire := range rows {
					t.Run(strconv.Itoa(i), func(t *testing.T) {
						if err := validate(wire); err != nil {
							t.Fatalf("the schema refuses its own fixture: %v", err)
						}
						value := newContractValue(name)
						if value == nil {
							t.Fatalf("no Go type for %s", name)
						}
						decoder := json.NewDecoder(bytes.NewReader(wire))
						decoder.DisallowUnknownFields()
						if err := decoder.Decode(value); err != nil {
							t.Fatal(err)
						}
						got, err := json.Marshal(value)
						if err != nil {
							t.Fatal(err)
						}
						if !reflect.DeepEqual(comparableJSON(t, got), comparableJSON(t, wire)) {
							t.Fatalf("the round trip changed the fixture:\n got %s\nwant %s", got, wire)
						}
					})
				}
			})
		}
	}
}

func TestEveryEventTypeHasAFixture(t *testing.T) {
	t.Parallel()
	var schema struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(EventJSONSchema), &schema); err != nil {
		t.Fatal(err)
	}
	var types []string
	for name := range schema.Defs {
		if strings.Contains(name, ".") {
			types = append(types, name)
		}
	}
	var fixtures []string
	for name := range readFixtures(t, "engine-events/events.json") {
		fixtures = append(fixtures, name)
	}
	slices.Sort(types)
	slices.Sort(fixtures)
	if len(types) == 0 || !slices.Equal(types, fixtures) {
		t.Fatalf("event types %v, fixtures %v", types, fixtures)
	}
}

func TestTheSchemasRefuseWhatTheContractLeavesOut(t *testing.T) {
	t.Parallel()
	for _, refused := range []struct{ definition, wire string }{
		{"work.obligation_opened", `{"run_epoch":1,"mode":"a2","mode_epoch":1,"record_revision":1,` +
			`"obligation_id":"f2a7c4e1-8b3d-4f6a-9c2e-5d1b7a3e9f40","kind":"report","source_kind":"handoff",` +
			`"source_id":"h","owed_since":"2026-12-24T08:00:00Z","deadline":"2026-12-24T08:15:00Z"}`},
		{"EngineWorkDecisionRequest", `{"run_epoch":1,"mode_epoch":1,"expected_record_revision":0,"obligation_ids":[],` +
			`"actions":[{"action_id":"9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a","kind":"close","result":"cancelled"}]}`},
		{"EngineDeliverySetRequest", `{"run_epoch":1,"mode_epoch":1,"expected_record_revision":2,"verification_version":3,` +
			`"delivers":"no_repository_change","pull_requests":[{"repo":"o/r","number":1,"task_id":"t1"}]}`},
		{"EngineRequestAnswer", `{"request_id":"5a7c9e1b-3d5f-4b7d-8f1a-2c4e6a8b0d13","request_kind":"work_decision",` +
			`"answer":"refused","reason":"close_basis_unmet","current_revision":1,"record_revision":1,` +
			`"result":{"decision_id":"5a7c9e1b-3d5f-4b7d-8f1a-2c4e6a8b0d13","actions":[]}}`},
		{"EngineAttemptFields", `{"request_id":"0d5f3a52-6c44-4c1f-9a4e-63d7f2b1e8c4","attempt":"a:1","state":"stalled"}`},
	} {
		validate, err := Validator(refused.definition)
		if err != nil {
			t.Fatal(err)
		}
		if validate([]byte(refused.wire)) == nil {
			t.Errorf("%s accepts %s", refused.definition, refused.wire)
		}
	}
}

func TestEachRequestDefinitionStandsAloneAndValidatesAsItsSchema(t *testing.T) {
	t.Parallel()
	for name, rows := range readFixtures(t, "engine-requests/requests.json") {
		definition, err := Definition(name)
		if err != nil {
			t.Fatal(err)
		}
		written, err := json.Marshal(definition)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(written, []byte(`"$ref"`)) {
			t.Fatalf("%s keeps a reference: %s", name, written)
		}
		compiler := jsonschema.NewCompiler()
		compiler.AssertFormat()
		document, err := jsonschema.UnmarshalJSON(bytes.NewReader(written))
		if err != nil {
			t.Fatal(err)
		}
		if err := compiler.AddResource("definition.json", document); err != nil {
			t.Fatal(err)
		}
		schema, err := compiler.Compile("definition.json")
		if err != nil {
			t.Fatal(err)
		}
		for _, wire := range rows {
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(wire))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Errorf("%s refuses its own fixture: %v", name, err)
			}
		}
	}
	if _, err := Definition("NoSuchDefinition"); err == nil {
		t.Error("Definition answers a definition the schemas lack")
	}
}
