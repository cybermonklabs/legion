package fixturetext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDecodeJoinsOnlyFixtureText(t *testing.T) {
	var got any
	if err := Decode([]byte(`{"plain":"unchanged","nested":[{"parts":["é","\u0000","日"]},{"parts":[]}],"pad":0}`), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"plain": "unchanged", "nested": []any{"é\x00日", ""}, "pad": float64(0)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("joined fixture = %#v, want %#v", got, want)
	}
	for _, raw := range []string{`{"parts":null}`, `{"parts":"word"}`, `{"parts":[1]}`, `{"parts":["a"],"other":true}`} {
		if _, err := Join([]byte(raw)); err == nil {
			t.Errorf("Join(%s) accepted malformed fixture text", raw)
		}
	}
	if _, err := Join([]byte(`"first" "second"`)); err == nil {
		t.Error("Join accepted more than one JSON value")
	}
	joined, err := Join([]byte(`{"number":9007199254740993,"text":{"parts":["a","b"]}}`))
	if err != nil || string(joined) != `{"number":9007199254740993,"text":"ab"}` {
		t.Errorf("Join changed a non-text value: %s (%v)", joined, err)
	}
}

func TestAnswersKeepsActualComparisonForPlainAndPartsWants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cases.json")
	raw := []byte(`{"cases":[{"want":"plain"},{"want":{"parts":["in ","parts"]}},{"want":"plain"},{"want":{"parts":["in ","parts"]}}]}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	answer := Answers(t, path)
	for _, tc := range []struct {
		actual, want string
	}{
		{"plain", `"plain"`},
		{"in parts", `{"parts":["in ","parts"]}`},
		{"changed plain", `"changed plain"`},
		{"changed parts", `"changed parts"`},
	} {
		encoded, err := json.Marshal(answer(t, tc.actual))
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != tc.want {
			t.Errorf("answer(%q) = %s, want %s", tc.actual, encoded, tc.want)
		}
	}
}
