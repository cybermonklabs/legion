//go:build testhooks || cistore_check_written

package cistore

import (
	"fmt"
	"reflect"
)

// checkWritten, where set, is handed each state a write takes from writtenRecords in place of
// decoding the bytes, and each row the store's copy takes, with the decode it saves.
var checkWritten func(key string, taken any, decode func() (any, error))

func checkTaken(key string, taken any, decode func() (any, error)) {
	if checkWritten != nil {
		checkWritten(key, taken, decode)
	}
}

// failWrittenDifference is checkWritten's check, as the package's tests and a build with the
// cistore_check_written tag set it: it decodes what the store took in place of a decode and panics
// where the two differ. A map or slice that is empty reads as one that is nil, since encoding/json
// writes both alike under omitempty and the store reads them alike.
func failWrittenDifference(key string, taken any, decode func() (any, error)) {
	decoded, err := decode()
	if err != nil {
		panic(fmt.Sprintf("cistore: the record of %s that the store took from its own write does not decode: %v", key, err))
	}
	if path, differs := writtenDifference(reflect.ValueOf(taken), reflect.ValueOf(decoded), "record"); differs {
		panic(fmt.Sprintf("cistore: the record of %s that the store took from its own write differs from its decode at %s:\ntaken   %+v\ndecoded %+v", key, path, taken, decoded))
	}
}

func writtenDifference(a, b reflect.Value, path string) (string, bool) {
	if a.Kind() != b.Kind() || a.Type() != b.Type() {
		return path, true
	}
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if p, differs := writtenDifference(a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name); differs {
				return p, true
			}
		}
	case reflect.Map:
		if a.Len() != b.Len() {
			return path, true
		}
		iter := a.MapRange()
		for iter.Next() {
			other := b.MapIndex(iter.Key())
			if !other.IsValid() {
				return fmt.Sprintf("%s[%v]", path, iter.Key()), true
			}
			if p, differs := writtenDifference(iter.Value(), other, fmt.Sprintf("%s[%v]", path, iter.Key())); differs {
				return p, true
			}
		}
	case reflect.Slice, reflect.Array:
		if a.Len() != b.Len() {
			return path, true
		}
		for i := range a.Len() {
			if p, differs := writtenDifference(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", path, i)); differs {
				return p, true
			}
		}
	case reflect.Pointer, reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return path, a.IsNil() != b.IsNil()
		}
		return writtenDifference(a.Elem(), b.Elem(), path)
	case reflect.String:
		return path, a.String() != b.String()
	case reflect.Bool:
		return path, a.Bool() != b.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return path, a.Int() != b.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return path, a.Uint() != b.Uint()
	default:
		return path + " (" + a.Kind().String() + ", not compared)", true
	}
	return "", false
}
