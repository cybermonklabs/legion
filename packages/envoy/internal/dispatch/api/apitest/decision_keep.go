//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	KeptWords    = "We ship REST first."
	KeptReading  = "The agent reads it as REST for every service."
	KeptDocument = "::::decision{#d1}\n" + KeptWords + "\n\n:::reading{#g1}\n" + KeptReading + "\n:::\n::::\n\n" +
		":::decision{#d2 replaced=\"true\"}\nWe shipped gRPC first.\n:::\n"
)

// KeepDecision answers the person's Keep of the document's decision or decisions heading at blockID,
// read at the text whose digest is textSHA256.
func KeepDecision(t testing.TB, handler http.Handler, artifactID, blockID, textSHA256, login string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+artifactID+"/decisions/"+blockID+"/state",
		map[string]any{"state": "kept", "text_sha256": textSHA256}, login)
}
