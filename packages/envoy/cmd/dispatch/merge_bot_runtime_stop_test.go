//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runtimeStopBody(stopped bool, reason string) string {
	body, _ := json.Marshal(map[string]any{"merge_bot": map[string]any{runtimeRepo: map[string]any{"stopped": stopped, "reason": reason}}})
	return string(body)
}

type runtimeStopAct struct {
	mu       sync.Mutex
	posted   bool
	at       time.Time
	answered chan httpAnswer
	failed   chan error
	err      error
	done     chan struct{}
}

func (a *runtimeStopAct) beforeAnswer(h *mergeBotRuntime, r *http.Request, body []byte, status int) {
	h.mu.Lock()
	head := h.pulls[1].Head
	h.mu.Unlock()
	a.mu.Lock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == runtimeRepoPath+"/check-runs" && status == http.StatusCreated:
		var check runtimeCheck
		if json.Unmarshal(body, &check) == nil && check.Name == "merge-bot" && check.Conclusion == "success" && check.Head == head {
			a.posted = true
		}
		a.mu.Unlock()
		return
	case r.Method != http.MethodGet || r.URL.Path != runtimeRepoPath+"/rules/branches/main" || !a.posted || !a.at.IsZero():
		a.mu.Unlock()
		return
	}
	ctx := testwait.Context(h.t)
	var sends int
	if err := h.database.Pool.QueryRow(ctx, `select count(*) from merge_bot_operator_stop_sends where repo = $1`, runtimeRepo).Scan(&sends); err != nil || sends == 0 {
		a.mu.Unlock()
		return
	}
	a.at = time.Now()
	a.mu.Unlock()
	defer close(a.done)
	conn, err := h.database.Pool.Acquire(ctx)
	if err != nil {
		a.err = err
		return
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "listen "+mergebotstore.OperatorStopsChannel); err != nil {
		a.err = err
		return
	}
	go func() {
		answer, err := h.process.trySend(http.MethodPatch, "/api/v2/settings", runtimeStopBody(true, "a bad change landed"), asKeyed("alice", uuid.NewString()))
		if err != nil {
			a.failed <- err
			return
		}
		a.answered <- answer
	}()
	_, a.err = conn.Conn().WaitForNotification(ctx)
}

func (a *runtimeStopAct) answer(t *testing.T, h *mergeBotRuntime) httpAnswer {
	t.Helper()
	select {
	case answer := <-a.answered:
		return answer
	case err := <-a.failed:
		t.Fatalf("the stop through PATCH /api/v2/settings: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for the answer of the stop through PATCH /api/v2/settings:\n%s", h.process.Output.String())
	}
	return httpAnswer{}
}

func (h *mergeBotRuntime) checkPostedAfter(head, conclusion string, after time.Time) (runtimeHTTP, bool) {
	for _, call := range h.recorder.all() {
		var check runtimeCheck
		if call.Method == http.MethodPost && strings.SplitN(call.URL, "?", 2)[0] == runtimeRepoPath+"/check-runs" && call.At.After(after) &&
			json.Unmarshal([]byte(call.Body), &check) == nil && check.Name == "merge-bot" && check.Head == head && check.Conclusion == conclusion {
			return call, true
		}
	}
	return runtimeHTTP{}, false
}

func (h *mergeBotRuntime) mergeCalls(number int) []runtimeHTTP {
	var calls []runtimeHTTP
	for _, call := range h.recorder.all() {
		if call.Method == http.MethodPut && strings.SplitN(call.URL, "?", 2)[0] == fmt.Sprintf("%s/pulls/%d/merge", runtimeRepoPath, number) {
			calls = append(calls, call)
		}
	}
	return calls
}

// runtimeLandStop stops the landings through PATCH /api/v2/settings while the serving process's
// merge call of #2 reads the rules of main: after its success post on head-2, after its guard read
// no stop, and with the call's send record in place. The process reads the stop again right before
// it sends (the send gate), so GitHub gets no merge of #2; the process takes back the success on
// head-2, and the stop answers 200 once the refused send settled. After the resume the process
// lands #2 and #3. The test logs the time from the act to the refusal, and from the resume to the
// merge of #2.
func runtimeLandStop(t *testing.T) {
	act := &runtimeStopAct{done: make(chan struct{}), answered: make(chan httpAnswer, 1), failed: make(chan error, 1)}
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "stop", BuildService: true, BeforeAnswer: act.beforeAnswer})
	h.releaseWholeGroup()
	staging := h.acceptBuildPassForLanding()
	select {
	case <-act.done:
	case <-testwait.Context(t).Done():
		t.Fatalf("the merge call of #2 never read the rules of main with its send recorded:\n%s", h.process.Output.String())
	}
	if act.err != nil {
		t.Fatalf("the stop set while the merge call of #2 read the rules did not commit: %v", act.err)
	}
	h.mu.Lock()
	head := h.pulls[1].Head
	h.mu.Unlock()
	var refusal runtimeHTTP
	testwait.Until(t, "the serving process to take back the success on head-2", func() (withOutput[string], bool) {
		var found bool
		refusal, found = h.checkPostedAfter(head, "failure", act.at)
		return readWith(fmt.Sprintf("%+v", h.mergeCalls(2)), h.process.Output), found
	})
	t.Logf("the serving process refused the merge of #2 %s after the operator's act", refusal.At.Sub(act.at))
	answer := act.answer(t, h)
	h.assert("stop-answers-200", "c-stop", nil, answer.status == http.StatusOK, map[string]any{"status": answer.status, "body": string(answer.body)})
	h.assert("no-merge-of-2-after-the-stop", "c-stop", nil, len(h.mergeCalls(2)) == 0 && strings.Contains(refusal.Body, "an operator stopped"),
		map[string]any{"merges": h.mergeCalls(2), "refusal": refusal.Body})
	var records int
	if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_operator_stop_sends where repo = $1`, runtimeRepo).Scan(&records); err != nil || records != 0 {
		t.Fatalf("%d send records remain after the refused send (%v), want none", records, err)
	}
	resumedAt := time.Now()
	resumed := h.process.send(t, http.MethodPatch, "/api/v2/settings", runtimeStopBody(false, "main is green again"), asKeyed("alice", uuid.NewString()))
	h.assert("resume-answers-200", "c-stop", nil, resumed.status == http.StatusOK, map[string]any{"status": resumed.status, "body": string(resumed.body)})
	landed := h.awaitLanded(staging)
	h.assert("resume-lands-the-rest", "c-stop", nil, len(landed) == len(staging.Members) && len(landed) == len(h.pulls), landed)
	merges := h.mergeCalls(2)
	h.assert("one-merge-of-2-after-the-resume", "c-stop", nil, len(merges) == 1 && merges[0].Status == http.StatusOK && merges[0].At.After(resumedAt), merges)
	t.Logf("the serving process sent the merge of #2 %s after the resume", merges[0].At.Sub(resumedAt))
}
