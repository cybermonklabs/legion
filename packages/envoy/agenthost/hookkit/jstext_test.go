package hookkit

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestLoneSurrogatesMatchBun(t *testing.T) {
	for _, c := range []struct{ json, stringified, wellFormed string }{
		{`"a\ud800b\udc00c\ud83d\ude00d"`, `"a\ud800b\udc00c😀d"`, "a\uFFFDb\uFFFDc😀d"},
		{`"\uD800"`, `"\ud800"`, "\uFFFD"},
		{`"\udc00\ud800"`, `"\udc00\ud800"`, "\uFFFD\uFFFD"},
		{`"\ud800\u0041"`, `"\ud800A"`, "\uFFFDA"},
		{`"x\ud83d"`, `"x\ud83d"`, "x\uFFFD"},
	} {
		value, err := DecodeJS([]byte(c.json))
		if err != nil {
			t.Fatalf("DecodeJS(%s): %v", c.json, err)
		}
		text, _ := value.(string)
		if got := QuoteJS(text); got != c.stringified {
			t.Errorf("JSON.stringify(JSON.parse(%s)) = %s, Bun gives %s", c.json, got, c.stringified)
		}
		if got := WellFormed(text); got != c.wellFormed {
			t.Errorf("WellFormed(JSON.parse(%s)) = %q, Bun writes %q", c.json, got, c.wellFormed)
		}
		shallow, err := ParseJSON([]byte(c.json))
		if err != nil {
			t.Fatalf("ParseJSON(%s): %v", c.json, err)
		}
		if shallow != text {
			t.Errorf("ParseJSON(%s) = %q, DecodeJS gives %q", c.json, shallow, text)
		}
		if got, ok := JSONString([]byte(c.json)); !ok || got != text {
			t.Errorf("JSONString(%s) = %q, %v, DecodeJS gives %q", c.json, got, ok, text)
		}
	}
	value, err := DecodeJS([]byte(`{"k\udc00":["\ud800"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := StringifyValue(value), `{"k\udc00":["\ud800"]}`; got != want || JSONStringify(json.RawMessage(`{"k\udc00":["\uD800"]}`)) != want {
		t.Errorf("a key and an item with lone surrogates: %s, Bun gives %s", got, want)
	}
	object, err := ParseJSON([]byte(`{"k\udc00":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := object.(map[string]json.RawMessage)["k\xed\xb0\x80"]; !ok {
		t.Errorf("ParseJSON dropped the lone surrogate of a key: %v", object)
	}
	taken, err := TakesJSONParse(`{"k":"\ud800"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := StringifyValue(taken), `{"k":"\ud800"}`; got != want {
		t.Errorf("TakesJSONParse: %s, Bun gives %s", got, want)
	}
}

func TestUTF16UnitsKeepLoneSurrogates(t *testing.T) {
	text := "a\xed\xa0\x80b😀"
	if got := UTF16Len(text); got != 5 {
		t.Errorf("UTF16Len = %d, want 5", got)
	}
	if got := FromUTF16(UTF16(text)); got != text {
		t.Errorf("FromUTF16(UTF16(%q)) = %q", text, got)
	}
	if got, want := QuoteJS(FromUTF16(UTF16("😀😀")[:3])), `"😀\ud83d"`; got != want {
		t.Errorf(`"😀😀".slice(0, 3) = %s, Bun gives %s`, got, want)
	}
	if got, want := QuoteJS("\xed\xa0\xbd\xed\xb8\x80"), `"😀"`; got != want {
		t.Errorf("a high and a low surrogate in a row = %s, want %s", got, want)
	}
}

func TestEncodeURIComponentJSRefusesLoneSurrogates(t *testing.T) {
	if _, err := EncodeURIComponentJS("s\xed\xa0\x80"); !errors.Is(err, ErrURIMalformed) || err.Error() != "String contained an illegal UTF-16 sequence." {
		t.Errorf("a lone surrogate: %v", err)
	}
	if got, err := EncodeURIComponentJS("a b/é😀"); err != nil || got != "a%20b%2F%C3%A9%F0%9F%98%80" {
		t.Errorf("a well-formed string: %q, %v", got, err)
	}
	if got := FormEncode([][2]string{{"k", "a\xed\xb0\x80\xed\xa0\x80b"}}); got != "k=a%EF%BF%BD%EF%BF%BDb" {
		t.Errorf("URLSearchParams with two lone surrogates: %s", got)
	}
}
