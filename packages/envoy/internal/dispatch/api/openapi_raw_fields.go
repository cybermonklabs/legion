package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (e *openAPIEmitter) rawFieldKey(p jsonschema.InterceptPropParams) (bool, rawFieldKeyOf) {
	if p.ParentSchema == nil || p.ParentSchema.ReflectType == nil {
		return false, rawFieldKeyOf{}
	}
	carrier := openAPIStructOf(p.ParentSchema.ReflectType)
	if carrier == nil {
		return false, rawFieldKeyOf{}
	}
	key, named, err := rawFieldMatch(carrier, p.Name, p.Field, rawFieldSchemas)
	if err != nil {
		e.fail("%v", err)
		return false, rawFieldKeyOf{}
	}
	return named, key
}

func rawFieldMatch(carrier reflect.Type, name string, field reflect.StructField, rows map[rawFieldKeyOf]rawField) (rawFieldKeyOf, bool, error) {
	var matched []rawFieldKeyOf
	for key, walked := range openAPIObjectFields(carrier) {
		if key.Field == name && walked.Name == field.Name && walked.Type == field.Type &&
			walked.Tag == field.Tag && slices.Equal(walked.Index, field.Index) &&
			!slices.Contains(matched, key) {
			matched = append(matched, key)
		}
	}
	switch len(matched) {
	case 0:
		return rawFieldKeyOf{}, false, nil
	case 1:
		_, named := rows[matched[0]]
		return matched[0], named, nil
	}
	for _, key := range matched {
		if _, named := rows[key]; named {
			return rawFieldKeyOf{}, false, fmt.Errorf("%s's property %s is declared alike by %v, and "+
				"the rawFieldSchemas row of %v cannot be told to its field: rename one of the fields "+
				"or give one another json name", carrier, name, matched, key)
		}
	}
	return rawFieldKeyOf{}, false, nil
}

func (e *openAPIEmitter) resolveRawFields(routes []core.ApiRoute) error {
	declarers := openAPIDeclarersOf(routes)
	keys := openAPISortedRawFieldKeys()
	for _, pass := range []bool{false, true} {
		for _, key := range keys {
			row := rawFieldSchemas[key]
			if (row.GoType != nil) != pass || !declarers[key.Owner] {
				continue
			}
			schema := row.Fragment
			if row.GoType != nil {
				reflected, err := e.schema(row.GoType)
				if err != nil {
					return fmt.Errorf("rawFieldSchemas row %s: %w", key, err)
				}
				schema = reflected
			}
			if len(schema) == 0 {
				return fmt.Errorf("rawFieldSchemas row %s names neither a Go type nor a schema", key)
			}
			if row.Nullable {
				schema = routing.NullableSchema(schema)
			}
			if row.MapValues {
				schema = map[string]any{"type": "object", "additionalProperties": schema}
			}
			e.rawFragments[key] = schema
		}
	}
	return nil
}

func openAPIDeclarersOf(routes []core.ApiRoute) map[reflect.Type]bool {
	reached := map[reflect.Type]bool{}
	for _, route := range routes {
		shape := route.ShapeForAPI()
		for _, value := range slices.Concat([]any{shape.Request, shape.Response, shape.Advice}, shape.OtherAdvice, openAPIUnionArms(route)) {
			if value != nil {
				openAPIReach(reflect.TypeOf(value), reached, nil)
			}
		}
		for _, answer := range slices.Concat(shape.Also, route.RichRefusals(shape)) {
			for _, carried := range slices.Concat([]any{answer.Body, answer.Advice}, answer.OtherAdvice) {
				if carried != nil {
					openAPIReach(reflect.TypeOf(carried), reached, nil)
				}
			}
		}
	}
	declarers := map[reflect.Type]bool{}
	for object := range reached {
		for key := range openAPIObjectFields(object) {
			declarers[key.Owner] = true
		}
	}
	return declarers
}

func openAPISortedRawFieldKeys() []rawFieldKeyOf {
	keys := make([]rawFieldKeyOf, 0, len(rawFieldSchemas))
	for key := range rawFieldSchemas {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b rawFieldKeyOf) int {
		if owner := strings.Compare(a.Owner.String(), b.Owner.String()); owner != 0 {
			return owner
		}
		return strings.Compare(a.Field, b.Field)
	})
	return keys
}

func openAPIApplyFragment(target *jsonschema.Schema, fragment map[string]any) error {
	encoded, err := json.Marshal(fragment)
	if err != nil {
		return fmt.Errorf("encode a json.RawMessage field's schema: %w", err)
	}
	var written jsonschema.Schema
	if err := json.Unmarshal(encoded, &written); err != nil {
		return fmt.Errorf("read a json.RawMessage field's schema: %w", err)
	}
	*target = written
	return nil
}
