package envoytools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf16"
)

type kind int

const (
	text kind = iota
	texts
	integer
	boolean
	choice
	expectsReply
)

type field struct {
	name        string
	kind        kind
	required    bool
	choices     []string
	min, max    int
	description string
}

var expectsReplySpellings = map[string]string{`"false"`: `false`, `"none"`: `false`, `true`: `"required"`, `"true"`: `"required"`}

var expectsReplyValues = []string{`false`, `"optional"`, `"required"`}

type arguments map[string]any

func (a arguments) has(name string) bool { _, ok := a[name]; return ok }

func (a arguments) text(name string) string { s, _ := a[name].(string); return s }

func (a arguments) optional(name string) *string {
	if s, ok := a[name].(string); ok {
		return &s
	}
	return nil
}

func (a arguments) texts(name string) []string { list, _ := a[name].([]string); return list }

func (a arguments) flag(name string) bool { b, _ := a[name].(bool); return b }

func (a arguments) integer(name string) *int64 {
	if n, ok := a[name].(int64); ok {
		return &n
	}
	return nil
}

func (a arguments) raw(name string) json.RawMessage { r, _ := a[name].(json.RawMessage); return r }

// issue is one way a call's arguments do not fit: a member of the wrong type, a value outside its
// choices, a text too short or too long, or a check of the tool's own.
type issue struct {
	path     []any
	code     string
	expected string
	input    json.RawMessage
	values   []string
	limit    int
	units    int
	message  string
}

const (
	invalidType  = "invalid_type"
	invalidValue = "invalid_value"
	tooSmall     = "too_small"
	tooBig       = "too_big"
	custom       = "custom"
)

// decode reads a call's arguments against the tool's fields. Members the tool does not name are
// ignored, and absent or null arguments are an empty object.
func decode(fields []field, raw json.RawMessage) (arguments, []issue) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		trimmed = []byte("{}")
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &members); err != nil || members == nil {
		return nil, []issue{{path: []any{}, code: invalidType, expected: "object", input: trimmed}}
	}
	args := arguments{}
	var issues []issue
	for _, f := range fields {
		value, present := members[f.name]
		if !present {
			if f.required {
				issues = append(issues, issue{path: []any{f.name}, code: invalidType, expected: f.expected()})
			}
			continue
		}
		decoded, problem := f.read(value)
		if problem != nil {
			issues = append(issues, *problem)
			continue
		}
		args[f.name] = decoded
	}
	return args, issues
}

func checked(problems []string) []issue {
	issues := make([]issue, 0, len(problems))
	for _, p := range problems {
		issues = append(issues, issue{path: []any{}, code: custom, message: p})
	}
	return issues
}

func (f field) expected() string {
	switch f.kind {
	case texts:
		return "array"
	case integer:
		return "int"
	case boolean:
		return "boolean"
	}
	return "string"
}

func (f field) read(value json.RawMessage) (any, *issue) {
	wrong := func(path []any, expected string, input json.RawMessage) (any, *issue) {
		return nil, &issue{path: path, code: invalidType, expected: expected, input: input}
	}
	switch f.kind {
	case text:
		var s string
		if json.Unmarshal(value, &s) != nil || value[0] != '"' {
			return wrong([]any{f.name}, "string", value)
		}
		if problem := f.length(s); problem != nil {
			return nil, problem
		}
		return s, nil
	case texts:
		var items []json.RawMessage
		if json.Unmarshal(value, &items) != nil || value[0] != '[' {
			return wrong([]any{f.name}, "array", value)
		}
		list := make([]string, 0, len(items))
		for i, item := range items {
			var s string
			if json.Unmarshal(item, &s) != nil || item[0] != '"' {
				return wrong([]any{f.name, i}, "string", item)
			}
			list = append(list, s)
		}
		return list, nil
	case integer:
		var n float64
		if json.Unmarshal(value, &n) != nil || (value[0] != '-' && (value[0] < '0' || value[0] > '9')) || n != math.Trunc(n) || math.Abs(n) > 1<<53-1 {
			return wrong([]any{f.name}, "int", value)
		}
		return int64(n), nil
	case boolean:
		var b bool
		if json.Unmarshal(value, &b) != nil || (value[0] != 't' && value[0] != 'f') {
			return wrong([]any{f.name}, "boolean", value)
		}
		return b, nil
	case choice:
		var s string
		if json.Unmarshal(value, &s) == nil && value[0] == '"' {
			for _, c := range f.choices {
				if s == c {
					return s, nil
				}
			}
		}
		values := make([]string, 0, len(f.choices))
		for _, c := range f.choices {
			quoted, _ := json.Marshal(c)
			values = append(values, string(quoted))
		}
		return nil, &issue{path: []any{f.name}, code: invalidValue, values: values, input: value}
	case expectsReply:
		spelled := compact(value)
		if replacement, ok := expectsReplySpellings[spelled]; ok {
			spelled = replacement
		}
		for _, v := range expectsReplyValues {
			if spelled == v {
				return json.RawMessage(spelled), nil
			}
		}
		return nil, &issue{path: []any{f.name}, code: invalidValue, values: expectsReplyValues, input: value}
	}
	return nil, &issue{path: []any{f.name}, code: custom, message: f.name + " has no reader"}
}

