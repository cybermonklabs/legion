//go:build testhooks

package testserver

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func CommentListBody(t *testing.T, response *httptest.ResponseRecorder, what string) []byte {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	if response.Header().Get("Content-Encoding") != core.CompressedEncodingForTest {
		return response.Body.Bytes()
	}
	reader, err := gzip.NewReader(bytes.NewReader(response.Body.Bytes()))
	if err != nil {
		t.Fatalf("%s: the answer says gzip and is no gzip stream: %v", what, err)
	}
	inflated, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("%s: the compressed answer does not inflate: %v", what, err)
	}
	return inflated
}
