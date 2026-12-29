package acpclient

import (
	"encoding/json"
	"reflect"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

// fillUnions gives each union that a variant holds its first member, because the SDK encodes no
// empty union. A union of this SDK is a struct whose fields are all pointers.
func fillUnions(v reflect.Value) {
	for i := range v.NumField() {
		field := v.Field(i)
		if field.Kind() != reflect.Struct || field.NumField() == 0 {
			continue
		}
		union := true
		for j := range field.NumField() {
			union = union && field.Type().Field(j).Type.Kind() == reflect.Pointer
		}
		if union {
			field.Field(0).Set(reflect.New(field.Type().Field(0).Type.Elem()))
		}
	}
}

// listsKind answers true for every kind the SDK's own union encodes. The kinds come from the SDK:
// each variant of SessionUpdate, encoded, states its own discriminator. A variant whose kind this
// test cannot read fails it.
func TestListsKindKnowsEveryKindTheSDKEncodes(t *testing.T) {
	t.Parallel()
	union := reflect.TypeFor[acp.SessionUpdate]()
	read := 0
	for i := range union.NumField() {
		field := union.Field(i)
		variant := reflect.New(field.Type.Elem())
		fillUnions(variant.Elem())
		value := reflect.New(union).Elem()
		value.Field(i).Set(variant)

		body, err := json.Marshal(value.Interface())
		if err != nil {
			t.Errorf("%s: its kind is unknown, because the SDK did not encode it: %v", field.Name, err)
			continue
		}
		var head struct {
			Kind string `json:"sessionUpdate"`
		}
		if err := json.Unmarshal(body, &head); err != nil || head.Kind == "" {
			t.Errorf("%s: no discriminator in %s (%v)", field.Name, body, err)
			continue
		}
		read++
		if !listsKind(head.Kind) {
			t.Errorf("listsKind(%q) = false, and the SDK encodes it as %s", head.Kind, field.Name)
		}
	}
	if read != union.NumField() || read == 0 {
		t.Fatalf("read %d of the union's %d kinds", read, union.NumField())
	}
	if listsKind("async_task_spawned") {
		t.Error("listsKind answers true for a kind the SDK does not list")
	}
}
