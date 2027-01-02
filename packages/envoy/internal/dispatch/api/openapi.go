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
	"iter"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/swaggest/jsonschema-go"
	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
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
	version        core.ApiVersion
	reflector      *openapi31.Reflector
	schemas        map[reflect.Type]map[string]any
	declared       map[string]bool
	declaredAs     map[reflect.Type]string
	schemaOwners   map[string]reflect.Type
	steppedMembers map[string]string
	rawFragments   map[rawFieldKeyOf]map[string]any
	rawFieldsSeen  map[rawFieldKeyOf]bool
	requestBodies  map[reflect.Type]bool
	leftOutAtACut  map[rawFieldKeyOf]bool
	writeAnswers   map[string]bool
	failures       []string
}

func newOpenAPIEmitter(version core.ApiVersion, routes []core.ApiRoute) (*openAPIEmitter, []reflect.Type) {
	bodies, bothDirections := openAPIRequestBodyTypes(routes)
	emitter := &openAPIEmitter{
		version:        version,
		reflector:      openapi31.NewReflector(),
		schemaOwners:   map[string]reflect.Type{},
		steppedMembers: map[string]string{},
		rawFragments:   map[rawFieldKeyOf]map[string]any{},
		rawFieldsSeen:  map[rawFieldKeyOf]bool{},
		requestBodies:  bodies,
		leftOutAtACut:  membersLeftOutAtACut(routes),
		schemas:        map[reflect.Type]map[string]any{},
		declared:       map[string]bool{},
		declaredAs:     map[reflect.Type]string{},
		writeAnswers:   map[string]bool{},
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

func membersLeftOutAtACut(routes []core.ApiRoute) map[rawFieldKeyOf]bool {
	members := map[rawFieldKeyOf]bool{}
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
				members[rawFieldKeyOf{Owner: holder, Field: segments[len(segments)-1]}] = true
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
	if name, overridden := schemaNames[t]; overridden {
		return name
	}
	return routing.SchemaName(t)
}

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

func (e *openAPIEmitter) interceptProp(p jsonschema.InterceptPropParams) error {
	if p.Field.Tag.Get("jsonschema") == "-" {
		return jsonschema.ErrSkipProperty
	}
	if !p.Processed {
		if e.version == core.ApiV1 && openAPIIssueEligibility(openAPIStructOf(p.ParentSchema.ReflectType), p.Field) ||
			e.version == core.ApiV2 && openAPIIssueBlockedBy(p.Field) {
			return jsonschema.ErrSkipProperty
		}
		return nil
	}
	if named, key := e.rawFieldKey(p); named {
		e.rawFieldsSeen[key] = true
		if p.Field.Type != reflect.TypeOf(json.RawMessage{}) {
			return fmt.Errorf("rawFieldSchemas row %s names a %s field: the table is for the "+
				"json.RawMessage fields a handler holds unparsed, and a field with a Go type of "+
				"its own is reflected like any other", key, p.Field.Type)
		}
		fragment, resolved := e.rawFragments[key]
		if !resolved {
			return fmt.Errorf("rawFieldSchemas row %s was read before it was resolved", key)
		}
		if p.PropertySchema == nil {
			return fmt.Errorf("rawFieldSchemas row %s names a field with no schema to write", key)
		}
		return openAPIApplyFragment(p.PropertySchema, fragment)
	}
	if err := e.listClosedSet(p.PropertySchema, p.Field); err != nil {
		return err
	}
	if err := openAPIEnumOntoItems(p.PropertySchema, p.Field); err != nil {
		return err
	}
	if !openAPIOmitsEmpty(p.Field.Tag.Get("json")) || openAPIIssueBlockedBy(p.Field) {
		parent := openAPIStructOf(p.ParentSchema.ReflectType)
		throughPointer := openAPIThroughPointer(parent, p.Field)
		leftOut := e.leftOutAtACut[rawFieldKeyOf{Owner: parent, Field: p.Name}]
		if !e.requestBodies[parent] && !throughPointer && !leftOut && !slices.Contains(p.ParentSchema.Required, p.Name) {
			p.ParentSchema.Required = append(p.ParentSchema.Required, p.Name)
		}
		openAPIAllowNullRef(p.PropertySchema, p.Field.Type)
		openAPIAllowNullEnum(p.PropertySchema)
		if p.PropertySchema != nil && p.Field.Tag.Get("nullable") == "false" {
			p.PropertySchema.RemoveType(jsonschema.Null)
		}
		return nil
	}
	if p.PropertySchema != nil {
		if p.Field.Tag.Get("nullable") == "true" {
			if p.PropertySchema.Ref == nil {
				p.PropertySchema.AddType(jsonschema.Null)
			}
			openAPIAllowNullRef(p.PropertySchema, p.Field.Type)
			openAPIAllowNullEnum(p.PropertySchema)
		} else if !openAPIStatesItsSchema(p.Field.Type) {
			p.PropertySchema.RemoveType(jsonschema.Null)
		}
	}
	return nil
}

func openAPIIssueEligibility(parent reflect.Type, field reflect.StructField) bool {
	member, declared := reflect.TypeFor[model.IssueEligibility]().FieldByName(field.Name)
	if !declared || member.Type != field.Type || member.Tag != field.Tag || parent == nil {
		return false
	}
	issue := reflect.TypeFor[model.Issue]()
	embedded, embeds := parent.FieldByName(issue.Name())
	return parent == issue || embeds && embedded.Anonymous && embedded.Type == issue
}

// openAPIIssueBlockedBy tells the field blocked_by of an issue, which each answer of /api/v1 has and no
// answer of /api/v2 (core.NameNeedsOnce).
func openAPIIssueBlockedBy(field reflect.StructField) bool {
	blockedBy, _ := reflect.TypeFor[model.Issue]().FieldByName("BlockedBy")
	return field.Name == blockedBy.Name && field.Tag == blockedBy.Tag
}

func openAPIStatesItsSchema(goType reflect.Type) bool {
	return goType.Kind() != reflect.Pointer && goType.Implements(reflect.TypeFor[jsonschema.RawExposer]()) &&
		goType.Implements(reflect.TypeFor[json.Marshaler]())
}

func openAPIThroughPointer(parent reflect.Type, field reflect.StructField) bool {
	if parent == nil {
		return false
	}
	promoted, found := parent.FieldByName(field.Name)
	if !found || promoted.Type != field.Type || promoted.Tag != field.Tag {
		return false
	}
	holder := parent
	for _, index := range promoted.Index[:len(promoted.Index)-1] {
		embedded := holder.Field(index).Type
		if embedded.Kind() == reflect.Pointer {
			return true
		}
		holder = embedded
	}
	return false
}

func (e *openAPIEmitter) closeObject(params jsonschema.InterceptSchemaParams) (bool, error) {
	if !params.Processed || !params.Value.IsValid() || params.Schema == nil || !params.Schema.HasType(jsonschema.Object) {
		return false, nil
	}
	goType := params.Value.Type()
	for goType.Kind() == reflect.Pointer {
		goType = goType.Elem()
	}
	if goType.Kind() != reflect.Struct || e.requestBodies[goType] {
		return false, nil
	}
	if openAPIMarshalsItself(goType) && goType != reflect.TypeFor[legion.Admission]() {
		return false, nil
	}
	closed := false
	params.Schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &closed})
	return false, nil
}

