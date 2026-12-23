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

const (
	engineRequestURL = "https://dispatch.invalid/engine-requests.schema.json"
	engineEventURL   = "https://dispatch.invalid/engine-events.schema.json"
)

var requestValidators = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	for _, input := range []struct{ url, source string }{
		{engineRequestURL, RequestJSONSchema}, {engineEventURL, EventJSONSchema},
	} {
		var document any
		if err := json.Unmarshal([]byte(input.source), &document); err != nil {
			return nil, err
		}
		if err := compiler.AddResource(input.url, document); err != nil {
			return nil, err
		}
	}
	var root struct {
		Requests []struct {
			Ref string `json:"$ref"`
		} `json:"anyOf"`
	}
	if err := json.Unmarshal([]byte(RequestJSONSchema), &root); err != nil {
		return nil, err
	}
	validators := make(map[string]*jsonschema.Schema, len(root.Requests))
	for _, request := range root.Requests {
		validator, err := compiler.Compile(engineRequestURL + request.Ref)
		if err != nil {
			return nil, err
		}
		validators[strings.TrimPrefix(request.Ref, "#/$defs/")] = validator
	}
	return validators, nil
})

// RequestValidator returns a validator only for a shared engine request type.
func RequestValidator(typ reflect.Type) (func([]byte) error, error) {
	if typ.PkgPath() != reflect.TypeFor[EngineSessionFactRequest]().PkgPath() || !strings.HasSuffix(typ.Name(), "Request") {
		return nil, nil
	}
	validators, err := requestValidators()
	if err != nil {
		return nil, err
	}
	validator, ok := validators[typ.Name()]
	if !ok {
		return nil, fmt.Errorf("%s has no shared request definition", typ.Name())
	}
	return func(data []byte) error {
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return err
		}
		return validator.Validate(value)
	}, nil
}
