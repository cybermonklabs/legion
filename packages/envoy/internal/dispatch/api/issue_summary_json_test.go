package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A field added to IssueSummary or any nested type must fail this byte comparison until the hand-written encoder writes it too.
// Reflection fills every exported field, including fields tagged json:"-", pointers and two-element
// slices; only time.Time and a display tree are opaque values, since time's own encoder owns its
// unexported fields and a tree is a stored JSON text, which its fixture writes whole.
func TestIssueSummariesAreWrittenAsEncodingJSONWritesEveryField(t *testing.T) {
	t.Parallel()
	var filled [2]displaymodel.IssueSummary
	fillIssueSummaryJSONValue(t, reflect.ValueOf(&filled).Elem(), "issues", 0)
	east := time.Date(2026, 12, 11, 12, 34, 56, 123456789, time.FixedZone("east", 5*3600+30*60))
	west := time.Date(2026, 12, 10, 23, 59, 59, 987654321, time.FixedZone("west", -8*3600))
	zero := time.Time{}
	empty := ""
	for _, row := range []struct {
		name   string
		issues []displaymodel.IssueSummary
	}{
		{"every exported field", filled[:]},
		{"nil list", nil},
		{"empty list", []displaymodel.IssueSummary{}},
		{"nil pointers and slices and omitted moves", []displaymodel.IssueSummary{{}}},
		{"empty slices", []displaymodel.IssueSummary{{
			Labels: []string{}, BlockedBy: []string{}, Advances: []model.IssueAdvance{},
			Components:           model.IssueComponents{IDs: []string{}, Unknown: []string{}},
			ComponentsReasonTree: displaymodel.DisplayTree{},
		}}},
		{"zero omitempty actor members and nonnil zero moved time", []displaymodel.IssueSummary{{
			MovedAt: &zero, MovedBy: &model.Actor{},
			CreatedBy: &model.Actor{
				Origin: &model.ActorOrigin{}, Act: &model.ActorAct{Scopes: []string{}},
				Owner: &empty, Service: &empty, Project: &empty,
			},
		}}},
		{"non-UTC times with nanoseconds", []displaymodel.IssueSummary{{
			CreatedAt: east, UpdatedAt: west, ClosedAt: &west, MovedAt: &east,
			Claim: &model.IssueClaim{At: west},
		}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := json.Marshal(row.issues)
			if err != nil {
				t.Fatalf("encoding/json: %v", err)
			}
			want = append(want, '\n')
			response := httptest.NewRecorder()
			writeIssueSummariesJSON(response, http.StatusOK, row.issues)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
				t.Errorf("response status %d and Content-Type %q, want 200 and application/json", response.Code, response.Header().Get("Content-Type"))
			}
			if got := response.Body.Bytes(); !bytes.Equal(got, want) {
				t.Errorf("writeIssueSummariesJSON = %q, want encoding/json's %q", got, want)
			}
		})
	}
}

// The actor's direct encoder must follow every present and future exported JSON field, including
// nested Origin and Act fields and their omitempty rules, independently of the issue-list writer.
func TestActorsAreWrittenAsEncodingJSONWritesEveryField(t *testing.T) {
	t.Parallel()
	var filled model.Actor
	fillIssueSummaryJSONValue(t, reflect.ValueOf(&filled).Elem(), "actor", 0)
	empty := ""
	for _, row := range []struct {
		name  string
		actor *model.Actor
	}{
		{"every exported field", &filled},
		{"nil actor", nil},
		{"zero actor", &model.Actor{}},
		{"empty origin", &model.Actor{Origin: &model.ActorOrigin{}}},
		{"empty act and nil scopes", &model.Actor{Act: &model.ActorAct{}}},
		{"empty act and empty scopes", &model.Actor{Act: &model.ActorAct{Scopes: []string{}}}},
		{"nonnull empty string pointers", &model.Actor{Owner: &empty, Service: &empty, Project: &empty}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := json.Marshal(row.actor)
			if err != nil {
				t.Fatalf("encoding/json: %v", err)
			}
			if got := appendActorJSON(nil, row.actor); !bytes.Equal(got, want) {
				t.Errorf("appendActorJSON = %q, want encoding/json's %q", got, want)
			}
		})
	}
}

