package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestAnOperatorTaskIsRefusedBeforeACommandProcessStarts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := spawnBody()
	body.Task = "An operator's task."
	answer := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
	if answer.Code < 400 || !strings.Contains(answer.Body.String(), "send a message to its session or role instead") {
		t.Fatalf("spawn with task = %d %s, want message guidance", answer.Code, answer.Body)
	}
	if calls := h.runtime.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("refused task started %d processes", len(calls))
	}
}
