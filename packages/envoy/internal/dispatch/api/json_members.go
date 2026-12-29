package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
)

var declaredMembers sync.Map

func membersDeclaredBy(t reflect.Type) map[string]struct{} {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	if cached, ok := declaredMembers.Load(t); ok {
		return cached.(map[string]struct{})
	}
	names := make(map[string]struct{})
	collectDeclaredMembers(t, func(name string, _ reflect.Type) { names[name] = struct{}{} })
	cached, _ := declaredMembers.LoadOrStore(t, names)
	return cached.(map[string]struct{})
}

// A field exported by the API package split can remain private to the wire.
func publicWireField(field reflect.StructField) bool {
	return field.IsExported() && field.Tag.Get("dispatch") != "private"
}

func collectDeclaredMembers(t reflect.Type, visit func(name string, field reflect.Type)) {
	for i := range t.NumField() {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				collectDeclaredMembers(embedded, visit)
				continue
			}
		}
		if !publicWireField(field) {
			continue
		}
		if name == "" {
			name = field.Name
		}
		visit(name, field.Type)
	}
}

func undeclaredMembers(value any, body []byte) []string {
	declared := membersDeclaredBy(reflect.TypeOf(value))
	if declared == nil {
		return nil
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil {
		return nil
	}
	var undeclared []string
	for member := range members {
		if !declaresMember(declared, member) {
			undeclared = append(undeclared, member)
		}
	}
	slices.Sort(undeclared)
	return undeclared
}

func logUndeclaredMembers(r *http.Request, value any, body []byte) {
	ctx := r.Context()
	if !slog.Default().Enabled(ctx, slog.LevelDebug) {
		return
	}
	undeclared := undeclaredMembers(value, body)
	if len(undeclared) == 0 {
		return
	}
	slog.DebugContext(ctx, "dispatch: request body members the route does not declare were ignored", "route", r.Pattern, "members", undeclared)
}

func declaresMember(declared map[string]struct{}, member string) bool {
	if _, ok := declared[member]; ok {
		return true
	}
	for name := range declared {
		if strings.EqualFold(name, member) {
			return true
		}
	}
	return false
}
