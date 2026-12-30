//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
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
	Status  int
	Code    string
	Send    func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
}

func RequireRefused(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var refusal RefusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != status || refusal.Code != code {
		t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

const LegionOtherProject = "OTH"

func LegionStatusChangePath(key string) string { return "/api/v1/issues/" + key + "/status-change" }
