package nuljson

import (
	"runtime"
	"strings"
	"testing"
)

// TestWithoutNulRewritesEachNulEscapeAlone: each NUL escape, in a member's name or a value, becomes
// U+FFFD's escape, and an escaped backslash followed by "u0000" stays, since that is text.
func TestWithoutNulRewritesEachNulEscapeAlone(t *testing.T) {
	for data, want := range map[string]string{
		`{"a":"b"}`:                  `{"a":"b"}`,
		`{"a":"b\u0000c"}`:           `{"a":"b\ufffdc"}`,
		`{"a\u0000":["\u0000","x"]}`: `{"a\ufffd":["\ufffd","x"]}`,
		`{"a":"c\\u0000d"}`:          `{"a":"c\\u0000d"}`,
		`{"a":"c\\\u0000d"}`:         `{"a":"c\\\ufffdd"}`,
		`{"a":"\"\u0000"}`:           `{"a":"\"\ufffd"}`,
	} {
		if got := string(WithoutNul([]byte(data))); got != want {
			t.Errorf("WithoutNul(%s) = %s, want %s", data, got, want)
		}
	}
}

func TestNulInJSONFindsTheFirstStringHoldingANulWhereverItStands(t *testing.T) {
	for _, row := range []struct {
		name, prefix, data, place, value string
	}{
		{name: "a top-level member", data: `{"planReason":"fit\u0000"}`, place: "planReason", value: "fit\x00"},
		{name: "a nested object's member", data: `{"plan":{"source":"own\u0000er"}}`, place: "plan.source", value: "own\x00er"},
		{name: "an array element", data: `{"labels":["ok","b\u0000"]}`, place: "labels[1]", value: "b\x00"},
		{name: "a member of an array's object", data: `{"options":[{"label":"a"},{"label":"é\u0000"}]}`, place: "options[1].label", value: "é\x00"},
		{name: "a member of an object in an array's object", data: `{"ops":[{"attributes":{"title":"t\u0000"}}]}`, place: "ops[0].attributes.title", value: "t\x00"},
		{name: "an element of an array in an array", data: `{"grid":[["ok"],["ok","é\u0000"]]}`, place: "grid[1][1]", value: "é\x00"},
		{name: "a member a later null repeats", data: `{"planReason":"fit\u0000","planReason":null}`, place: "planReason", value: "fit\x00"},
		{name: "a member a later string repeats", data: `{"planReason":"fit\u0000","planReason":"fit"}`, place: "planReason", value: "fit\x00"},
		{name: "an object a later one repeats", data: `{"actor":{"origin":{"cwd":"a\u0000b"}},"actor":{"kind":"session"}}`, place: "actor.origin.cwd", value: "a\x00b"},
		{name: "a member's name", data: `{"a\u0000b":"x"}`, place: `a\u0000b`, value: "a\x00b"},
		{name: "the first of two", data: `{"title":"a\u0000","body":"b\u0000"}`, place: "title", value: "a\x00"},
		{name: "a bare string", data: `"a\u0000b"`, place: "body", value: "a\x00b"},
		{name: "a bare string under a prefix", prefix: "actor", data: `"a\u0000b"`, place: "actor", value: "a\x00b"},
		{name: "a member under a prefix", prefix: "actor", data: `{"id":"s\u0000"}`, place: "actor.id", value: "s\x00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			place, value, found := NulInJSON(row.prefix, []byte(row.data))
			if !found || place != row.place || value != row.value {
				t.Fatalf("NulInJSON(%q, %s) = %q, %q, %t; want %q, %q, true", row.prefix, row.data, place, value, found, row.place, row.value)
			}
			if strings.Contains(place, "\x00") {
				t.Fatalf("the place %q carries the U+0000 itself", place)
			}
		})
	}

	for _, data := range []string{
		`{"planReason":"fit","plan":{"source":"owner"},"labels":["ok","b"],"tasks":[{"text":"a"},{"text":"é"}],"grid":[["ok"],["b"]]}`,
		`{"planReason":"fit\\u0000"}`,
		`{"planReason":"fit\\u0000","planReason":null,"plan":{"source":"owner"},"plan":{},"grid":[["ok","b"]]}`,
		`{"title":"ok",}"\u0000"`,
		`["ok" "\u0000"]`,
	} {
		if place, value, found := NulInJSON("", []byte(data)); found {
			t.Errorf("NulInJSON(%s) = %q, %q, true; want nothing found", data, place, value)
		}
	}
}

// Not parallel: it reads the memory that the whole process allocated.
func TestNulInJSONHoldsEachOpenLevelsOwnNameAlone(t *testing.T) {
	const depth, maxAllocated = 1000, 1 << 20
	name := strings.Repeat("k", 16<<10)
	for _, row := range []struct{ kind, open, shut, step string }{
		{kind: "arrays", open: "[", shut: "]", step: "[0]"},
		{kind: "objects", open: `{"m":`, shut: "}", step: ".m"},
	} {
		t.Run(row.kind, func(t *testing.T) {
			data := []byte(`{"` + name + `":` + strings.Repeat(row.open, depth) + `"a\u0000"` + strings.Repeat(row.shut, depth) + `}`)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			place, value, found := NulInJSON("", data)
			runtime.ReadMemStats(&after)
			if want := name + strings.Repeat(row.step, depth); !found || place != want || value != "a\x00" {
				t.Errorf("NulInJSON found %t, %q at a place of %d bytes; want true, %q at the member's own place of %d bytes", found, value, len(place), "a\x00", len(want))
			}
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > maxAllocated {
				t.Errorf("NulInJSON allocated %d bytes for %d bytes of JSON under one long name; want at most %d", allocated, len(data), maxAllocated)
			}
		})
	}
}
