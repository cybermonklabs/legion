//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func AddAskBlock(t *testing.T, handler http.Handler, artifactID, blockID, question string) {
	t.Helper()
	written := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + blockID + "}\n" + question + "\n:::\n"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write the ask block %q: status=%d body=%s", blockID, written.Code, written.Body.String())
	}
	AwaitIndexedAskBlock(t, handler, artifactID, blockID, question)
}
