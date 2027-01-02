package api

import (
	"iter"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func openAPIRequestBodyTypes(routes []core.ApiRoute) (map[reflect.Type]bool, []reflect.Type) {
	request, response := map[reflect.Type]bool{}, map[reflect.Type]bool{}
	var bodies []reflect.Type
	reach := func(value any, into map[reflect.Type]bool, carried *[]reflect.Type) {
		if value != nil {
			openAPIReach(reflect.TypeOf(value), into, carried)
		}
	}
	routes = slices.Clone(routes)
	slices.SortFunc(routes, func(left, right core.ApiRoute) int {
		return strings.Compare(left.Method+" "+left.Pattern, right.Method+" "+right.Pattern)
	})
	for _, route := range routes {
		shape := route.ShapeForAPI()
		for _, body := range slices.Concat([]any{shape.Request}, openAPIUnionArms(route)) {
			if body != nil {
				bodies = append(bodies, reflect.TypeOf(body))
				reach(body, request, &bodies)
			}
		}
		reach(shape.Response, response, nil)
		for _, advice := range slices.Concat([]any{shape.Advice}, shape.OtherAdvice) {
			reach(advice, response, nil)
		}
		for _, answer := range slices.Concat(shape.Also, route.RichRefusals(shape)) {
			for _, carried := range slices.Concat([]any{answer.Body, answer.Advice}, answer.OtherAdvice) {
				reach(carried, response, nil)
			}
		}

	}
	openAPIReach(reflect.TypeFor[refusalform.ErrorBody](), response, nil)
	openAPIReach(reflect.TypeFor[dispatchwire.Problem](), response, nil)

	var bothDirections []reflect.Type
	for _, body := range bodies {
		if response[body] && !slices.Contains(bothDirections, body) {
			bothDirections = append(bothDirections, body)
		}
	}
	for answered := range response {
		delete(request, answered)
	}
	return request, bothDirections
}

func openAPIUnionArms(route core.ApiRoute) []any {
	if !route.Decoded() || (route.Body.Kind != routing.BodyStateUnion && route.Body.Kind != routing.BodyKindUnion) {
		return nil
	}
	arms := make([]any, 0, len(route.Body.Arms))
	for _, value := range slices.Sorted(maps.Keys(route.Body.Arms)) {
		arms = append(arms, reflect.Zero(route.Body.Arms[value]).Interface())
	}
	return arms
}

func openAPIReach(t reflect.Type, into map[reflect.Type]bool, carried *[]reflect.Type) {
	t = openAPIStructOf(t)
	if t == nil || into[t] {
		return
	}
	into[t] = true
	openAPIReachFields(t, into, carried)
	if union, named := itemUnions[t]; named {
		for _, value := range slices.Sorted(maps.Keys(union.Arms)) {
			arm := union.Arms[value]
			if carried != nil {
				*carried = append(*carried, arm)
			}
			openAPIReach(arm, into, carried)
		}
	}
}

var typesReached sync.Map

func typesReachedFrom(body reflect.Type) map[reflect.Type]bool {
	if known, held := typesReached.Load(body); held {
		return known.(map[reflect.Type]bool)
	}
	reached := map[reflect.Type]bool{}
	openAPIReach(body, reached, nil)
	typesReached.Store(body, reached)
	return reached
}

func openAPIReachFields(t reflect.Type, into map[reflect.Type]bool, carried *[]reflect.Type) {
	for key, field := range openAPIObjectFields(t) {
		if row, named := rawFieldSchemas[key]; named && row.GoType != nil {
			held := reflect.TypeOf(row.GoType)
			if carried != nil {
				*carried = append(*carried, held)
			}
			openAPIReach(held, into, carried)
			continue
		}
		openAPIReach(field.Type, into, carried)
	}
}

func openAPIObjectFields(t reflect.Type) iter.Seq2[rawFieldKeyOf, reflect.StructField] {
	return func(yield func(rawFieldKeyOf, reflect.StructField) bool) {
		openAPIYieldObjectFields(t, yield)
	}
}

func openAPIYieldObjectFields(t reflect.Type, yield func(rawFieldKeyOf, reflect.StructField) bool) bool {
	for index := range t.NumField() {
		field := t.Field(index)
		if field.PkgPath != "" && !field.Anonymous {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" || field.Tag.Get("jsonschema") == "-" {
			continue
		}
		if field.Anonymous && name == "" {
			if embedded := openAPIStructOf(field.Type); embedded != nil {
				if !openAPIYieldObjectFields(embedded, yield) {
					return false
				}
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		if !yield(rawFieldKeyOf{Owner: t, Field: name}, field) {
			return false
		}
	}
	return true
}

func openAPIStructOf(t reflect.Type) reflect.Type {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice ||
		t.Kind() == reflect.Array || t.Kind() == reflect.Map) {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	return t
}
