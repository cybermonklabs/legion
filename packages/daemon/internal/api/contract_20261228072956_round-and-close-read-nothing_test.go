package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestPodReleaseConfirmationAndRecordRoutesAreNotServed(t *testing.T) {
	handler, reads := stateReadServer(testStateToken, Options{})
	live := readState(handler, "/legion/v1/state", readerHeader(testOperatorToken, ""))
	if live.Code != http.StatusOK || reads.Load() != 1 {
		t.Fatalf("authorized state read = %d with %d reads, want 200 with one read", live.Code, reads.Load())
	}
	removed := RemovedRoutes()
	for _, route := range []string{
		"POST /legion/v1/issues/pod-release-confirmation",
		"GET /legion/v1/issues/pod-release-records",
		"POST /legion/v1/operator/issues/pod-release-confirmation",
		"GET /legion/v1/operator/issues/pod-release-records",
	} {
		t.Run(route, func(t *testing.T) {
			if got, want := removed[route], entryNumber(roundAndCloseReadNothingContract); got != want {
				t.Errorf("removal recorded at contract %d, want %d", got, want)
			}
			method, path, _ := strings.Cut(route, " ")
			for _, contract := range []int{entryNumber(workspaceReleaseConfirmationContract), DaemonAPIVersion()} {
				t.Run(strconv.Itoa(contract), func(t *testing.T) {
					req := httptest.NewRequest(method, path, nil)
					req.Header.Set("Authorization", "Bearer "+testOperatorToken)
					req.Header.Set(pluginContractHeader, strconv.Itoa(contract))
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, req)
					refusedSaying(t, answer, http.StatusNotFound, "", "no route")
				})
			}
		})
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("retired routes increased state reads to %d, want only the authorized state read", got)
	}
}
