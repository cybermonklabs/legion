package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type schemaProperty struct {
	Type                 string          `json:"type"`
	Ref                  string          `json:"$ref"`
	Items                *schemaProperty `json:"items"`
	AdditionalProperties *schemaProperty `json:"additionalProperties"`
}

type integerSchema struct {
	Resources map[string]struct {
		InputProperties map[string]schemaProperty `json:"inputProperties"`
	} `json:"resources"`
	Types map[string]struct {
		Properties map[string]schemaProperty `json:"properties"`
	} `json:"types"`
}

func refuseFractionalIntegers(prov p.Provider) p.Provider {
	getSchema, construct := prov.GetSchema, prov.Construct
	var once sync.Once
	var schema integerSchema
	var schemaErr error
	prov.Construct = func(ctx context.Context, req p.ConstructRequest) (p.ConstructResponse, error) {
		once.Do(func() {
			resp, err := getSchema(context.WithoutCancel(ctx), p.GetSchemaRequest{})
			if err != nil {
				schemaErr = fmt.Errorf("reading the schema to check integer inputs: %w", err)
				return
			}
			if err := json.Unmarshal([]byte(resp.Schema), &schema); err != nil {
				schemaErr = fmt.Errorf("decoding the schema to check integer inputs: %w", err)
			}
		})
		if schemaErr != nil {
			return p.ConstructResponse{}, schemaErr
		}
		typ, name := string(req.Urn.Type()), req.Urn.Name()
		if bus.HoldsSeed(name) {
			return construct(ctx, req)
		}
		if refusal := schema.fractional(schema.Resources[typ].InputProperties, req.Inputs, "", false); refusal != "" {
			return p.ConstructResponse{}, fmt.Errorf("%s %s: %s", typ, name, refusal)
		}
		return construct(ctx, req)
	}
	return prov
}

func (s integerSchema) fractional(props map[string]schemaProperty, inputs property.Map, prefix string, secret bool) string {
	for key, value := range inputs.AllStable {
		spec, ok := props[key]
		if !ok {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if refusal := s.fractionalValue(spec, value, path, secret); refusal != "" {
			return refusal
		}
	}
	return ""
}

func (s integerSchema) fractionalValue(spec schemaProperty, value property.Value, path string, secret bool) string {
	secret = secret || value.Secret()
	switch {
	case value.IsComputed() || value.IsNull():
		return ""
	case spec.Type == "integer" && value.IsNumber():
		n := value.AsNumber()
		whole := n == math.Trunc(n)
		inRange := n >= math.MinInt64 && n < math.MaxInt64
		switch {
		case whole && inRange:
			return ""
		case secret:
			return path + " must be a whole number within the 64-bit integer range (not echoed, as it is secret)"
		case whole || math.IsInf(n, 0):
			return fmt.Sprintf("%s %s is outside the 64-bit integer range", path, strconv.FormatFloat(n, 'g', -1, 64))
		}
		return fmt.Sprintf("%s %s must be a whole number", path, strconv.FormatFloat(n, 'g', -1, 64))
	case spec.Ref != "" && value.IsMap():
		ref := strings.TrimPrefix(spec.Ref, "#/types/")
		return s.fractional(s.Types[ref].Properties, value.AsMap(), path, secret)
	case spec.Type == "array" && spec.Items != nil && value.IsArray():
		for i, item := range value.AsArray().All {
			if refusal := s.fractionalValue(*spec.Items, item, fmt.Sprintf("%s[%d]", path, i), secret); refusal != "" {
				return refusal
			}
		}
	case spec.Type == "object" && spec.AdditionalProperties != nil && value.IsMap():
		for key, item := range value.AsMap().AllStable {
			itemPath := fmt.Sprintf("%s[%q]", path, key)
			if bus.HoldsSeed(key) {
				itemPath = path + "[a key not echoed, as it holds an nkey seed]"
			}
			if refusal := s.fractionalValue(*spec.AdditionalProperties, item, itemPath, secret); refusal != "" {
				return refusal
			}
		}
	}
	return ""
}
