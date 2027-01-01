//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// RequireWorkBeside requires that beside, the work of a project with one more part, is order with that part added.
func RequireWorkBeside(t *testing.T, order, beside *httptest.ResponseRecorder, part string) {
	t.Helper()
	want := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "read the order of the project", order, http.StatusOK))
	got := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "read the work with "+part, beside, http.StatusOK))
	if _, held := got[part]; !held {
		t.Errorf("the work with %s is %s, which leaves that part out", part, beside.Body.String())
	}
	delete(got, part)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the work with %s is %s, want the order beside it as it is alone: %s", part, beside.Body.String(), order.Body.String())
	}
}
