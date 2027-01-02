package api

import (
	"slices"

	"github.com/swaggest/jsonschema-go"
)

func (State) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "issues", "pendingStatusWrites", "heldOutboxRows", "capabilities", "consumers", "wakesWaiting")
	stateWireOptional(schema, "intakeGiveUps")
	return nil
}

func (ObservedState) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "issues")
	return nil
}

func (IntakeGiveUpsView) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "consumers", "newest")
	return nil
}

func (Issue) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "workers")
	return nil
}

func (Admission) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "active", "waiting", "trees", "blocked", "held")
	return nil
}

func (RepositoriesView) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "live", "withoutWebhookApp", "caches")
	return nil
}

func (PriorityView) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type":["integer","null"],"minimum":0,"maximum":3}`), nil
}

func (StartWaitView) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"anyOf":[{"type":"string"},{"type":"object","properties":{"role":{"type":"string"},"token":{"type":"string"}},"required":["role","token"],"additionalProperties":false}]}`), nil
}

func stateWireNonNull(schema *jsonschema.Schema, names ...string) {
	for _, name := range names {
		if property := schema.Properties[name].TypeObject; property != nil {
			property.RemoveType(jsonschema.Null)
			property.AnyOf = slices.DeleteFunc(property.AnyOf, func(arm jsonschema.SchemaOrBool) bool {
				return arm.TypeObject != nil && arm.TypeObject.HasType(jsonschema.Null) && arm.TypeObject.IsTrivial()
			})
		}
	}
}

func stateWireOptional(schema *jsonschema.Schema, names ...string) {
	schema.Required = slices.DeleteFunc(schema.Required, func(name string) bool { return slices.Contains(names, name) })
}
