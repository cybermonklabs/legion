//go:build testhooks

package documentstest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func AskOfBlock(t *testing.T, handler http.Handler, asks, document, block string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, asks, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", asks, response.Code, response.Body.String())
	}
	var rows []struct {
		ID            string `json:"id"`
		BlockID       string `json:"block_id"`
		BlockArtifact struct {
			ID string `json:"id"`
		} `json:"block_artifact"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode %s: %v; body=%s", asks, err, response.Body.String())
	}
	for _, row := range rows {
		if row.BlockID == block && row.BlockArtifact.ID == document {
			return row.ID
		}
	}
	t.Fatalf("%s lists no ask of block %s of %s: %s", asks, block, document, response.Body.String())
	return ""
}
