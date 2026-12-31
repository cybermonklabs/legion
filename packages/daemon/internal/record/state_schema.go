package record

import "github.com/swaggest/jsonschema-go"

func (AdmissionBlock) PrepareJSONSchema(schema *jsonschema.Schema) error {
	for _, name := range []string{"active", "waiting", "trees", "blocked", "held"} {
		schema.Properties[name].TypeObject.RemoveType(jsonschema.Null)
	}
	return nil
}

func (AdmissionRank) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Properties["order"].TypeObject.RemoveType(jsonschema.Null)
	return nil
}

func (BlockedIssue) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Properties["blockedBy"].TypeObject.RemoveType(jsonschema.Null)
	return nil
}
