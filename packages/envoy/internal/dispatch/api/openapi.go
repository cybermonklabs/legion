// openapi.go emits the OpenAPI 3.1 documents of the Dispatch HTTP API from the route table and the
// Go types each of its routes takes and answers: one document per version of the API,
// /api/v1's from the route declarations and the Go types each states as its Shape, and /api/v2's
// from the query, body and answer types each /api/v2 routeRow declares. The calls of /api/internal
// have a document of their own, which the public two do not mention.
// It is the one generator between the
// server and its clients: the dashboard's and the CLI's TypeScript types are rendered from the
// documents this file writes, so a route the table grows reaches them without anyone hand-writing
// a type for it, and a shape that changes cannot quietly disagree with the handler that answers it.
//
// Nothing here reads the database or opens a listener, as WriteRouteIndex needs neither: the table
// with no test hook (routes() of a server with the hooks off) and reflection over the Go types its
// routes name are the whole input of these three documents, in both builds. The testhooks build
// renders a fourth, the test hooks' own (openapi_testhooks.go), which the production build holds
// no line of.
// `envoy-dispatch openapi` writes the ignored aggregates and their committed per-path/component
// entries for the documents of its build; --check holds those entries to the emitter.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/swaggest/jsonschema-go"
	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// OpenAPIDocumentPath, OpenAPIV2DocumentPath and OpenAPIInternalDocumentPath are the ignored
// aggregate outputs for /api/v1, /api/v2 and /api/internal, from the repository root.
// OpenAPITestHooksDocumentPath is the test hooks' aggregate, which only the testhooks build renders
// (RenderOpenAPI). Each document's committed entries live in the directory with the same name
// without .json.
const (
	OpenAPIDocumentPath          = "packages/contracts/schemas/dispatch-openapi.json"
	OpenAPIV2DocumentPath        = "packages/contracts/schemas/dispatch-openapi-v2.json"
	OpenAPIInternalDocumentPath  = "packages/contracts/schemas/dispatch-openapi-internal.json"
	OpenAPITestHooksDocumentPath = "packages/contracts/schemas/dispatch-openapi-test-hooks.json"
)

// OpenAPIFile is one document `envoy-dispatch openapi` writes: the version of the API it
// describes (0 for /api/internal and for the test hooks of both versions), its aggregate output
// path, and its bytes.
type OpenAPIFile struct {
	Version int
	Path    string
	Bytes   []byte
}

// RenderOpenAPI renders the OpenAPI 3.1 document of each version of the API, /api/v1's first,
// each of every route that version mounts with no test hook, then the document of /api/internal,
// and after them, in the testhooks build alone, the test hooks' own document (withOpenAPIHooks),
// each two spaces to the level and a newline at its end. So the first three documents are the same
// bytes in both builds. Two runs on one tree write identical bytes: every map it walks is sorted and
// every list it writes is the table's own order. These three are rendered in one call because the
// emitter's own tables serve them all, and a row of them is stale only when no document reads it.
func RenderOpenAPI() ([]OpenAPIFile, error) {
	documents, err := openAPIDocuments()
	if err != nil {
		return nil, err
	}
	files := make([]OpenAPIFile, 0, len(documents)+1)
	for _, document := range documents {
		rendered, err := encodeOpenAPI(document.spec)
		if err != nil {
			return nil, fmt.Errorf("write the %s document: %w", document.root, err)
		}
		files = append(files, OpenAPIFile{Version: document.version, Path: document.path, Bytes: rendered})
	}
	return withOpenAPIHooks(files)
}

func encodeOpenAPI(spec *openapi31.Spec) ([]byte, error) {
	var rendered bytes.Buffer
	encoder := json.NewEncoder(&rendered)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(spec); err != nil {
		return nil, err
	}
	return rendered.Bytes(), nil
}

func openAPIDocumentPathOf(version core.ApiVersion) string {
	if version == core.ApiV2 {
		return OpenAPIV2DocumentPath
	}
	return OpenAPIDocumentPath
}

type openAPIEmitter struct {
	version       core.ApiVersion
	reflector     *openapi31.Reflector
	schemas       map[reflect.Type]map[string]any
	declared      map[string]bool
	declaredAs    map[reflect.Type]string
	schemaOwners  map[string]reflect.Type
	rawFragments  map[rawFieldKeyOf]map[string]any
	rawFieldsSeen map[rawFieldKeyOf]bool
	requestBodies map[reflect.Type]bool
	leftOutAtACut map[routing.SchemaMember]bool
	failures      []string
}

func newOpenAPIEmitter(version core.ApiVersion, routes []core.ApiRoute) (*openAPIEmitter, []reflect.Type) {
	bodies, bothDirections := openAPIRequestBodyTypes(routes)
	emitter := &openAPIEmitter{
		version:       version,
		reflector:     openapi31.NewReflector(),
		schemaOwners:  map[string]reflect.Type{},
		rawFragments:  map[rawFieldKeyOf]map[string]any{},
		rawFieldsSeen: map[rawFieldKeyOf]bool{},
		requestBodies: bodies,
		leftOutAtACut: membersLeftOutAtACut(routes),
		schemas:       map[reflect.Type]map[string]any{},
		declared:      map[string]bool{},
		declaredAs:    map[reflect.Type]string{},
	}
	emitter.reflector.InlineDefinition(model.EditAttributes{})
	emitter.reflector.InlineDefinition(pmdoc.BlockValues{})
	emitter.reflector.DefaultOptions = append(emitter.reflector.DefaultOptions,
		jsonschema.InterceptDefName(emitter.defName),
		jsonschema.InterceptProp(emitter.interceptProp),
		jsonschema.InterceptSchema(emitter.referDeclared),
	)
	if version == core.ApiV2 {
		emitter.reflector.DefaultOptions = append(emitter.reflector.DefaultOptions,
			jsonschema.InterceptSchema(emitter.closeObject))
	}
	return emitter, bothDirections
}

