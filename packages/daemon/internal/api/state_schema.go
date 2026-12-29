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

func (RepositoriesView) JSONSchemaAnyOf() []any {
	return []any{repositoriesAt152{}}
}

func (RepositoriesView) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "live", "withoutWebhookApp", "caches")
	live := *schema
	live.AnyOf = nil
	schema.AnyOf = append([]jsonschema.SchemaOrBool{live.ToSchemaOrBool()}, schema.AnyOf...)
	schema.Properties = nil
	schema.Required = nil
	schema.AdditionalProperties = nil
	return nil
}

func (repositoriesAt152) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireNonNull(schema, "owners", "mapped", "refused", "withoutWebhookApp", "caches")
	return nil
}

func (TaskCountsView) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireStandIn(schema, "rounds", roundsStandIn)
	return nil
}

func (PhaseView) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireStandIn(schema, "rounds", roundsStandIn)
	return nil
}

func (WaitingLineView) PrepareJSONSchema(schema *jsonschema.Schema) error {
	rootRank := jsonschema.Schema{}
	rootRank.AddType(jsonschema.String)
	schema.Properties["rootRank"] = rootRank.ToSchemaOrBool()
	return nil
}

func (Settings) PrepareJSONSchema(schema *jsonschema.Schema) error {
	stateWireStandIn(schema, "review_round_cap", reviewRoundCapStandIn)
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

func stateWireStandIn(schema *jsonschema.Schema, name string, value int) {
	standIn := jsonschema.Schema{}
	standIn.AddType(jsonschema.Integer)
	standIn.WithConst(value)
	if schema.Properties == nil {
		schema.Properties = map[string]jsonschema.SchemaOrBool{}
	}
	schema.Properties[name] = standIn.ToSchemaOrBool()
}
