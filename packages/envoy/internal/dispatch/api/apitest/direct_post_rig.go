//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const (
	DirectSession    = "s-alpha"
	StrangerSession  = "s-beta"
	SuccessorSession = "s-gamma"
	DirectRole       = "r-alpha"
)

func DirectText(what string) string {
	return what + " " + uuid.NewString()
}

func RequireDirectRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, text string) {
	t.Helper()
	if response.Code != status || RefusalCode(response.Body.Bytes()) != code {
		t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if text != "" && strings.Contains(response.Body.String(), text) {
		t.Errorf("%s: the refusal holds the post's text %q: %s", what, text, response.Body.String())
	}
}
