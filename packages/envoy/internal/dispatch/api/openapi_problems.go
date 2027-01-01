package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func (e *openAPIEmitter) problemSchema(schema, problem map[string]any) (map[string]any, error) {
	reference, _ := schema["$ref"].(string)
	bodyName, named := strings.CutPrefix(reference, routing.SchemaPrefix)
	if !named {
		return nil, fmt.Errorf("the refusal body %v is no named struct: a problem's body is a schema of its own", schema)
	}
	if bodyName == routing.SchemaName(reflect.TypeFor[core.ErrorBody]()) {
		return problem, nil
	}
	name := bodyName + "Problem"
	if owner, taken := e.schemaOwners[name]; taken {
		return nil, fmt.Errorf("the problem of %s is %s, a name %s already takes", bodyName, name, routing.GoTypeName(owner))
	}
	components := e.reflector.SpecEns().ComponentsEns()
	if _, declared := components.Schemas[name]; !declared {
		encoded, err := json.Marshal(components.Schemas[bodyName])
		if err != nil {
			return nil, fmt.Errorf("copy the schema %s: %w", bodyName, err)
		}
		var copied map[string]any
		if err := json.Unmarshal(encoded, &copied); err != nil {
			return nil, fmt.Errorf("copy the schema %s: %w", bodyName, err)
		}
		properties, isObject := copied["properties"].(map[string]any)
		problemName, _ := strings.CutPrefix(problem["$ref"].(string), routing.SchemaPrefix)
		header, _ := components.Schemas[problemName]["properties"].(map[string]any)
		if !isObject || header == nil {
			return nil, fmt.Errorf("%s is no object with members a problem's header can stand beside", bodyName)
		}
		headerMembers := refusalform.ProblemHeaderMembers()
		required := make([]any, 0, len(headerMembers))
		for _, member := range headerMembers {
			if _, clash := properties[member]; clash {
				return nil, fmt.Errorf("%s holds %s, a member of a problem's header", bodyName, member)
			}
			properties[member] = header[member]
			required = append(required, member)
		}
		own, _ := copied["required"].([]any)
		copied["required"] = append(required, own...)
		components.WithSchemasItem(name, copied)
	}
	return map[string]any{"$ref": routing.SchemaPrefix + name}, nil
}

func (e *openAPIEmitter) keptRefusalProblem(bodies []map[string]any, problem map[string]any) (map[string]any, error) {
	if len(bodies) == 0 {
		return problem, nil
	}
	shapes := make([]any, 0, len(bodies)+1)
	for _, body := range bodies {
		schema, err := e.problemSchema(body, problem)
		if err != nil {
			return nil, err
		}
		shapes = append(shapes, schema)
	}
	return map[string]any{"anyOf": append(shapes, problem)}, nil
}
