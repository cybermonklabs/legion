package hookkit

import (
	"math"
	"testing"
)

func TestParseJSONMessages(t *testing.T) {
	cases := map[string]string{
		"":              "Unexpected EOF",
		"  \n":          "Unexpected EOF",
		"{":             "Expected '}'",
		"{not json":     "Expected '}'",
		"{a:1}":         "Expected '}'",
		`{"a":1 "b":2}`: "Expected '}'",
		"not json":      `Unexpected identifier "not"`,
		"NaN":           `Unexpected identifier "NaN"`,
		`{"a":1,}`:      "Property name must be a string literal",
		"[1,]":          "Unexpected comma at the end of array expression",
		`{"a" 1}`:       "Expected ':' before value in object property definition",
		`{"a":1}x`:      "Unable to parse JSON string",
		`{"a":nulls}`:   "Expected '}'",
		"[nulls]":       "Expected ']'",
		"nulls":         "Unable to parse JSON string",
		`{"a":nul}`:     `Unexpected identifier "nul"`,
		`{"a":Null}`:    `Unexpected identifier "Null"`,
		`{"a":true1}`:   "Expected '}'",
		"\u00a0{}":      "Unrecognized token '\u00a0'",
		"{}\u00a0":      "Unrecognized token '\u00a0'",
		"\u2028{}":      "Unrecognized token '\u2028'",
		"01":            "Unable to parse JSON string",
		`{"a":1}}`:      "Unable to parse JSON string",
		`"abc`:          "Unterminated string",
		`"\x"`:          "Invalid escape character x",
		"-":             "Invalid number",
		"1.":            "Invalid digits after decimal point",
		"\x00":          "Unrecognized token '\x00'",
	}
	for input, want := range cases {
		_, err := ParseJSON([]byte(input))
		if err == nil || err.Error() != "JSON Parse error: "+want {
			t.Errorf("ParseJSON(%q) = %v, want %q", input, err, want)
		}
	}
	if _, err := ParseJSON([]byte("\xef\xbb\xbf{\"a\":1}")); err == nil || err.Error() != "JSON Parse error: Unrecognized token '\ufeff'" {
		t.Errorf("a byte order mark: %v", err)
	}
}

func TestParseJSONTakesNumbersPastTheRangeAsInfinity(t *testing.T) {
	value, err := ParseJSON([]byte("1e999999"))
	if err != nil || !math.IsInf(value.(float64), 1) {
		t.Fatalf("ParseJSON(1e999999) = %v, %v", value, err)
	}
	if got := JSONStringify([]byte("[1e999999,-1e999999]")); got != "[null,null]" {
		t.Errorf("JSONStringify = %s, want [null,null]", got)
	}
}
