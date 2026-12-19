package record

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestReadablePredicateUsesJSONStringForQuotedFields(t *testing.T) {
	t.Parallel()
	type quoted struct {
		Number int    `json:"number,string"`
		Flag   bool   `json:"flag,string"`
		Text   string `json:"text,string"`
		Normal int    `json:"normal"`
		List   []int  `json:"list,string"`
	}
	got := readableFieldTypes(reflect.TypeFor[quoted]())
	for name, want := range map[string]string{
		"number": "string", "flag": "string", "text": "string", "normal": "number", "list": "array",
	} {
		if got[name] != want {
			t.Errorf("field %s has JSON type %q, want %q", name, got[name], want)
		}
	}
}

type plainX struct {
	X int `json:"x"`
}

type quotedX struct {
	X int `json:"x,string"`
}

type deeperQuotedX struct{ quotedX }

// shadowedQuotedX holds key x twice: a plain number at depth 1 and a `,string` number at depth 2.
// encoding/json keeps the shallower field, so x is read as a JSON number.
type shadowedQuotedX struct {
	plainX
	deeperQuotedX
}

// A key's `,string` option counts only on the field encoding/json keeps for that key: a deeper
// field of the same name that carries the option leaves the key a JSON number.
func TestAQuotedFieldTheDecoderShadowsLeavesItsKeyANumber(t *testing.T) {
	t.Parallel()
	var number shadowedQuotedX
	if err := json.Unmarshal([]byte(`{"x":5}`), &number); err != nil || number.X != 5 {
		t.Fatalf(`encoding/json reads {"x":5} as %+v, %v; want the shallower x, 5`, number, err)
	}
	if err := json.Unmarshal([]byte(`{"x":"5"}`), new(shadowedQuotedX)); err == nil {
		t.Fatal(`encoding/json reads {"x":"5"}; want a refusal, since the field it keeps is a plain number`)
	}
	if got := readableFieldTypes(reflect.TypeFor[shadowedQuotedX]())["x"]; got != "number" {
		t.Errorf("x has JSON type %q, want %q, the type of the field encoding/json keeps", got, "number")
	}
}
