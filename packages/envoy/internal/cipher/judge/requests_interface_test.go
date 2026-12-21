package judge

import (
	"reflect"
	"testing"
)

// TestTheRequestsInterfaceTakesNoUntypedMap holds every method of Requests, the judge's side of
// the request machine, to typed values: no parameter or result is, or holds, a map[string]any
// or any other empty interface, so the judged detail crosses as audit.Judged. The check reads
// through slices, arrays, maps, pointers and struct fields. Its control is that the same check
// finds a map[string]any, an any and a struct holding one.
func TestTheRequestsInterfaceTakesNoUntypedMap(t *testing.T) {
	for _, control := range []reflect.Type{
		reflect.TypeFor[map[string]any](),
		reflect.TypeFor[any](),
		reflect.TypeFor[struct{ Detail []map[string]any }](),
	} {
		if untypedIn(control, map[reflect.Type]bool{}) == "" {
			t.Fatalf("the check finds no untyped value in %s; it would pass anything", control)
		}
	}

	requestsType := reflect.TypeFor[Requests]()
	if requestsType.NumMethod() == 0 {
		t.Fatal("Requests has no methods; the check read nothing")
	}
	for i := range requestsType.NumMethod() {
		method := requestsType.Method(i)
		for j := range method.Type.NumIn() {
			if where := untypedIn(method.Type.In(j), map[reflect.Type]bool{}); where != "" {
				t.Errorf("Requests.%s takes %s as parameter %d, which holds %s", method.Name, method.Type.In(j), j, where)
			}
		}
		for j := range method.Type.NumOut() {
			if where := untypedIn(method.Type.Out(j), map[reflect.Type]bool{}); where != "" {
				t.Errorf("Requests.%s answers %s as result %d, which holds %s", method.Name, method.Type.Out(j), j, where)
			}
		}
	}
}

// untypedIn is the first untyped value t is or holds, a map with an empty-interface element or
// an empty interface itself, or "" for none. Interfaces with methods, such as context.Context and
// error, are typed.
func untypedIn(t reflect.Type, seen map[reflect.Type]bool) string {
	if seen[t] {
		return ""
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Interface:
		if t.NumMethod() == 0 {
			return t.String()
		}
	case reflect.Map:
		if t.Elem().Kind() == reflect.Interface && t.Elem().NumMethod() == 0 {
			return t.String()
		}
		if where := untypedIn(t.Key(), seen); where != "" {
			return where
		}
		return untypedIn(t.Elem(), seen)
	case reflect.Slice, reflect.Array, reflect.Pointer, reflect.Chan:
		return untypedIn(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if where := untypedIn(t.Field(i).Type, seen); where != "" {
				return t.Field(i).Name + " " + where
			}
		}
	}
	return ""
}
