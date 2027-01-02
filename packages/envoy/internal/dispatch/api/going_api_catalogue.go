package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const goingAPIVersionPrefix = "/api/v2/"

// BuildGoingAPI is the command bar's catalogue of the /api/v2 rows of package api's own route
// table, as `envoy-dispatch` serves them. A caller outside a request builds it to read what the
// bar may do.
func BuildGoingAPI() (goingapi.Catalogue, error) {
	return buildGoingAPI(requestkit.ServedAt(core.ApiV2, (&server{Server: &core.Server{}}).routes()))
}

func buildGoingAPI(served []core.ApiRoute) (goingapi.Catalogue, error) {
	emitter, spec, err := openAPIDocumentFor(core.ApiV2, served)
	if err != nil {
		return goingapi.Catalogue{}, fmt.Errorf("emit the /api/v2 document the catalogue reads: %w", err)
	}
	definitions, err := goingAPIDefinitions(spec)
	if err != nil {
		return goingapi.Catalogue{}, err
	}
	schemas, err := goingapi.New(nil, nil, definitions)
	if err != nil {
		return goingapi.Catalogue{}, err
	}
	var operations []goingapi.Operation
	var left []goingapi.LeftOut
	for _, route := range served {
		name := route.Method + " " + route.Pattern
		if reason := goingAPILeftOut(route); reason != "" {
			left = append(left, goingapi.LeftOut{Name: name, Reason: reason})
			continue
		}
		emitted, found := goingAPIOperation(spec, route)
		if !found {
			return goingapi.Catalogue{}, fmt.Errorf("%s is served and the /api/v2 document holds no operation for it", name)
		}
		built, leftOut, err := goingAPIOperations(emitter, schemas, route, emitted)
		if err != nil {
			return goingapi.Catalogue{}, fmt.Errorf("%s: %w", name, err)
		}
		operations = append(operations, built...)
		left = append(left, leftOut...)
	}
	return goingapi.New(operations, left, definitions)
}

type goingAPITable struct {
	registries core.RouteRegistries
	routes     int
}

var goingAPIs sync.Map

func goingAPIOf(registries core.RouteRegistries, v2Routes []core.ApiRoute) (goingapi.Catalogue, error) {
	built, _ := goingAPIs.LoadOrStore(goingAPITable{registries: registries, routes: len(v2Routes)},
		sync.OnceValues(func() (goingapi.Catalogue, error) { return buildGoingAPI(v2Routes) }))
	return built.(func() (goingapi.Catalogue, error))()
}

func registerGoingAPI(s *server, v2Routes []core.ApiRoute) {
	catalogue, err := goingAPIOf(s.Registries(), v2Routes)
	if err != nil {
		panic("api.Register: the route table holds a row the command bar's catalogue cannot hold: " + err.Error())
	}
	s.GoingAPI, s.GoingMounts = catalogue, catalogue.Mounts()
}

func goingAPIDefinitions(spec *openapi31.Spec) (map[string]json.RawMessage, error) {
	var schemas map[string]map[string]any
	if spec.Components != nil {
		schemas = spec.Components.Schemas
	} else if components, held := spec.MapOfAnything["components"].(map[string]any); held {
		schemas, _ = components["schemas"].(map[string]map[string]any)
	}
	if len(schemas) == 0 {
		return nil, fmt.Errorf("the /api/v2 document holds no component schema, so no body that names one could be checked")
	}
	definitions := make(map[string]json.RawMessage, len(schemas))
	for name, schema := range schemas {
		raw, err := json.Marshal(schema)
		if err != nil {
			return nil, fmt.Errorf("the schema %s the catalogue names: %w", name, err)
		}
		definitions[name] = raw
	}
	return definitions, nil
}

func goingAPIOperation(spec *openapi31.Spec, route core.ApiRoute) (*openapi31.Operation, bool) {
	if spec.Paths == nil {
		return nil, false
	}
	item, held := spec.Paths.MapOfPathItemValues[route.Pattern]
	if !held {
		return nil, false
	}
	var operation *openapi31.Operation
	switch route.Method {
	case http.MethodGet:
		operation = item.Get
	case http.MethodPut:
		operation = item.Put
	case http.MethodPost:
		operation = item.Post
	case http.MethodDelete:
		operation = item.Delete
	case http.MethodPatch:
		operation = item.Patch
	}
	return operation, operation != nil
}

