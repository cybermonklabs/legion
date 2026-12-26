package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// The S3 client uses HTTP against a test-owned server. The fixture and its database are synthetic.
func TestAnAuthorizedFilePageReadsItsS3Object(t *testing.T) {
	t.Parallel()
	const bucket = "viewer-synthetic-files"
	backing := filestest.NewS3Server(t, bucket)
	fileStore := files.NewS3FromConfig(backing.Config(), bucket)
	handler, database, _ := newTestServer(t, testServerOptions{files: fileStore})
	issue := fileIssue(t, handler)
	body, err := os.ReadFile("testdata/html-page-object.html")
	if err != nil {
		t.Fatal(err)
	}
	artifact := uploadVersions(t, handler, "/api/v1/issues/"+issue, "object-page.html", "text/html; charset=utf-8", body)

	var rowIsObjectOnly bool
	var digest string
	var size int64
	err = database.Pool.QueryRow(t.Context(), `
		select content is null, sha256, size from artifact_versions
		where artifact_id = $1 and number = 1`, artifact.ID).Scan(&rowIsObjectOnly, &digest, &size)
	if err != nil {
		t.Fatal(err)
	}
	if !rowIsObjectOnly || digest != files.SHA256(body) || size != int64(len(body)) {
		t.Fatalf("fixture row: content is null=%t digest=%q size=%d; want object-only fixture of size %d", rowIsObjectOnly, digest, size, len(body))
	}
	getRequest := "GET /" + bucket + "/" + files.Key(digest)
	getCount := func() int {
		count := 0
		for _, request := range backing.Requests() {
			if request == getRequest {
				count++
			}
		}
		return count
	}
	address := fmt.Sprintf("/api/v2/artifacts/%s/versions/1/page", artifact.ID)
	read := func(destination string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, address, nil, "alice")
		if destination != "" {
			request.Header.Set("Sec-Fetch-Dest", destination)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	// Control first: remove only this test-owned object and require the handler to refuse it.
	backing.DeleteObject(files.Key(digest))
	before := getCount()
	missing := read("iframe")
	if missing.Code != http.StatusInternalServerError || !strings.Contains(missing.Body.String(), `"code":"FILE_MISSING"`) {
		t.Fatalf("missing synthetic object: status %d body %s, want 500 FILE_MISSING", missing.Code, missing.Body.String())
	}
	if getCount() != before+1 {
		t.Fatalf("missing-object control issued %d GETs, want 1", getCount()-before)
	}
	if err := fileStore.Put(t.Context(), digest, "text/html; charset=utf-8", body); err != nil {
		t.Fatalf("restore synthetic object through S3: %v", err)
	}

	for _, destination := range []string{"iframe", "document", ""} {
		before = getCount()
		response := read(destination)
		if response.Code != http.StatusOK || response.Body.String() != string(body) {
			t.Fatalf("destination %q: status %d body %q, want exact synthetic bytes", destination, response.Code, response.Body.String())
		}
		if getCount() != before+1 {
			t.Errorf("destination %q issued %d S3 GETs, want 1", destination, getCount()-before)
		}
		requirePagePolicy(t, response.Header().Get("Content-Security-Policy"))
		if destination == "iframe" {
			requireHeaders(t, address, response.Header(), map[string]string{"Content-Type": "text/html; charset=utf-8", "Content-Disposition": "inline"})
		} else {
			if response.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment;") {
				t.Errorf("destination %q: type %q disposition %q", destination, response.Header().Get("Content-Type"), response.Header().Get("Content-Disposition"))
			}
		}
	}
}
