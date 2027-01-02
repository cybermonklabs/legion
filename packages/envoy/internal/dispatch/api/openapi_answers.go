package api

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func answerSetOf(shape core.RouteShape) routing.AnswerSet {
	return routing.AnswerSet{
		Status: shape.Status, Response: shape.Response, Headers: shape.Headers, Nullable: shape.Nullable,
		Advice: shape.Advice, OtherAdvice: shape.OtherAdvice, Also: shape.Also, Refusals: shape.Refusals,
		Opaque: shape.Opaque, OpaqueContentTypes: shape.OpaqueContentTypes,
		NoETag: shape.NoETag, TaggedAtV1: shape.TaggedAtV1,
	}
}

func ResponseSet(set routing.AnswerSet, facts RouteFacts) []routing.ResponseEntry {
	entries := map[int]*routing.ResponseEntry{}
	var order []int
	at := func(status int) *routing.ResponseEntry {
		if entries[status] == nil {
			entries[status] = &routing.ResponseEntry{Status: status,
				Recipients: facts.ReportsRecipients && (status == set.Status || status >= 200 && status < 300)}
			order = append(order, status)
		}
		return entries[status]
	}
	add := func(answer routing.StatusBody) *routing.ResponseEntry {
		entry := at(answer.Status)
		if answer.Body != nil {
			entry.Bodies = append(entry.Bodies, answer)
		}
		return entry
	}

	success := add(routing.StatusBody{Status: set.Status, Body: set.Response, Advice: set.Advice, OtherAdvice: set.OtherAdvice})
	success.Nullable = set.Nullable && set.Response != nil
	success.Headers = set.Headers
	if set.Opaque != "" {
		success.Description = set.Opaque
		success.ContentTypes = set.OpaqueContentTypes
	}
	for _, also := range set.Also {
		add(also)
	}
	if facts.Tagged && set.Status == http.StatusOK &&
		(set.Response != nil || slices.Contains(set.OpaqueContentTypes, "application/json")) {
		at(http.StatusNotModified).Description = "The answer the caller holds under the ETag it sent in " +
			"If-None-Match stands: this answer carries that ETag and no body."
	}
	for _, refusal := range core.WithLayerRefusals(set.Refusals, facts.Decoded, facts.AmbiguousID, facts.DeletedDocument) {
		if entry := add(refusal); !entry.Plain {
			entry.Plain, entry.PlainAt = true, len(entry.Bodies)
		}
	}
	sort.Ints(order)
	sorted := make([]routing.ResponseEntry, 0, len(order))
	for _, status := range order {
		entry := entries[status]
		if facts.Problem && status >= http.StatusBadRequest && !entry.Plain {
			entry.Plain, entry.PlainAt = true, len(entry.Bodies)
		}
		sorted = append(sorted, *entry)
	}
	return sorted
}

func documentAnswers(shape core.RouteShape, facts RouteFacts) (answers []routing.ResponseEntry, kept map[int][]any) {
	set := answerSetOf(shape)
	if !facts.Problem {
		return ResponseSet(set, facts), nil
	}
	set.Refusals, kept = nil, map[int][]any{}
	for _, refusal := range shape.Refusals {
		if refusal.Status >= http.StatusBadRequest {
			set.Refusals = append(set.Refusals, refusal)
		} else {
			kept[refusal.Status] = append(kept[refusal.Status], refusal.Body)
		}
	}
	return ResponseSet(set, facts), kept
}

func (e *openAPIEmitter) responses(route core.ApiRoute, shape core.RouteShape, facts RouteFacts) (*openapi31.Responses, error) {
	if shape.Opaque != "" && len(shape.OpaqueContentTypes) == 0 {
		return nil, fmt.Errorf("%s %s answers bytes Dispatch does not model and names no "+
			"content type for them (routeShape.OpaqueContentTypes)", route.Method, route.Pattern)
	}
	refusals := routing.RefusalSchemas{Components: e, Form: route.RefusalFormForAPI()}
	var plainBody refusalform.ErrorBody
	var err error
	if refusals.Plain, err = e.schema(plainBody); err != nil {
		return nil, err
	}
	if e.version == core.ApiV2 {
		var problemBody dispatchwire.Problem
		if refusals.Problem, err = e.schema(problemBody); err != nil {
			return nil, err
		}
	}
	if facts.V2 && facts.Keyed {
		if refusals.Step, err = e.schema(invocations.Step{}); err != nil {
			return nil, err
		}
	}
	entries, kept := documentAnswers(shape, facts)
	objects, err := refusals.Answers(entries, kept, e.schema, e.bodies)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", route.Method, route.Pattern, err)
	}
	responses := &openapi31.Responses{}
	for status, object := range objects {
		response := openapi31.ResponseOrReference{Response: openAPIResponse(object)}
		if status == routing.DefaultAnswer {
			responses.WithDefault(response)
		} else {
			responses.WithMapOfResponseOrReferenceValuesItem(status, response)
		}
	}
	return responses, nil
}

