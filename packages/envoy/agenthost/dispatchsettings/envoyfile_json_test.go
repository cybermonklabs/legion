package dispatchsettings

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func TestJSONPositionAndDecodingMatchBun(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "envoyfile_positions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Positions []struct {
			Text     string  `json:"text"`
			Parses   bool    `json:"parses"`
			Position *string `json:"position"`
		} `json:"positions"`
		Decodes []struct {
			Hex  string `json:"hex"`
			Text string `json:"text"`
		} `json:"decodes"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	for _, c := range recorded.Positions {
		if got := jsonValid(c.Text); got != c.Parses {
			t.Errorf("jsonValid(%q) = %v, JSON.parse parses it: %v", c.Text, got, c.Parses)
		}
		position, found := jsonErrorPosition(hookkit.UTF16(c.Text))
		switch {
		case c.Position == nil && found:
			t.Errorf("jsonErrorPosition(%q) = %q, want none", c.Text, position)
		case c.Position != nil && (!found || position != *c.Position):
			t.Errorf("jsonErrorPosition(%q) = %q (%v), want %q", c.Text, position, found, *c.Position)
		}
	}
	for _, c := range recorded.Decodes {
		bytes, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		if got := decodeUTF8(bytes); got != c.Text {
			t.Errorf("decodeUTF8(%s) = %q, want %q", c.Hex, got, c.Text)
		}
	}
}

func TestDecodeJSONValueKeepsJavaScriptPropertyOrder(t *testing.T) {
	value, err := decodeJSONValue(`{"b":1,"a":{"z":1,"10":2,"2":3},"b":[1e999,"x",null,true],"01":0,"4294967295":0,"4294967294":0}`)
	if err != nil {
		t.Fatal(err)
	}
	object := value.(hookkit.Object)
	keys := []string{}
	for _, field := range object {
		keys = append(keys, field.Key)
	}
	if got, want := hookkit.StringifyValue(keys), `["4294967294","b","a","01","4294967295"]`; got != want {
		t.Errorf("top-level keys %s, want %s", got, want)
	}
	inner, _ := object.Get("a")
	innerKeys := []string{}
	for _, field := range inner.(hookkit.Object) {
		innerKeys = append(innerKeys, field.Key)
	}
	if got, want := hookkit.StringifyValue(innerKeys), `["2","10","z"]`; got != want {
		t.Errorf("inner keys %s, want %s", got, want)
	}
	last, _ := object.Get("b")
	if items, ok := last.([]any); !ok || len(items) != 4 || zodParsedType(items[0]) != "number" {
		t.Errorf("the last b is %#v", last)
	}
}
