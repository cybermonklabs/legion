package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

type clientClosingFileStore struct {
	*filestest.Memory
	closeClient context.CancelFunc
}

func (s *clientClosingFileStore) Put(ctx context.Context, sha, mime string, body []byte) error {
	if s.closeClient == nil {
		return s.Memory.Put(ctx, sha, mime, body)
	}
	return s.closed(ctx)
}

func (s *clientClosingFileStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	if s.closeClient == nil {
		return s.Memory.Get(ctx, sha)
	}
	return nil, s.closed(ctx)
}

func (s *clientClosingFileStore) closed(ctx context.Context) error {
	s.closeClient()
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("the store call's context did not end with its client's")
}

func requireClosedByClient(t *testing.T, logged *logBuffer, response *httptest.ResponseRecorder, method, route string) {
	t.Helper()
	lines := routeLines(t, logged, method, route)
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)) {
		t.Errorf("request lines %q, want one with status=%d", lines, accesslog.StatusClientClosed)
	}
	if faults := errorLines(logged); len(faults) != 0 {
		t.Errorf("a request its client closed wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	if closed, _ := handlerErrorLines(logged); len(closed) != 1 {
		t.Errorf("logged %q, want one debug line for a request its client closed", closed)
	}
	if response.Code != http.StatusBadGateway || responseCode(t, response) != "FILE_STORE_UNAVAILABLE" {
		t.Errorf("answered %d %s, want 502 FILE_STORE_UNAVAILABLE", response.Code, response.Body.String())
	}
}

//nolint:paralleltest // It sets the process-wide test-fixture path.
func TestBrowserFileReadsRequireTheFileStoreFixture(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "worker")
	t.Setenv(browserFileStoreGuard, marker)
	memory := filestest.NewMemory()
	body := []byte("saved bytes")
	sha := files.SHA256(body)
	if err := memory.Put(t.Context(), sha, "application/octet-stream", body); err != nil {
		t.Fatal(err)
	}
	s := server{deps: Deps{Files: memory, TestHooksEnabled: true}}
	read := func(content []byte, hash *string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/artifacts/example/versions/1", nil)
		s.serveFileVersion(response, request, "example", "notes.bin", 1, false, content, nil, hash, nil)
		return response
	}
	if denied := read(nil, &sha); denied.Code != http.StatusServiceUnavailable ||
		!strings.Contains(denied.Body.String(), "./file-store-test") {
		t.Fatalf("unmarked read = %d %s, want the file fixture refusal", denied.Code, denied.Body.String())
	}
	if denial, err := os.ReadFile(marker + ".denied"); err != nil || len(denial) == 0 {
		t.Fatalf("recorded denial = %q, %v", denial, err)
	}
	if inline := read(body, nil); inline.Code != http.StatusOK || inline.Body.String() != "saved bytes" {
		t.Fatalf("inline read = %d %s, want the inline bytes without a store request", inline.Code, inline.Body.String())
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if allowed := read(nil, &sha); allowed.Code != http.StatusOK || allowed.Body.String() != "saved bytes" {
		t.Fatalf("marked read = %d %s, want the saved bytes", allowed.Code, allowed.Body.String())
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	s.deps.TestHooksEnabled = false
	if ordinary := read(nil, &sha); ordinary.Code != http.StatusOK || ordinary.Body.String() != "saved bytes" {
		t.Fatalf("ordinary read = %d %s, want the stored bytes without the test guard", ordinary.Code, ordinary.Body.String())
	}
}

//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUploadItsClientClosedIsLoggedAs499(t *testing.T) {
	store := &clientClosingFileStore{Memory: filestest.NewMemory()}
	handler, database, _ := newTestServer(t, testServerOptions{files: store})
	issue := fileIssue(t, handler)
	logged := captureDebugLog(t)

	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	store.closeClient = closeClient
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	requireClosedByClient(t, logged, response, http.MethodPost, "/api/v1/issues/{key}/artifacts")
	var artifacts int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = $1 and kind <> 'doc'`, issue).Scan(&artifacts); err != nil {
		t.Fatalf("count artifacts: %v", err)
	}
	if artifacts != 0 {
		t.Fatalf("%d file artifacts exist after an upload its client closed, want none", artifacts)
	}
}

//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAFileReadItsClientClosedIsLoggedAs499(t *testing.T) {
	store := &clientClosingFileStore{Memory: filestest.NewMemory()}
	handler, _, _ := newTestServer(t, testServerOptions{files: store})
	issue := fileIssue(t, handler)
	upload := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.bin"}, "shot.bin", "application/octet-stream", []byte("shot bytes"), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	version := decodeBody[uploaded](t, upload)
	logged := captureDebugLog(t)

	ctx, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	store.closeClient = closeClient
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/artifacts/"+version.Artifact.ID+"/versions/1", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	requireClosedByClient(t, logged, response, http.MethodGet, "/api/v1/artifacts/{id}/versions/{number}")
}
