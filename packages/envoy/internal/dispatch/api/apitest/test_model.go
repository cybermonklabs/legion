//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func WantCode(t *testing.T, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Code != code {
		t.Errorf("answer %s, want the code %s", response.Body.String(), code)
	}
}
