//go:build testhooks

package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// Each operation of the test hooks' OpenAPI document, which the testhooks build renders from its
// route table, has one request in hookRequests, and each request names one of them, so the
// production build's 404 run (TestTheProductionBuildServesNoHook) reaches every hook.
func TestTheHookRequestsAreEveryHookOfTheTestHooksDocument(t *testing.T) {
	t.Parallel()
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatalf("render the OpenAPI documents: %v", err)
	}
	var documented []string
	for _, file := range files {
		if file.Path != api.OpenAPITestHooksDocumentPath {
			continue
		}
		var document struct {
			Paths map[string]map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			t.Fatalf("decode %s: %v", file.Path, err)
		}
		for path, item := range document.Paths {
			for method := range item {
				switch method {
				case "get", "put", "post", "delete", "patch":
					documented = append(documented, strings.ToUpper(method)+" "+path)
				}
			}
		}
	}
	if len(documented) == 0 {
		t.Fatalf("RenderOpenAPI answered no operation of %s", api.OpenAPITestHooksDocumentPath)
	}
	requested := make([]string, 0, len(hookRequests))
	for _, request := range hookRequests {
		path, _, _ := strings.Cut(request.path, "?")
		requested = append(requested, request.method+" "+path)
	}
	slices.Sort(documented)
	slices.Sort(requested)
	if !slices.Equal(requested, documented) {
		t.Fatalf("hookRequests names\n%s\nwant one request of each operation of the test hooks' document:\n%s",
			strings.Join(requested, "\n"), strings.Join(documented, "\n"))
	}
}
