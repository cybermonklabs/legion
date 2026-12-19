package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The runtime stand-in models GitHub's push trigger of ci.yaml: it starts a push run only on a
// branch the trigger at the head names, the merge bot's, and models no workflow dispatch, so a bot
// that dispatched a run would meet an unmodeled request.
func TestRuntimeGithubStartsPushRunsOnlyOnTheTriggersBranches(t *testing.T) {
	h := &mergeBotRuntime{t: t, root: runtimeSource(t), runs: map[int64]runtimeRun{}, ciComplete: true}
	h.pushBranches = h.ciPushBranches()
	for branch, want := range map[string]bool{
		"automation/merge-bot/019404f0-0000-7000-8000-000000000001/1": true,
		"automation/merge-bot/019404f0-0000-7000-8000-000000000002/3": true,
		"main":                            false,
		"gh-readonly-queue/main/pr-1-abc": false,
		"automation/merge-bot-other/1":    false,
	} {
		if got := h.pushTriggers(branch); got != want {
			t.Errorf("push of %s starts a run: %t, want %t (trigger branches %v)", branch, got, want, h.pushBranches)
		}
	}
	request := httptest.NewRequest(http.MethodPost, runtimeRepoPath+"/actions/workflows/ci.yaml/dispatches", nil)
	if status, _ := h.githubAnswer(httptest.NewRecorder(), request, []byte(`{"ref":"main"}`)); status != 0 || len(h.runs) != 0 {
		t.Fatalf("a dispatch was modeled: status=%d runs=%d", status, len(h.runs))
	}
}
