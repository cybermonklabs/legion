package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"slices"

	"github.com/sjawhar/envoy/internal/redact"
)

// MessageIDKeyFileEnvVar names the file holding the optional message ID key.
const MessageIDKeyFileEnvVar = "ENVOY_MESSAGE_ID_KEY_FILE"

// MessageIDKey holds an immutable key and its raw file fingerprint.
type MessageIDKey struct {
	key         [32]byte
	fingerprint string
}

// LoadMessageIDKey reads exactly 64 lowercase hexadecimal bytes from the configured file.
// An unset setting returns no key.
func LoadMessageIDKey(lookup func(string) (string, bool)) (*MessageIDKey, error) {
	path, set := lookup(MessageIDKeyFileEnvVar)
	if !set {
		return nil, nil
	}
	if path == "" {
		return nil, fmt.Errorf("%s is set but empty", MessageIDKeyFileEnvVar)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s names a file that could not be read: %w", MessageIDKeyFileEnvVar, redact.File(err))
	}
	var key MessageIDKey
	if len(contents) != hex.EncodedLen(len(key.key)) {
		return nil, fmt.Errorf("%s must name a file containing exactly 64 lowercase hexadecimal bytes", MessageIDKeyFileEnvVar)
	}
	if _, err := hex.Decode(key.key[:], contents); err != nil {
		return nil, fmt.Errorf("%s must name a file containing exactly 64 lowercase hexadecimal bytes", MessageIDKeyFileEnvVar)
	}
	for _, c := range contents {
		if c >= 'A' && c <= 'F' {
			return nil, fmt.Errorf("%s must name a file containing exactly 64 lowercase hexadecimal bytes", MessageIDKeyFileEnvVar)
		}
	}
	digest := sha256.Sum256(contents)
	key.fingerprint = hex.EncodeToString(digest[:6])
	return &key, nil
}

// Fingerprint returns the first 12 lowercase hex digits of the key file's SHA-256 digest.
// A nil key has no fingerprint.
func (k *MessageIDKey) Fingerprint() string {
	if k == nil {
		return ""
	}
	return k.fingerprint
}

// Bytes returns a copy of the key, for a program that makes ids by a rule of its own.
func (k *MessageIDKey) Bytes() []byte { return slices.Clone(k.key[:]) }

func reportMessageIDKey(logger *slog.Logger, key *MessageIDKey) {
	if key == nil {
		logger.Info("envoy message ID key", "available", false)
		return
	}
	logger.Info("envoy message ID key", "available", true, "fingerprint", key.Fingerprint())
}
