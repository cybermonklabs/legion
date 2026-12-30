//go:build testhooks

package apitest

import (
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func DeclaredQueryKeys(route core.ApiRouteForTest) []string {
	keys := []string{}
	if !route.NoSession {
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
	if route.Query != nil {
		collect(reflect.TypeOf(route.Query))
	}
	slices.Sort(keys)
	return keys
}