func membersLeftOutAtACut(routes []core.ApiRoute) map[routing.SchemaMember]bool {
	members := map[routing.SchemaMember]bool{}
	for route := range core.AnsweringRoutes(routes) {
		if !route.Decoded() || route.Read.AsOf != routing.AsOfAnswers {
			continue
		}
		for _, field := range route.AbsentFields {
			if field.StillRequired != "" {
				continue
			}
			holder := reflect.TypeOf(route.Shape.Response)
			segments := strings.Split(strings.TrimPrefix(field.Pointer, "/"), "/")
			for _, segment := range segments[:len(segments)-1] {
				if segment != "*" {
					holder = openAPIMemberType(openAPIStructOf(holder), segment)
				}
			}
			if holder = openAPIStructOf(holder); holder != nil {
				members[routing.SchemaMember{Owner: holder, Name: segments[len(segments)-1]}] = true
			}
		}
	}
	return members
}

func openAPIMemberType(holder reflect.Type, name string) reflect.Type {
	if holder == nil {
		return nil
	}
	for key, field := range openAPIObjectFields(holder) {
		if key.Field == name {
			return field.Type
		}
	}
	return nil
}

func (e *openAPIEmitter) fail(format string, args ...any) {
	e.failures = append(e.failures, fmt.Sprintf(format, args...))
}

func (e *openAPIEmitter) defName(t reflect.Type, defaultDefName string) string {
	name := documentSchemaName(t)
	if name == "" {
		return defaultDefName
	}
	switch owner, taken := e.schemaOwners[name]; {
	case !taken:
		e.schemaOwners[name] = t
	case owner != t:
		e.fail("schema name %s is wanted by both %s and %s: name one of them in schemaNames",
			name, routing.GoTypeName(owner), routing.GoTypeName(t))
	}
	return name
}

func documentSchemaName(t reflect.Type) string {
	if name, named := routing.NameMethod(t); named {
		return name
	}
	if name, overridden := schemaNames[t]; overridden {
		return name
	}
	return routing.SchemaName(t)
}

//carry:part openapi_reach.go

//carry:part openapi_members.go

//carry:part openapi_raw_fields.go

//carry:part openapi_members.go

func (e *openAPIEmitter) operation(route core.ApiRoute) (*openapi31.Operation, error) {
	name := route.Method + " " + route.Pattern
	shape := route.ShapeForAPI()
	operation := &openapi31.Operation{}
	operation.WithID(routing.OperationID(route.Method, route.Pattern))
	operation.WithDescription(route.Description)
	facts := routeFactsOf(route)
	extensions := Extensions(mountedPolicy(route), facts)
	if route.HasCases() {
		extensions = caseExtensions(route, extensions)
	}
	operation.WithMapOfAnything(extensions)
	if route.AtInternal() {
		operation.WithMapOfAnythingItem("x-programs", route.Internal.Programs)
	}

	parameters, err := e.parameters(route, shape)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	operation.Parameters = parameters

	switch {
	case len(openAPIUnionArms(route)) > 0:
		body, err := e.unionBody(route)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		operation.RequestBody = &openapi31.RequestBodyOrReference{RequestBody: body}
	case shape.HasRequestBody() || shape.OptionalRequest:
		body, err := e.requestBody(shape, name, route.WritesContent)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		operation.RequestBody = &openapi31.RequestBodyOrReference{RequestBody: body}
	}

	responses, err := e.responses(route, shape, facts)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	operation.Responses = responses
	return operation, nil
}

//carry:part openapi_codes.go

//carry:part openapi_requests.go

//carry:part openapi_answers.go

// Component answers a copy, since the reflector's own schema is one that the document states.
func (e *openAPIEmitter) Component(name string) (map[string]any, error) {
	encoded, err := json.Marshal(e.reflector.SpecEns().ComponentsEns().Schemas[name])
	if err != nil {
		return nil, fmt.Errorf("copy the schema %s: %w", name, err)
	}
	var copied map[string]any
	if err := json.Unmarshal(encoded, &copied); err != nil {
		return nil, fmt.Errorf("copy the schema %s: %w", name, err)
	}
	return copied, nil
}

// Declare gives name to the schema that derive makes, where the document states none under it yet.
func (e *openAPIEmitter) Declare(name string, derive func() (map[string]any, error)) error {
	if owner, taken := e.schemaOwners[name]; taken {
		return fmt.Errorf("the schema %s is a name %s already takes", name, routing.GoTypeName(owner))
	}
	components := e.reflector.SpecEns().ComponentsEns()
	if _, declared := components.Schemas[name]; declared {
		return nil
	}
	schema, err := derive()
	if err != nil {
		return err
	}
	components.WithSchemasItem(name, schema)
	return nil
}
