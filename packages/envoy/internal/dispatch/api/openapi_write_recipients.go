package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// recipientAnswer copies only a write's top-level schema. Shared read rows stay unchanged,
// including closed v2 rows. Non-object writes also describe the negotiated value wrapper.
func (e *openAPIEmitter) recipientAnswer(route apiRoute, schema map[string]any) (map[string]any, error) {
	recipients, err := e.schema(model.WriteRecipients{})
	if err != nil {
		return nil, err
	}
	if reference, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(reference, openAPISchemaPrefix)
		components := e.reflector.SpecEns().ComponentsEns()
		encoded, err := json.Marshal(components.Schemas[name])
		if err != nil {
			return nil, err
		}
		var copied map[string]any
		if err := json.Unmarshal(encoded, &copied); err != nil {
			return nil, err
		}
		if own, ok := copied["properties"].(map[string]any); ok {
			if _, present := own["write_recipients"]; present {
				return schema, nil
			}
		}
		name += "WithRecipients"
		if _, occupied := e.schemaOwners[name]; occupied {
			return nil, fmt.Errorf("write wrapper %s conflicts with a Go schema", name)
		}
		extended, err := e.recipientAnswer(route, copied)
		if err != nil {
			return nil, err
		}
		components.WithSchemasItem(name, extended)
		return map[string]any{"$ref": openAPISchemaPrefix + name}, nil
	}
	for _, union := range []string{"anyOf", "oneOf"} {
		if choices, ok := schema[union].([]any); ok {
			extended := make([]any, 0, len(choices))
			for _, choice := range choices {
				branch, ok := choice.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("write union %s has a non-schema branch", union)
				}
				answer, err := e.recipientAnswer(route, branch)
				if err != nil {
					return nil, err
				}
				extended = append(extended, answer)
			}
			return map[string]any{union: extended}, nil
		}
	}
	if own, ok := schema["properties"].(map[string]any); ok {
		copied := maps.Clone(schema)
		properties := maps.Clone(own)
		properties["write_recipients"] = recipients
		copied["properties"] = properties
		return copied, nil
	}
	_, array := schema["items"]
	if array || schema["type"] == "null" {
		wrapper := map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"value"},
			"properties": map[string]any{"value": schema, "write_recipients": recipients},
		}
		return map[string]any{"anyOf": []any{schema, wrapper}}, nil
	}
	return map[string]any{"allOf": []any{schema, map[string]any{
		"type": "object", "properties": map[string]any{"write_recipients": recipients},
	}}}, nil
}
