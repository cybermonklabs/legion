package settingsfields

import (
	"fmt"
	"reflect"
	"strings"
)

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
		if value := rv.Field(i).String(); value != "" {
			fields[name] = value
		}
	}
	return fields
}

func Merge(into, from map[string]string) error {
	for name, value := range from {
		if held, taken := into[name]; taken {
			return fmt.Errorf("the settings field %s is answered twice, %q and %q", name, held, value)
		}
		into[name] = value
	}
	return nil
}
