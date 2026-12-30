//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"testing"
)

const (
	PrivateTestProject = "PRIV"
	ScopedToken        = "a-token-naming-its-own-project"
	NamingToken        = "a-token-naming-the-private-project"
	MissingIssue       = "NONE-1"
	MissingProject     = "NONE"
)

func RequireTaken(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
}
