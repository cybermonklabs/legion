//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
)

func answered[T any](t testing.TB, handler http.Handler, method, target string, body any, login string, want int, holds func(T) bool) T {
	t.Helper()
	response := DispatchRequest(t, handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("%s %s with %v as %q: status=%d body=%s, want %d", method, target, body, login, response.Code, response.Body.String(), want)
	}
	var answer T
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s %s with %v as %q: decode %s: %v", method, target, body, login, response.Body.String(), err)
	}
	if !holds(answer) {
		t.Fatalf("%s %s with %v as %q answers something other than what was asked for: %s", method, target, body, login, response.Body.String())
	}
	return answer
}
