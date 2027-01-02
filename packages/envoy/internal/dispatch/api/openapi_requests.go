package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/swaggest/jsonschema-go"
	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (e *openAPIEmitter) parameters(
	route core.ApiRoute,
	shape core.RouteShape,
) ([]openapi31.ParameterOrReference, error) {
	stated := routing.PathParameters(route.Pattern)
	if route.Decoded() {
		query, err := core.CompileV2Query(route.Query)
		if err != nil {
			return nil, err
		}
		stated = append(stated, routing.QueryParameters(query, route.List)...)
	}
	parameters, err := openAPIParameters(stated)
	if err != nil {
		return nil, err
	}
	if !route.Decoded() && shape.Params != nil {
		query, err := e.queryParameters(shape.Params)
		if err != nil {
			return nil, err
		}
		parameters = append(parameters, query...)
	}
	if route.Version == core.ApiV2 && usecases.KeyedMethod(route) {
		keyed, err := openAPIParameters(routing.KeyedWriteParameters(route.RequiresRequestKey))
		if err != nil {
			return nil, err
		}
		parameters = append(parameters, keyed...)
	}
	if route.NoSession {
		return parameters, nil
	}
	session, err := openAPIParameters([]*huma.Param{routing.SessionParameter()})
	return append(parameters, session...), err
}

func openAPIParameters(stated []*huma.Param) ([]openapi31.ParameterOrReference, error) {
	parameters := make([]openapi31.ParameterOrReference, 0, len(stated))
	for _, param := range stated {
		encoded, err := json.Marshal(param.Schema)
		if err != nil {
			return nil, fmt.Errorf("render the schema of the parameter %s: %w", param.Name, err)
		}
		parameter := &openapi31.Parameter{Name: param.Name, In: openapi31.ParameterIn(param.In)}
		if err := json.Unmarshal(encoded, &parameter.Schema); err != nil {
			return nil, fmt.Errorf("read the schema of the parameter %s: %w", param.Name, err)
		}
		if param.Description != "" {
			parameter.WithDescription(param.Description)
		}
		if param.Required {
			parameter.WithRequired(true)
		}
		for name, value := range param.Extensions {
			parameter.WithMapOfAnythingItem(name, value)
		}
		parameters = append(parameters, openapi31.ParameterOrReference{Parameter: parameter})
	}
	return parameters, nil
}

func (e *openAPIEmitter) queryParameters(params any) ([]openapi31.ParameterOrReference, error) {
	structure := reflect.TypeOf(params)
	if structure.Kind() != reflect.Struct {
		return nil, fmt.Errorf("query parameters of %T are not a struct", params)
	}
	parameters := make([]openapi31.ParameterOrReference, 0, structure.NumField())
	for index := range structure.NumField() {
		field := structure.Field(index)
		key, tagged := field.Tag.Lookup("query")
		if !tagged {
			return nil, fmt.Errorf("%s.%s carries no query tag", structure.Name(), field.Name)
		}
		if _, tagged := field.Tag.Lookup("closedset"); tagged {
			return nil, fmt.Errorf("%s.%s carries a closedset tag, which the decoder of an /api/v1 query does not read: list its values in an enum tag", structure.Name(), field.Name)
		}
		reflected, err := e.reflector.Reflect(reflect.New(field.Type).Interface(), jsonschema.InlineRefs)
		if err != nil {
			return nil, fmt.Errorf("reflect %s.%s: %w", structure.Name(), field.Name, err)
		}
		reflected.RemoveType(jsonschema.Null)
		if values, tagged := field.Tag.Lookup("enum"); tagged {
			for _, value := range strings.Split(values, ",") {
				reflected.Enum = append(reflected.Enum, value)
			}
			if err := openAPIEnumOntoItems(&reflected, field); err != nil {
				return nil, fmt.Errorf("%s.%s: %w", structure.Name(), field.Name, err)
			}
		}
		schema, err := reflected.ToSchemaOrBool().ToSimpleMap()
		if err != nil {
			return nil, fmt.Errorf("render the schema of %s.%s: %w", structure.Name(), field.Name, err)
		}
		for _, tag := range []struct{ name, keyword string }{
			{"min", "minimum"}, {"max", "maximum"}, {"default", "default"},
		} {
			raw, tagged := field.Tag.Lookup(tag.name)
			if !tagged {
				continue
			}
			number, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || (field.Type.Kind() != reflect.Int && field.Type.Kind() != reflect.Int64) {
				return nil, fmt.Errorf("%s.%s: %s:%q requires an integer field and value", structure.Name(), field.Name, tag.name, raw)
			}
			schema[tag.keyword] = number
		}
		parameter := &openapi31.Parameter{
			Name:   key,
			In:     openapi31.ParameterInQuery,
			Schema: schema,
		}
		if field.Tag.Get("required") == "true" {
			parameter.WithRequired(true)
		}
		parameters = append(parameters, openapi31.ParameterOrReference{Parameter: parameter})
	}
	return parameters, nil
}