func (f field) length(s string) *issue {
	units := len(utf16.Encode([]rune(s)))
	if f.min > 0 && units < f.min {
		return &issue{path: []any{f.name}, code: tooSmall, limit: f.min, units: units}
	}
	if f.max > 0 && units > f.max {
		return &issue{path: []any{f.name}, code: tooBig, limit: f.max, units: units}
	}
	return nil
}

func pathText(path []any) string {
	parts := make([]string, 0, len(path))
	for _, p := range path {
		parts = append(parts, fmt.Sprint(p))
	}
	if len(parts) == 0 {
		return "arguments"
	}
	return strings.Join(parts, ".")
}

// line is an issue as one line of the refusal.
func (i issue) line() string {
	path := pathText(i.path)
	switch i.code {
	case invalidType:
		if i.input == nil {
			return fmt.Sprintf("%s is required (%s)", path, i.expected)
		}
		return fmt.Sprintf("%s must be %s, not %s", path, article(i.expected), describe(i.input))
	case invalidValue:
		values := make([]string, 0, len(i.values))
		for _, v := range i.values {
			values = append(values, strings.Trim(v, `"`))
		}
		return fmt.Sprintf("%s must be one of %s; got %s", path, strings.Join(values, "|"), compact(i.input))
	case tooSmall:
		return fmt.Sprintf("%s must have at least %d character%s", path, i.limit, plural(i.limit))
	case tooBig:
		return fmt.Sprintf("%s %s", path, overLimit(i.units, i.limit))
	}
	return i.message
}

func overLimit(units, limit int) string {
	return fmt.Sprintf("is %d characters over the %d-character limit (%d/%d)", units-limit, limit, units, limit)
}

func article(expected string) string {
	switch expected {
	case "int":
		return "an integer"
	case "array", "object":
		return "an " + expected
	}
	return "a " + expected
}

func describe(value json.RawMessage) string {
	v := bytes.TrimSpace(value)
	if len(v) == 0 {
		return "nothing"
	}
	switch v[0] {
	case 'n':
		return "null"
	case '[':
		return "an array"
	case '{':
		return "an object"
	case '"':
		return "a string"
	}
	return string(v)
}

func compact(value json.RawMessage) string {
	var out bytes.Buffer
	if json.Compact(&out, value) != nil {
		return string(value)
	}
	return out.String()
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// inputText is the refusal of a call whose arguments do not fit: one line naming the tool and
// the count, then one line for each issue.
func inputText(tool string, issues []issue) string {
	lines := []string{fmt.Sprintf("%s was not called: %d problem%s", tool, len(issues), plural(len(issues)))}
	for _, i := range issues {
		lines = append(lines, "- "+i.line())
	}
	return strings.Join(lines, "\n")
}

// schema is the JSON Schema of the fields: an object with each field's type, choices, length
// bounds and description, and the required fields.
func schema(fields []field) json.RawMessage {
	properties := map[string]any{}
	required := []string{}
	for _, f := range fields {
		p := map[string]any{}
		switch f.kind {
		case text:
			p["type"] = "string"
			if f.min > 0 {
				p["minLength"] = f.min
			}
			if f.max > 0 {
				p["maxLength"] = f.max
			}
		case texts:
			p["type"] = "array"
			p["items"] = map[string]any{"type": "string"}
		case integer:
			p["type"] = "integer"
		case boolean:
			p["type"] = "boolean"
		case choice:
			p["type"] = "string"
			p["enum"] = f.choices
		case expectsReply:
			p["enum"] = []any{false, "optional", "required"}
		}
		if f.description != "" {
			p["description"] = f.description
		}
		properties[f.name] = p
		if f.required {
			required = append(required, f.name)
		}
	}
	out := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		out["required"] = required
	}
	data, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return data
}
