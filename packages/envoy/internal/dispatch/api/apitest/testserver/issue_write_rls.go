//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func IssueWriteRequest(t *testing.T, mounted *RlsServer, person, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return mounted.Serve(t, apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), person))
}
