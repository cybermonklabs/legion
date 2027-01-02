//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func GetRowsOf(table []core.ApiRouteForTest) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range table {
		if route.Method == http.MethodGet {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	return mux
}

func DrivenRequest(request *http.Request) *http.Request {
	request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
	request.Header.Set(texttrees.Header, "1")
	return request
}

func PersonalSend(who, token string) apitest.DriveSend {
	return apitest.DriveSend{Who: who, Request: func(t *testing.T, target string) *http.Request {
		return DrivenRequest(apitest.BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, ""))
	}}
}
