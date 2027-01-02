package hook

import (
	"unicode/utf16"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

// zodField is one key of a zod object schema of string, enum or unknown fields.
type zodField struct {
	Key      string
	Enum     []string
	Unknown  bool
	Optional bool
	Nullable bool
	Min      int
	Catch    bool
}

// parseZodObject checks value against fields as zod v4 does: one issue per bad field, in schema
// order, or one invalid_type issue when value is not an object. The object it gives holds the
// schema's keys only; a field that is absent, or caught, holds hookkit.Undefined.
func parseZodObject(value any, fields []zodField) (hookkit.Object, error) {
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, &hookkit.ZodError{Issues: []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(value))}}
	}
	var issues []hookkit.Object
	out := hookkit.Object{}
	for _, field := range fields {
		got, present := object.Get(field.Key)
		if !present {
			got = hookkit.Undefined
		}
		path := hookkit.Path{field.Key}
		switch {
		case field.Unknown:
		case got == hookkit.Undefined && field.Optional:
		case got == nil && field.Nullable:
		case field.Enum != nil:
			text, isString := got.(string)
			if !isString || !contains(field.Enum, text) {
				if field.Catch {
					got = hookkit.Undefined
					break
				}
				issues = append(issues, hookkit.ZodInvalidValue(path, field.Enum))
			}
		default:
			text, isString := got.(string)
			if !isString {
				if field.Catch {
					got = hookkit.Undefined
					break
				}
				issues = append(issues, hookkit.ZodInvalidType(path, "string", hookkit.ZodTypeOf(got)))
			} else if len(utf16.Encode([]rune(text))) < field.Min {
				if field.Catch {
					got = hookkit.Undefined
					break
				}
				issues = append(issues, hookkit.ZodTooSmallString(path, field.Min))
			}
		}
		out = append(out, hookkit.Field{Key: field.Key, Value: got})
	}
	if len(issues) > 0 {
		return nil, &hookkit.ZodError{Issues: issues}
	}
	return out, nil
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// optionalString is a parsed optional string field: its text, and whether it is set.
func optionalString(object hookkit.Object, key string) (string, bool) {
	value, _ := object.Get(key)
	text, ok := value.(string)
	return text, ok
}
