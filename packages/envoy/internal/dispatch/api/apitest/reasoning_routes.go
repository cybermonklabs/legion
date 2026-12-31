//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
)

func NodePath(address, route string) string {
	return "/nodes/" + url.PathEscape(address) + "/" + route
}

func RequireRefusedNaming(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code string, names ...string) RefusalAnswer {
	t.Helper()
	t.Logf("%s: status=%d body=%s", name, response.Code, response.Body.String())
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	refusal := DecodeBody[RefusalAnswer](t, response)
	if refusal.Code != code || !graphstoretest.NamesAsAWord(refusal.Error, names...) {
		t.Fatalf("%s is refused %+v, want %s naming %q", name, refusal, code, names)
	}
	return refusal
}
