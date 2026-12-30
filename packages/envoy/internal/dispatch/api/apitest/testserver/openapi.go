//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
)

var OpenAPIVersions = []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest}

func RenderOpenAPI(t testing.TB, render func() ([]api.OpenAPIFile, error), version core.ApiVersionForTest) []byte {
	t.Helper()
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

func ReadOpenAPI(t testing.TB, render func() ([]api.OpenAPIFile, error), version core.ApiVersionForTest) ([]byte, apitest.OpenAPIDocumentForTest) {
	t.Helper()
	raw := RenderOpenAPI(t, render, version)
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

func ReadOpenAPITree(t testing.TB, render func() ([]api.OpenAPIFile, error)) (any, apitest.OpenAPIDocumentForTest) {
	t.Helper()
	return ReadOpenAPITreeOf(t, render, core.ApiV1ForTest)
}

func ReadOpenAPITreeOf(t testing.TB, render func() ([]api.OpenAPIFile, error), version core.ApiVersionForTest) (any, apitest.OpenAPIDocumentForTest) {
	t.Helper()
	raw, document := ReadOpenAPI(t, render, version)
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	return tree, document
}

var committedOpenAPIEntries = sync.OnceValues(func() (map[core.ApiVersionForTest][]byte, error) {
	documents := make(map[core.ApiVersionForTest][]byte, len(OpenAPIVersions))
	for _, version := range OpenAPIVersions {
		path := filepath.Join("../../..", "..", "..", "..", "..", filepath.FromSlash(api.OpenAPIDocumentPathOfForTest(version)))
		data, err := openapifiles.Read(path)
		if err != nil {
			return nil, err
		}
		documents[version] = data
	}
	return documents, nil
})

func CommittedOpenAPIOf(t testing.TB, version core.ApiVersionForTest) []byte {
	t.Helper()
	documents, err := committedOpenAPIEntries()
	if err != nil {
		t.Fatalf("read the committed /api/v%d document: %v", version, err)
	}
	return documents[version]
}
