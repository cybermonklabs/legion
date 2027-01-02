//go:build testhooks

package testserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/testcheckout"
)

var OpenAPIVersions = []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest}

var RenderedOpenAPI = sync.OnceValues(api.RenderOpenAPI)

func RenderOpenAPI(t testing.TB, version core.ApiVersionForTest) []byte {
	t.Helper()
	files, err := RenderedOpenAPI()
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
		t.Run(file.Name, func(t *testing.T) {
			var tree any
			var document apitest.OpenAPIDocumentForTest
			if err := errors.Join(json.Unmarshal(file.Bytes, &tree), json.Unmarshal(file.Bytes, &document)); err != nil {
				t.Fatalf("read the emitted %s document: %v", file.Name, err)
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

// OpenAPIDocumentOf names the document that states route: the test hooks' own for a test hook.
func OpenAPIDocumentOf(route core.ApiRouteForTest) string {
	if strings.Contains(route.Pattern, "/_test") {
		return api.OpenAPITestHooksDocument
	}
	if route.AtInternal() {
		return api.OpenAPIInternalDocument
	}
	return OpenAPIVersionDocument(route.Version)
}

func OpenAPIVersionDocument(version core.ApiVersionForTest) string {
	return fmt.Sprintf("v%d", version)
}

// builtOpenAPI reads each document that the build writes (//packages/contracts:api_documents) from
// the runfiles, once, so the refusal guard's end of a run does not render them. go test has no
// runfiles: there it renders them in memory.
var builtOpenAPI = func() map[string]func() ([]byte, error) {
	read := map[string]func() ([]byte, error){}
	for _, name := range api.OpenAPIDocuments {
		read[name] = sync.OnceValues(func() ([]byte, error) { return readBuiltOpenAPI(name) })
	}
	return read
}()

var renderedBuiltOpenAPI = sync.OnceValues(app.RenderOpenAPI)

func readBuiltOpenAPI(name string) ([]byte, error) {
	if os.Getenv("TEST_SRCDIR") != "" {
		return os.ReadFile(testcheckout.Runfile("packages/contracts/generated/dispatch-api-" + name + "/openapi.json"))
	}
	files, err := renderedBuiltOpenAPI()
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Name == name {
			return file.Bytes, nil
		}
	}
	return nil, fmt.Errorf("the build renders no %s document", name)
}

func builtOpenAPINamed(name string) ([]byte, error) {
	read, written := builtOpenAPI[name]
	if !written {
		return nil, fmt.Errorf("the build writes no %s document", name)
	}
	return read()
}

func BuiltOpenAPIOf(t testing.TB, version core.ApiVersionForTest) []byte {
	t.Helper()
	return BuiltOpenAPIAt(t, OpenAPIVersionDocument(version))
}

func BuiltOpenAPIAt(t testing.TB, name string) []byte {
	t.Helper()
	document, err := builtOpenAPINamed(name)
	if err != nil {
		t.Fatalf("render the %s document: %v", name, err)
	}
	return document
}
