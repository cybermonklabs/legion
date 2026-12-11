package judge

import (
	"crypto/sha256"
	"encoding/hex"
)

// Digest is the one form of each digest an admission carries (R8): "sha256:" and the lowercase
// hex of the SHA-256 of b's exact bytes, with nothing trimmed or normalised. The prompt digest
// (PromptDigest), a key's guidance digest (the UTF-8 bytes of its guidance as the served policy
// holds it) and a cases file's digest (its bytes) are each Digest of their bytes, so the held
// answer, the scopes route, the replay's report and the admitted-keys file carry one string for
// one input, and cipher-judge serve compares strings.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// promptDigest is PromptDigest's answer, made once.
var promptDigest = Digest(append([]byte(systemPrompt), finalSchema...))

// PromptDigest is Digest of what fixes how the model is asked: the bytes of systemPrompt, then
// the JSON bytes of finalSchema, as Model.Ask hands both to every call.
func PromptDigest() string { return promptDigest }
