// Package settingsfields turns a secret store's fields of GET /v1/settings into the map the
// settings answer carries beside its fixed fields. A store documents its fields in a struct of
// string fields with JSON tags, which cipher-refgen reads, and hands the broker Of of that struct.
package settingsfields

import (
	"fmt"
	"reflect"
	"strings"
)

// Of is v's string fields by JSON name, each field whose value is "" left out, as omitempty leaves
// it out of the JSON body. v is a struct or a pointer to one; an unexported field, or one with no
// JSON name or named "-", is not a settings field. A field of any type but string panics: a
// settings field is text.
func Of(v any) map[string]string {
	rv := reflect.Indirect(reflect.ValueOf(v))
	if rv.Kind() != reflect.Struct {
		panic(fmt.Sprintf("settingsfields.Of of %T, which is no struct", v))
	}
	fields := map[string]string{}
	for i := range rv.NumField() {
		field := rv.Type().Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		if field.Type.Kind() != reflect.String {
			panic(fmt.Sprintf("settingsfields.Of: %s.%s (%s) is no string", rv.Type(), field.Name, field.Type))
		}
		if rv.Type().Field(i).IsExported() && rv.Field(i).String() != "" {
			fields[name] = rv.Field(i).String()
		}
	}
	return fields
}

// Merge writes from's fields into into, and refuses a name both hold, naming it: GET /v1/settings
// answers one value per field, and two contributors answering one name is a build that cannot say
// which, so the broker refuses to start rather than serve whichever the map happened to hold
// (cmd/cipherd, where the store's fields and the identity providers' are merged). A nil or empty
// from writes nothing and is no error.
func Merge(into, from map[string]string) error {
	for name, value := range from {
		if held, taken := into[name]; taken {
			return fmt.Errorf("the settings field %s is answered twice, %q and %q", name, held, value)
		}
		into[name] = value
	}
	return nil
}
