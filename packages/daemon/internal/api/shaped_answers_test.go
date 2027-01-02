package api

import (
	"net/http"
	"testing"
)

func stateStating(t *testing.T, handler http.Handler, remote string, contract int) []byte {
	t.Helper()
	recorder := asked(t, handler, remote, "/legion/v1/state", contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("state = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}
