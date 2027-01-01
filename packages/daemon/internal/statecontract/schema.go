package statecontract

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/swaggest/jsonschema-go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
)

type Artifact struct {
	Path  string
	Bytes []byte
}

func Render() ([]Artifact, error) {
	var artifacts []Artifact
	for _, root := range []struct {
		path  string
		title string
		value any
	}{
		{"observed-state.schema.json", "ObservedState", api.ObservedState{}},
		{"state-message.schema.json", "StateMessage", stateevent.Message{}},
		{"state.schema.json", "State", api.State{}},
	} {
		emitter := newEmitter()
		if _, message := root.value.(stateevent.Message); message {
			if err := emitter.composeMessage(); err != nil {
				return nil, fmt.Errorf("%s: %w", root.path, err)
			}
		}
		schema, err := emitter.reflect(root.value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", root.path, err)
		}
		schema.WithSchema("http://json-schema.org/draft-07/schema#")
		schema.WithTitle(root.title)
		schema.Definitions = emitter.definitions
		encoded, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", root.path, err)
		}
		artifacts = append(artifacts, Artifact{Path: root.path, Bytes: append(encoded, '\n')})
	}
	return artifacts, nil
}

type emitter struct {
	reflector   jsonschema.Reflector
	definitions map[string]jsonschema.SchemaOrBool
	event       jsonschema.SchemaOrBool
	admission   jsonschema.SchemaOrBool
	settings    jsonschema.SchemaOrBool
	fieldValues map[stateevent.Field]jsonschema.SchemaOrBool
	values      jsonschema.SchemaOrBool
}

func newEmitter() *emitter {
	e := &emitter{definitions: map[string]jsonschema.SchemaOrBool{}}
	e.reflector.DefaultOptions = []func(*jsonschema.ReflectContext){
		jsonschema.ProcessWithoutTags,
		jsonschema.RootRef,
		func(context *jsonschema.ReflectContext) { context.EnvelopNullability = true },
		jsonschema.CollectDefinitions(func(name string, schema jsonschema.Schema) {
			e.definitions[name] = schema.ToSchemaOrBool()
		}),
		jsonschema.InterceptProp(e.property),
		jsonschema.InterceptSchema(e.object),
	}
	return e
}

func (e *emitter) reflect(value any) (jsonschema.Schema, error) {
	schema, err := e.reflector.Reflect(value)
	if err != nil {
		return jsonschema.Schema{}, fmt.Errorf("reflect %T: %w", value, err)
	}
	schema.Definitions = nil
	return schema, nil
}

func (e *emitter) composeMessage() error {
	e.fieldValues = map[stateevent.Field]jsonschema.SchemaOrBool{}
	var union []jsonschema.SchemaOrBool
	for _, field := range append(slices.Clone(stateevent.Fields), stateevent.FieldInTurn) {
		var schema jsonschema.Schema
		if field == stateevent.FieldDesignGate {
			schema.AddType(jsonschema.String)
			for _, raw := range []json.RawMessage{stateevent.GateOpen, stateevent.GateClosed} {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return fmt.Errorf("decode design-gate value %s: %w", raw, err)
				}
				schema.Enum = append(schema.Enum, value)
			}
		} else {
			owner, member, err := fieldDeclaration(field)
			if err != nil {
				return err
			}
			declared, found := owner.FieldByName(member)
			if !found {
				return fmt.Errorf("state field %s names absent %s.%s", field, owner, member)
			}
			typ := declared.Type
			for typ.Kind() == reflect.Pointer {
				typ = typ.Elem()
			}
			if schema, err = e.reflect(reflect.Zero(typ).Interface()); err != nil {
				return err
			}
		}
		nullable := jsonschema.Schema{AnyOf: []jsonschema.SchemaOrBool{schema.ToSchemaOrBool(), jsonschema.Null.ToSchemaOrBool()}}
		e.fieldValues[field] = nullable.ToSchemaOrBool()
		union = append(union, nullable.ToSchemaOrBool())
	}
	e.values = (&jsonschema.Schema{AnyOf: union}).ToSchemaOrBool()
	for _, target := range []struct {
		value any
		into  *jsonschema.SchemaOrBool
	}{
		{record.AdmissionBlock{}, &e.admission},
		{api.Settings{}, &e.settings},
		{stateevent.Event{}, &e.event},
	} {
		schema, err := e.reflect(target.value)
		if err != nil {
			return err
		}
		*target.into = schema.ToSchemaOrBool()
	}
	return nil
}

func fieldDeclaration(field stateevent.Field) (reflect.Type, string, error) {
	observation := reflect.TypeFor[record.IssueObservation]()
	switch field {
	case stateevent.FieldPhase:
		return observation, "Phase", nil
	case stateevent.FieldTree:
		return observation, "Tree", nil
	case stateevent.FieldWaitingOn:
		return observation, "WaitingOn", nil
	case stateevent.FieldStepRole:
		return observation, "StepRole", nil
	case stateevent.FieldGeneration:
		return observation, "Generation", nil
	case stateevent.FieldSlot:
		return reflect.TypeFor[record.Slot](), "Index", nil
	case stateevent.FieldClaim:
		return reflect.TypeFor[api.ObservedClaim](), "State", nil
	case stateevent.FieldInTurn:
		return reflect.TypeFor[api.ObservedClaim](), "InTurn", nil
	default:
		return nil, "", fmt.Errorf("state field %s has no producer value declaration", field)
	}
}

