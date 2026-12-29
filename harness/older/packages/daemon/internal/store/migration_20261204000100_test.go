package store

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
)

const taskHeldVersion = 20261204000100

func decodeWithout(payload []byte, shape any, added []string) error {
	of := reflect.TypeOf(shape)
	var fields []reflect.StructField
	for i := range of.NumField() {
		if field := of.Field(i); !slices.Contains(added, field.Name) {
			fields = append(fields, field)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	return decoder.Decode(reflect.New(reflect.StructOf(fields)).Interface())
}

func keptAllBut(t *testing.T, what, queued string, payload []byte, keys ...string) {
	t.Helper()
	var before, after map[string]any
	if err := json.Unmarshal([]byte(queued), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &after); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		delete(before, key)
	}
	if !maps.EqualFunc(before, after, func(a, b any) bool { return reflect.DeepEqual(a, b) }) {
		t.Fatalf("%s after the way back = %v, want %v: %v taken off and every other key kept", what, after, before, keys)
	}
}
