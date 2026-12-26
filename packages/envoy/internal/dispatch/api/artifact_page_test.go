package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// These tests use synthetic files for issue, project, and agent owners. Removing the
// sandbox or serving a page in a top-level navigation makes the tests fail.
func TestAFramedPageVersionAnswersASandboxedPage(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			content := []byte("<p>synthetic page</p>")
			artifact := uploadVersions(t, handler, route.owner, "page.html", "text/html; charset=utf-8", content)
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
			request.Header.Set("Sec-Fetch-Dest", "iframe")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Body.String() != string(content) {
				t.Fatalf("framed page: status %d body %q", response.Code, response.Body.String())
			}
			requireHeaders(t, target, response.Header(), map[string]string{
				"Content-Type":            "text/html; charset=utf-8",
				"Content-Disposition":     "inline",
				"Content-Security-Policy": "sandbox allow-scripts; frame-ancestors 'self'",
				"Referrer-Policy":         "no-referrer",
				"Cache-Control":           "private, no-cache",
				"X-Content-Type-Options":  "nosniff",
			})
			if !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "Sec-Fetch-Dest") {
				t.Errorf("framed page Vary %q does not include Sec-Fetch-Dest", response.Header().Values("Vary"))
			}
			if response.Header().Get("ETag") == "" {
				t.Error("framed page has no ETag")
			}
		})
	}
}

func TestAPageVersionOutsideAFrameIsADownload(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			artifact := uploadVersions(t, handler, route.owner, "page.html", "text/html", []byte("<p>page</p>"))
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status %d: %s", response.Code, response.Body.String())
			}
			if !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment;") {
				t.Errorf("top-level page must be an attachment: %q", response.Header().Get("Content-Disposition"))
			}
		})
	}
}

func TestAPageVersionAnswers304ToItsOwnTag(t *testing.T) {
	handler, routes := downloadRoutes(t)
	artifact := uploadVersions(t, handler, routes[0].owner, "page.html", "text/html", []byte("<p>page</p>"))
	target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	request.Header.Set("Sec-Fetch-Dest", "iframe")
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, request)
	if first.Code != http.StatusOK || first.Header().Get("ETag") == "" {
		t.Fatalf("first answer %d, ETag %q", first.Code, first.Header().Get("ETag"))
	}
	secondRequest := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	secondRequest.Header.Set("Sec-Fetch-Dest", "iframe")
	secondRequest.Header.Set("If-None-Match", first.Header().Get("ETag"))
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, secondRequest)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Errorf("conditional answer %d, body %q", second.Code, second.Body.String())
	}
}

func TestADocumentVersionIsNotAPage(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			if strings.Contains(route.owner, "/agents/") {
				t.Skip("agent conversations cannot hold documents")
			}
			artifact := uploadVersions(t, handler, route.owner, "notes.md", "text/markdown", []byte("# Notes\n"))
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusUnsupportedMediaType {
				t.Errorf("document page: status %d body %s, want 415", response.Code, response.Body.String())
			}
		})
	}
}
