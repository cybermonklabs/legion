package builder

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"google.golang.org/api/option"
)

func TestSchedulerBundleRequiresTheApprovedRepositoryAndAttemptKey(t *testing.T) {
	t.Parallel()
	const run = "00000000-0000-4000-8000-000000000011"
	const prefix = "codegraph-source/v1/github.com/example/source/repositories/12345/" + run + "/1/"
	digest := strings.Repeat("a", 64)
	for name, object := range map[string]string{
		"approved":           prefix + digest + ".bundle",
		"wrong ID":           strings.Replace(prefix, "/12345/", "/12346/", 1) + digest + ".bundle",
		"wrong attempt":      strings.TrimSuffix(prefix, "1/") + "2/" + digest + ".bundle",
		"obsolete placement": "codegraph-source/attempts/" + run + "/1/" + digest + ".bundle",
	} {
		req := sourceBuildRequest()
		req.Run = run
		req.Bundle = &SourceBundle{Bucket: "example-source", Object: object, RepositoryID: fixtureRepoID, Generation: 7, Size: 9}
		if err := req.Validate(jobspec.Update); (err == nil) != (name == "approved") {
			t.Errorf("%s: Validate = %v", name, err)
		}
	}
}

func TestPinnedBundleCopyRejectsChangedBytes(t *testing.T) {
	t.Parallel()
	const original = "sealed bundle"
	bundle := &SourceBundle{Size: int64(len(original)), CRC32C: crc32.Checksum([]byte(original), crc32.MakeTable(crc32.Castagnoli))}
	for _, body := range []string{original + " extra", original[:len(original)-1], "sealed bunglx", original} {
		written, err := copyPinnedBundle(io.Discard, strings.NewReader(body), bundle)
		if (err == nil) != (body == original) || err == nil && written != bundle.Size {
			t.Errorf("copyPinnedBundle(%q) = %d, %v", body, written, err)
		}
	}
}

func TestStageSourceBundleSealsMetadataAndMediaGeneration(t *testing.T) {
	t.Parallel()
	const body = "sealed bundle"
	const generation = 7
	for _, tc := range []struct {
		name, mediaGeneration, wantError string
		wrongMetadataID                  bool
	}{
		{"wrong metadata repository", "7", "metadata differs", true},
		{"wrong media generation", "8", "media response generation", false},
		{"missing media generation", "", "media response generation", false},
		{"exact", "7", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := sourceBuildRequest()
			req.Bundle = &SourceBundle{
				Bucket: "example-source", Object: "codegraph-source/fixture.bundle",
				RepositoryID: req.RepositoryID, Generation: generation, Size: int64(len(body)),
				CRC32C: crc32.Checksum([]byte(body), crc32.MakeTable(crc32.Castagnoli)),
			}
			crc := base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, req.Bundle.CRC32C))
			metadataID := req.RepositoryID
			if tc.wrongMetadataID {
				metadataID++
			}
			var metadataReads, mediaReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/example-source/o/"+req.Bundle.Object ||
					r.URL.Query().Get("generation") != strconv.Itoa(generation) {
					http.Error(w, "expected the sealed object generation", http.StatusBadRequest)
					return
				}
				if r.URL.Query().Get("alt") == "media" {
					mediaReads.Add(1)
					w.Header().Set("X-Goog-Generation", tc.mediaGeneration)
					w.Header().Set("X-Goog-Hash", "crc32c="+crc)
					_, _ = io.WriteString(w, body)
					return
				}
				metadataReads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": req.Bundle.Object, "generation": strconv.Itoa(generation), "size": strconv.Itoa(len(body)), "crc32c": crc,
					"metadata": map[string]string{
						"repo": req.Repo, "commit": req.Commit, "repository-id": strconv.FormatInt(metadataID, 10),
						"size": strconv.Itoa(len(body)), "crc32c": strconv.FormatUint(uint64(req.Bundle.CRC32C), 10),
					},
				})
			}))
			defer server.Close()
			client, err := codegraphbases.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			target := filepath.Join(t.TempDir(), "bundle")
			backend := jobStorage{request: req, store: &codegraphbases.Store{Client: client}}
			size, err := backend.stageSourceBundle(t.Context(), target)
			wantMedia := int32(1)
			if tc.wrongMetadataID {
				wantMedia = 0
			}
			if metadataReads.Load() != 1 || mediaReads.Load() != wantMedia {
				t.Fatalf("pinned metadata reads = %d, media reads = %d, error = %v", metadataReads.Load(), mediaReads.Load(), err)
			}
			data, readErr := os.ReadFile(target)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("staged %d bytes, error %v, destination read %v, want refusal %q", size, err, readErr, tc.wantError)
				}
				return
			}
			if err != nil || readErr != nil || size != int64(len(body)) || string(data) != body {
				t.Fatalf("exact bundle = %q (%d bytes), errors = %v and %v", data, size, err, readErr)
			}
		})
	}
}
