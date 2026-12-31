//go:build testhooks

package apitest

import (
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// RequireTryAgain checks that response refuses a wait for a database connection with code: under the
// code's status, and with a Retry-After of 1 to 3 s.
func RequireTryAgain(t testing.TB, what string, response *http.Response, code apicode.Code) {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s: read the refusal: %v", what, err)
	}
	after := response.Header.Get("Retry-After")
	if response.StatusCode != code.Status() || RefusalCode(body) != code.Name() || !slices.Contains([]string{"1", "2", "3"}, after) {
		t.Errorf("%s: status=%d Retry-After=%q body=%s, want %d %s and 1 to 3 s", what, response.StatusCode, after, body, code.Status(), code.Name())
	}
}

// TryAgainCode is the code of a request whose nth wait for a database connection was refused, where
// the request calls no other service.
func TryAgainCode(nth int) apicode.Code {
	if nth == 1 {
		return apicode.Overloaded
	}
	return apicode.DatabaseBusy
}
