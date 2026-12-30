//go:build testhooks

package apitest

import (
	"net/url"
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

func WithQueryValue(query url.Values, key, value string) url.Values {
	with := url.Values{}
	for name, values := range query {
		with[name] = slices.Clone(values)
	}
	with.Add(key, value)
	return with
}

func DeclaredQueryKeys(query any, noSession bool) []string {
	keys := []string{}
	if !noSession {
		keys = append(keys, "session")
	}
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
