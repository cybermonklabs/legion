//go:build testhooks

package apitest

import (
	"reflect"
	"strings"
)

func QueryTagsOf(params any) []string { return tagsOf(params, "query") }

func tagsOf(value any, tag string) []string {
	if value == nil {
		return nil
	}
	structure := reflect.TypeOf(value)
	if structure.Kind() != reflect.Struct {
		return nil
	}
	var keys []string
	for index := range structure.NumField() {
		name, tagged := structure.Field(index).Tag.Lookup(tag)
		if name, _, _ = strings.Cut(name, ","); tagged && name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}