func openAPIMarshalsItself(goType reflect.Type) bool {
	marshaler := reflect.TypeFor[json.Marshaler]()
	return goType.Implements(marshaler) || reflect.PointerTo(goType).Implements(marshaler)
}

func (e *openAPIEmitter) listClosedSet(schema *jsonschema.Schema, field reflect.StructField) error {
	tag, tagged := field.Tag.Lookup("closedset")
	if !tagged {
		return nil
	}
	name, option, _ := strings.Cut(tag, ",")
	values, known := routing.ClosedSets[name]
	switch {
	case !known:
		return fmt.Errorf("the closedset tag of the field %s names %q, which is no set of routing.ClosedSets", field.Name, name)
	case option != "" && option != "v1":
		return fmt.Errorf("the closedset tag of the field %s has the option %q, and its one option is v1: list the set in the /api/v1 document too", field.Name, option)
	case schema == nil:
		return fmt.Errorf("the closedset tag of the field %s names the set %q, and the field has no schema to list it in", field.Name, name)
	}
	if e.version == core.ApiV1 && option != "v1" {
		return nil
	}
	if field.Tag.Get("required") == "true" {
		schema.RemoveType(jsonschema.Null)
	}
	schema.Enum = make([]any, len(values))
	for index, value := range values {
		schema.Enum[index] = value
	}
	return nil
}

func openAPIEnumOntoItems(schema *jsonschema.Schema, field reflect.StructField) error {
	if schema == nil || len(schema.Enum) == 0 || !openAPIIsList(field.Type) {
		return nil
	}
	if schema.Items == nil || schema.Items.SchemaOrBool == nil || schema.Items.SchemaOrBool.TypeObject == nil {
		return fmt.Errorf("the enum tag of the slice field %s names no items schema to carry it", field.Name)
	}
	schema.Items.SchemaOrBool.TypeObject.Enum = schema.Enum
	schema.Enum = nil
	return nil
}

func openAPIIsList(t reflect.Type) bool {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array)
}

func openAPIOmitsEmpty(tag string) bool {
	return strings.Contains(tag, ",omitempty") || strings.Contains(tag, ",omitzero")
}

func openAPIAllowNullRef(schema *jsonschema.Schema, field reflect.Type) {
	if schema == nil || schema.Ref == nil {
		return
	}
	switch field.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
	default:
		return
	}
	null := jsonschema.Schema{}
	null.AddType(jsonschema.Null)
	referred := jsonschema.Schema{Ref: schema.Ref}
	schema.Ref = nil
	schema.WithAnyOf(referred.ToSchemaOrBool(), null.ToSchemaOrBool())
}

