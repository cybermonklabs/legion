//go:build testhooks

package locksteps

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func (r *StoreWriterRig) AsProjectDaemon(t *testing.T, method, path, project string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := r.fresh("a-store-writer-daemon-token")
	r.Broker.Says(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, caller.Presenting(t, method, path, token, body))
	return response
}
