package builder

import (
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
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
