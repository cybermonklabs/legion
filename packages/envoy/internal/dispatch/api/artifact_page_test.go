package api

import (
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func requirePagePolicy(t *testing.T, value string) {
	t.Helper()
	directives := map[string][]string{}
	for _, part := range strings.Split(value, ";") {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		name := strings.ToLower(fields[0])
		if _, duplicate := directives[name]; duplicate {
			t.Errorf("duplicate policy directive %q", name)
		}
		directives[name] = fields[1:]
	}
	if got := directives["sandbox"]; !slices.Equal(got, []string{"allow-scripts"}) {
		t.Errorf("sandbox tokens = %q, want allow-scripts alone", got)
	}
	if got := directives["frame-ancestors"]; !slices.Equal(got, []string{"'self'"}) {
		t.Errorf("frame-ancestors = %q, want 'self'", got)
	}
	if len(directives) != 2 {
		t.Errorf("page policy has extra or missing directives: %q", value)
	}
}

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
				"Content-Type":           "text/html; charset=utf-8",
				"Content-Disposition":    "inline",
				"Referrer-Policy":        "no-referrer",
				"Cache-Control":          "private, no-cache",
				"X-Content-Type-Options": "nosniff",
			})
			requirePagePolicy(t, response.Header().Get("Content-Security-Policy"))
			if !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "Sec-Fetch-Dest") {
				t.Errorf("framed page Vary %q does not include Sec-Fetch-Dest", response.Header().Values("Vary"))
			}
			if response.Header().Get("ETag") == "" {
				t.Error("framed page has no ETag")
			}
		})
	}
}

func TestAnOctetStreamFilePageIsHTMLInAFrame(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			content := []byte("<p>synthetic octet-stream file</p>")
			artifact := uploadVersions(t, handler, route.owner, "page.html", "application/octet-stream", content)
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
			request.Header.Set("Sec-Fetch-Dest", "iframe")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Body.String() != string(content) {
				t.Fatalf("framed file: status %d body %q", response.Code, response.Body.String())
			}
			requireHeaders(t, target, response.Header(), map[string]string{
				"Content-Type":           "text/html",
				"Content-Disposition":    "inline",
				"X-Content-Type-Options": "nosniff",
			})
			requirePagePolicy(t, response.Header().Get("Content-Security-Policy"))
		})
	}
}

func TestAPageVersionOutsideAFrameIsADownload(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			artifact := uploadVersions(t, handler, route.owner, "page.html", "text/html", []byte("<p>page</p>"))
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			for _, dest := range []string{"", "document"} {
				label := dest
				if label == "" {
					label = "no-fetch-dest"
				}
				t.Run(label, func(t *testing.T) {
					request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
					if dest != "" {
						request.Header.Set("Sec-Fetch-Dest", dest)
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if response.Code != http.StatusOK {
						t.Fatalf("status %d: %s", response.Code, response.Body.String())
					}
					disposition, parameters, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
					if err != nil || disposition != "attachment" || parameters["filename"] != "page.html" {
						t.Errorf("top-level Content-Disposition = %q, error %v; want attachment named page.html", response.Header().Get("Content-Disposition"), err)
					}
					if response.Body.String() != "<p>page</p>" {
						t.Errorf("download body = %q, want the file bytes", response.Body.String())
					}
					requirePagePolicy(t, response.Header().Get("Content-Security-Policy"))
					requireHeaders(t, target, response.Header(), map[string]string{
						"Cache-Control":          "private, no-cache",
						"Content-Type":           "application/octet-stream",
						"Referrer-Policy":        "no-referrer",
						"X-Content-Type-Options": "nosniff",
					})
					if response.Header().Get("ETag") == "" {
						t.Error("top-level answer has no ETag")
					}
					if !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "Sec-Fetch-Dest") {
						t.Errorf("top-level Vary = %q, want Sec-Fetch-Dest", response.Header().Values("Vary"))
					}
				})
			}
		})
	}
}

func TestAFilePageOutsideAFrameUsesBinaryMediaType(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			content := []byte("<p>synthetic attachment</p>")
			artifact := uploadVersions(t, handler, route.owner, "page.html", "text/html; charset=utf-8", content)
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			for _, dest := range []string{"", "document"} {
				request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
				if dest != "" {
					request.Header.Set("Sec-Fetch-Dest", dest)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != http.StatusOK || response.Body.String() != string(content) {
					t.Fatalf("destination %q: status %d body %q", dest, response.Code, response.Body.String())
				}
				requireHeaders(t, target, response.Header(), map[string]string{
					"Content-Type":           "application/octet-stream",
					"Cache-Control":          "private, no-cache",
					"Referrer-Policy":        "no-referrer",
					"X-Content-Type-Options": "nosniff",
				})
				requirePagePolicy(t, response.Header().Get("Content-Security-Policy"))
				disposition, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
				if err != nil || disposition != "attachment" || params["filename"] != "page.html" {
					t.Errorf("destination %q: Content-Disposition %q, error %v", dest, response.Header().Get("Content-Disposition"), err)
				}
			}
		})
	}
}

