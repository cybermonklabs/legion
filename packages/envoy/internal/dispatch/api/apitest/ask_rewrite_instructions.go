//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func RawDispatchRequest(method, target, body, login string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	return request
}

func WithKept(t *testing.T, reply string, kept ...string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(reply), &fields); err != nil {
		t.Fatal(err)
	}
	fields["kept"] = append([]string{}, kept...)
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func KeptAgainst(t *testing.T, kept ...string) string {
	t.Helper()
	return WithKept(t, KeptRewrite(t), kept...)
}
