//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
)

type OpenAPIDocumentForTest struct {
	Paths      map[string]map[string]OpenAPIOperationForTest `json:"paths"`
	Components struct {
		Schemas      map[string]json.RawMessage `json:"schemas"`
		RefusalCodes map[string]any             `json:"x-refusal-codes"`
	} `json:"components"`
}

type OpenAPIOperationForTest struct {
	ID           string         `json:"operationId"`
	Description  string         `json:"description"`
	TestHook     bool           `json:"x-test-hook"`
	RefusalCodes map[string]any `json:"x-refusal-codes"`
	Parameters   []struct {
		Name        string `json:"name"`
		In          string `json:"in"`
		Description string `json:"description"`
	} `json:"parameters"`
}

func WalkOpenAPI(node any, path string, visit func(path string, m map[string]any)) {
	switch value := node.(type) {
	case map[string]any:
		visit(path, value)
		for key, child := range value {
			WalkOpenAPI(child, path+"/"+key, visit)
		}
	case []any:
		for index, child := range value {
			WalkOpenAPI(child, fmt.Sprintf("%s/%d", path, index), visit)
		}
	}
}

func OpenAPIAt(node map[string]any, path ...string) map[string]any {
	for _, key := range path {
		node, _ = node[key].(map[string]any)
	}
	return node
}
