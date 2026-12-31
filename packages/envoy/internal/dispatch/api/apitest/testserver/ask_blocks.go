//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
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
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, version := DocumentTexts(t, handler, document)
		if holds(version) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the document's latest version never showed %s:\n%s", what, version)
		}
	}
}
