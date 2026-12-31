//go:build testhooks

package apitest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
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

// RequireWaitRefused checks that response refuses a wait for a database connection, under either code.
func RequireWaitRefused(t testing.TB, what string, response *http.Response) {
	t.Helper()
	code := apicode.DatabaseBusy
	if response.StatusCode == apicode.Overloaded.Status() {
		code = apicode.Overloaded
	}
	RequireTryAgain(t, what, response, code)
}

// RefuseEachWait sends the request that request makes once for each of its waits for a database
// connection, each time with another wait refused, and then once more with none. It hands each answer
// to answered.
func RefuseEachWait(t *testing.T, handler http.Handler, request func(nth int) *http.Request, answered func(what string, refused bool, response *httptest.ResponseRecorder)) {
	t.Helper()
	const mostWaits = 200
	for nth := 1; nth <= mostWaits; nth++ {
		sent := request(nth)
		ctx, refused := connwait.RefuseWait(sent.Context(), nth)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sent.WithContext(ctx))
		reached := refused.Reached()
		answered(fmt.Sprintf("the request that has its wait %d refused", nth), reached, response)
		if reached {
			continue
		}
		if nth == 1 {
			t.Fatal("the request waited for no connection")
		}
		return
	}
	t.Fatalf("the request still waits for a connection after %d waits", mostWaits)
}

// RequireEachWaitRefused checks that the request answers a refusal whichever of its waits for a database
// connection is refused, and status where none is.
func RequireEachWaitRefused(t *testing.T, handler http.Handler, status int, request func(nth int) *http.Request) {
	t.Helper()
	RefuseEachWait(t, handler, request, func(what string, refused bool, response *httptest.ResponseRecorder) {
		t.Helper()
		if refused {
			RequireWaitRefused(t, what, response.Result())
			return
		}
		WantStatus(t, what, response, status)
	})
}
