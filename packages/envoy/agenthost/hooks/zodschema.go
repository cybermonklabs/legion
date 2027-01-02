package hooks

import (
	"unicode/utf16"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

type zodField struct {
	Key      string
	Enum     []string
	Unknown  bool
	Optional bool
	Nullable bool
	Min      int
	Catch    bool
}

func parseZodObject(value any, fields []zodField) (kit.Object, error) {
	object, ok := value.(kit.Object)
	if !ok {
		return nil, &kit.ZodError{Issues: []kit.Object{kit.ZodInvalidType(nil, "object", kit.ZodTypeOf(value))}}
	}
	var issues []kit.Object
	out := kit.Object{}
	for _, field := range fields {
		got, present := object.Get(field.Key)
		if !present {
			got = kit.Undefined
		}
		path := kit.Path{field.Key}
		switch {
		case field.Unknown:
		case got == kit.Undefined && field.Optional:
		case got == nil && field.Nullable:
		case field.Enum != nil:
			text, isString := got.(string)
			if !isString || !contains(field.Enum, text) {
				if field.Catch {
					got = kit.Undefined
					break
				}
				issues = append(issues, kit.ZodInvalidValue(path, field.Enum))
			}
		default:
			text, isString := got.(string)
			if !isString {
				if field.Catch {
					got = kit.Undefined
					break
				}
				issues = append(issues, kit.ZodInvalidType(path, "string", kit.ZodTypeOf(got)))
			} else if len(utf16.Encode([]rune(text))) < field.Min {
				if field.Catch {
					got = kit.Undefined
					break
				}
				issues = append(issues, kit.ZodTooSmallString(path, field.Min))
			}
		}
		out = append(out, kit.Field{Key: field.Key, Value: got})
	}
	if len(issues) > 0 {
		return nil, &kit.ZodError{Issues: issues}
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

func optionalString(object kit.Object, key string) (string, bool) {
	value, _ := object.Get(key)
	text, ok := value.(string)
	return text, ok
}
