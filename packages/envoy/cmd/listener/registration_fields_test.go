package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// TestEverySubscribeRequestFieldHasAClass holds subscribeFieldClasses to the body of POST
// /v1/interests/subscribe: every field of listenerwire.SubscribeRequest, and of the
// SubscribeDelivery and SubscribeResume it holds, read by reflection under its JSON path, has
// exactly one class there, and that class is one of subscribeFieldClass's, so the decision between
// the unchanged path and the full path knows what a change of the field means. A field a change
// adds to the body with no class fails here, and so does a classed path that names no field of the
// body, which would leave a class standing for a field the decision no longer reads.
func TestEverySubscribeRequestFieldHasAClass(t *testing.T) {
	t.Parallel()
	known := []subscribeFieldClass{
		fieldFullPathCause, fieldRidesEntryWrite, fieldRidesEntryWriteWhileConsumer,
		fieldNoChange, fieldHolder, fieldRefusedBeforeEitherPath, fieldScopedRegistration,
	}
	paths := subscribeBodyPaths(reflect.TypeFor[listenerwire.SubscribeRequest](), "")
	if len(paths) == 0 {
		t.Fatal("the reflection of listenerwire.SubscribeRequest found no field")
	}
	seen := map[string]int{}
	for _, path := range paths {
		seen[path]++
	}
	for _, path := range paths {
		switch class, ok := subscribeFieldClasses[path]; {
		case seen[path] > 1:
			t.Errorf("subscribe body field %s is named by %d fields of the body, so its one entry in subscribeFieldClasses classes two fields", path, seen[path])
		case !ok:
			t.Errorf("subscribe body field %s has no class in subscribeFieldClasses", path)
		case !slices.Contains(known, class):
			t.Errorf("subscribe body field %s has class %d in subscribeFieldClasses, which is no subscribeFieldClass", path, class)
		}
	}
	for path := range subscribeFieldClasses {
		if seen[path] == 0 {
			t.Errorf("subscribeFieldClasses classes %s, which names no field of the subscribe body", path)
		}
	}
}

// subscribeBodyPaths is the JSON path of each field of typ, a struct of the subscribe body, under
// prefix, and the paths of the fields of each SubscribeDelivery and SubscribeResume it holds, whose
// fields subscribeFieldClasses classes one by one.
func subscribeBodyPaths(typ reflect.Type, prefix string) []string {
	var paths []string
	for field := range typ.Fields() {
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		path := prefix + name
		paths = append(paths, path)
		held := field.Type
		for held.Kind() == reflect.Pointer {
			held = held.Elem()
		}
		switch held {
		case reflect.TypeFor[listenerwire.SubscribeDelivery](), reflect.TypeFor[listenerwire.SubscribeResume]():
			paths = append(paths, subscribeBodyPaths(held, path+".")...)
		}
	}
	return paths
}