func (e *openAPIEmitter) requestBody(shape core.RouteShape, name string, writesContent bool) (*openapi31.RequestBody, error) {
	if !shape.HasRequestBody() {
		return nil, fmt.Errorf("%s has no body to leave out: OptionalRequest is read only for a "+
			"row with a Request, a Multipart or an OpaqueRequest", name)
	}
	body := &openapi31.RequestBody{Content: map[string]openapi31.MediaType{}}
	if shape.OpaqueRequest != "" {
		if shape.Request != nil {
			return nil, fmt.Errorf("%s names both a request type and OpaqueRequest", name)
		}
		body.WithDescription(shape.OpaqueRequest)
		body.Content["application/json"] = openapi31.MediaType{
			Schema: map[string]any{"type": "object", "additionalProperties": map[string]any{}},
		}
		return body, nil
	}
	if shape.Request != nil {
		schema, err := e.schema(shape.Request)
		if err != nil {
			return nil, err
		}
		body.Content["application/json"] = openapi31.MediaType{Schema: schema}
	}
	if shape.Multipart {
		body.Content["multipart/form-data"] = openapi31.MediaType{Schema: routing.MultipartSchema(writesContent)}
	}
	if !shape.OptionalRequest {
		body.WithRequired(true)
	}
	return body, nil
}

func (e *openAPIEmitter) unionBody(route core.ApiRoute) (*openapi31.RequestBody, error) {
	arms, mapping, err := e.unionArms(route.Body.Arms)
	if err != nil {
		return nil, err
	}
	union := routing.UnionBody(route.Body, route.Pattern, arms, mapping)
	body := &openapi31.RequestBody{Content: map[string]openapi31.MediaType{"application/json": {Schema: union}}}
	if !route.Body.Optional {
		body.WithRequired(true)
	}
	return body, nil
}

func (e *openAPIEmitter) unionArms(byValue map[string]reflect.Type) ([]routing.UnionArm, map[string]any, error) {
	return routing.GroupArms(slices.Sorted(maps.Keys(byValue)),
		func(value string) reflect.Type { return byValue[value] },
		func(value string) (map[string]any, error) { return e.schema(reflect.Zero(byValue[value]).Interface()) })
}

func (e *openAPIEmitter) writeItemUnions() error {
	schemas := e.reflector.SpecEns().ComponentsEns().Schemas
	for _, goType := range itemUnionTypes() {
		name := documentSchemaName(goType)
		own, declared := schemas[name]
		if !declared || e.schemaOwners[name] != goType {
			continue
		}
		union := itemUnions[goType]
		if properties, _ := own["properties"].(map[string]any); properties[union.Key] == nil {
			return fmt.Errorf("itemUnions keys %s by %s, which is no member of it", routing.GoTypeName(goType), union.Key)
		}
		arms, mapping, err := e.unionArms(union.Arms)
		if err != nil {
			return fmt.Errorf("%s: %w", routing.GoTypeName(goType), err)
		}
		own["oneOf"] = routing.KeyedMembers(arms, union.Key)
		own["x-discriminator"] = map[string]any{"propertyName": union.Key, "mapping": mapping}
	}
	return nil
}

func itemUnionTypes() []reflect.Type {
	types := slices.Collect(maps.Keys(itemUnions))
	slices.SortFunc(types, func(left, right reflect.Type) int {
		return strings.Compare(documentSchemaName(left), documentSchemaName(right))
	})
	return types
}
