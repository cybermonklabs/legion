package storetext

import "reflect"

const maxDepth = 64

func Strings[T any](v T) T {
	if !holdsChange(reflect.ValueOf(v), 0) {
		return v
	}
	return cleaned(reflect.ValueOf(v), 0).Interface().(T)
}

func holdsChange(v reflect.Value, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch v.Kind() {
	case reflect.String:
		return !storable(v.String())
	case reflect.Pointer:
		return !v.IsNil() && holdsChange(v.Elem(), depth+1)
	case reflect.Interface:
		return !v.IsNil() && !v.Elem().Type().Implements(reflect.TypeFor[error]()) && holdsChange(v.Elem(), depth+1)
	case reflect.Struct:
		t := v.Type()
		for i := range v.NumField() {
			if t.Field(i).IsExported() && holdsChange(v.Field(i), depth+1) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		if !mayHoldText(v.Type().Elem()) {
			return false
		}
		for i := range v.Len() {
			if holdsChange(v.Index(i), depth+1) {
				return true
			}
		}
	case reflect.Map:
		t := v.Type()
		keys, elems := mayHoldText(t.Key()), mayHoldText(t.Elem())
		if v.Len() == 0 || !keys && !elems {
			return false
		}
		for _, key := range v.MapKeys() {
			if keys && holdsChange(key, depth+1) || elems && holdsChange(v.MapIndex(key), depth+1) {
				return true
			}
		}
	}
	return false
}

func mayHoldText(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.String, reflect.Struct, reflect.Pointer, reflect.Interface, reflect.Map:
		return true
	case reflect.Slice, reflect.Array:
		return mayHoldText(t.Elem())
	}
	return false
}

func cleaned(v reflect.Value, depth int) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.String:
		out := reflect.New(t).Elem()
		out.SetString(Text(v.String()))
		return out
	case reflect.Pointer:
		out := reflect.New(t.Elem())
		out.Elem().Set(cleaned(v.Elem(), depth+1))
		return out
	case reflect.Interface:
		out := reflect.New(t).Elem()
		out.Set(cleaned(v.Elem(), depth+1))
		return out
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if field := v.Field(i); t.Field(i).IsExported() && holdsChange(field, depth+1) {
				out.Field(i).Set(cleaned(field, depth+1))
			}
		}
		return out
	case reflect.Slice, reflect.Array:
		var out reflect.Value
		if v.Kind() == reflect.Slice {
			out = reflect.MakeSlice(t, v.Len(), v.Len())
			reflect.Copy(out, v)
		} else {
			out = reflect.New(t).Elem()
			out.Set(v)
		}
		for i := range v.Len() {
			if element := v.Index(i); holdsChange(element, depth+1) {
				out.Index(i).Set(cleaned(element, depth+1))
			}
		}
		return out
	case reflect.Map:
		out := reflect.MakeMapWithSize(t, v.Len())
		var originals originalKeys
		if t.Key().Kind() == reflect.String {
			originals = make(originalKeys, v.Len())
		}
		var entries reflect.MapIter
		entries.Reset(v)
		for entries.Next() {
			original, elem := entries.Key(), entries.Value()
			key := original
			if holdsChange(key, depth+1) {
				key = cleaned(key, depth+1)
			}
			if originals != nil && !originals.keeps(key.String(), original.String()) {
				continue
			}
			if holdsChange(elem, depth+1) {
				elem = cleaned(elem, depth+1)
			}
			out.SetMapIndex(key, elem)
		}
		return out
	}
	return v
}