func TestAPageVersionAnswers304ToItsOwnTag(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			artifact := uploadVersions(t, handler, route.owner, "page.html", "text/html", []byte("<p>page</p>"))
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
			requirePagePolicy(t, second.Header().Get("Content-Security-Policy"))
			if !strings.Contains(strings.Join(second.Header().Values("Vary"), ","), "Sec-Fetch-Dest") {
				t.Errorf("304 Vary = %q", second.Header().Values("Vary"))
			}
			topRequest := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
			topRequest.Header.Set("If-None-Match", first.Header().Get("ETag"))
			top := httptest.NewRecorder()
			handler.ServeHTTP(top, topRequest)
			if top.Code != http.StatusOK || !strings.HasPrefix(top.Header().Get("Content-Disposition"), "attachment;") {
				t.Errorf("top-level read with frame tag: status %d disposition %q, want a new attachment", top.Code, top.Header().Get("Content-Disposition"))
			}
			topTag := top.Header().Get("ETag")
			if topTag == "" || topTag == first.Header().Get("ETag") {
				t.Fatalf("top-level ETag %q must exist and differ from frame ETag %q", topTag, first.Header().Get("ETag"))
			}
			topAgain := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
			topAgain.Header.Set("If-None-Match", topTag)
			notModified := httptest.NewRecorder()
			handler.ServeHTTP(notModified, topAgain)
			if notModified.Code != http.StatusNotModified || notModified.Body.Len() != 0 {
				t.Errorf("conditional top-level answer %d, body %q", notModified.Code, notModified.Body.String())
			}
			requirePagePolicy(t, notModified.Header().Get("Content-Security-Policy"))
			requireHeaders(t, target, notModified.Header(), map[string]string{
				"Cache-Control":   "private, no-cache",
				"ETag":            topTag,
				"Referrer-Policy": "no-referrer",
			})
			if !strings.Contains(strings.Join(notModified.Header().Values("Vary"), ","), "Sec-Fetch-Dest") {
				t.Errorf("304 top-level Vary = %q", notModified.Header().Values("Vary"))
			}
		})
	}
}

func TestADocumentVersionIsNotAPage(t *testing.T) {
	handler, routes := downloadRoutes(t)
	for _, route := range routes {
		if strings.Contains(route.owner, "/agents/") {
			continue // Agent conversations store files and images, not documents.
		}
		t.Run(route.name, func(t *testing.T) {
			artifact := uploadVersions(t, handler, route.owner, "notes.md", "text/markdown", []byte("# Notes\n"))
			target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusUnsupportedMediaType || !strings.Contains(response.Body.String(), `"code":"NOT_A_PAGE"`) {
				t.Errorf("document page: status %d body %s, want 415 NOT_A_PAGE", response.Code, response.Body.String())
			}
		})
	}
}

func TestAPrivateFilePageIsVisibleOnlyToAuthorizedReaders(t *testing.T) {
	rig := newPrivateDocumentRig(t, testServerOptions{})
	content := []byte("<p>private synthetic file</p>")
	upload := multipartRequest(t, rig.handler, "/api/v1/projects/"+rig.private.project+"/artifacts",
		map[string]string{"name": "private-page.html"}, "private-page.html", "text/html", content, brokerTestPerson)
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload private fixture: status %d body %s", upload.Code, upload.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload).Artifact
	target := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
	read := func(id, login string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, id, nil, login)
		request.Header.Set("Sec-Fetch-Dest", "iframe")
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		return answer
	}
	authorized := read(target, listedPerson)
	if authorized.Code != http.StatusOK || authorized.Body.String() != string(content) {
		t.Fatalf("authorized file read: status %d body %q", authorized.Code, authorized.Body.String())
	}
	hidden := read(target, unlistedPerson)
	missing := read(fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", missingDocument), unlistedPerson)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code {
		t.Errorf("hidden and missing files: status %d and %d, want both 404", hidden.Code, missing.Code)
	}
	if strings.Contains(hidden.Body.String(), string(content)) {
		t.Error("the hidden file's bytes were returned to an unauthorized reader")
	}
}

func TestAFilePageRejectsAnUnknownVersion(t *testing.T) {
	handler, routes := downloadRoutes(t)
	artifact := uploadVersions(t, handler, routes[0].owner, "page.html", "text/html", []byte("<p>page</p>"))
	for _, number := range []string{"0", "2", "bad"} {
		target := fmt.Sprintf("/api/v2/artifacts/%s/versions/%s/page", artifact.ID, number)
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"VERSION_NOT_FOUND"`) {
			t.Errorf("version %s: status %d body %s, want 404 VERSION_NOT_FOUND", number, response.Code, response.Body.String())
		}
	}
}
