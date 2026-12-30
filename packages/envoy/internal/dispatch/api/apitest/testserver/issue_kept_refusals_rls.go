//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func RequireWithheldRefusal(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code, changed string) {
	t.Helper()
	want, err := json.Marshal(api.WithheldRefusalForTest{Code: code, Error: api.KeptRefusalWithheldForTest, Changed: json.RawMessage(changed)})
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != status || !apitest.Replayed(response) || strings.TrimSpace(response.Body.String()) != string(want) {
		t.Errorf("%s replays %d %s; want %d %s", name, response.Code, response.Body, status, want)
	}
}
