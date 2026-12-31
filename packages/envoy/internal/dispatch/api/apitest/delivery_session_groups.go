//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type ApiErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func ExpectRefusal(t *testing.T, label string, response interface {
	Result() *http.Response
}, status int, code string, names ...string) {
	t.Helper()
	result := response.Result()
	defer result.Body.Close()
	var body ApiErrorBody
	if err := json.NewDecoder(result.Body).Decode(&body); err != nil {
		t.Fatalf("%s: decode refusal (status %d): %v", label, result.StatusCode, err)
	}
	if result.StatusCode != status || body.Code != code {
		t.Fatalf("%s: status = %d code = %q (%s), want %d %s", label, result.StatusCode, body.Code, body.Error, status, code)
	}
	for _, name := range names {
		if !strings.Contains(body.Error, name) {
			t.Errorf("%s: message %q does not name %q", label, body.Error, name)
		}
	}
}