// Every pointer, slice backing array and map must be owned by the clone, including a field added
// later anywhere under Actor; the reflection walk deliberately includes fields tagged json:"-".
func TestClonedActorsOwnEveryNestedReference(t *testing.T) {
	t.Parallel()
	var source model.Actor
	fillIssueSummaryJSONValue(t, reflect.ValueOf(&source).Elem(), "actor", 0)
	cloned := cloneActor(&source)
	if !reflect.DeepEqual(cloned, &source) {
		t.Fatalf("cloneActor = %#v, want a deep-equal copy of %#v", cloned, &source)
	}
	if cloneActor(nil) != nil {
		t.Error("cloneActor(nil) is nonnil")
	}

	type backingArray struct {
		start, end uintptr
		path       string
	}
	pointers := make(map[uintptr]string)
	var arrays []backingArray
	walkIssueSummaryJSONReferences(reflect.ValueOf(&source), "source", func(value reflect.Value, path string) {
		switch value.Kind() {
		case reflect.Pointer:
			pointers[value.Pointer()] = path
		case reflect.Map:
			pointers[uintptr(value.UnsafePointer())] = path
		case reflect.Slice:
			start := value.Pointer()
			arrays = append(arrays, backingArray{start, start + uintptr(value.Cap())*value.Type().Elem().Size(), path})
		}
	})
	walkIssueSummaryJSONReferences(reflect.ValueOf(cloned), "clone", func(value reflect.Value, path string) {
		switch value.Kind() {
		case reflect.Pointer:
			if original, ok := pointers[value.Pointer()]; ok {
				t.Errorf("%s shares its pointer with %s", path, original)
			}
		case reflect.Map:
			if original, ok := pointers[uintptr(value.UnsafePointer())]; ok {
				t.Errorf("%s shares its map with %s", path, original)
			}
		case reflect.Slice:
			start := value.Pointer()
			end := start + uintptr(value.Cap())*value.Type().Elem().Size()
			for _, original := range arrays {
				if start < original.end && original.start < end {
					t.Errorf("%s shares its slice backing array with %s", path, original.path)
				}
			}
		}
	})
	runtime.KeepAlive(&source)
}

// fillIssueSummaryJSONValue gives every exported field a nonzero value rather than enumerating
// today's fields. Every string includes quotes, a backslash, HTML escapes, a line separator,
// a control byte and invalid UTF-8, so escaping cannot be missed by filling only ordinary names.
// A display tree is a stored JSON text, so it gets one with spaces between its tokens and HTML
// characters and a line separator in a string, which encoding/json compacts and escapes.
func fillIssueSummaryJSONValue(t *testing.T, value reflect.Value, path string, depth int) {
	t.Helper()
	if depth > 32 {
		t.Fatalf("%s: recursive type needs an explicit finite fixture", path)
	}
	if value.Type() == reflect.TypeFor[time.Time]() {
		value.Set(reflect.ValueOf(time.Date(2026, 12, 11, 12, 34, 56, 123456789, time.FixedZone("east", 5*3600+30*60))))
		return
	}
	if value.Type() == reflect.TypeFor[displaymodel.DisplayTree]() {
		value.Set(reflect.ValueOf(displaymodel.DisplayTree(`{ "type": "doc", "content": [ { "type": "text", "text": "<>&` + "\u2028" + `" } ] }`)))
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillIssueSummaryJSONValue(t, value.Elem(), path, depth+1)
	case reflect.Struct:
		for index := range value.NumField() {
			field := value.Type().Field(index)
			if field.IsExported() {
				fillIssueSummaryJSONValue(t, value.Field(index), path+"."+field.Name, depth+1)
			}
		}
	case reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 2, 2))
		for index := range value.Len() {
			fillIssueSummaryJSONValue(t, value.Index(index), fmt.Sprintf("%s[%d]", path, index), depth+1)
		}
	case reflect.Array:
		for index := range value.Len() {
			fillIssueSummaryJSONValue(t, value.Index(index), fmt.Sprintf("%s[%d]", path, index), depth+1)
		}
	case reflect.Map:
		value.Set(reflect.MakeMapWithSize(value.Type(), 2))
		for index := range 2 {
			key, entry := reflect.New(value.Type().Key()).Elem(), reflect.New(value.Type().Elem()).Elem()
			fillIssueSummaryJSONValue(t, key, fmt.Sprintf("%s.key[%d]", path, index), depth+1)
			fillIssueSummaryJSONValue(t, entry, fmt.Sprintf("%s.value[%d]", path, index), depth+1)
			value.SetMapIndex(key, entry)
		}
	case reflect.String:
		value.SetString(path + " quote\" backslash\\ <>&\u2028\x01\xff")
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value.SetInt(37)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		value.SetUint(41)
	case reflect.Float32, reflect.Float64:
		value.SetFloat(1.5)
	default:
		t.Fatalf("%s: add a nonzero fixture for %s", path, value.Type())
	}
}

func walkIssueSummaryJSONReferences(value reflect.Value, path string, visit func(reflect.Value, string)) {
	if value.Type() == reflect.TypeFor[time.Time]() {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			visit(value, path)
			walkIssueSummaryJSONReferences(value.Elem(), path, visit)
		}
	case reflect.Struct:
		for index := range value.NumField() {
			field := value.Type().Field(index)
			if field.IsExported() {
				walkIssueSummaryJSONReferences(value.Field(index), path+"."+field.Name, visit)
			}
		}
	case reflect.Slice:
		if !value.IsNil() {
			visit(value, path)
		}
		for index := range value.Len() {
			walkIssueSummaryJSONReferences(value.Index(index), fmt.Sprintf("%s[%d]", path, index), visit)
		}
	case reflect.Array:
		for index := range value.Len() {
			walkIssueSummaryJSONReferences(value.Index(index), fmt.Sprintf("%s[%d]", path, index), visit)
		}
	case reflect.Map:
		if !value.IsNil() {
			visit(value, path)
			for iter := value.MapRange(); iter.Next(); {
				walkIssueSummaryJSONReferences(iter.Key(), path+".key", visit)
				walkIssueSummaryJSONReferences(iter.Value(), path+".value", visit)
			}
		}
	}
}
