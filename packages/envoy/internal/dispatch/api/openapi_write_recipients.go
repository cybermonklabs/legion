package api

import (
	"fmt"
	"maps"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (e *openAPIEmitter) recipientAnswer(schema map[string]any) (map[string]any, error) {
	recipients, err := e.schema(model.WriteRecipients{})
	if err != nil {
		return nil, err
	}
	if reference, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(reference, openAPISchemaPrefix)
		if e.declareInPlace(name, recipients) {
			return schema, nil
		}
		schema = e.reflector.SpecEns().ComponentsEns().Schemas[name]
	}
	if members, ok := schema["allOf"].([]any); ok {
		for _, member := range members {
			branch, _ := member.(map[string]any)
			if reference, ok := branch["$ref"].(string); ok && e.declareInPlace(strings.TrimPrefix(reference, openAPISchemaPrefix), recipients) {
				return schema, nil
			}
		}
	}
	for _, union := range []string{"anyOf", "oneOf"} {
		if choices, ok := schema[union].([]any); ok {
			extended := make([]any, 0, len(choices))
			for _, choice := range choices {
				branch, ok := choice.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("write union %s has a non-schema branch", union)
				}
				answer, err := e.recipientAnswer(branch)
				if err != nil {
					return nil, err
				}
				extended = append(extended, answer)
			}
			copied := maps.Clone(schema)
			copied[union] = extended
			return copied, nil
		}
	}
	if own, ok := schema["properties"].(map[string]any); ok || schema["type"] == "object" && schema["additionalProperties"] == false {
		copied := maps.Clone(schema)
		properties := maps.Clone(own)
		if properties == nil {
			properties = make(map[string]any, 1)
		}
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

func (e *openAPIEmitter) declareInPlace(name string, recipients map[string]any) bool {
	properties, ok := e.reflector.SpecEns().ComponentsEns().Schemas[name]["properties"].(map[string]any)
	if !ok {
		return false
	}
	if _, present := properties["write_recipients"]; !present {
		properties["write_recipients"] = recipients
		e.writeAnswers[name] = true
	}
	return true
}
