package record

import (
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
