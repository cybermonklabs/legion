package contracts

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestDispatchPayloadIsEventAgreesWithTheHostsReading holds DispatchPayloadIsEvent to
// readDispatchPayload, the host's reading of a Dispatch payload in packages/contracts, which the
// plugin's renderInbound calls: for every payload of
// packages/contracts/fixtures/dispatch-frame-verdicts.json, which gen-go writes from that function
// over dispatchFrameCorpus (the four payloads a host reads as events and every one-step change of
// them), the payload is an event here exactly when the host reads it as one. A
// change of the zod shapes that `bun run gen:go` was not run for fails the fixture's check there,
// and a change of either reader that splits them fails here.
func TestDispatchPayloadIsEventAgreesWithTheHostsReading(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/fixtures/dispatch-frame-verdicts.json")
	if err != nil {
		t.Fatalf("read the verdicts fixture: %v", err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
		Kind    string `json:"kind"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("decode the verdicts fixture: %v", err)
	}
	delegationCases := map[string]bool{}
	for _, kind := range []string{"message", "comment"} {
		name := "delegated targeted " + kind
		delegationCases[name] = true
		for _, field := range []string{"author.proven", "author.act.session_proven"} {
			for _, value := range []string{"false", "null", "number", "string", "object", "array"} {
				delegationCases[name+": "+field+" "+value] = false
			}
		}
	}
	for _, c := range cases {
		if want, required := delegationCases[c.Name]; required {
			if got := c.Kind == "event"; got != want {
				t.Errorf("the host reads %s as %s, want event=%t", c.Name, c.Kind, want)
			}
			delete(delegationCases, c.Name)
		}
		if got := DispatchPayloadIsEvent([]byte(c.Payload)); got != (c.Kind == "event") {
			t.Errorf("DispatchPayloadIsEvent(%s) = %t; the host reads it as %s (%s)", c.Payload, got, c.Kind, c.Name)
		}
	}
	for name := range delegationCases {
		t.Errorf("the generated fixture is missing %s", name)
	}
}

// TestDispatchPayloadIsEventRefusesAPrototypeKey holds the one place the Go reader is stricter
// than the host's: a "__proto__" key at any depth, which zod's passthrough copies onto a prototype.
func TestDispatchPayloadIsEventRefusesAPrototypeKey(t *testing.T) {
	t.Parallel()
	event := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	if !DispatchPayloadIsEvent([]byte(event)) {
		t.Fatalf("control: DispatchPayloadIsEvent(%s) = false, want true", event)
	}
	proto := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","__proto__":{"body":"PUB"}}}`
	if DispatchPayloadIsEvent([]byte(proto)) {
		t.Fatalf("DispatchPayloadIsEvent(%s) = true, want false", proto)
	}
}

func TestDispatchFrameShapeChecksPrimitiveConstants(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		schema   string
		accepted []string
		refused  []string
	}{
		{
			name: "true", schema: `{"type":"boolean","const":true}`,
			accepted: []string{"true"},
			refused:  []string{"false", "null", "0", `"true"`, "{}", "[]"},
		},
		{
			name: "false", schema: `{"const":false}`,
			accepted: []string{"false"},
			refused:  []string{"true", "null", "0", `"false"`, "{}", "[]"},
		},
		{
			name: "null", schema: `{"const":null}`,
			accepted: []string{"null"},
			refused:  []string{"false", "0", `""`, "{}", "[]"},
		},
		{
			name: "string", schema: `{"const":"session"}`,
			accepted: []string{`"session"`},
			refused:  []string{`"Session"`, `""`, "null", "true", "1", "{}", "[]"},
		},
		{
			name: "empty string", schema: `{"const":""}`,
			accepted: []string{`""`},
			refused:  []string{`"session"`, "null", "false", "0"},
		},
		{
			name: "number", schema: `{"const":1}`,
			accepted: []string{"1", "1.0", "1e0"},
			refused:  []string{"0", "1.5", `"1"`, "true", "null", "{}", "[]"},
		},
		{
			name: "zero", schema: `{"const":0}`,
			accepted: []string{"0", "-0", "0.0"},
			refused:  []string{"1", "false", "null", `""`},
		},
		{
			name: "const intersects enum", schema: `{"const":true,"enum":[true,false]}`,
			accepted: []string{"true"},
			refused:  []string{"false", "null"},
		},
		{
			name: "enum excludes const", schema: `{"const":true,"enum":[false]}`,
			refused: []string{"true", "false", "null"},
		},
		{
			name: "type excludes const", schema: `{"type":"string","const":true}`,
			refused: []string{"true", `"true"`},
		},
		{
			name: "const intersects anyOf", schema: `{"const":1,"anyOf":[{"type":"number"},{"type":"string"}]}`,
			accepted: []string{"1"},
			refused:  []string{"2", `"1"`},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			shape, err := readShape(json.RawMessage(row.schema))
			if err != nil {
				t.Fatalf("readShape(%s): %v", row.schema, err)
			}
			check := func(raw string, want bool) {
				t.Helper()
				decoder := json.NewDecoder(strings.NewReader(raw))
				decoder.UseNumber()
				var value any
				if err := decoder.Decode(&value); err != nil {
					t.Fatalf("decode the test value %s: %v", raw, err)
				}
				if got := shape.holds(value); got != want {
					t.Errorf("schema %s holds %s = %t, want %t", row.schema, raw, got, want)
				}
			}
			for _, raw := range row.accepted {
				check(raw, true)
			}
			for _, raw := range row.refused {
				check(raw, false)
			}
		})
	}
}

func TestDispatchFrameShapeRefusesUncheckedConstraints(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{
		`{"const":[]}`,
		`{"const":{}}`,
		`{"const":true,"not":{}}`,
	} {
		if _, err := readShape(json.RawMessage(schema)); err == nil {
			t.Errorf("readShape(%s) accepted an unchecked constraint", schema)
		}
	}
}
