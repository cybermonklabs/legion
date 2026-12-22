package answer

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func parsedFallbackChains(t testing.TB, raw, modelRoles string) FallbackChains {
	t.Helper()
	chains, err := ParseFallbackChains([]byte(raw), []byte(modelRoles))
	if err != nil {
		t.Fatal(err)
	}
	return chains
}

// TestParseFallbackChainsRefusesInvalidObjects checks the complete chains object's boundary, not
// just the first chain it could read. No refused input returns partial chains or role assignments.
func TestParseFallbackChainsRefusesInvalidObjects(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			chains, err := ParseFallbackChains([]byte(tc.raw), []byte(`{"plan":"openai/model"}`))
			if err == nil {
				t.Fatalf("ParseFallbackChains(%q) accepted an invalid chains object", tc.raw)
			}
			if len(chains.entries) != 0 || len(chains.roles) != 0 {
				t.Errorf("ParseFallbackChains(%q) returned partial settings: %+v", tc.raw, chains)
			}
		})
	}
}

// TestParseFallbackChainsRefusesInvalidModelRolesObjects checks the raw record's JSON boundary.
// Even a fault after valid chains and role values returns no partial settings.
func TestParseFallbackChainsRefusesInvalidModelRolesObjects(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
	}{
		{name: "empty input", raw: ""},
		{name: "whitespace only", raw: " \n\t"},
		{name: "top-level null", raw: `null`},
		{name: "top-level array", raw: `[]`},
		{name: "top-level string", raw: `"plan"`},
		{name: "top-level number", raw: `1`},
		{name: "top-level boolean", raw: `true`},
		{name: "duplicate key", raw: `{"plan":"openai/model","plan":"anthropic/model"}`},
		{name: "escaped duplicate key", raw: `{"plan":"openai/model","\u0070lan":"anthropic/model"}`},
		{name: "duplicate key inside an object value", raw: `{"plan":{"a":1,"a":2}}`},
		{name: "escaped duplicate key inside an object in an array", raw: `{"plan":[{"a":1,"\u0061":2}]}`},
		{name: "unclosed object", raw: `{"plan":"openai/model"`},
		{name: "unclosed string", raw: `{"plan":"openai/model}`},
		{name: "missing value", raw: `{"plan":}`},
		{name: "missing colon", raw: `{"plan" "openai/model"}`},
		{name: "invalid escape", raw: `{"plan":"\q"}`},
		{name: "unclosed array", raw: `{"plan":["openai/model"`},
		{name: "unclosed nested object", raw: `{"plan":{"a":1}`},
		{name: "mismatched closer", raw: `{"plan":[}`},
		{name: "trailing comma", raw: `{"plan":"openai/model",}`},
		{name: "trailing object", raw: `{"plan":"openai/model"} {}`},
		{name: "trailing null", raw: `{"plan":"openai/model"} null`},
		{name: "trailing malformed JSON", raw: `{"plan":"openai/model"} !`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chains, err := ParseFallbackChains([]byte(`{"default":["anthropic/model"]}`), []byte(tc.raw))
			if err == nil {
				t.Fatalf("ParseFallbackChains accepted invalid modelRoles %q", tc.raw)
			}
			if len(chains.entries) != 0 || len(chains.roles) != 0 {
				t.Errorf("invalid modelRoles %q returned partial settings: %+v", tc.raw, chains)
			}
		})
	}
}

// TestParseFallbackChainsKeepsBothObjectsInOrder checks that keys and assignments stay verbatim,
// including an unrelated role and judge. Neither input is expanded or sorted.
func TestParseFallbackChainsKeepsBothObjectsInOrder(t *testing.T) {
	chains := parsedFallbackChains(t, `{"vision":[" anthropic/model:high","openai/*"],"default":[]}`,
		`{"plan":" openai/model:high ","vision":"openai/model, anthropic/model","judge":"anthropic/judge","": "openai/empty-role"}`)
	wantEntries := []fallbackChainEntry{
		{key: "vision", selectors: []string{" anthropic/model:high", "openai/*"}},
		{key: "default"},
	}
	if !reflect.DeepEqual(chains.entries, wantEntries) {
		t.Errorf("parsed chains = %+v; want %+v", chains.entries, wantEntries)
	}
	var roles, values []string
	for _, role := range chains.roles {
		roles = append(roles, role.role)
		values = append(values, role.value.Value)
	}
	if !slices.Equal(roles, []string{"plan", "vision", "judge", ""}) ||
		!slices.Equal(values, []string{" openai/model:high ", "openai/model, anthropic/model", "anthropic/judge", "openai/empty-role"}) {
		t.Errorf("roles = %q, values = %q; want the input's order and unchanged strings", roles, values)
	}
	if empty := parsedFallbackChains(t, "{}", "{}"); !reflect.DeepEqual(empty, FallbackChains{}) {
		t.Errorf("empty objects = %+v; want the zero value", empty)
	}
}

// TestParseFallbackChainsKeepsEveryRoleValue accepts every JSON value without normalization and
// checks its YAML round trip, including strings whose Unicode line breaks YAML would normalize.
func TestParseFallbackChainsKeepsEveryRoleValue(t *testing.T) {
	for _, raw := range []string{
		`"openai/model"`, `""`, `" \t\n"`, `"null"`, `"\u0085\u2028\u2029"`,
		`["openai/model","anthropic/model"]`, `[]`, `["openai/model",null,1,true,{"b":2,"a":1}]`,
		`null`, `42`, `-1.25e+30`, `true`, `false`, `{"z":[null,false],"a":{"last":2,"first":1}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			input := []byte(`{"unrelated":` + raw + `,"judge":` + raw + `}`)
			chains, err := ParseFallbackChains([]byte("{}"), input)
			if err != nil {
				t.Fatal(err)
			}
			clear(input)
			if len(chains.roles) != 2 || chains.roles[0].role != "unrelated" || chains.roles[1].role != "judge" {
				t.Fatalf("role entries = %+v; want unrelated then judge", chains.roles)
			}
			var want any
			if err := json.Unmarshal([]byte(raw), &want); err != nil {
				t.Fatal(err)
			}
			wantJSON, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range chains.roles {
				written, err := yaml.Marshal(role.value)
				if err != nil {
					t.Fatal(err)
				}
				var got any
				if err := yaml.Unmarshal(written, &got); err != nil {
					t.Fatal(err)
				}
				gotJSON, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				if string(gotJSON) != string(wantJSON) {
					t.Errorf("role %s round trip = %s; want %s", role.role, gotJSON, wantJSON)
				}
			}
		})
	}
	chains := parsedFallbackChains(t, "{}", `{"plan":{"z":1,"a":{"last":2,"first":1}}}`)
	assertSettingsKeyOrder(t, "role object", *chains.roles[0].value, "z", "a")
	assertSettingsKeyOrder(t, "nested role object", *chains.roles[0].value.Content[3], "last", "first")
}
