package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestARetryOfAWorkerWithoutItsTaskMessageEndsTheWaitOfTheStoppedLaunch(t *testing.T) {
	t.Parallel()
	f := newSecondLaunch(t, func(r *issueRig, _ *specs) { r.sup.deps.StopRow = outboxStopRow(r.sup.store) })
	r := &liveWaitRig{deadWaitRig: newWaitRig(f, true)}
	r.restarts()
	r.declared()
	token := r.second.Claim
	for _, event := range []supervise.Event{supervise.StreamTurnEnd{Claim: token},
		supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}} {
		if err := r.m.Handle(r.ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
		r.m.Wait()
	}
	before := r.starts()
	r.passes(2)
	if got := r.latest(); got.Launch != 2 || r.starts() != before || len(r.board.ended) != 0 {
		t.Fatalf("while the stop stands the task is at launch %d after %d starts and the ends %q of the wait, want nothing done",
			got.Launch, r.starts()-before, r.board.ended)
	}

	woken := 0
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: r.rig.sup, Pool: r.st.Pool(), Record: r.w.records,
		Project: "legion", DispatchProject: "LEGION", OperatorToken: testOperatorToken, Dispatch: r.board, Log: quietLogger(),
		TaskRetryIssues: r.st.TaskRetryIssues, EndStoppedTaskLaunch: r.st.EndStoppedTaskLaunch,
		WakeTaskIssue: func(context.Context, string) error { woken++; return nil }}).Handler
	req := httptest.NewRequestWithContext(r.ctx, http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	if answer.Code != http.StatusAccepted || woken != 1 {
		t.Fatalf("the retry returned %d and woke the issue %d times, want %d and once: %s", answer.Code, woken, http.StatusAccepted, answer.Body)
	}

	wakeAt := r.snapshot.People.Waits[0].TaskWait.WakeAt
	r.passes(1)
	if got := r.latest(); got.Launch != 3 || r.starts() != before+1 {
		t.Fatalf("after the retry, %s before the time of the wait, the task is at launch %d after %d starts, want launch 3 after one",
			wakeAt.Sub(r.now).Round(time.Minute), got.Launch, r.starts()-before)
	}
	r.passes(2)
	if len(r.board.ended) != 1 || r.snapshot.People.Waits[0].TaskWait.Current || r.starts() != before+1 {
		t.Errorf("when launch 3 runs, the wait of launch 2 has the ends %q and the task had %d starts, want one of each", r.board.ended, r.starts()-before)
	}
}
