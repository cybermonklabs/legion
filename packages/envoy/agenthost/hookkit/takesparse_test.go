package hookkit

import (
	"math"
	"testing"
)

func TestTakesUTF8TextDecodesAsBunReadFile(t *testing.T) {
	for _, c := range []struct {
		raw  []byte
		want string
	}{
		{raw: []byte{0xe2, 0x82, 0x41}, want: "\ufffdA"},
		{raw: []byte{0xf0, 0x9f, 0x98, 0x41}, want: "\ufffdA"},
		{raw: []byte{0xc0, 0xaf}, want: "\ufffd\ufffd"},
		{raw: []byte{0xed, 0xa0, 0x80}, want: "\ufffd\ufffd\ufffd"},
		{raw: []byte{0xef, 0xbb, 0xbf, 0x41}, want: "\ufeffA"},
		{raw: []byte{0xf4, 0x90, 0x80, 0x80}, want: "\ufffd\ufffd\ufffd\ufffd"},
		{raw: []byte{0xe0, 0x80, 0x41}, want: "\ufffd\ufffdA"},
		{raw: []byte("plain \u00e9\u2028\U0001f600"), want: "plain \u00e9\u2028\U0001f600"},
		{raw: []byte{0xff}, want: "\ufffd"},
	} {
		if got := TakesUTF8Text(c.raw); got != c.want {
			t.Errorf("TakesUTF8Text(% x) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestTakesJSONParseReadsAsJSONParse(t *testing.T) {
	for _, c := range []struct {
		text string
		want string
	}{
		{text: "not JSON", want: `JSON Parse error: Unexpected identifier "not"`},
		{text: "", want: "JSON Parse error: Unexpected EOF"},
		{text: `{"handled":`, want: "JSON Parse error: Unexpected EOF"},
		{text: `{"rows":[]} x`, want: "JSON Parse error: Unable to parse JSON string"},
		{text: "\ufeff{}", want: "JSON Parse error: Unrecognized token '\ufeff'"},
	} {
		_, err := TakesJSONParse(c.text)
		if err == nil || MessageFor(err) != c.want {
			t.Errorf("TakesJSONParse(%q) error %v, want %q", c.text, err, c.want)
		}
	}
	value, err := TakesJSONParse(`{"b":1e400,"a":[-1e400,"x",null,true],"b":2}`)
	if err != nil {
		t.Fatal(err)
	}
	object, ok := value.(Object)
	if !ok {
		t.Fatalf("value %#v", value)
	}
	if got, _ := object.Get("b"); got != float64(2) {
		t.Errorf("a repeated key keeps the last value: %#v", got)
	}
	list, _ := object.Get("a")
	if items, ok := list.([]any); !ok || len(items) != 4 || !math.IsInf(items[0].(float64), -1) || items[1] != "x" || items[2] != nil || items[3] != true {
		t.Errorf("list %#v", list)
	}
}
