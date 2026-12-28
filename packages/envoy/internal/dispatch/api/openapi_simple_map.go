package api

import (
	"encoding/json"
	"math"
	"unicode/utf8"

	"github.com/swaggest/jsonschema-go"
)

// openAPISimpleMap is jsonschema-go's SchemaOrBool.ToSimpleMap for a schema object without its
// JSON round trip: it builds the map[string]any that encoding the schema and decoding the bytes
// into a map would give, member for member and Go type for Go type (an object is a
// map[string]any, an array a []any, a number a float64), so a reader that type-asserts a member
// reads what it read before. A schema this walk does not model (a dependencies member, a type or
// items union the encoder refuses, a member its extra properties also name, a string that is not
// UTF-8, a number JSON cannot hold) takes the round trip, so the map is the round trip's in every
// case; TestOpenAPISimpleMapIsTheRoundTrip holds the two to each other.
func openAPISimpleMap(schema *jsonschema.Schema) (map[string]any, error) {
	if simple, modelled := openAPISchemaObject(schema); modelled {
		return simple, nil
	}
	return schema.ToSchemaOrBool().ToSimpleMap()
}

func openAPISchemaObject(s *jsonschema.Schema) (map[string]any, bool) {
	simple := map[string]any{}
	ok := true
	text := func(key string, value *string) {
		if value != nil {
			if !utf8.ValidString(*value) {
				ok = false
			}
			simple[key] = *value
		}
	}
	flag := func(key string, value *bool) {
		if value != nil {
			simple[key] = *value
		}
	}
	number := func(key string, value *float64) {
		if value != nil {
			if math.IsInf(*value, 0) || math.IsNaN(*value) {
				ok = false
			}
			simple[key] = *value
		}
	}
	count := func(key string, value *int64) {
		if value != nil {
			simple[key] = float64(*value)
		}
	}
	least := func(key string, value int64) {
		if value != 0 {
			simple[key] = float64(value)
		}
	}
	nested := func(key string, value *jsonschema.SchemaOrBool) {
		if value != nil {
			converted, modelled := openAPISchemaOrBool(*value)
			ok = ok && modelled
			simple[key] = converted
		}
	}
	schemas := func(key string, values map[string]jsonschema.SchemaOrBool) {
		if len(values) == 0 {
			return
		}
		converted := make(map[string]any, len(values))
		for name, value := range values {
			if !utf8.ValidString(name) {
				ok = false
			}
			member, modelled := openAPISchemaOrBool(value)
			ok = ok && modelled
			converted[name] = member
		}
		simple[key] = converted
	}
	list := func(key string, values []jsonschema.SchemaOrBool) {
		if len(values) == 0 {
			return
		}
		converted := make([]any, 0, len(values))
		for _, value := range values {
			member, modelled := openAPISchemaOrBool(value)
			ok = ok && modelled
			converted = append(converted, member)
		}
		simple[key] = converted
	}
	values := func(key string, items []any) {
		if len(items) == 0 {
			return
		}
		converted := make([]any, 0, len(items))
		for _, item := range items {
			value, modelled := openAPIPlainValue(item)
			ok = ok && modelled
			converted = append(converted, value)
		}
		simple[key] = converted
	}
	value := func(key string, held *any) {
		if held != nil {
			converted, modelled := openAPIPlainValue(*held)
			ok = ok && modelled
			simple[key] = converted
		}
	}

	text("$id", s.ID)
	text("$schema", s.Schema)
	text("$ref", s.Ref)
	text("$comment", s.Comment)
	text("title", s.Title)
	text("description", s.Description)
	value("default", s.Default)
	flag("readOnly", s.ReadOnly)
	flag("writeOnly", s.WriteOnly)
	flag("deprecated", s.Deprecated)
	values("examples", s.Examples)
	number("multipleOf", s.MultipleOf)
	number("maximum", s.Maximum)
	number("exclusiveMaximum", s.ExclusiveMaximum)
	number("minimum", s.Minimum)
	number("exclusiveMinimum", s.ExclusiveMinimum)
	count("maxLength", s.MaxLength)
	least("minLength", s.MinLength)
	text("pattern", s.Pattern)
	nested("additionalItems", s.AdditionalItems)
	if s.Items != nil {
		items, modelled := openAPIItems(*s.Items)
		ok = ok && modelled
		simple["items"] = items
	}
	count("maxItems", s.MaxItems)
	least("minItems", s.MinItems)
	flag("uniqueItems", s.UniqueItems)
	nested("contains", s.Contains)
	count("maxProperties", s.MaxProperties)
	least("minProperties", s.MinProperties)
	if len(s.Required) > 0 {
		required := make([]any, 0, len(s.Required))
		for _, name := range s.Required {
			if !utf8.ValidString(name) {
				ok = false
			}
			required = append(required, name)
		}
		simple["required"] = required
	}
	nested("additionalProperties", s.AdditionalProperties)
	schemas("definitions", s.Definitions)
	schemas("properties", s.Properties)
	schemas("patternProperties", s.PatternProperties)
	if len(s.Dependencies) > 0 {
		ok = false
	}
	nested("propertyNames", s.PropertyNames)
	value("const", s.Const)
	values("enum", s.Enum)
	if s.Type != nil {
		types, modelled := openAPIType(*s.Type)
		ok = ok && modelled
		simple["type"] = types
	}
	text("format", s.Format)
	text("contentMediaType", s.ContentMediaType)
	text("contentEncoding", s.ContentEncoding)
	nested("if", s.If)
	nested("then", s.Then)
	nested("else", s.Else)
	list("allOf", s.AllOf)
	list("anyOf", s.AnyOf)
	list("oneOf", s.OneOf)
	nested("not", s.Not)
	for key, extra := range s.ExtraProperties {
		if _, named := simple[key]; named || !utf8.ValidString(key) {
			return nil, false
		}
		converted, modelled := openAPIPlainValue(extra)
		ok = ok && modelled
		simple[key] = converted
	}
	if !ok {
		return nil, false
	}
	return simple, true
}

