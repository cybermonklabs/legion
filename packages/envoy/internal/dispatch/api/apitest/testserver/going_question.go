//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AskAndWait(t *testing.T, as http.Handler, input api.GoingRunInputForTest) string {
	t.Helper()
	res := apitest.DispatchRequest(t, as, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "start a question run", res, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, res).ID
	testwait.Until(t, "the question run to end", func() (string, bool) {
		read := apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, "")
		apitest.RequireCommandStatus(t, "read the run", read, http.StatusOK)
		state := apitest.DecodeBody[struct{ State string }](t, read).State
		if state == "failed" {
			t.Fatalf("the question run failed: %s", read.Body)
		}
		return state, state == "done"
	})
	return id
}
