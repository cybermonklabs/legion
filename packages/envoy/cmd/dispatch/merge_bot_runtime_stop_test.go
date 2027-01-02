//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runtimeStopBody(stopped bool, reason string) string {
	body, _ := json.Marshal(map[string]any{"merge_bot": map[string]any{runtimeRepo: map[string]any{"stopped": stopped, "reason": reason}}})
	return string(body)
}

type runtimeStopAct struct {
	mu        sync.Mutex
	posted    bool
	fired     bool
	tookBack  bool
	at        time.Time
	committed time.Time
	settledAt time.Time
	settleErr error
	sends     []string
	answered  chan httpAnswer
	failed    chan error
	err       error
	done      chan struct{}
	settled   chan struct{}
	takenBack chan struct{}
}

func (a *runtimeStopAct) beforeAnswer(h *mergeBotRuntime, r *http.Request, body []byte, status int) {
	h.mu.Lock()
	head := h.pulls[1].Head
	h.mu.Unlock()
	a.mu.Lock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == runtimeRepoPath+"/check-runs" && status == http.StatusCreated:
		var check runtimeCheck
		if json.Unmarshal(body, &check) == nil && check.Name == "merge-bot" && check.Head == head {
			switch {
			case check.Conclusion == "success":
				a.posted = true
			case check.Conclusion == "failure" && a.fired && !a.tookBack:
				a.tookBack = true
				close(a.takenBack)
			}
		}
		a.mu.Unlock()
		return
	case r.Method != http.MethodGet || r.URL.Path != runtimeRepoPath+"/rules/branches/main" || !a.posted || a.fired:
		a.mu.Unlock()
		return
	}
	var sends []string
	if err := h.database.Pool.QueryRow(testwait.Context(h.t), `select coalesce(array_agg(id::text), '{}') from merge_bot_operator_stop_sends where repo = $1`, runtimeRepo).Scan(&sends); err != nil || len(sends) == 0 {
		a.mu.Unlock()
		return
	}
	a.sends = sends
	a.fired = true
	a.mu.Unlock()
	committed := make(chan error, 1)
	go a.watch(h, committed)
	a.err = <-committed
	close(a.done)
}

func (a *runtimeStopAct) watch(h *mergeBotRuntime, committed chan<- error) {
	defer close(a.settled)
	ctx := testwait.Context(h.t)
	conn, err := h.database.Pool.Acquire(ctx)
	if err != nil {
		committed <- err
		return
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "listen "+mergebotstore.OperatorStopsChannel+"; listen "+mergebotstore.OperatorStopSendsChannel); err != nil {
		committed <- err
		return
	}
	a.at = time.Now()
	go func() {
		answer, err := h.process.trySend(http.MethodPatch, "/api/v2/settings", runtimeStopBody(true, "a bad change landed"), asKeyed("alice", uuid.NewString()))
		if err != nil {
			a.failed <- err
			return
		}
		a.answered <- answer
	}()
	if a.committed, err = notifiedOn(ctx, conn, mergebotstore.OperatorStopsChannel, ""); err != nil {
		committed <- err
		return
	}
	committed <- nil
	a.settledAt, a.settleErr = settledOn(ctx, conn, runtimeRepo, a.sends)
}

func notifiedOn(ctx context.Context, conn *pgxpool.Conn, channel, payload string) (time.Time, error) {
	for {
		notification, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return time.Time{}, err
		}
		if notification.Channel == channel && notification.Payload == payload {
			return time.Now(), nil
		}
	}
}

func settledOn(ctx context.Context, conn *pgxpool.Conn, repo string, ids []string) (time.Time, error) {
	for {
		if _, err := notifiedOn(ctx, conn, mergebotstore.OperatorStopSendsChannel, repo); err != nil {
			return time.Time{}, err
		}
		at := time.Now()
		var open int
		if err := conn.QueryRow(ctx, `select count(*) from merge_bot_operator_stop_sends where id::text = any($1::text[])`, ids).Scan(&open); err != nil {
			return time.Time{}, err
		}
		if open == 0 {
			return at, nil
		}
	}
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

func runtimeLandStop(t *testing.T) {
	act := &runtimeStopAct{done: make(chan struct{}), settled: make(chan struct{}), takenBack: make(chan struct{}), answered: make(chan httpAnswer, 1), failed: make(chan error, 1)}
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
	select {
	case <-act.settled:
	case <-testwait.Context(t).Done():
		t.Fatalf("the send record of the merge call of #2 never settled after the stop:\n%s", h.process.Output.String())
	}
	if act.settleErr != nil {
		t.Fatalf("wait for the settle of the merge call of #2 after the stop: %v", act.settleErr)
	}
	h.assert("no-merge-of-2-after-the-stop", "c-stop", []string{"stop-gate-allows"}, len(h.mergeCalls(2)) == 0, h.mergeCalls(2))
	select {
	case <-act.takenBack:
	case <-testwait.Context(t).Done():
		t.Fatalf("the serving process never took back the success on head-2; merge calls of #2: %+v\n%s", h.mergeCalls(2), h.process.Output.String())
	}
	h.mu.Lock()
	head := h.pulls[1].Head
	h.mu.Unlock()
	refusal, found := h.checkPostedAfter(head, "failure", act.at)
	if !found {
		t.Fatalf("the recorder holds no failure post on head-2 after the PATCH although the fake GitHub answered one")
	}
	var refusedAt time.Time
	for _, line := range h.process.linesMatching(logLine("dispatch: merge bot posts no merge-bot success and sends no merge: an operator stopped its landings", "repo", runtimeRepo)) {
		at, err := parseLineTime(line)
		if err != nil {
			t.Fatal(err)
		}
		if !at.Before(act.at) {
			refusedAt = at
			break
		}
	}
	if refusedAt.IsZero() {
		t.Fatalf("the serving process logged no refusal for the stop after the PATCH:\n%s", h.process.Output.String())
	}
	t.Logf("after the PATCH that stops the landings was sent: the stop committed in %s; the %d send record(s) open at the rules read of #2, the merge of #2's among them, were settled in %s; the serving process logged the stop, which it does after it refused the merge of #2 for the stop and that send settled, in %s; the process posted the failure on head-2 in %s",
		act.committed.Sub(act.at), len(act.sends), act.settledAt.Sub(act.at), refusedAt.Sub(act.at), refusal.At.Sub(act.at))
	h.assert("success-on-head-2-taken-back-for-the-stop", "c-stop", nil, strings.Contains(refusal.Body, "an operator stopped"), refusal.Body)
	answer := act.answer(t, h)
	h.assert("stop-answers-200", "c-stop", nil, answer.status == http.StatusOK, map[string]any{"status": answer.status, "body": string(answer.body)})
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