// openAPISchemaOrBool is what encoding a jsonschema.SchemaOrBool and decoding it into an any
// gives: the schema object's map, or the boolean.
func openAPISchemaOrBool(value jsonschema.SchemaOrBool) (any, bool) {
	switch {
	case value.TypeObject != nil:
		return openAPISchemaObject(value.TypeObject)
	case value.TypeBoolean != nil:
		return *value.TypeBoolean, true
	}
	return nil, false
}

// openAPIItems follows jsonschema.Items.MarshalJSON, a union of its schema and its schema list
// where an empty schema object counts as absent; a schema beside a list does not encode.
func openAPIItems(items jsonschema.Items) (any, bool) {
	var one any
	if items.SchemaOrBool != nil {
		converted, modelled := openAPISchemaOrBool(*items.SchemaOrBool)
		if !modelled {
			return nil, false
		}
		if object, isObject := converted.(map[string]any); !isObject || len(object) > 0 {
			one = converted
		}
	}
	if items.SchemaArray == nil {
		if one == nil {
			return map[string]any{}, true
		}
		return one, true
	}
	if one != nil {
		return nil, false
	}
	list := make([]any, 0, len(items.SchemaArray))
	for _, item := range items.SchemaArray {
		converted, modelled := openAPISchemaOrBool(item)
		if !modelled {
			return nil, false
		}
		list = append(list, converted)
	}
	return list, true
}

// openAPIType follows jsonschema.Type.MarshalJSON: one type is its name, a list of types an array
// of names, and neither an empty object.
func openAPIType(types jsonschema.Type) (any, bool) {
	switch {
	case types.SimpleTypes != nil && types.SliceOfSimpleTypeValues != nil:
		return nil, false
	case types.SimpleTypes != nil:
		return string(*types.SimpleTypes), openAPIKnownType(*types.SimpleTypes)
	case types.SliceOfSimpleTypeValues != nil:
		names := make([]any, 0, len(types.SliceOfSimpleTypeValues))
		for _, name := range types.SliceOfSimpleTypeValues {
			if !openAPIKnownType(name) {
				return nil, false
			}
			names = append(names, string(name))
		}
		return names, true
	}
	return map[string]any{}, true
}

func openAPIKnownType(name jsonschema.SimpleType) bool {
	switch name {
	case jsonschema.Array, jsonschema.Boolean, jsonschema.Integer, jsonschema.Null,
		jsonschema.Number, jsonschema.Object, jsonschema.String:
		return true
	}
	return false
}

// openAPIPlainValue is what encoding a value and decoding it into an any gives. A value already
// of that form is copied as it stands; any other Go value takes the round trip on its own.
func openAPIPlainValue(value any) (any, bool) {
	switch value := value.(type) {
	case nil:
		return nil, true
	case string:
		return value, utf8.ValidString(value)
	case bool:
		return value, true
	case float64:
		return value, !math.IsInf(value, 0) && !math.IsNaN(value)
	case map[string]any:
		if value == nil {
			return nil, true
		}
		copied := make(map[string]any, len(value))
		for key, member := range value {
			converted, modelled := openAPIPlainValue(member)
			if !modelled || !utf8.ValidString(key) {
				return nil, false
			}
			copied[key] = converted
		}
		return copied, true
	case []any:
		if value == nil {
			return nil, true
		}
		copied := make([]any, 0, len(value))
		for _, member := range value {
			converted, modelled := openAPIPlainValue(member)
			if !modelled {
				return nil, false
			}
			copied = append(copied, converted)
		}
		return copied, true
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil, false
	}
	return decoded, true
}
