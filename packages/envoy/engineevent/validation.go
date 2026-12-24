// Package engineevent holds the Go form of Dispatch's engine contract: the payloads of the engine
// events, the requests an architect and the daemon send, and the records Dispatch answers, all
// generated from packages/contracts/schemas/engine-*.schema.json.
package engineevent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const schemaBase = "https://dispatch.invalid/"

var schemaFiles = []struct{ name, source string }{
	{"engine-events.schema.json", EventJSONSchema},
	{"engine-requests.schema.json", RequestJSONSchema},
	{"engine-records.schema.json", RecordJSONSchema},
}

var compiledSchemas = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	for _, file := range schemaFiles {
		document, err := jsonschema.UnmarshalJSON(strings.NewReader(file.source))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file.name, err)
		}
		if err := compiler.AddResource(schemaBase+file.name, document); err != nil {
			return nil, err
		}
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, file := range schemaFiles {
		var defs struct {
			Defs map[string]json.RawMessage `json:"$defs"`
		}
		if err := json.Unmarshal([]byte(file.source), &defs); err != nil {
			return nil, err
		}
		for definition := range defs.Defs {
			schema, err := compiler.Compile(schemaBase + file.name + "#/$defs/" + definition)
			if err != nil {
				return nil, err
			}
			schemas[definition] = schema
		}
	}
	return schemas, nil
})

// Validator checks a JSON document against one definition of the engine schemas, named as
// its $defs key, such as EngineWorkDecisionRequest or work.session_requested.
func Validator(definition string) (func([]byte) error, error) {
	schemas, err := compiledSchemas()
	if err != nil {
		return nil, err
	}
	schema, ok := schemas[definition]
	if !ok {
		return nil, fmt.Errorf("the engine schemas define no %s", definition)
	}
	return func(data []byte) error {
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return err
		}
		return schema.Validate(value)
	}, nil
}

// Definition is one definition of the engine schemas, named as its $defs key, with every
// reference it makes written in place, so it stands alone as a schema of OpenAPI 3.1.
func Definition(definition string) (map[string]any, error) {
	documents := make(map[string]map[string]any, len(schemaFiles))
	for _, file := range schemaFiles {
		var document struct {
			Defs map[string]any `json:"$defs"`
		}
		if err := json.Unmarshal([]byte(file.source), &document); err != nil {
			return nil, err
		}
		documents[file.name] = document.Defs
	}
	var inline func(file string, node any) (any, error)
	inline = func(file string, node any) (any, error) {
		switch value := node.(type) {
		case map[string]any:
			if ref, ok := value["$ref"].(string); ok {
				source, name, _ := strings.Cut(ref, "#/$defs/")
				if source == "" {
					source = file
				}
				target, ok := documents[source][name]
				if !ok {
					return nil, fmt.Errorf("the engine schemas define no %s", ref)
				}
				return inline(source, target)
			}
			out := make(map[string]any, len(value))
			for key, member := range value {
				written, err := inline(file, member)
				if err != nil {
					return nil, err
				}
				out[key] = written
			}
			return out, nil
		case []any:
			out := make([]any, len(value))
			for index, member := range value {
				written, err := inline(file, member)
				if err != nil {
					return nil, err
				}
				out[index] = written
			}
			return out, nil
		}
		return node, nil
	}
	for _, file := range schemaFiles {
		if root, ok := documents[file.name][definition]; ok {
			written, err := inline(file.name, root)
			if err != nil {
				return nil, err
			}
			return written.(map[string]any), nil
		}
	}
	return nil, fmt.Errorf("the engine schemas define no %s", definition)
}
