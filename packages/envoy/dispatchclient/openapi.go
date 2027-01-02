package dispatchclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Document holds the operations declared by one Dispatch OpenAPI document.
type Document struct {
	paths       map[string]map[string]Operation
	invocations bool
}

// Operation holds an operation's accepted query keys and top-level JSON request body members.
type Operation struct {
	QueryKeys   []string
	BodyMembers []string
}

// Operation reads the declaration for an HTTP method and a route template.
func (d Document) Operation(method, path string) (Operation, bool) {
	op, ok := d.paths[path][strings.ToLower(method)]
	return Operation{QueryKeys: slices.Clone(op.QueryKeys), BodyMembers: slices.Clone(op.BodyMembers)}, ok
}

type openAPISpec struct {
	Paths       map[string]map[string]json.RawMessage `json:"paths"`
	Invocations bool                                  `json:"x-dispatch-invocations"`
	Components  openAPIComponents                     `json:"components"`
}

type openAPIComponents struct {
	Parameters    map[string]openAPIParameter   `json:"parameters"`
	RequestBodies map[string]openAPIRequestBody `json:"requestBodies"`
	Schemas       map[string]openAPISchema      `json:"schemas"`
}

type openAPIOperation struct {
	Parameters  []openAPIParameter `json:"parameters"`
	RequestBody openAPIRequestBody `json:"requestBody"`
}

type openAPIParameter struct {
	Ref  string `json:"$ref"`
	Name string `json:"name"`
	In   string `json:"in"`
}

type openAPIRequestBody struct {
	Ref     string `json:"$ref"`
	Content map[string]struct {
		Schema openAPISchema `json:"schema"`
	} `json:"content"`
}

type openAPISchema struct {
	Ref        string                     `json:"$ref"`
	Properties map[string]json.RawMessage `json:"properties"`
	AllOf      []openAPISchema            `json:"allOf"`
	AnyOf      []openAPISchema            `json:"anyOf"`
	OneOf      []openAPISchema            `json:"oneOf"`
}

// ParseDocument reads the HTTP operations and the invocation declaration from a Dispatch
// OpenAPI document. Local component references are resolved without fetching external documents.
func ParseDocument(body []byte) (Document, error) {
	var spec *openAPISpec
	if err := json.Unmarshal(body, &spec); err != nil {
		return Document{}, err
	}
	if spec == nil {
		return Document{}, errors.New("OpenAPI document is null")
	}
	doc := Document{paths: make(map[string]map[string]Operation, len(spec.Paths)), invocations: spec.Invocations}
	for path, item := range spec.Paths {
		var pathParams []openAPIParameter
		if raw, found := item["parameters"]; found {
			if err := json.Unmarshal(raw, &pathParams); err != nil {
				return Document{}, fmt.Errorf("OpenAPI parameters of %s: %w", path, err)
			}
		}
		ops := make(map[string]Operation)
		for _, method := range [...]string{"get", "put", "post", "delete", "options", "head", "patch", "trace"} {
			raw, found := item[method]
			if !found {
				continue
			}
			var op *openAPIOperation
			if err := json.Unmarshal(raw, &op); err != nil {
				return Document{}, fmt.Errorf("OpenAPI operation %s %s: %w", method, path, err)
			}
			if op != nil {
				ops[method] = spec.Components.operation(pathParams, *op)
			}
		}
		doc.paths[path] = ops
	}
	return doc, nil
}

func (c openAPIComponents) operation(pathParams []openAPIParameter, op openAPIOperation) Operation {
	var queryKeys []string
	if len(pathParams)+len(op.Parameters) != 0 {
		keys := make(map[string]struct{})
		for _, params := range [][]openAPIParameter{pathParams, op.Parameters} {
			for _, param := range params {
				if name, ok := componentName(param.Ref, "#/components/parameters/"); ok {
					param = c.Parameters[name]
				}
				if param.In == "query" && param.Name != "" {
					keys[param.Name] = struct{}{}
				}
			}
		}
		queryKeys = slices.Sorted(maps.Keys(keys))
	}
	body := op.RequestBody
	if name, ok := componentName(body.Ref, "#/components/requestBodies/"); ok {
		body = c.RequestBodies[name]
	}
	members := make(map[string]struct{})
	for _, contentType := range [...]string{"application/json", "multipart/form-data"} {
		if media, ok := body.Content[contentType]; ok {
			c.collectMembers(media.Schema, members, make(map[string]bool))
		}
	}
	return Operation{QueryKeys: queryKeys, BodyMembers: slices.Sorted(maps.Keys(members))}
}

func (c openAPIComponents) collectMembers(schema openAPISchema, members map[string]struct{}, seen map[string]bool) {
	if name, ok := componentName(schema.Ref, "#/components/schemas/"); ok && !seen[name] {
		seen[name] = true
		c.collectMembers(c.Schemas[name], members, seen)
	}
	for name := range schema.Properties {
		members[name] = struct{}{}
	}
	for _, alternatives := range [][]openAPISchema{schema.AllOf, schema.AnyOf, schema.OneOf} {
		for _, alternative := range alternatives {
			c.collectMembers(alternative, members, seen)
		}
	}
}

func componentName(ref, prefix string) (string, bool) {
	name, ok := strings.CutPrefix(ref, prefix)
	if !ok {
		return "", false
	}
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(name), true
}
