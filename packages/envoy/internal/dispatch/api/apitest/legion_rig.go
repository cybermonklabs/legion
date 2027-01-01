//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
)

const (
	LegionSharedToken       = "the shared token"
	LegionDaemonToken       = "the daemon's broker token"
	LegionBrowserSignIn     = "a browser sign-in"
	LegionPersonScopedToken = "a broker token scoped to a person"
)

type legionVerdict int

const (
	_ legionVerdict = iota
	LegionRefusedFirst
)

type LegionCredential struct {
	Name    string
	Verdict legionVerdict
	Code    string
	Send    func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
}

func RequireRefused(t *testing.T, response *httptest.ResponseRecorder, status int, code string, names ...string) RefusalAnswer {
	t.Helper()
	if code == "" {
		t.Fatalf("RequireRefused needs a refusal code; an answer with no code is checked by its status alone")
	}
	if response.Code != status {
		t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	refusal := DecodeBody[RefusalAnswer](t, response)
	if refusal.Code != code {
		t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	for _, name := range names {
		if !graphstoretest.NamesAsAWord(refusal.Error, name) {
			t.Errorf("the refusal %q does not name %q", refusal.Error, name)
		}
	}
	return refusal
}

const LegionOtherProject = "OTH"

func LegionStatusChangePath(key string) string { return "/api/v1/issues/" + key + "/status-change" }