func goingAPILeftOut(route core.ApiRoute) string {
	facts := core.CallerKindFactsOf(route.Caller.Kind)
	switch {
	case route.Going.LeftOut != "":
		return route.Going.LeftOut
	case !facts.PersonsOwnSignIn:
		return "a person's own sign-in cannot call it: it is for " + requestkit.CallerKindName(route.Caller.Kind)
	case route.CreatesCredential:
		return "it makes a credential"
	case route.AnswerHoldsSecret:
		return "its answer holds a secret"
	case route.Kind == core.KindStreamForAPI:
		return "it answers a stream of frames, which has no end for the bar to read"
	case route.Body.Kind == core.BodyBytes || route.ShapeForAPI().Multipart && route.ShapeForAPI().Request == nil:
		return "it takes a file, which the bar does not send"
	}
	return ""
}

func goingAPIOperations(
	emitter *openAPIEmitter,
	schemas goingapi.Catalogue,
	route core.ApiRoute,
	emitted *openapi31.Operation,
) ([]goingapi.Operation, []goingapi.LeftOut, error) {
	name := route.Method + " " + route.Pattern
	query, err := goingAPIQuery(emitted)
	if err != nil {
		return nil, nil, err
	}
	answer, err := goingAPIAnswer(route, emitted)
	if err != nil {
		return nil, nil, err
	}
	shared := goingapi.Operation{
		Name:          name,
		Method:        route.Method,
		Pattern:       route.Pattern,
		Description:   route.Description,
		Group:         goingAPIGroup(route.Pattern),
		Query:         query,
		BodyRequired:  emitted.RequestBody != nil && emitted.RequestBody.RequestBody != nil && emitted.RequestBody.RequestBody.Required != nil && *emitted.RequestBody.RequestBody.Required,
		Keyed:         usecases.KeyedMethod(route) && !route.AnswerHoldsSecret && route.KeyedFor == nil,
		Picks:         route.Going.Picks,
		Computes:      route.Kind == core.KindComputation,
		QueryDefaults: route.Going.QueryDefaults,
		Own:           goingAPIOwn(route),
		Auto:          route.Going.Auto,
		Kept:          route.Going.Kept,
		Undo:          goingAPIUndo(route.Going.Undo),
		Since:         goingAPISince(route.Going.Since),
		Answer:        answer,
		Records:       goingAPIRecords(route.Going.Records),
		Prefix:        route.Going.Prefix,
		Fills:         route.Going.Fills,
		Choices:       route.Going.Choices,
		People:        route.Going.People,
		Label:         route.Going.Label,
		Content:       route.Going.Content,
		Of:            goingAPIServed(route.Going.Of),
		After:         route.Going.After,
		Noun:          route.Going.Noun,
		Row:           route.Going.Row,
		Heading:       route.Going.Heading,
		Count:         route.Going.Count,
		Words:         route.Going.Words,
		Example:       route.Going.Example,
		Lead:          route.Going.Lead,
		Same:          goingAPIName(route.Going.Same),
		Beyond:        route.Going.Beyond,
		Edits:         route.Going.Edits,
		Evented:       route.Going.Evented,
		Outside:       route.Going.Outside,
		Copied:        goingAPICopied(route.Going.Copied),
		Leaves:        route.Going.Leaves,
		Unfilled:      route.Going.Unfilled,
		New:           route.Going.New,
	}
	if shared.Leaves != goingapi.LeavesNothing && shared.Undo.Made() {
		return nil, nil, fmt.Errorf("its declaration says what an Undo leaves of it (%s), and gives it an Undo", shared.Leaves)
	}
	if len(route.Body.Arms) == 0 {
		if len(route.Going.Arms) != 0 {
			return nil, nil, fmt.Errorf("its declaration states arms and its body declares none")
		}
		body, err := goingAPIBody(emitted)
		if err != nil {
			return nil, nil, err
		}
		shared.Body = body
		parts, err := goingAPIParts(schemas, route, shared)
		if err != nil {
			return nil, nil, err
		}
		return append([]goingapi.Operation{shared}, parts...), nil, nil
	}
	if len(route.Going.Parts) != 0 {
		return nil, nil, fmt.Errorf("its declaration states parts of a body that has arms")
	}
	return goingAPIArms(emitter, route, shared)
}