func (e *emitter) property(params jsonschema.InterceptPropParams) error {
	if !params.Processed {
		return nil
	}
	optional := false
	for _, option := range strings.Split(params.Field.Tag.Get("json"), ",")[1:] {
		optional = optional || option == "omitempty" || option == "omitzero"
	}
	if !optional && !slices.Contains(params.ParentSchema.Required, params.Name) {
		params.ParentSchema.Required = append(params.ParentSchema.Required, params.Name)
	}
	if !optional && slices.ContainsFunc(params.PropertySchema.AnyOf, nullSchema) {
		params.PropertySchema.Type = nil
	}
	if optional && !hasRawSchema(params.Field.Type) {
		params.PropertySchema.RemoveType(jsonschema.Null)
		params.PropertySchema.AnyOf = slices.DeleteFunc(params.PropertySchema.AnyOf, nullSchema)
	}
	switch indirect(params.ParentSchema.ReflectType) {
	case reflect.TypeFor[stateevent.Message]():
		if params.Name == "events" {
			params.PropertySchema.RemoveType(jsonschema.Null)
			params.PropertySchema.WithItems(jsonschema.Items{SchemaOrBool: &e.event})
			params.PropertySchema.WithMinItems(1)
		}
	case reflect.TypeFor[stateevent.Event]():
		switch params.Name {
		case "admission":
			*params.PropertySchema = *e.admission.TypeObject
		case "settings":
			*params.PropertySchema = *e.settings.TypeObject
		}
	case reflect.TypeFor[stateevent.FieldChange]():
		if params.Name == "old" || params.Name == "new" {
			*params.PropertySchema = *e.values.TypeObject
		}
	}
	return nil
}

func (e *emitter) object(params jsonschema.InterceptSchemaParams) (bool, error) {
	if !params.Processed || !params.Value.IsValid() {
		return false, nil
	}
	typ := indirect(params.Value.Type())
	if typ.Kind() == reflect.Struct && params.Schema.HasType(jsonschema.Object) {
		params.Schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: new(false)})
	}
	switch typ {
	case reflect.TypeFor[stateevent.Event]():
		params.Schema.Properties["kind"].TypeObject.WithEnum("change", "admission", "boot")
		params.Schema.AllOf = append(params.Schema.AllOf,
			variant("kind", "change", []string{"issue", "changes"}, []string{"admission", "settings", "schemaVersion"}, nil),
			variant("kind", "admission", []string{"admission"}, []string{"issue", "changes", "settings", "schemaVersion"}, nil),
			variant("kind", "boot", []string{"settings", "schemaVersion"}, []string{"issue", "changes", "admission"}, nil))
	case reflect.TypeFor[stateevent.FieldChange]():
		var fields []any
		for _, field := range append(slices.Clone(stateevent.Fields), stateevent.FieldInTurn) {
			fields = append(fields, string(field))
			required, forbidden := []string(nil), []string{"role", "step"}
			if field == stateevent.FieldClaim || field == stateevent.FieldInTurn {
				required, forbidden = []string{"role"}, []string{"step"}
			} else if field == stateevent.FieldDesignGate {
				required, forbidden = []string{"step"}, []string{"role"}
			}
			params.Schema.AllOf = append(params.Schema.AllOf, variant("field", string(field), required, forbidden,
				map[string]jsonschema.SchemaOrBool{"old": e.fieldValues[field], "new": e.fieldValues[field]}))
		}
		params.Schema.Properties["field"].TypeObject.WithEnum(fields...)
	}
	return false, nil
}

func variant(discriminator, value string, required, forbidden []string, properties map[string]jsonschema.SchemaOrBool) jsonschema.SchemaOrBool {
	condition := jsonschema.Schema{Properties: map[string]jsonschema.SchemaOrBool{
		discriminator: (&jsonschema.Schema{}).WithConst(value).ToSchemaOrBool(),
	}, Required: []string{discriminator}}
	body := jsonschema.Schema{Required: required, Properties: properties}
	for _, name := range forbidden {
		if body.Properties == nil {
			body.Properties = map[string]jsonschema.SchemaOrBool{}
		}
		body.Properties[name] = jsonschema.SchemaOrBool{TypeBoolean: new(false)}
	}
	return (&jsonschema.Schema{If: schemaPointer(condition), Then: schemaPointer(body)}).ToSchemaOrBool()
}

func schemaPointer(schema jsonschema.Schema) *jsonschema.SchemaOrBool {
	value := schema.ToSchemaOrBool()
	return &value
}

func hasRawSchema(typ reflect.Type) bool {
	typ = indirect(typ)
	return typ.Implements(reflect.TypeFor[jsonschema.RawExposer]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[jsonschema.RawExposer]())
}

func indirect(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

func nullSchema(schema jsonschema.SchemaOrBool) bool {
	return schema.TypeObject != nil && schema.TypeObject.HasType(jsonschema.Null) && schema.TypeObject.IsTrivial()
}
