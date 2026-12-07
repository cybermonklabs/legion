package judge

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestTheGuidanceDigestIsOfTheExactBytes: a guidance's digest is "sha256:" and the lowercase hex
// of the SHA-256 of its exact bytes, nothing trimmed, nothing normalised: the literal vectors of
// c-replay-gate, a trailing space and a non-ASCII guidance among them.
func TestTheGuidanceDigestIsOfTheExactBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ guidance, want string }{
		{"abc", "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{"abc ", "sha256:5488613c42b0d34d60f7aa9e94be317a3ee102a2bbd91ccc73cc79fbc2269955"},
		{"résumé", "sha256:e9f7b5b696661e938834cbc285688cfa43371150ee5261b47b7d60f6ed73a6f5"},
	} {
		if got := Digest([]byte(row.guidance)); got != row.want {
			t.Errorf("Digest(%q) = %s; want %s", row.guidance, got, row.want)
		}
	}
}

// TestThePromptDigestIsOfThePromptThenTheSchema: the prompt digest is Digest of systemPrompt's
// bytes followed by finalSchema's, so a change of either moves it.
func TestThePromptDigestIsOfThePromptThenTheSchema(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte(systemPrompt + string(finalSchema)))
	if want := "sha256:" + hex.EncodeToString(sum[:]); PromptDigest() != want {
		t.Errorf("PromptDigest() = %s; want %s, the digest of systemPrompt then finalSchema", PromptDigest(), want)
	}
}
