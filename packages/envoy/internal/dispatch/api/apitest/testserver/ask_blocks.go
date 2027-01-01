//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func DocumentTexts(t *testing.T, handler http.Handler, document string) (string, string) {
	t.Helper()
	read := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
		Version  *int   `json:"version"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice"))
	if read.Version == nil {
		return read.Markdown, ""
	}
	version := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", document, *read.Version), nil, "alice"))
	return read.Markdown, version.Markdown
}

func AwaitVersionText(t *testing.T, handler http.Handler, document, what string, holds func(string) bool) {
	t.Helper()
	testwait.Until(t, "the document's latest version to show "+what, func() (string, bool) {
		_, version := DocumentTexts(t, handler, document)
		return version, holds(version)
	})
}
