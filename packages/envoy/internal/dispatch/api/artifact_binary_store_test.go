package api

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// The fixture is synthetic; the API uses the real S3 client against a test-owned HTTP server.
func TestAnAuthorizedBinaryVersionReadsItsS3Object(t *testing.T) {
	t.Parallel()
	const bucket = "viewer-synthetic-binary"
	backing := filestest.NewS3Server(t, bucket)
	fileStore := files.NewS3FromConfig(backing.Config(), bucket)
	handler, database, _ := newTestServer(t, testServerOptions{files: fileStore})
	issue := fileIssue(t, handler)
	encoded, err := os.ReadFile("testdata/binary-object.bin.b64")
	if err != nil {
		t.Fatal(err)
	}
	body, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	artifact := uploadVersions(t, handler, "/api/v1/issues/"+issue, "object.bin", "application/octet-stream", body)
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
		t.Fatalf("fixture row: content is null=%t digest=%q size=%d, want the object-only fixture", rowIsObjectOnly, digest, size)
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
	address := fmt.Sprintf("/api/v1/artifacts/%s/versions/1", artifact.ID)

	// Control first: only this test's synthetic object is removed, and the real route must refuse it.
	backing.DeleteObject(files.Key(digest))
	before := getCount()
	missing := dispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
	if missing.Code != http.StatusInternalServerError || !strings.Contains(missing.Body.String(), `"code":"FILE_MISSING"`) {
		t.Fatalf("missing synthetic object: status %d body %s, want 500 FILE_MISSING", missing.Code, missing.Body.String())
	}
	if getCount() != before+1 {
		t.Fatalf("missing-object control issued %d GETs, want 1", getCount()-before)
	}
	if err := fileStore.Put(t.Context(), digest, "application/octet-stream", body); err != nil {
		t.Fatalf("restore synthetic object through S3: %v", err)
	}

	before = getCount()
	answer := dispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
	if answer.Code != http.StatusOK || !bytes.Equal(answer.Body.Bytes(), body) {
		t.Fatalf("binary read: status %d size %d, want exact %d synthetic bytes", answer.Code, answer.Body.Len(), len(body))
	}
	if getCount() != before+1 {
		t.Errorf("binary read issued %d S3 GETs, want 1", getCount()-before)
	}
	requireHeaders(t, address, answer.Header(), map[string]string{"Content-Type": "application/octet-stream", "X-Content-Type-Options": "nosniff"})
	if !strings.HasPrefix(answer.Header().Get("Content-Disposition"), "attachment;") {
		t.Errorf("binary Content-Disposition = %q, want attachment", answer.Header().Get("Content-Disposition"))
	}
}