func openAPIAllowNullEnum(schema *jsonschema.Schema) {
	if schema == nil || len(schema.Enum) == 0 || !schema.HasType(jsonschema.Null) || slices.Contains(schema.Enum, nil) {
		return
	}
	schema.Enum = append(schema.Enum, nil)
}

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

func (e *openAPIEmitter) schema(value any) (map[string]any, error) {
	goType := reflect.TypeOf(value)
	if kept, ok := e.schemas[goType]; ok {
		return kept, nil
	}
	reflected, err := e.reflector.Reflect(value,
		jsonschema.RootRef,
		jsonschema.DefinitionsPrefix(routing.SchemaPrefix),
		jsonschema.CollectDefinitions(e.define),
	)
	if err != nil {
		return nil, fmt.Errorf("reflect %T: %w", value, err)
	}
	simple, err := reflected.ToSchemaOrBool().ToSimpleMap()
	if err != nil {
		return nil, fmt.Errorf("render the schema of %T: %w", value, err)
	}
	e.schemas[goType] = simple
	return simple, nil
}

func (e *openAPIEmitter) define(name string, schema jsonschema.Schema) {
	if e.declared[name] {
		return
	}
	simple, err := schema.ToSchemaOrBool().ToSimpleMap()
	if err != nil {
		e.fail("render schema %s: %v", name, err)
		return
	}
	e.declared[name] = true
	if schema.ReflectType != nil {
		e.declaredAs[openAPIIndirect(schema.ReflectType)] = name
	}
	if name == documentSchemaName(reflect.TypeFor[model.WriteRecipients]()) {
		simple["description"] = routing.WriteRecipientAnswerDescription
	}
	e.reflector.SpecEns().ComponentsEns().WithSchemasItem(name, simple)
}

func (e *openAPIEmitter) referDeclared(params jsonschema.InterceptSchemaParams) (bool, error) {
	rc := params.Context
	if params.Processed || !params.Value.IsValid() || rc.InlineRefs || rc.CollectDefinitions == nil {
		return false, nil
	}
	name, declared := e.declaredAs[openAPIIndirect(params.Value.Type())]
	if !declared {
		return false, nil
	}
	*params.Schema = jsonschema.Ref{Path: rc.DefinitionsPrefix, Name: name}.Schema()
	return true, nil
}

