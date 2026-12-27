package api

import (
	"bytes"
	"encoding/json"
	"fmt"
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
		if !field.IsExported() {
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

func scanJSONMembers(body []byte, visit func(string, int, int) bool) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	var value json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		end := int(decoder.InputOffset())
		if !visit(key.(string), end-len(value), end) {
			return nil
		}
	}
	_, err := decoder.Token()
	return err
}

func topLevelMember(body []byte, name string) (start, end int, found bool) {
	err := scanJSONMembers(body, func(key string, from, to int) bool {
		if key != name {
			return true
		}
		start, end, found = from, to, true
		return false
	})
	if err != nil {
		return 0, 0, false
	}
	return start, end, found
}

func effectiveJSONStringMember(body []byte, name string) (start, end int, found bool, err error) {
	err = scanJSONMembers(body, func(key string, from, to int) bool {
		if strings.EqualFold(key, name) && from < to && body[from] == '"' {
			start, end, found = from, to, true
		}
		return true
	})
	return start, end, found, err
}
