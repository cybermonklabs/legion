package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The runtime stand-in must model GitHub's dispatch input validation. In particular, a bot
// that sends an undeclared input must not get a successful workflow dispatch from the stand-in.
func TestRuntimeGithubRefusesUndeclaredWorkflowDispatchInputs(t *testing.T) {
	h := &mergeBotRuntime{t: t, root: runtimeSource(t), scenario: runtimeScenario{DispatchCI: true}, runs: map[int64]runtimeRun{}, ciComplete: true}
	h.declared = h.declaredDispatchInputs()
	path := runtimeRepoPath + "/actions/workflows/ci.yaml/dispatches"
	request := httptest.NewRequest(http.MethodPost, path, nil)
	status, _ := h.githubAnswer(httptest.NewRecorder(), request, []byte(`{"ref":"refs/heads/example","inputs":{"not-declared":"value"}}`))
	if status != http.StatusUnprocessableEntity || h.dispatches != 0 || len(h.runs) != 0 {
		t.Fatalf("undeclared input: status=%d dispatches=%d runs=%d", status, h.dispatches, len(h.runs))
	}
	status, body := h.githubAnswer(httptest.NewRecorder(), request, []byte(`{"ref":"refs/heads/example","inputs":{"migration-base":"base"}}`))
	if status != http.StatusNoContent || h.dispatches != 1 || len(h.runs) != 1 {
		t.Fatalf("declared input: status=%d body=%s dispatches=%d runs=%d", status, strings.TrimSpace(string(body)), h.dispatches, len(h.runs))
	}
}
