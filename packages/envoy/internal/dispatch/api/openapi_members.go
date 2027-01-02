package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (e *openAPIEmitter) interceptProp(p jsonschema.InterceptPropParams) error {
	if p.Field.Tag.Get("jsonschema") == "-" {
		return jsonschema.ErrSkipProperty
	}
	if !p.Processed {
		if e.version == core.ApiV1 && openAPIIssueEligibility(openAPIStructOf(p.ParentSchema.ReflectType), p.Field) {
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
	if err := openAPIEnumAsNumbers(p.PropertySchema, p.Field); err != nil {
		return err
	}
	if err := openAPIEnumOntoItems(p.PropertySchema, p.Field); err != nil {
		return err
	}
	if !openAPIOmitsEmpty(p.Field.Tag.Get("json")) {
		parent := openAPIStructOf(p.ParentSchema.ReflectType)
		throughPointer := openAPIThroughPointer(parent, p.Field)
		leftOut := e.leftOutAtACut[routing.SchemaMember{Owner: parent, Name: p.Name}]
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
		if p.Field.Tag.Get("nullable") == "true" || p.Field.Tag.Get("ornull") == "true" {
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

// openAPIEnumAsNumbers states the values of a number's enum tag as numbers: the library keeps a list
// with commas as text. It refuses a list in JSON, which the library reads and Huma does not, since
// Huma splits each enum tag at its commas.
func openAPIEnumAsNumbers(schema *jsonschema.Schema, field reflect.StructField) error {
	tag := field.Tag.Get("enum")
	if schema == nil || tag == "" || !openAPIIsNumber(field.Type) {
		return nil
	}
	values := strings.Split(tag, ",")
	schema.Enum = make([]any, len(values))
	for index, value := range values {
		number, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("the enum tag of the field %s is %q, and the one of a number lists numbers with a comma between them, as 1,2,4", field.Name, tag)
		}
		schema.Enum[index] = number
	}
	return nil
}

func openAPIIsNumber(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	return reflect.Int <= t.Kind() && t.Kind() <= reflect.Float64 && t.Kind() != reflect.Uintptr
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
	switch name {
	case documentSchemaName(reflect.TypeFor[model.WriteRecipients]()):
		simple["description"] = routing.WriteRecipientAnswerDescription
	case documentSchemaName(reflect.TypeFor[report.TaskChild]()):
		simple["type"] = []any{"object", "null"}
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
