//go:build testhooks

package routedrives

import (
	"net/http/httptest"
	"strings"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func (f *SightFixture) KeyedWrite(method, path, body, key, login string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	return response
}