func openAPIAnswerHeaders() map[string]openapi31.HeaderOrReference {
	header := (&openapi31.Header{}).WithDescription(routing.CallerHeaderDescription).WithSchema(map[string]any{"type": "string"})
	return map[string]openapi31.HeaderOrReference{routing.CallerHeader: {Header: header}}
}

const problemRefusalDescription = "A refusal: an RFC 9457 problem of its code and its message, which every refusal this route does " +
	"not give a richer body writes (writeError)."

func refusalResponse(mediaType string, refusal map[string]any, description string) openapi31.ResponseOrReference {
	return openapi31.ResponseOrReference{Response: (&openapi31.Response{
		Headers: openAPIAnswerHeaders(),
		Content: map[string]openapi31.MediaType{mediaType: {Schema: refusal}},
	}).WithDescription(description)}
}

func (e *openAPIEmitter) bodies(entry routing.ResponseEntry) ([]map[string]any, error) {
	bodies := make([]map[string]any, 0, len(entry.Bodies))
	for index, body := range entry.Bodies {
		schema, err := e.advisedAnswer(body.Body, body.Advice, body.OtherAdvice)
		if err != nil {
			return nil, err
		}
		if entry.Nullable && index == 0 {
			schema = routing.NullableSchema(schema)
		}
		if entry.Recipients {
			if schema, err = e.recipientAnswer(schema); err != nil {
				return nil, err
			}
		}
		bodies = append(bodies, schema)
	}
	return bodies, nil
}

func openAPIResponse(object map[string]any) *openapi31.Response {
	description, _ := object["description"].(string)
	response := &openapi31.Response{Description: description, Headers: map[string]openapi31.HeaderOrReference{}}
	headers, _ := object["headers"].(map[string]any)
	for name, stated := range headers {
		header, _ := stated.(map[string]any)
		text, _ := header["description"].(string)
		schema, _ := header["schema"].(map[string]any)
		response.Headers[name] = openapi31.HeaderOrReference{Header: (&openapi31.Header{}).WithDescription(text).WithSchema(schema)}
	}
	if content, ok := object["content"].(map[string]any); ok {
		response.Content = make(map[string]openapi31.MediaType, len(content))
		for contentType, media := range content {
			schema, _ := media.(map[string]any)["schema"].(map[string]any)
			response.Content[contentType] = openapi31.MediaType{Schema: schema}
		}
	}
	return response
}

func (e *openAPIEmitter) advisedAnswer(body, advice any, otherAdvice []any) (map[string]any, error) {
	schema, err := e.schema(body)
	if err != nil || advice == nil {
		return schema, err
	}
	advices := make([]map[string]any, 0, 1+len(otherAdvice))
	for _, carried := range slices.Concat([]any{advice}, otherAdvice) {
		reflected, err := e.schema(carried)
		if err != nil {
			return nil, err
		}
		advices = append(advices, reflected)
	}
	if e.version == core.ApiV2 {
		return e.advisedSchema(body, schema, advices, routing.AdviceSchema(advices))
	}
	return routing.AdvisedV1(schema, routing.AdviceSchema(advices)), nil
}

func (e *openAPIEmitter) advisedSchema(payload any, payloadSchema map[string]any, advices []map[string]any, adviceSchema map[string]any) (map[string]any, error) {
	payloadReference, _ := payloadSchema["$ref"].(string)
	payloadName, named := strings.CutPrefix(payloadReference, routing.SchemaPrefix)
	if !named {
		return nil, fmt.Errorf("%T is advised and no named struct: an advised answer's payload is a schema of its own", payload)
	}
	adviceNames := make([]string, 0, len(advices))
	for _, advice := range advices {
		adviceReference, _ := advice["$ref"].(string)
		adviceName, named := strings.CutPrefix(adviceReference, routing.SchemaPrefix)
		if !named {
			return nil, fmt.Errorf("%T's advice %v is no named struct: each advice shape is a schema of its own", payload, advice)
		}
		adviceNames = append(adviceNames, adviceName)
	}
	name := routing.AdvisedName(payloadName, adviceNames)
	if owner, taken := e.schemaOwners[name]; taken {
		return nil, fmt.Errorf("the advised answer %s is a name %s already takes", name, routing.GoTypeName(owner))
	}
	components := e.reflector.SpecEns().ComponentsEns()
	if _, declared := components.Schemas[name]; !declared {
		advised, err := routing.AdvisedV2(components.Schemas[payloadName], adviceSchema)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", payloadName, err)
		}
		components.WithSchemasItem(name, advised)
	}
	return map[string]any{"$ref": routing.SchemaPrefix + name}, nil
}
