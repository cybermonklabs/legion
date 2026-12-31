//go:build testhooks

package testserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles/openapifilestest"
)

var OpenAPIVersions = []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest}

var renderedPublicOpenAPI = sync.OnceValues(api.RenderPublicOpenAPIForTest)

var RenderedOpenAPI = sync.OnceValues(func() ([]api.OpenAPIFile, error) {
	public, err := renderedPublicOpenAPI()
	if err != nil {
		return nil, err
	}
	return api.AppendOpenAPIHooksForTest(public)
})

func RenderOpenAPI(t testing.TB, version core.ApiVersionForTest) []byte {
	t.Helper()
	render := RenderedOpenAPI
	if version == core.ApiV1ForTest || version == core.ApiV2ForTest {
		render = renderedPublicOpenAPI
	}
	files, err := render()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	for _, file := range files {
		if file.Version == int(version) {
			return file.Bytes
		}
	}
	t.Fatalf("RenderOpenAPI rendered no /api/v%d document", version)
	return nil
}

func ReadOpenAPI(t testing.TB, version core.ApiVersionForTest) ([]byte, apitest.OpenAPIDocumentForTest) {
	t.Helper()
	raw := RenderOpenAPI(t, version)
	var document apitest.OpenAPIDocumentForTest
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	return raw, document
}

func EachOpenAPIVersion(t *testing.T, check func(t *testing.T, version core.ApiVersionForTest)) {
	for _, version := range OpenAPIVersions {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) { check(t, version) })
	}
}

// EachOpenAPIDocument checks every document that the testhooks build renders, the test hooks' own
// among them: a rule that every schema or operation keeps goes through here.
func EachOpenAPIDocument(t *testing.T, check func(t *testing.T, tree any, document apitest.OpenAPIDocumentForTest)) {
	t.Helper()
	files, err := RenderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file.Path), func(t *testing.T) {
			var tree any
			var document apitest.OpenAPIDocumentForTest
			if err := errors.Join(json.Unmarshal(file.Bytes, &tree), json.Unmarshal(file.Bytes, &document)); err != nil {
				t.Fatalf("read the emitted %s: %v", file.Path, err)
			}
			check(t, tree, document)
		})
	}
}

func ReadOpenAPITree(t testing.TB) (any, apitest.OpenAPIDocumentForTest) {
	t.Helper()
	return ReadOpenAPITreeOf(t, core.ApiV1ForTest)
}

func ReadOpenAPITreeOf(t testing.TB, version core.ApiVersionForTest) (any, apitest.OpenAPIDocumentForTest) {
	t.Helper()
	raw, document := ReadOpenAPI(t, version)
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	return tree, document
}

func OpenAPIPathOf(route core.ApiRouteForTest) string {
	if strings.Contains(route.Pattern, "/_test") {
		return api.OpenAPITestHooksDocumentPath
	}
	return api.OpenAPIDocumentPathOfForTest(route.Version)
}

var committedOpenAPI = map[string]func() ([]byte, error){
	api.OpenAPIDocumentPath:          committedOpenAPIReader(api.OpenAPIDocumentPath),
	api.OpenAPIV2DocumentPath:        committedOpenAPIReader(api.OpenAPIV2DocumentPath),
	api.OpenAPITestHooksDocumentPath: committedOpenAPIReader(api.OpenAPITestHooksDocumentPath),
}

func committedOpenAPIReader(path string) func() ([]byte, error) {
	return sync.OnceValues(func() ([]byte, error) {
		return openapifilestest.Read(filepath.Join("../../..", "..", "..", "..", "..", filepath.FromSlash(path)))
	})
}

func CommittedOpenAPIOf(t testing.TB, version core.ApiVersionForTest) []byte {
	t.Helper()
	return CommittedOpenAPIAt(t, api.OpenAPIDocumentPathOfForTest(version))
}

func CommittedOpenAPIAt(t testing.TB, path string) []byte {
	t.Helper()
	document, err := committedOpenAPI[path]()
	if err != nil {
		t.Fatalf("read the committed %s: %v", path, err)
	}
	return document
}
