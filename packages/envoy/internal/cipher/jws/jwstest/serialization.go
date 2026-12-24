// Package jwstest builds synthetic signed proofs, shared refusal cases and lossless
// serialization variants for tests. None of these fixtures is an issuer-provider capture.
package jwstest

import (
	"strings"
	"testing"
)

// JSONSerializations follows internal/oidc's jwsJSON convention. Both JSON forms carry exactly
// the compact input's three segments, including its one signature. Multiple signatures have no
// equivalent compact serialization.
func JSONSerializations(t testing.TB, compact string) map[string]string {
	t.Helper()
	parts := compactParts(t, compact)
	flattened := struct {
		Protected string `json:"protected"`
		Payload   string `json:"payload"`
		Signature string `json:"signature"`
	}{parts[0], parts[1], parts[2]}
	type signature struct {
		Protected string `json:"protected"`
		Signature string `json:"signature"`
	}
	general := struct {
		Payload    string      `json:"payload"`
		Signatures []signature `json:"signatures"`
	}{parts[1], []signature{{parts[0], parts[2]}}}
	return map[string]string{
		"flattened JSON": marshal(t, flattened),
		"general JSON":   marshal(t, general),
	}
}

// CompactControls is compact and its whitespace forms, internal/oidc's whiteSpaced cases: a reader
// that strips every space (jws.StripSpaces) takes each of them and refuses only a JSON
// serialization.
func CompactControls(t testing.TB, compact string) map[string]string {
	t.Helper()
	parts := compactParts(t, compact)
	payload := strings.IndexByte(compact, '.') + 1 + len(parts[1])/2
	signature := strings.LastIndexByte(compact, '.') + 1 + len(parts[2])/2
	return map[string]string{
		"compact":                    compact,
		"compact with trailing LF":   compact + "\n",
		"compact with trailing CRLF": compact + "\r\n",
		"compact with payload space": compact[:payload] + " " + compact[payload:],
		"compact with signature tab": compact[:signature] + "\t" + compact[signature:],
		"compact with trailing NBSP": compact + "\u00a0",
	}
}

func compactParts(t testing.TB, compact string) []string {
	t.Helper()
	parts := strings.Split(compact, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		t.Fatal("the serialization fixture needs three nonempty compact JWS segments")
	}
	return parts
}
