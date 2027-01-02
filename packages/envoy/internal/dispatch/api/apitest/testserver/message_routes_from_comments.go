//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func PostID(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}
