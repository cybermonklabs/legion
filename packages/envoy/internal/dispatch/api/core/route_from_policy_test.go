package core

import (
	"cmp"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestARouteHoldsEachFieldOfItsPolicy: an operation that states a field which its route does not hold is served as
// if it had not stated it, with no error.
func TestARouteHoldsEachFieldOfItsPolicy(t *testing.T) {
	t.Parallel()
	inTheAddress := map[string]bool{"TestHook": true}
	heldAs := map[string]string{"Programs": "Internal"}
	for field := range reflect.TypeFor[routing.Policy]().Fields() {
		if inTheAddress[field.Name] {
			continue
		}
		var policy routing.Policy
		stated := reflect.ValueOf(&policy).Elem().FieldByIndex(field.Index)
		if field.Name == "BodyLimit" {
			policy.BodyLimit = UploadBodyLimit
		} else if !setAny(stated) {
			t.Errorf("this test can set no value of the policy's field %s, a %s", field.Name, field.Type)
			continue
		}
		route := RouteFromPolicy(http.MethodGet, "/api/v2/things", policy, nil, routing.RequestBody{})
		held := reflect.ValueOf(route).FieldByName(cmp.Or(heldAs[field.Name], field.Name))
		if !held.IsValid() || held.IsZero() || stated.Comparable() && !held.Equal(stated) {
			t.Errorf("a policy states %s and its route does not hold it: copy the field in RouteFromPolicy", field.Name)
		}
	}
}

// setAny gives value something other than its zero, and reports whether it could.
func setAny(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int, reflect.Int64:
		value.SetInt(1)
	case reflect.String:
		value.SetString("stated")
	case reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
	case reflect.Func:
		value.Set(reflect.MakeFunc(value.Type(), func([]reflect.Value) []reflect.Value { return nil }))
	case reflect.Struct:
		for index := range value.NumField() {
			if inner := value.Field(index); inner.CanSet() && setAny(inner) {
				return true
			}
		}
		return false
	default:
		return false
	}
	return true
}
