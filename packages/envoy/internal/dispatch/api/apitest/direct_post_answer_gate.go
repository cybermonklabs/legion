//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const ConversationWriter = "s-delta"

func RequireNoneOf(t *testing.T, what string, response *httptest.ResponseRecorder, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("%s: status=%d body=%s, which holds %q", what, response.Code, response.Body.String(), secret)
		}
	}
}
