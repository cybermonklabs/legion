package webhook

import (
	"strings"
	"testing"
)

func BenchmarkGitHubDeliveryDigest(b *testing.B) {
	raw := []byte(`{"ref":"refs/heads/main","after":"abc","installation":{"id":123},"padding":"` +
		strings.Repeat("x", 2<<20) + `"}`)
	body := map[string]any{"ref": "refs/heads/main", "after": "abc"}
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		_, _, digest, _ := githubDeliveryIdentity("push", body, raw)
		if len(digest) != 64 {
			b.Fatal("missing digest")
		}
	}
}
