//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
)

func RawDispatchRequest(method, target, body, login string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	return request
}
