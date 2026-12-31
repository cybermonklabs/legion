//go:build testhooks

package resttest

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func RequireAnsweredAsANewRequest(t *testing.T, late, next *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if late.Code != status || apitest.ResponseCode(t, late) != code {
		t.Errorf("the write whose body ended late was answered %d %s, want %d %s", late.Code, late.Body, status, code)
	}
	oneVary := func(header http.Header) http.Header {
		header = header.Clone()
		if status >= http.StatusInternalServerError {
			for _, named := range []string{"Dispatch-Caller", core.TokenExpiresHeaderForTest, "Cache-Control"} {
				header.Del(named)
			}
		}
		if vary := header.Values("Vary"); len(vary) > 1 {
			header.Set("Vary", strings.Join(vary, ", "))
		}
		return header
	}
	if next.Code != late.Code || next.Body.String() != late.Body.String() || !maps.EqualFunc(oneVary(next.Result().Header), oneVary(late.Result().Header), slices.Equal) {
		t.Errorf("the write whose body ended late was answered\n%d %v %s\nwant what the credential's next request is\n%d %v %s",
			late.Code, late.Result().Header, late.Body, next.Code, next.Result().Header, next.Body)
	}
}
