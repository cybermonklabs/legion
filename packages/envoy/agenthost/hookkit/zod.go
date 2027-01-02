package hookkit

import (
	"encoding/json"
	"strings"
)

// ZodError is a failed zod v4 parse: its text is JSON.stringify(issues, null, 2), as zod v4 gives it.
type ZodError struct {
	Issues []Object
}

func (e *ZodError) Error() string {
	issues := make([]any, len(e.Issues))
	for i, issue := range e.Issues {
		issues[i] = issue
	}
	return Stringify(issues, "  ")
}

// Name is the error's class name, as a crash prints it before the message.
func (e *ZodError) Name() string { return "ZodError" }

// Path is a zod issue path: each element a string key or an int index.
type Path []any

func (p Path) value() []any {
	if p == nil {
		return []any{}
	}
	return p
}

// ZodReceived is the name zod v4 gives the type of a value in "received ...": "undefined" for an
// absent value (nil json.RawMessage), then null, array, object, string, number or boolean.
func ZodReceived(raw json.RawMessage) string {
	if raw == nil {
		return "undefined"
	}
	value, err := DecodeJS(raw)
	if err != nil {
		return "undefined"
	}
	return ZodTypeOf(value)
}

// ZodTypeOf is the name zod v4 gives the type of a decoded value (hookkit.DecodeJS), Undefined
// included.
func ZodTypeOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case []any:
		return "array"
	case Object:
		return "object"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	default:
		return "undefined"
	}
}

// ZodInvalidType is zod v4's invalid_type issue; received is ZodTypeOf or ZodReceived of the value.
func ZodInvalidType(path Path, expected, received string) Object {
	return Object{
		{"expected", expected},
		{"code", "invalid_type"},
		{"path", path.value()},
		{"message", "Invalid input: expected " + expected + ", received " + received},
	}
}

// ZodTooSmallString is zod v4's too_small issue of string().min(minimum).
func ZodTooSmallString(path Path, minimum int) Object {
	return Object{
		{"origin", "string"},
		{"code", "too_small"},
		{"minimum", minimum},
		{"inclusive", true},
		{"path", path.value()},
		{"message", "Too small: expected string to have >=" + itoa(minimum) + " characters"},
	}
}

// ZodInvalidValue is zod v4's invalid_value issue of an enum.
func ZodInvalidValue(path Path, values []string) Object {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = QuoteJS(value)
	}
	return Object{
		{"code", "invalid_value"},
		{"values", values},
		{"path", path.value()},
		{"message", "Invalid option: expected one of " + strings.Join(quoted, "|")},
	}
}

func itoa(n int) string { return FormatJSNumber(float64(n)) }

// ZodObject reads raw as the object a zod object schema parses: when raw is not an object, the
// error holds the one invalid_type issue zod gives for the whole input.
func ZodObject(raw json.RawMessage) (Object, *ZodError) {
	value, err := DecodeJS(raw)
	if object, ok := value.(Object); err == nil && ok {
		return object, nil
	}
	return nil, &ZodError{Issues: []Object{ZodInvalidType(nil, "object", ZodReceived(raw))}}
}

// Raw is the JSON of the property key, or nil when the object lacks it.
func (o Object) Raw(key string) json.RawMessage {
	value, ok := o.Get(key)
	if !ok {
		return nil
	}
	return json.RawMessage(Stringify(value, ""))
}
