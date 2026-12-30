//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
)

func StartResultRequest(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()
	return done
}
