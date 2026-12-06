package answer

import "testing"

func parsedFallbackChains(t testing.TB, raw string, modelRoles map[string]string) FallbackChains {
	t.Helper()
	chains, err := ParseFallbackChains([]byte(raw), modelRoles)
	if err != nil {
		t.Fatal(err)
	}
	return chains
}

// TestParseFallbackChainsRefusesInvalidObjects checks the complete JSON object's boundary, not
// just the first chain it could read, and refuses an empty or whitespace-only assignment of a role
// a chain key names, even after a chain it read whole. No refused input returns a partially parsed
// set of chains.
func TestParseFallbackChainsRefusesInvalidObjects(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   string
		roles map[string]string
	}{
		{name: "empty input", raw: ""},
		{name: "whitespace only", raw: " \n\t"},
		{name: "top-level null", raw: `null`},
		{name: "top-level array", raw: `[]`},
		{name: "top-level string", raw: `"default"`},
		{name: "top-level number", raw: `1`},
		{name: "top-level boolean", raw: `true`},
		{name: "duplicate key", raw: `{"default":[],"default":[]}`},
		{name: "escaped duplicate key", raw: `{"default":[],"\u0064efault":[]}`},
		{name: "null chain", raw: `{"default":null}`},
		{name: "string chain", raw: `{"default":"anthropic/model"}`},
		{name: "object chain", raw: `{"default":{}}`},
		{name: "number chain", raw: `{"default":1}`},
		{name: "boolean chain", raw: `{"default":false}`},
		{name: "null selector", raw: `{"default":[null]}`},
		{name: "number selector", raw: `{"default":[1]}`},
		{name: "boolean selector", raw: `{"default":[true]}`},
		{name: "object selector", raw: `{"default":[{}]}`},
		{name: "array selector", raw: `{"default":[[]]}`},
		{name: "null after a string", raw: `{"default":["anthropic/model",null]}`},
		{name: "invalid second chain", raw: `{"default":["anthropic/model"],"judge":null}`},
		{name: "unclosed object", raw: `{"default":[]`},
		{name: "unclosed array", raw: `{"default":[`},
		{name: "mismatched closer", raw: `{"default":[}`},
		{name: "unclosed string", raw: `{"default":["anthropic/model]}`},
		{name: "missing value", raw: `{"default":}`},
		{name: "missing colon", raw: `{"default" []}`},
		{name: "invalid escape", raw: `{"default":["\q"]}`},
		{name: "trailing object comma", raw: `{"default":[],}`},
		{name: "trailing array comma", raw: `{"default":["anthropic/model",]}`},
		{name: "trailing object", raw: `{} {}`},
		{name: "trailing null", raw: `{} null`},
		{name: "trailing malformed JSON", raw: `{} !`},
		{name: "empty assignment", raw: `{"vision":["anthropic/model"]}`, roles: map[string]string{"vision": ""}},
		{name: "whitespace-only assignment", raw: `{"default":[]}`, roles: map[string]string{"default": " \t\n"}},
		{name: "empty assignment after an assigned chain", raw: `{"vision":["anthropic/model"],"plan":[]}`,
			roles: map[string]string{"vision": "openai/model", "plan": " "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chains, err := ParseFallbackChains([]byte(tc.raw), tc.roles)
			if err == nil {
				t.Fatalf("ParseFallbackChains(%q, %q) accepted an invalid object", tc.raw, tc.roles)
			}
			if len(chains.entries) != 0 {
				t.Errorf("ParseFallbackChains(%q, %q) returned partial chains: %+v", tc.raw, tc.roles, chains.entries)
			}
		})
	}
}
