// Package engineevent holds the Go form of Dispatch's engine contract: the payloads of the engine
// events, the requests an architect and the daemon send, and the records Dispatch answers, all
// generated from packages/contracts/schemas/engine-*.schema.json.
package engineevent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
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

var compiledSchemas = sync.OnceValues(func() (*jsonschema.Compiler, error) {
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
	return compiler, nil
})

var validators sync.Map

// Validator checks a JSON document against one definition of the engine schemas, named as
// its $defs key, such as EngineWorkDecisionRequest or work.session_requested.
func Validator(definition string) (func([]byte) error, error) {
	if cached, ok := validators.Load(definition); ok {
		return cached.(func([]byte) error), nil
	}
	compiler, err := compiledSchemas()
	if err != nil {
		return nil, err
	}
	for _, file := range schemaFiles {
		var defs struct {
			Defs map[string]json.RawMessage `json:"$defs"`
		}
		if err := json.Unmarshal([]byte(file.source), &defs); err != nil {
			return nil, err
		}
		if _, ok := defs.Defs[definition]; !ok {
			continue
		}
		schema, err := compiler.Compile(schemaBase + file.name + "#/$defs/" + definition)
		if err != nil {
			return nil, err
		}
		validate := func(data []byte) error {
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
			if err != nil {
				return err
			}
			return schema.Validate(value)
		}
		validators.Store(definition, validate)
		return validate, nil
	}
	return nil, fmt.Errorf("the engine schemas define no %s", definition)
}

// RequestValidator returns the Validator of a request type of this package, and nil for any
// other type.
func RequestValidator(typ reflect.Type) (func([]byte) error, error) {
	if typ == nil || typ.PkgPath() != reflect.TypeFor[EngineWorkDecisionRequest]().PkgPath() ||
		!strings.HasSuffix(typ.Name(), "Request") {
		return nil, nil
	}
	return Validator(typ.Name())
}
