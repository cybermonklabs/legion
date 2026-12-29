//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

const CommandBarRuns = "/api/v2/going-runs"

func StartCommandBarRun(t *testing.T, handler http.Handler, login string) string {
	t.Helper()
	res := DispatchRequest(t, handler, http.MethodPost, CommandBarRuns, map[string]string{"words": "What changed?"}, login)
	if res.Code != http.StatusCreated {
		t.Fatalf("create run: status=%d body=%s", res.Code, res.Body)
	}
	run := DecodeBody[struct{ ID, State string }](t, res)
	if run.ID == "" || run.State != "queued" {
		t.Fatalf("created run = %+v, want id and queued state", run)
	}
	return run.ID
}
