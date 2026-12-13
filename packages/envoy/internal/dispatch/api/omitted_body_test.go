package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedBodyReadDocument records one document and version without live state. A nil markdown is
// an absent body; a pointer to "" is a recorded empty body. These are read fixtures, not an
// importer or a replacement for its transport proof.
func seedBodyReadDocument(t *testing.T, database *store.Store, issue string, markdown *string) string {
	t.Helper()
	var artifactID string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select key, project_key, 'body-notes', 'Body notes', 'doc', false, '{"kind":"user","id":"alice"}'
		from issues where key = $1 returning id::text
	`, issue).Scan(&artifactID); err != nil {
		t.Fatalf("record the document metadata: %v", err)
	}
	seedExec(t, database, "the document version", `
		insert into artifact_versions (artifact_id, number, markdown, mime, size, authors)
		values ($1, 1, $2, 'text/markdown', 0, '[{"kind":"user","id":"alice"}]')
	`, artifactID, markdown)
	return artifactID
}

// Control: change docs/read_cache.go coldRead's absent-state branch to return nil, nil, nil;
// the text readers then serve an absent body as empty 200. Separately remove serveArtifactVersion's
// row-backed document refusal; the numbered reads then return the wrong 503 file-store error.
func TestOmittedBodyHTTPReadersRefuseAbsentDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createArtifactIssue(t, handler)
	artifactID := seedBodyReadDocument(t, database, issue.Key, nil)
	v1 := "/api/v1/artifacts/" + artifactID
	v2 := "/api/v2/artifacts/" + artifactID
	bySlug := "/api/v1/issues/" + issue.Key + "/artifacts/body-notes"
	for _, read := range []apiRead{
		{api: "/api/v1", path: v1 + "/text"},
		{api: "/api/v1", path: v1 + "/text?blocks=true"},
		{api: "/api/v1", path: v1 + "/blocks"},
		{api: "/api/v1", path: v1 + "/blocks/absent"},
		{api: "/api/v1", path: bySlug + "/text"},
		{api: "/api/v1", path: bySlug + "/blocks"},
		{api: "/api/v2", path: v2 + "?include=text"},
		{api: "/api/v2", path: v2 + "?include=blocks"},
		{api: "/api/v2", path: v2 + "?include=text,blocks"},
		{api: "/api/v2", path: v2 + "/blocks/absent"},
		{api: "/api/v2", path: "/api/v2/issues/" + issue.Key + "/artifacts?slug=body-notes&include=text"},
		{api: "/api/v2", path: "/api/v2/issues/" + issue.Key + "/artifacts?slug=body-notes&include=blocks"},
	} {
		for _, asks := range []bool{false, true} {
			request := newDispatchRequest(t, http.MethodGet, read.path, nil, "alice")
			if asks {
				request.Header.Set("Dispatch-Asks", "1")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			refusal := decodeBody[refusedAnswer](t, response)
			if response.Code != http.StatusConflict || refusal.Code != apicode.DocumentBodyAbsent.Name() ||
				!strings.Contains(refusal.Error, "body is absent") || !strings.Contains(refusal.Error, artifactID) || !strings.Contains(refusal.Error, "version 1") {
				t.Errorf("GET %s (reads asks %t): %d %s; want 409 DOCUMENT_BODY_ABSENT naming version 1, never empty 200 or block-not-found",
					read.path, asks, response.Code, response.Body.String())
			}
		}
	}

	// Absence of a requested body does not remove its artifact or version metadata. /api/v1
	// lists versions in the artifact read; its /versions route only names a version (POST).
	for _, path := range []string{
		v1, bySlug, v2, v2 + "/versions",
		"/api/v2/issues/" + issue.Key + "/artifacts?slug=body-notes",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("metadata-only GET %s: %d %s, want 200", path, response.Code, response.Body.String())
		}
	}

	// Numbered document versions and downloads name the same absence, not a missing file store.
	requireVersionRefused(t, handler, artifactID, 1, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
	for _, api := range []string{"/api/v1", "/api/v2"} {
		requireRefusedAt(t, handler, apiRead{api: api, path: api + "/artifacts/" + artifactID + "/versions/1?download=true"}, apicode.DocumentBodyAbsent)
	}
	requireVersionRefused(t, handler, artifactID, 9, apicode.NotFound, apicode.VersionNotFound)
}

// Control: change absentDocumentBodySQL to treat a present empty markdown string as absent;
// the recorded-empty reads below then return 409 instead of the required 200.
func TestOmittedBodyRecordedEmptyHTTPReadsRemainValid(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createArtifactIssue(t, handler)
	empty := ""
	artifactID := seedBodyReadDocument(t, database, issue.Key, &empty)
	for _, path := range []string{
		"/api/v1/artifacts/" + artifactID + "/text",
		"/api/v1/artifacts/" + artifactID + "/text?blocks=true",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s, want the recorded empty document", path, response.Code, response.Body.String())
		}
		text := decodeBody[artifactText](t, response)
		if text.Markdown != "" || text.Version == nil || *text.Version != 1 || text.Unsettled {
			t.Errorf("GET %s: %+v, want the empty text of version 1", path, text)
		}
	}
	for _, include := range []string{"text", "blocks", "text,blocks"} {
		path := "/api/v2/artifacts/" + artifactID + "?include=" + include
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: %d %s, want the recorded empty document", path, response.Code, response.Body.String())
		}
	}
	requireVersionMarkdown(t, handler, artifactID, 1, "")
}

// Control: move serveFileVersion's byte-less/no-store refusal after versionNotModified;
// a matching tag or * then returns 304 for bytes the runtime cannot serve.
func TestOmittedBodyNoStoreConditionalFileReadDoesNotReturn304(t *testing.T) {
	t.Parallel()
	for _, content := range [][]byte{[]byte("file bytes"), {}} {
		name := "nonempty bytes"
		if len(content) == 0 {
			name = "present empty bytes"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
			issue := fileIssue(t, handler)
			response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "notes.bin"},
				"notes.bin", "application/octet-stream", content, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("upload row-backed bytes: %d %s", response.Code, response.Body.String())
			}
			artifactID := decodeBody[uploaded](t, response).Artifact.ID
			path := "/api/v2/artifacts/" + artifactID + "/versions/1"
			served := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if served.Code != http.StatusOK || served.Body.String() != string(content) || served.Header().Get("ETag") == "" {
				t.Fatalf("read the present bytes: %d %q headers=%v, want 200 and their ETag", served.Code, served.Body.String(), served.Header())
			}
			seedExec(t, database, "the same file metadata without its bytes", `update artifact_versions set content = null where artifact_id = $1`, artifactID)
			for _, tag := range []string{served.Header().Get("ETag"), "*"} {
				for _, download := range []string{"", "?download=true"} {
					request := newDispatchRequest(t, http.MethodGet, path+download, nil, "alice")
					request.Header.Set("If-None-Match", tag)
					refused := httptest.NewRecorder()
					handler.ServeHTTP(refused, request)
					if refused.Code != http.StatusServiceUnavailable || responseCode(t, refused) != apicode.FileStoreUnconfigured.Name() {
						t.Errorf("read byte-less file without a store (If-None-Match %q, download %q): %d %s, want 503 FILE_STORE_UNCONFIGURED, never 304",
							tag, download, refused.Code, refused.Body.String())
					}
					requireHeaders(t, "the refused file read", refused.Header(), map[string]string{"ETag": "", "Cache-Control": "", "Content-Disposition": ""})
				}
			}
		})
	}
}

// Controls: remove the test-hooks condition from the early refusal, or remove the late refusal;
// ordinary matching reads then return 503, or an unmatched read reaches a nil file store.
func TestNoStoreConditionalFileReadsWithoutTestHooksKeepOrdinaryResponses(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := fileIssue(t, handler)
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "notes.bin"},
		"notes.bin", "application/octet-stream", []byte("file bytes"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload row-backed bytes: %d %s", response.Code, response.Body.String())
	}
	artifactID := decodeBody[uploaded](t, response).Artifact.ID
	path := "/api/v2/artifacts/" + artifactID + "/versions/1"
	served := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if served.Code != http.StatusOK || served.Header().Get("ETag") == "" {
		t.Fatalf("read the present bytes: %d headers=%v, want 200 and their ETag", served.Code, served.Header())
	}
	tag := served.Header().Get("ETag")
	seedExec(t, database, "the same file metadata without its bytes", `update artifact_versions set content = null where artifact_id = $1`, artifactID)
	for _, read := range []struct {
		name, tag string
		status    int
	}{
		{"matching tag", tag, http.StatusNotModified},
		{"wildcard", "*", http.StatusNotModified},
		{"non-matching tag", `"different"`, http.StatusServiceUnavailable},
		{"no tag", "", http.StatusServiceUnavailable},
	} {
		t.Run(read.name, func(t *testing.T) {
			request := newDispatchRequest(t, http.MethodGet, path, nil, "alice")
			request.Header.Set("If-None-Match", read.tag)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if answer.Code != read.status {
				t.Fatalf("read byte-less file without test hooks (If-None-Match %q): %d %s, want %d",
					read.tag, answer.Code, answer.Body.String(), read.status)
			}
			if read.status == http.StatusNotModified {
				requireHeaders(t, "the conditional file read", answer.Header(), map[string]string{"ETag": tag, "Cache-Control": versionCacheControl})
			} else {
				if code := responseCode(t, answer); code != apicode.FileStoreUnconfigured.Name() {
					t.Errorf("read byte-less file without a store: %s, want FILE_STORE_UNCONFIGURED", code)
				}
				requireHeaders(t, "the refused file read", answer.Header(), map[string]string{"ETag": "", "Cache-Control": "", "Content-Disposition": ""})
			}
		})
	}
}

// Controls: omit the row-backed document refusal, drop its sha == nil guard, or handle a
// conditional request before refusing bytes that cannot be read.
func TestOmittedBodyNumberedReadsRefuseBeforeConditionalRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind           string
		retainedMarkdownHash bool
	}{
		{name: "absent document", kind: "doc"},
		{name: "object-backed file", kind: "file"},
		{name: "Markdown MIME with retained hash", kind: "doc", retainedMarkdownHash: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			input := fixtureArtifact(issue.Key, row.kind, "absent", "absent", unselectedText(1, 80, importTime(2, 0), fixtureAlice))
			code := apicode.DocumentBodyAbsent
			if row.kind == "file" {
				input.Versions[0].SHA256 = new(strings.Repeat("a", 64))
				input.Versions[0].MIME = new("application/octet-stream")
				code = apicode.FileStoreUnconfigured
			}
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			wantHash := input.Versions[0].SHA256
			if row.retainedMarkdownHash {
				// The importer refuses this impossible Markdown shape. Seed the ordinary row
				// directly to protect its retained-hash file-store refusal independently.
				wantHash = new(strings.Repeat("a", 64))
				seedExec(t, database, "a Markdown-typed row naming its retained object", `
					update artifact_versions set mime = 'text/markdown', sha256 = $2
					where artifact_id = $1 and number = 1
				`, input.Artifact.ID, *wantHash)
				code = apicode.FileStoreUnconfigured
			}
			for api, blocks := range map[string]string{"/api/v1": "?blocks=true", "/api/v2": "?include=blocks"} {
				suffixes := []string{"", "?download=true"}
				if row.kind == "doc" {
					suffixes = append(suffixes, blocks)
				}
				for _, suffix := range suffixes {
					request := newDispatchRequest(t, http.MethodGet, api+"/artifacts/"+input.Artifact.ID+"/versions/1"+suffix, nil, "alice")
					request.Header.Set("If-None-Match", "*")
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					status, name := codeAnsweredOn(api, code)
					requireRefused(t, response, status, name)
					requireHeaders(t, "the absent body read", response.Header(), map[string]string{"ETag": "", "Cache-Control": "", "Content-Disposition": ""})
				}
			}
			var storedHash *string
			if err := database.Pool.QueryRow(t.Context(), `select sha256 from artifact_versions where artifact_id = $1::uuid and number = 1`, input.Artifact.ID).Scan(&storedHash); err != nil || deref(storedHash) != deref(wantHash) {
				t.Fatalf("absent body hash = %v (%v), want retained metadata %v", storedHash, err, wantHash)
			}
		})
	}
}