func openAPIIndirect(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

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

type RouteFacts struct {
	Method            string
	V2                bool
	Decoded           bool
	ApproveStates     []string
	List              *core.RouteIndexList
	Offset            bool
	Position          *routing.RouteIndexPosition
	Body              routing.BodyKind
	BodyNamesWriter   bool
	AddressesSessions bool
	ActsAsPerson      bool
	Keyed             bool
	Tagged            bool
	ReportsRecipients bool
	AmbiguousID       bool
	DeletedDocument   bool
	Problem           bool
}

func Extensions(p routing.Policy, facts RouteFacts) map[string]any {
	extensions := map[string]any{"x-auth": requestkit.CallerRuleAuth(p.Caller)}
	if p.Scope != "" {
		extensions["x-write-scope"] = string(p.Scope)
	}
	if scopes := requestkit.CallerRuleScopes(p.Caller); len(scopes) > 0 {
		extensions["x-oauth-scopes"] = []string(scopes)
	}
	if alternative := requestkit.CallerRuleAlternative(p.Caller); alternative != routing.NoScopeRule {
		extensions["x-oauth-alternative"] = alternative.String()
	}
	if facts.Problem {
		extensions["x-refusal-codes"] = RefusalCodes(p, facts)
	}
	if facts.V2 && facts.Decoded {
		maps.Copy(extensions, v2Extensions(p, facts))
	}
	if facts.V2 {
		switch {
		case len(p.CLI) > 0:
			extensions["x-cli"] = map[string]any{"bindings": p.CLI}
		case p.NoCommand != "":
			extensions["x-cli"] = map[string]any{"no_command": p.NoCommand}
		}
		if len(p.DataChecks) > 0 {
			extensions["x-data-checks"] = p.DataChecks
		}
	}
	return extensions
}

func v2Extensions(p routing.Policy, facts RouteFacts) map[string]any {
	members := map[string]any{}
	if facts.Position != nil {
		members["x-position"] = *facts.Position
	}
	if facts.List != nil {
		members["x-list"] = *facts.List
	}
	if len(p.TimeFields) > 0 {
		members["x-time-fields"] = slices.Clone(p.TimeFields)
	}
	if len(p.Authorities) > 0 {
		authorities := make([]authorityExtension, 0, len(p.Authorities))
		for _, rule := range p.Authorities {
			if rule.Anyone {
				continue
			}
			authorities = append(authorities, authorityExtension{
				In: string(rule.Where.In), Name: rule.Where.Name, Value: rule.Value, Absent: rule.Absent,
				Scopes: slices.Clone([]string(rule.Scopes)), Alternative: rule.Alternative.String(),
			})
		}
		members["x-authorities"] = authorities
	}
	return members
}

type authorityExtension struct {
	In          string   `json:"in"`
	Name        string   `json:"name"`
	Value       string   `json:"value,omitempty"`
	Absent      bool     `json:"absent,omitempty"`
	Scopes      []string `json:"scopes"`
	Alternative string   `json:"alternative,omitempty"`
}

func CallerCodes() []apicode.Code {
	return []apicode.Code{
		apicode.Unauthorized, apicode.TokenRevoked, apicode.TokenExpired, apicode.OIDCTokenInvalid, apicode.OIDCIssuerUnavailable,
		apicode.BrokerTokenNotActive, apicode.BrokerTokenKeyMismatch, apicode.BrokerTokenProofInvalid,
		apicode.BrokerTokenNotASession, apicode.BrokerTokenRateLimited, apicode.BrokerUnavailable,
		apicode.ProofStoreUnavailable, apicode.TransactionTimeout,
		apicode.NoIdentity, apicode.SigninUnavailable, apicode.IdentityError,
	}
}

func RefusalCodes(p routing.Policy, facts RouteFacts) map[string]any {
	return codeStatuses(operationCodes(p, facts))
}

func codeStatuses(codes []apicode.Code) map[string]any {
	named := map[string]any{}
	for _, code := range codes {
		named[code.Name()] = CodeStatus(code)
	}
	return named
}

func operationCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	codes := append([]apicode.Code{apicode.NULCharacter, apicode.InvalidUTF8}, routeOwnRefusalCodes(p, facts)...)
	if facts.Decoded {
		codes = append(codes, apicode.QueryKeyUnknown, apicode.InvalidQuery)
	} else {
		codes = append(codes, apicode.AsOfNotServed)
	}
	if facts.Method == http.MethodGet {
		codes = append(codes, apicode.RequestTimeout)
	}
	if !p.CallerIntrospection {
		if !p.ApproveOnly || len(facts.ApproveStates) > 0 {
			codes = append(codes, apicode.ApproveOnlyToken)
		}
		if !p.ResultsScope {
			codes = append(codes, apicode.ResultsOnlyToken)
		}
		if p.Read.Writes != routing.ReadWritesNothing || p.Read.RefuseReadOnly {
			codes = append(codes, apicode.ReadOnlyToken)
		}
		if p.Read.Writes == routing.ReadWritesNothing && p.Read.AsOf == routing.AsOfNoHistory {
			codes = append(codes, apicode.AsOfTokenNotServed)
		}
		if p.Read.AsOf == routing.AsOfAnswers {
			codes = append(codes, apicode.InvalidAsOf)
		}
		if !core.AdmitsDelegation(p, facts.Method) || p.Delegation != "" {
			codes = append(codes, apicode.DelegationOnlyToken)
		}
		if !p.DeploysScope {
			codes = append(codes, apicode.DeploysOnlyToken)
		}
	} else if publisher := core.LegionPublisherService; core.LimitedServiceRefusal(model.Actor{Service: &publisher}, core.PolicyTokenFacts(p, facts.Method), "", facts.Method, nil) != nil {
		codes = append(codes, apicode.ReadOnlyToken)
	}
	if p.Caller.Kind == routing.CallerBrowserSignIn || p.CreatesCredential || len(p.CreatesCredentialStates) > 0 {
		codes = append(codes, apicode.BrowserSignInRequired)
	}
	gated := len(requestkit.CallerRuleScopes(p.Caller)) > 0 || len(p.Authorities) > 0
	if facts.List != nil {
		codes = append(codes, apicode.InvalidLimit)
	}
	if facts.Offset {
		codes = append(codes, apicode.InvalidOffset)
	}
	if gated {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	if facts.AmbiguousID {
		codes = append(codes, apicode.IDAmbiguous)
	}
	if ids := p.IDs; ids != nil && core.Resolves(*ids) {
		for _, notFound := range []apicode.Code{ids.NotFound, ids.BlockNotFound} {
			if !notFound.IsZero() {
				codes = append(codes, notFound)
			}
		}
		if ids.Kind == "comment" {
			codes = append(codes, apicode.ThreadForbidden)
		}
	}
	if p.FullMembersOnly && p.Sight != routing.SightProjectSettings {
		codes = append(codes, apicode.RestrictedMember)
	}
	switch p.Sight {
	case routing.SightProjectSettings:
		codes = append(codes, apicode.RestrictedMember)
		fallthrough
	case routing.SightPath:
		notFound, _ := access.SightNotFound(p.ProjectOf, p.IDs)
		codes = append(codes, notFound)
	case routing.SightUntilPrivate, routing.SightOpenOnly:
		codes = append(codes, apicode.RestrictedMember)
	}
	tooLarge := p.BodyLimit.Code
	if facts.Method != http.MethodGet {
		codes = append(codes, apicode.LoginChanged, apicode.GoingRequestNotFound, apicode.WriteConflict)
		if !p.CallerIntrospection {
			codes = append(codes, apicode.SignInRequired)
		}
		switch p.Scope {
		case routing.ScopeProject:
			codes = append(codes, apicode.ProjectScope)
		case routing.ScopeDeployment:
			codes = append(codes, apicode.ProjectScopeDeployment)
		}
		if !tooLarge.IsZero() {
			codes = append(codes, tooLarge)
		}
		if fenceRefuses(p, facts) {
			codes = append(codes, apicode.StaleEpoch, apicode.EpochNotRaised, apicode.EpochInput)
		}
	}
	if facts.AddressesSessions {
		codes = append(codes, apicode.SessionScope)
	}
	switch facts.Body {
	case routing.BodyJSON, routing.BodyStateUnion, routing.BodyKindUnion:
		codes = append(codes, apicode.InvalidJSON, apicode.JSONContentType, apicode.RequestBodyUnreadable, apicode.RequestBodiesBusy)
	case routing.BodyUpload:
		codes = append(codes, apicode.InvalidJSON, apicode.JSONContentType, apicode.RequestBodyUnreadable, apicode.RequestBodiesBusy,
			apicode.InvalidBody, apicode.CapExceededTooLarge)
	}
	switch facts.Body {
	case routing.BodyStateUnion:
		codes = append(codes, apicode.StateInvalid)
	case routing.BodyKindUnion:
		codes = append(codes, apicode.InvalidKind)
	}
	if !tooLarge.IsZero() && facts.Body != routing.BodyNone {
		codes = append(codes, tooLarge)
	}
	if p.RefusesClosedOwner {
		codes = append(codes, apicode.IssueClosed, apicode.IssueNotFound)
	}
	if facts.Keyed {
		codes = append(codes, apicode.KeyReused, apicode.KeyInFlight, apicode.KeyInvalid, apicode.KeyCommitted, apicode.AnswerNotKept,
			apicode.RequestBodyUnreadable, apicode.RequestBodiesBusy)
	}
	if facts.V2 {
		codes = slices.Concat(codes, handlerOnlyRefusalCodes(p, facts), []apicode.Code{apicode.ReadOnlyToken})
		if core.CallerKindFactsOf(p.Caller.Kind).NoCredential {
			codes = append(codes, apicode.Unauthorized)
		}
		if p.RefusesCut && !p.CallerIntrospection {
			codes = append(codes, apicode.AsOfTokenNotServed)
		}
	}
	return codes
}

func mountedPolicy(route core.ApiRoute) routing.Policy {
	policy := route.Policy()
	policy.BodyLimit = route.BodyLimitForAPI()
	return policy
}

func routeFactsOf(route core.ApiRoute) RouteFacts {
	facts := RouteFacts{
		Method: route.Method, V2: route.Version == core.ApiV2, Decoded: route.Decoded(),
		ApproveStates: route.ApproveStates, List: core.RouteIndexListOf(route), Position: core.RouteIndexPositionOf(route),
		Body: route.Body.Kind, BodyNamesWriter: usecases.BodyDeclaresMember(route.Body, "actor"),
		AddressesSessions: access.AddressesOneSession(route) || access.AddressesSessions(route.Body),
		ActsAsPerson:      slices.Contains(requestkit.CallerRuleScopes(route.Caller), model.ScopePerson), Keyed: usecases.KeyedMethod(route),
		Tagged: route.TagsItsAnswers(), ReportsRecipients: core.ReportsWriteRecipients(route), AmbiguousID: route.AnswersAmbiguousID(),
		DeletedDocument: route.AnswersDeletedDocument(),
		Problem:         heldToRefusals(route),
	}
	if query, err := core.CompileV2Query(route.Query); err == nil {
		_, facts.Offset = query.Field("offset")
	}
	return facts
}

func CodeStatus(code apicode.Code) any {
	if code.StatusFromCall() {
		return "*"
	}
	return code.Status()
}

func (e *openAPIEmitter) writeCodeList(spec *openapi31.Spec, codes []apicode.Code) {
	listed := map[string]any{}
	for _, code := range codes {
		if !code.InV2() {
			continue
		}
		status := CodeStatus(code)
		if held, named := listed[code.Name()]; named && held != status {
			e.fail("the code %s is answered at %v and at %v: one name has one status", code.Name(), held, status)
		}
		listed[code.Name()] = status
	}
	spec.WithMapOfAnythingItem("components", map[string]any{
		"schemas":         spec.ComponentsEns().Schemas,
		"x-refusal-codes": listed,
	})
	spec.Components = nil
}

func (e *openAPIEmitter) parameters(
	route core.ApiRoute,
	shape core.RouteShape,
) ([]openapi31.ParameterOrReference, error) {
	var parameters []openapi31.ParameterOrReference
	for _, name := range openAPIPathParameters(route.Pattern) {
		parameter := openapi31.Parameter{
			Name:   name,
			In:     openapi31.ParameterInPath,
			Schema: map[string]any{"type": "string"},
		}
		parameter.WithRequired(true)
		parameters = append(parameters, openapi31.ParameterOrReference{Parameter: &parameter})
	}
	var query []openapi31.ParameterOrReference
	var err error
	switch {
	case route.Decoded():
		query, err = v2QueryParameters(route)
	case shape.Params != nil:
		query, err = e.queryParameters(shape.Params)
	}
	if err != nil {
		return nil, err
	}
	parameters = append(parameters, query...)
	if route.Version == core.ApiV2 && usecases.KeyedMethod(route) {
		keyPattern := strings.TrimSuffix(strings.TrimPrefix(contracts.IdempotencyKeyPattern, "^"), "$")
		keyUse := "Required with invocation headers; otherwise optional."
		if route.RequiresRequestKey {
			keyUse = "This route refuses a write without it."
		}
		for _, header := range []struct {
			name, description string
			schema            map[string]any
		}{
			{
				name: contracts.IdempotencyKeyHeader,
				description: "Send once as a bare key or an RFC 9651 String. Quoted and bare spellings name " +
					"the same logical key; replies echo this request's spelling. With invocation headers " +
					"it is a step key, separate from plain keys. " + keyUse,
				schema: map[string]any{
					"type":    "string",
					"pattern": `^[ \t]*(?:` + keyPattern + `|"` + keyPattern + `")[ \t]*$`,
				},
			},
			{
				name: contracts.DispatchInvocationIDHeader,
				description: "Opaque, case-sensitive invocation id in the key alphabet. Send once together with " +
					contracts.DispatchInvocationDigestHeader + " and a valid " + contracts.IdempotencyKeyHeader +
					". Omit both invocation headers for a plain keyed write.",
				schema: map[string]any{
					"type": "string", "minLength": 1, "maxLength": contracts.IdempotencyKeyMax,
					"pattern": contracts.IdempotencyKeyPattern,
				},
			},
			{
				name: contracts.DispatchInvocationDigestHeader,
				description: "The caller's SHA-256 of the invocation's inputs: exactly 64 ASCII hexadecimal digits, " +
					"compared byte-for-byte including case. Send once together with " + contracts.DispatchInvocationIDHeader +
					" and a valid " + contracts.IdempotencyKeyHeader +
					". A different digest for the same live invocation is 422 KEY_REUSED and runs nothing.",
				schema: map[string]any{"type": "string", "pattern": "^[0-9A-Fa-f]{64}$", "maxLength": 64},
			},
		} {
			parameter := openapi31.Parameter{Name: header.name, In: openapi31.ParameterInHeader, Schema: header.schema}
			parameter.WithDescription(header.description)
			if route.RequiresRequestKey && header.name == contracts.IdempotencyKeyHeader {
				parameter.WithRequired(true)
			}
			parameters = append(parameters, openapi31.ParameterOrReference{Parameter: &parameter})
		}
	}
	if route.NoSession {
		return parameters, nil
	}
	session := openapi31.Parameter{
		Name:   "session",
		In:     openapi31.ParameterInQuery,
		Schema: map[string]any{"type": "string"},
	}
	session.WithDescription(routing.SessionParameterDescription)
	return append(parameters, openapi31.ParameterOrReference{Parameter: &session}), nil
}

func openAPIPathParameters(pattern string) []string {
	var names []string
	for _, segment := range strings.Split(pattern, "/") {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			names = append(names, segment[1:len(segment)-1])
		}
	}
	return names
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

func v2QueryParameters(route core.ApiRoute) ([]openapi31.ParameterOrReference, error) {
	query, err := core.CompileV2Query(route.Query)
	if err != nil {
		return nil, err
	}
	fields := slices.Clone(query.Fields)
	slices.SortFunc(fields, func(left, right routing.QueryField) int { return slices.Compare(left.Index, right.Index) })
	parameters := make([]openapi31.ParameterOrReference, 0, len(fields))
	for _, field := range fields {
		parameter := &openapi31.Parameter{
			Name:   field.Key,
			In:     openapi31.ParameterInQuery,
			Schema: openAPIQueryFieldSchema(field, route.List),
		}
		if field.Required {
			parameter.WithRequired(true)
		}
		if field.Comma {
			parameter.WithMapOfAnythingItem("x-comma-list", true)
		}
		if field.Kind == routing.QueryLimit && query.Rendering != nil {
			parameter.WithDescription(routing.IncludedPageText(route.List, query.Rendering.Renders) +
				routing.RendersEachRowText(query.Rendering.Renders) + ".")
		}
		parameters = append(parameters, openapi31.ParameterOrReference{Parameter: parameter})
	}
	return parameters, nil
}

func openAPIQueryFieldSchema(field routing.QueryField, bounds routing.ListBounds) map[string]any {
	switch field.Kind {
	case routing.QueryLimit:
		least, fallback, most := bounds.Limits()
		schema := map[string]any{"type": "integer", "minimum": least}
		if !bounds.Whole {
			schema["maximum"], schema["default"] = most, fallback
		}
		return schema
	case routing.QueryOffset:
		return map[string]any{"type": "integer", "minimum": 0, "default": 0}
	case routing.QuerySortValue:
		values := make([]string, 0, 2*len(field.Enum))
		for _, sortable := range field.Enum {
			values = append(values, sortable, "-"+sortable)
		}
		order := field.Fallback.Interface().(routing.QuerySort)
		fallback := order.Field
		if order.Descending {
			fallback = "-" + fallback
		}
		return map[string]any{"type": "string", "enum": values, "default": fallback}
	}
	scalar := openAPIQueryScalarSchema(field)
	switch field.Kind {
	case routing.QueryList:
		return map[string]any{"type": "array", "items": scalar}
	case routing.QueryFilterValue:
		return map[string]any{"anyOf": []any{scalar, map[string]any{"const": routing.QueryNone}}}
	case routing.QueryOne:
		if field.HasFallback {
			scalar["default"] = field.Fallback.Interface()
		}
	}
	return scalar
}

func openAPIQueryScalarSchema(field routing.QueryField) map[string]any {
	switch {
	case field.Scalar == routing.TimeType():
		return map[string]any{"type": "string", "format": "date-time"}
	case field.Scalar.Kind() == reflect.String:
		schema := map[string]any{"type": "string"}
		if len(field.Enum) > 0 {
			schema["enum"] = slices.Clone(field.Enum)
		}
		return schema
	case field.Scalar.Kind() == reflect.Bool:
		return map[string]any{"type": "boolean"}
	}
	schema := map[string]any{"type": "integer"}
	if field.Min != nil {
		schema["minimum"] = *field.Min
	}
	if field.Max != nil {
		schema["maximum"] = *field.Max
	}
	return schema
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

func (e *openAPIEmitter) responses(route core.ApiRoute, shape core.RouteShape, facts RouteFacts) (*openapi31.Responses, error) {
	if shape.Opaque != "" && len(shape.OpaqueContentTypes) == 0 {
		return nil, fmt.Errorf("%s %s answers bytes Dispatch does not model and names no "+
			"content type for them (routeShape.OpaqueContentTypes)", route.Method, route.Pattern)
	}
	var plainBody refusalform.ErrorBody
	plain, err := e.schema(plainBody)
	if err != nil {
		return nil, err
	}

	set := answerSetOf(shape)
	keptRefusals := map[int][]map[string]any{}
	if facts.Problem {
		set.Refusals = nil
		for _, refusal := range shape.Refusals {
			if refusal.Status >= http.StatusBadRequest {
				set.Refusals = append(set.Refusals, refusal)
				continue
			}
			schema, err := e.schema(refusal.Body)
			if err != nil {
				return nil, err
			}
			keptRefusals[refusal.Status] = append(keptRefusals[refusal.Status], schema)
		}
	}
	var problem map[string]any
	if e.version == core.ApiV2 {
		var problemBody dispatchwire.Problem
		if problem, err = e.schema(problemBody); err != nil {
			return nil, err
		}
	}
	form, mediaType, refusal := refusalform.V2, "application/json", plain
	if facts.Problem {
		form, mediaType, refusal = refusalform.V2Problem, refusalform.ProblemContentType, problem
	}
	stepped := facts.V2 && facts.Keyed
	if stepped {
		if refusal, err = e.invocationSteppedRefusal(refusal, form); err != nil {
			return nil, err
		}
	}

	responses := &openapi31.Responses{}
	for _, entry := range ResponseSet(set, facts) {
		switch {
		case facts.Problem && entry.Status >= http.StatusBadRequest:
			entry.MediaType = refusalform.ProblemContentType
		case facts.Problem && entry.Status/100 == 2 && entry.Status != http.StatusNoContent && facts.Keyed:
			if entry.Problem, err = e.keptRefusalProblem(keptRefusals[entry.Status], problem); err != nil {
				return nil, fmt.Errorf("%s %s's %d: %w", route.Method, route.Pattern, entry.Status, err)
			}
			delete(keptRefusals, entry.Status)
		}
		response, err := e.response(entry, refusal, problem, form, stepped)
		if err != nil {
			return nil, err
		}
		responses.WithMapOfResponseOrReferenceValuesItem(
			fmt.Sprintf("%d", entry.Status), openapi31.ResponseOrReference{Response: response})
	}
	if len(keptRefusals) > 0 {
		return nil, fmt.Errorf("%s %s declares a refusal at %d, a status below 400 at which only the ANSWER_NOT_KEPT of a keyed write in the problem form is a refusal",
			route.Method, route.Pattern, slices.Sorted(maps.Keys(keptRefusals))[0])
	}
	description := routing.DefaultRefusalDescription
	if facts.Problem {
		description = problemRefusalDescription
	}
	responses.WithDefault(refusalResponse(mediaType, refusal, description))
	return responses, nil
}

const problemRefusalDescription = "A refusal: an RFC 9457 problem of its code and its message, which every refusal this route does " +
	"not give a richer body writes (writeError)."

func refusalResponse(mediaType string, refusal map[string]any, description string) openapi31.ResponseOrReference {
	return openapi31.ResponseOrReference{Response: (&openapi31.Response{
		Headers: openAPIAnswerHeaders(),
		Content: map[string]openapi31.MediaType{mediaType: {Schema: refusal}},
	}).WithDescription(description)}
}

func (e *openAPIEmitter) response(entry routing.ResponseEntry, refusal, problem map[string]any, form refusalform.Form, stepped bool) (*openapi31.Response, error) {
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
		if entry.MediaType == refusalform.ProblemContentType {
			if schema, err = e.problemSchema(schema, problem); err != nil {
				return nil, err
			}
		}
		if stepped && entry.Status >= http.StatusBadRequest {
			if schema, err = e.invocationSteppedRefusal(schema, form); err != nil {
				return nil, err
			}
		}
		bodies = append(bodies, schema)
	}
	object, err := routing.StatusResponse(entry, bodies, refusal)
	if err != nil {
		return nil, err
	}
	response, err := openAPIResponse(object)
	if err != nil {
		return nil, err
	}
	headers := openAPIAnswerHeaders()
	maps.Copy(headers, response.Headers)
	response.Headers = headers
	return response, nil
}

func openAPIResponse(object map[string]any) (*openapi31.Response, error) {
	if _, headed := object["headers"]; headed {
		encoded, err := json.Marshal(object)
		if err != nil {
			return nil, err
		}
		response := &openapi31.Response{}
		if err := json.Unmarshal(encoded, response); err != nil {
			return nil, err
		}
		return response, nil
	}
	description, _ := object["description"].(string)
	response := &openapi31.Response{Description: description}
	if content, ok := object["content"].(map[string]any); ok {
		response.Content = make(map[string]openapi31.MediaType, len(content))
		for contentType, media := range content {
			schema, _ := media.(map[string]any)["schema"].(map[string]any)
			response.Content[contentType] = openapi31.MediaType{Schema: schema}
		}
	}
	return response, nil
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

const openAPICallerHeaderText = "The identity and cut GET /api/v2/me answers for the request's credential, every " +
	"member but member_kind and admin, as an RFC 9651 Dictionary; absent where no credential resolved."

func openAPIAnswerHeaders() map[string]openapi31.HeaderOrReference {
	header := (&openapi31.Header{}).WithDescription(openAPICallerHeaderText).WithSchema(map[string]any{"type": "string"})
	return map[string]openapi31.HeaderOrReference{requestkit.CallerHeader: {Header: header}}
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

func (e *openAPIEmitter) invocationSteppedRefusal(schema map[string]any, form refusalform.Form) (map[string]any, error) {
	step, err := e.schema(invocations.Step{})
	if err != nil {
		return nil, err
	}
	return e.steppedSchema(schema, refusalform.InvocationStepsMember(form), map[string]any{"type": "array", "items": step})
}

func (e *openAPIEmitter) steppedSchema(schema map[string]any, member string, steps map[string]any) (map[string]any, error) {
	if reference, named := schema["$ref"].(string); named {
		return e.steppedComponent(strings.TrimPrefix(reference, routing.SchemaPrefix), member, steps)
	}
	for _, union := range []string{"anyOf", "oneOf"} {
		choices, held := schema[union].([]any)
		if !held {
			continue
		}
		extended := make([]any, 0, len(choices))
		for _, choice := range choices {
			branch, isSchema := choice.(map[string]any)
			if !isSchema {
				return nil, fmt.Errorf("a refusal's %s has a branch that is no schema", union)
			}
			stepped, err := e.steppedSchema(branch, member, steps)
			if err != nil {
				return nil, err
			}
			extended = append(extended, stepped)
		}
		copied := maps.Clone(schema)
		copied[union] = extended
		return copied, nil
	}
	own, isObject := schema["properties"].(map[string]any)
	if !isObject {
		return nil, fmt.Errorf("a refusal of a keyed /api/v2 write is no object with room for its invocation steps: %v", schema)
	}
	if _, clash := own[member]; clash {
		return schema, nil
	}
	copied := maps.Clone(schema)
	properties := maps.Clone(own)
	properties[member] = steps
	copied["properties"] = properties
	return copied, nil
}

func (e *openAPIEmitter) steppedComponent(name, member string, steps map[string]any) (map[string]any, error) {
	stepped := name + "WithInvocationSteps"
	if owner, taken := e.schemaOwners[stepped]; taken {
		return nil, fmt.Errorf("the refusal schema %s is a name %s already takes", stepped, routing.GoTypeName(owner))
	}
	components := e.reflector.SpecEns().ComponentsEns()
	switch steppedBy, declared := e.steppedMembers[stepped]; {
	case declared && steppedBy != member:
		return nil, fmt.Errorf("the refusal schema %s holds the invocation's steps under %s, not under %s", stepped, steppedBy, member)
	case !declared:
		e.steppedMembers[stepped] = member
		encoded, err := json.Marshal(components.Schemas[name])
		if err != nil {
			return nil, fmt.Errorf("copy the schema %s: %w", name, err)
		}
		var copied map[string]any
		if err := json.Unmarshal(encoded, &copied); err != nil {
			return nil, fmt.Errorf("copy the schema %s: %w", name, err)
		}
		widened, err := e.steppedSchema(copied, member, steps)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		components.WithSchemasItem(stepped, widened)
	}
	return map[string]any{"$ref": routing.SchemaPrefix + stepped}, nil
}
