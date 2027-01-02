package dispatchclient

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"strconv"
)

// StepKey is the lowercase hex SHA-256 of the byte length of invocationID in decimal,
// a colon, invocationID, and step. The length separates the two values unambiguously.
func StepKey(invocationID, step string) string {
	sum := sha256.Sum256([]byte(strconv.Itoa(len(invocationID)) + ":" + invocationID + step))
	return hex.EncodeToString(sum[:])
}

// Digest is the lowercase hex SHA-256 of the RFC 8785 canonical JSON array [command, input].
// Input contains the parsed command arguments and file contents as byte slices, encoded in
// JSON as base64 strings. Input contains the file contents at the place of the file argument.
func Digest(command string, input any) (string, error) {
	encoded, err := json.Marshal([2]any{command, input})
	if err != nil {
		return "", err
	}
	canonical := jsontext.Value(encoded)
	if err := canonical.Canonicalize(); err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
