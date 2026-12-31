//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"time"
)

const RevokedWithin = 10 * time.Second

func ServedBy(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
