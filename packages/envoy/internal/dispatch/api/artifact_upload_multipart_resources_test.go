package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestArtifactMultipartEligibilityDoesNotRetainFilePayload(t *testing.T) {
	if os.Getenv(artifactMultipartEligibilityChild) != "payload-memory" {
		t.Parallel()
		setting := "multipartmaxparts=2000,multipartmaxheaders=20000"
		runArtifactMultipartEligibilityProcess(t, "payload-memory", &setting)
		return
	}
	spool := t.TempDir()
	blocked := filepath.Join(spool, "not-a-directory")
	if err := os.WriteFile(blocked, []byte("no upload spool"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocked)
	const boundary = "payload-memory"
	prefix := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"large.bin\"\r\n\r\n"
	suffix := "\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"actor\"\r\n\r\n" + artifactMultipartEligibilityActor + "\r\n--" + boundary + "--\r\n"
	request := func(size int64) (*http.Request, *countingBody) {
		file := &countingBody{Reader: io.LimitReader(repeatedByte('a'), size)}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentSession+"/artifacts",
			io.MultiReader(strings.NewReader(prefix), file, strings.NewReader(suffix)))
		r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
		return r, file
	}
	warm, _ := request(4096)
	if _, err := repeatedUploadActor(warm, artifactUploadMediaType(warm)); err != nil {
		t.Fatalf("warm upload inspection: %v", err)
	}
	for _, size := range []int64{256 << 10, 20 << 20} {
		r, file := request(size)
		media := artifactUploadMediaType(r)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		actor, err := repeatedUploadActor(r, media)
		runtime.ReadMemStats(&after)
		if err != nil || actor == nil || actor.Kind != "session" || actor.ID != agentSession {
			t.Fatalf("inspect %d-byte file: actor=%+v err=%v", size, actor, err)
		}
		if file.read.Load() != size {
			t.Errorf("read %d file bytes, want %d before the actor", file.read.Load(), size)
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
			t.Errorf("inspect %d-byte file allocated %d bytes, want at most %d without retaining payload", size, allocated, 1<<20)
		}
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 1 || entries[0].Name() != "not-a-directory" {
		t.Errorf("upload spool entries=%v err=%v, want only the unchanged no-spool sentinel", entries, err)
	}
	if held, err := os.ReadFile(blocked); err != nil || string(held) != "no upload spool" {
		t.Errorf("upload spool sentinel=%q err=%v", held, err)
	}
}

func TestArtifactMultipartEligibilityStopsAtOrdinaryMetadataBudget(t *testing.T) {
	t.Parallel()
	const boundary = "metadata-budget"
	readers := []io.Reader{strings.NewReader("--" + boundary + "\r\nContent-Disposition: form-data; name=\"actor\"\r\n\r\n" + artifactMultipartEligibilityActor + "\r\n")}
	for range 24 {
		readers = append(readers,
			strings.NewReader("--"+boundary+"\r\nContent-Disposition: form-data; name=\"file\"; filename=\"empty.bin\"\r\nX-Metadata: "),
			io.LimitReader(repeatedByte('h'), 512<<10),
			strings.NewReader("\r\n\r\n\r\n"))
	}
	readers = append(readers, strings.NewReader("--"+boundary+"--\r\n"))
	body := &countingBody{Reader: io.MultiReader(readers...)}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentSession+"/artifacts", body)
	r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	_, err := repeatedUploadActor(r, artifactUploadMediaType(r))
	var refusal *apiError
	if !errors.As(err, &refusal) {
		t.Fatalf("metadata inspection error=%v, want an ordinary parser refusal", err)
	}
	code, status, _ := apirefusal.VersionPair(apirefusal.V1, refusal.code)
	if status != http.StatusRequestEntityTooLarge || code != "CAP_EXCEEDED" {
		t.Errorf("metadata inspection=%d %s, want 413 CAP_EXCEEDED", status, code)
	}
	if consumed := body.read.Load(); consumed > 12<<20 {
		t.Errorf("metadata inspection consumed %d bytes before refusal, want at most %d including the current header", consumed, 12<<20)
	}
}
