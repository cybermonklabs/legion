package core

import (
	"reflect"
	"time"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type PutSetter struct {
	who    string
	anyone bool
}

func SetBy(who string) PutSetter {
	return PutSetter{who: who}
}

var NoSetterRecorded = PutSetter{anyone: true}

func PutChangesNothing[T any](sent, current T, setter PutSetter, caller string) bool {
	if !setter.anyone && (setter.who == "" || setter.who != caller) {
		return false
	}
	return sameMembers(reflect.ValueOf(&sent).Elem(), reflect.ValueOf(&current).Elem())
}

func sameMembers(sent, current reflect.Value) bool {
	if sent.Type() == routing.TimeType() {
		return sent.Interface().(time.Time).Equal(current.Interface().(time.Time))
	}
	switch sent.Kind() {
	case reflect.Pointer, reflect.Interface:
		if sent.IsNil() || current.IsNil() {
			return sent.IsNil() == current.IsNil()
		}
		if sent.Kind() == reflect.Interface && sent.Elem().Type() != current.Elem().Type() {
			return false
		}
		return sameMembers(sent.Elem(), current.Elem())
	case reflect.Struct:
		for index := range sent.NumField() {
			field := sent.Type().Field(index)
			if (routing.PublicWireField(field) || field.Anonymous) && !sameMembers(sent.Field(index), current.Field(index)) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if sent.Len() != current.Len() {
			return false
		}
		for index := range sent.Len() {
			if !sameMembers(sent.Index(index), current.Index(index)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if sent.Len() != current.Len() {
			return false
		}
		for _, key := range sent.MapKeys() {
			other := current.MapIndex(key)
			if !other.IsValid() || !sameMembers(sent.MapIndex(key), other) {
				return false
			}
		}
		return true
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false
	}
	return sent.Equal(current)
}
