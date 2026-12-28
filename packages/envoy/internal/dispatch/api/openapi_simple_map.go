package api

import (
	"math"
	"reflect"
	"unicode/utf8"

	"github.com/swaggest/jsonschema-go"
)

func openAPISimpleMap(schema *jsonschema.Schema) (map[string]any, error) {
	if simple, modelled := openAPISchemaObject(schema, 0); modelled {
		return simple, nil
	}
	return schema.ToSchemaOrBool().ToSimpleMap()
}

func openAPISchemaObject(s *jsonschema.Schema, depth int) (map[string]any, bool) {
	if s == nil || depth > openAPIMaxDepth {
		return nil, false
	}
	depth++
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
			converted, modelled := openAPISchemaOrBool(*value, depth)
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
			member, modelled := openAPISchemaOrBool(value, depth)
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
			member, modelled := openAPISchemaOrBool(value, depth)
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
			value, modelled := openAPIPlainValue(item, depth)
			ok = ok && modelled
			converted = append(converted, value)
		}
		simple[key] = converted
	}
	value := func(key string, held *any) {
		if held != nil {
			converted, modelled := openAPIPlainValue(*held, depth)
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
		items, modelled := openAPIItems(*s.Items, depth)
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
		converted, modelled := openAPIPlainValue(extra, depth)
		ok = ok && modelled
		simple[key] = converted
	}
	if !ok {
		return nil, false
	}
	return simple, true
}

func openAPISchemaOrBool(value jsonschema.SchemaOrBool, depth int) (any, bool) {
	switch {
	case value.TypeObject != nil:
		return openAPISchemaObject(value.TypeObject, depth)
	case value.TypeBoolean != nil:
		return *value.TypeBoolean, true
	}
	return nil, false
}

func openAPIItems(items jsonschema.Items, depth int) (any, bool) {
	var one any
	if items.SchemaOrBool != nil {
		converted, modelled := openAPISchemaOrBool(*items.SchemaOrBool, depth)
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
		converted, modelled := openAPISchemaOrBool(item, depth)
		if !modelled {
			return nil, false
		}
		list = append(list, converted)
	}
	return list, true
}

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

func openAPIPlainValue(value any, depth int) (any, bool) {
	if depth > openAPIMaxDepth {
		return nil, false
	}
	depth++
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
			converted, modelled := openAPIPlainValue(member, depth)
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
			converted, modelled := openAPIPlainValue(member, depth)
			if !modelled {
				return nil, false
			}
			copied = append(copied, converted)
		}
		return copied, true
	}
	return openAPIBasicValue(reflect.ValueOf(value), depth)
}

func openAPIBasicValue(v reflect.Value, depth int) (any, bool) {
	t := v.Type()
	if t.Implements(openAPIMarshalerType) || t.Implements(openAPITextMarshalerType) ||
		reflect.PointerTo(t).Implements(openAPIMarshalerType) || reflect.PointerTo(t).Implements(openAPITextMarshalerType) {
		return nil, false
	}
	switch t.Kind() {
	case reflect.String:
		return v.String(), utf8.ValidString(v.String())
	case reflect.Bool:
		return v.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(v.Uint()), true
	case reflect.Float64:
		return v.Float(), !math.IsInf(v.Float(), 0) && !math.IsNaN(v.Float())
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return nil, false
		}
		if v.IsNil() {
			return nil, true
		}
		copied := make([]any, 0, v.Len())
		for index := range v.Len() {
			converted, modelled := openAPIPlainValue(v.Index(index).Interface(), depth)
			if !modelled {
				return nil, false
			}
			copied = append(copied, converted)
		}
		return copied, true
	case reflect.Map:
		if t.Key() != openAPIStringType {
			return nil, false
		}
		if v.IsNil() {
			return nil, true
		}
		copied := make(map[string]any, v.Len())
		for key, member := range v.Seq2() {
			converted, modelled := openAPIPlainValue(member.Interface(), depth)
			if !modelled || !utf8.ValidString(key.String()) {
				return nil, false
			}
			copied[key.String()] = converted
		}
		return copied, true
	}
	return nil, false
}
