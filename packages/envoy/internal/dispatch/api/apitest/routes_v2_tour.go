//go:build testhooks

package apitest

import (
	"reflect"
	"slices"
	"strings"
)

type TourUpload struct {
	Fields      map[string]string
	Filename    string
	ContentType string
	Content     []byte
}

func DeclaredQueryKeys(query any) []string {
	keys := []string{"session"}
	var collect func(typ reflect.Type)
	collect = func(typ reflect.Type) {
		for index := range typ.NumField() {
			field := typ.Field(index)
			tag, tagged := field.Tag.Lookup("query")
			if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
				collect(field.Type)
				continue
			}
			if key, _, _ := strings.Cut(tag, ","); tagged {
				keys = append(keys, key)
			}
		}
	}
	if query != nil {
		collect(reflect.TypeOf(query))
	}
	slices.Sort(keys)
	return keys
}
