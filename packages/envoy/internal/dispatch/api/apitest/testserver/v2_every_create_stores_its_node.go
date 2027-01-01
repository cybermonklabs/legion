//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"
)

func (r *StoreWriterRig) AsProjectDaemon(t *testing.T, method, path, project string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := r.fresh("a-store-writer-daemon-token")
	r.Broker.Says(token, LiveDaemonTokenOf(caller.Jkt, project))
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, caller.Presenting(t, method, path, token, body))
	return response
}