func goingAPIParts(schemas goingapi.Catalogue, route core.ApiRoute, shared goingapi.Operation) ([]goingapi.Operation, error) {
	var operations []goingapi.Operation
	for _, part := range route.Going.Parts {
		operation := goingapi.Operation{
			Name: shared.Name + " " + part.Member, Method: shared.Method, Pattern: shared.Pattern, Description: part.Says,
			Group: shared.Group, Query: shared.Query, QueryDefaults: shared.QueryDefaults, BodyRequired: true, Keyed: shared.Keyed,
			Own: shared.Own, Records: goingAPIRecords(part.Records), Row: part.Row, Words: part.Words, Example: part.Example,
			Answer: shared.Answer, Evented: shared.Evented,
		}
		if part.Null {
			operation.Name += "=null"
			operation.Picks = map[string]any{part.Member: nil}
			operation.Body = json.RawMessage(`{"type":"object"}`)
			operations = append(operations, operation)
			continue
		}
		member, err := goingAPIPartSchema(schemas, shared.Body, part.Member)
		if err != nil {
			return nil, fmt.Errorf("its part %s: %w", part.Member, err)
		}
		operation.Within, operation.Body = part.Member, member
		operations = append(operations, operation)
	}
	return operations, nil
}

func goingAPIPartSchema(schemas goingapi.Catalogue, body json.RawMessage, member string) (json.RawMessage, error) {
	var schema map[string]any
	if err := json.Unmarshal(body, &schema); err != nil {
		return nil, fmt.Errorf("its body schema does not read: %w", err)
	}
	properties, _ := schemas.Schema(schema)["properties"].(map[string]any)
	held, declared := properties[member].(map[string]any)
	if !declared {
		return nil, fmt.Errorf("its body declares no member %s", member)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		options, _ := held[key].([]any)
		for _, option := range options {
			if sub, isSchema := option.(map[string]any); isSchema && sub["type"] != "null" {
				held = sub
				break
			}
		}
	}
	if object := schemas.Schema(held); object["type"] != "object" {
		return nil, fmt.Errorf("its member %s holds no object", member)
	}
	return json.Marshal(held)
}

func goingAPIArms(
	emitter *openAPIEmitter,
	route core.ApiRoute,
	shared goingapi.Operation,
) ([]goingapi.Operation, []goingapi.LeftOut, error) {
	member := goingAPIArmMember(route)
	declared := make(map[string]goingapi.Arm, len(route.Going.Arms))
	for _, arm := range route.Going.Arms {
		if _, armed := route.Body.Arms[arm.Value]; !armed {
			return nil, nil, fmt.Errorf("its declaration states the arm %q, which its body does not declare", arm.Value)
		}
		declared[arm.Value] = arm
	}
	var operations []goingapi.Operation
	var left []goingapi.LeftOut
	for _, value := range slices.Sorted(maps.Keys(route.Body.Arms)) {
		arm := declared[value]
		name := shared.Name + " " + member + "=" + value
		if arm.LeftOut != "" {
			left = append(left, goingapi.LeftOut{Name: name, Reason: arm.LeftOut})
			continue
		}
		schema, err := emitter.schema(reflect.Zero(route.Body.Arms[value]).Interface())
		if err != nil {
			return nil, nil, fmt.Errorf("the schema of its %s arm: %w", value, err)
		}
		raw, err := json.Marshal(schema)
		if err != nil {
			return nil, nil, fmt.Errorf("the schema of its %s arm: %w", value, err)
		}
		operation := shared
		operation.Name = name
		operation.Body = raw
		operation.Picks = map[string]any{member: value}
		maps.Copy(operation.Picks, shared.Picks)
		operation.Needs = arm.Needs
		operation.Own = cmp.Or(arm.Own, shared.Own)
		operation.Auto = arm.Auto
		operation.Row = cmp.Or(arm.Row, shared.Row)
		operation.Example = cmp.Or(arm.Example, shared.Example)
		operation.Undo = goingAPIUndo(arm.Undo)
		if operation.Leaves != goingapi.LeavesNothing && operation.Undo.Made() {
			return nil, nil, fmt.Errorf("its declaration says what an Undo leaves of it (%s), and its %s arm gives it an Undo", operation.Leaves, value)
		}
		if arm.Since.Kept() {
			operation.Since = goingAPISince(arm.Since)
		}
		operations = append(operations, operation)
	}
	return operations, left, nil
}

