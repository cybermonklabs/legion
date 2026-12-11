package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
)

// CanonicalJSON serializes v with the JSON Canonicalization Scheme (RFC 8785): members sorted by
// key, no whitespace, and every number as an IEEE-754 double. A policy document therefore writes a
// bigint identity as a base-10 string and holds no floating-point input. A nil slice or map is
// null, so a member that must be an empty array or object is made non-nil before it is written
// (Configuration.Resolved).
func CanonicalJSON(v any) ([]byte, error) {
	data, err := jsonv2.Marshal(v, jsonv2.FormatNilSliceAsNull(true), jsonv2.FormatNilMapAsNull(true))
	if err != nil {
		return nil, err
	}
	value := jsontext.Value(data)
	if err := value.Canonicalize(); err != nil {
		return nil, err
	}
	return value, nil
}

// CanonicalDigest is v's canonical document (CanonicalJSON) and its identity, sha256: and the hex
// SHA-256 of those bytes.
func CanonicalDigest(v any) ([]byte, string, error) {
	data, err := CanonicalJSON(v)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return data, "sha256:" + hex.EncodeToString(sum[:]), nil
}