func goingAPIOwn(route core.ApiRoute) goingapi.Own {
	if route.Going.Own == "" && slices.Contains(core.CallerKindFactsOf(route.Caller.Kind).Scopes, model.ScopeApprove) {
		return goingapi.OwnApproval
	}
	return route.Going.Own
}

func goingAPIArmMember(route core.ApiRoute) string {
	if route.Body.Kind == core.BodyKindUnionForAPI {
		return "kind"
	}
	return "state"
}

func goingAPIServed(pattern string) string {
	if pattern == "" || strings.HasPrefix(pattern, "/api/") {
		return pattern
	}
	return strings.TrimSuffix(goingAPIVersionPrefix, "/") + pattern
}

func goingAPIUndo(undo goingapi.Undo) goingapi.Undo {
	undo.Pattern = goingAPIServed(undo.Pattern)
	if len(undo.Held) != 0 {
		held := make(map[string]goingapi.Undo, len(undo.Held))
		for member, alternative := range undo.Held {
			held[member] = goingAPIUndo(alternative)
		}
		undo.Held = held
	}
	return undo
}

func goingAPISince(since goingapi.Since) goingapi.Since {
	method, pattern, cut := strings.Cut(since.Read, " ")
	if cut {
		since.Read = method + " " + goingAPIServed(pattern)
	}
	return since
}

func goingAPICopied(copied goingapi.Copied) goingapi.Copied {
	copied.Read = goingAPIName(copied.Read)
	return copied
}

func goingAPIName(declared string) string {
	method, pattern, cut := strings.Cut(declared, " ")
	if !cut {
		return declared
	}
	return method + " " + goingAPIServed(pattern)
}

func goingAPIRecords(records map[string]string) map[string]string {
	if len(records) == 0 {
		return nil
	}
	served := make(map[string]string, len(records))
	for member, read := range records {
		method, pattern, _ := strings.Cut(read, " ")
		pattern, query, asks := strings.Cut(pattern, "?")
		served[member] = method + " " + goingAPIServed(pattern)
		if asks {
			served[member] += "?" + query
		}
	}
	return served
}

func goingAPIAnswer(route core.ApiRoute, emitted *openapi31.Operation) (json.RawMessage, error) {
	if route.Method != http.MethodGet || emitted.Responses == nil {
		return nil, nil
	}
	answer, held := emitted.Responses.MapOfResponseOrReferenceValues["200"]
	if !held || answer.Response == nil {
		return nil, nil
	}
	content, held := answer.Response.Content["application/json"]
	if !held || content.Schema == nil {
		return nil, nil
	}
	return json.Marshal(content.Schema)
}

func goingAPIBody(emitted *openapi31.Operation) (json.RawMessage, error) {
	if emitted.RequestBody == nil || emitted.RequestBody.RequestBody == nil {
		return nil, nil
	}
	content, held := emitted.RequestBody.RequestBody.Content["application/json"]
	if !held || content.Schema == nil {
		return nil, nil
	}
	return json.Marshal(content.Schema)
}

func goingAPIQuery(emitted *openapi31.Operation) ([]goingapi.Parameter, error) {
	var query []goingapi.Parameter
	for _, held := range emitted.Parameters {
		parameter := held.Parameter
		if parameter == nil || parameter.In != openapi31.ParameterInQuery {
			continue
		}
		schema, err := json.Marshal(parameter.Schema)
		if err != nil {
			return nil, fmt.Errorf("the schema of the query key %s: %w", parameter.Name, err)
		}
		key := goingapi.Parameter{Name: parameter.Name, Schema: schema}
		if parameter.Description != nil {
			key.Description = *parameter.Description
		}
		if parameter.Required != nil {
			key.Required = *parameter.Required
		}
		query = append(query, key)
	}
	return query, nil
}

func goingAPIGroup(pattern string) string {
	rest, versioned := strings.CutPrefix(pattern, goingAPIVersionPrefix)
	if !versioned {
		return ""
	}
	group, _, _ := strings.Cut(rest, "/")
	return group
}
