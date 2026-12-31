package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestAVerifiedChildsReopenAfterAFailedCheckReleasesTheGrantItsAncestorsStopHolds(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRigOn(t, true, scratchDispatchOptions{github: parentWaitGitHub(t)})
	r.reconcile("to start the task")
	r.reconcile("to launch the task")
	snapshot, slot := r.read()
	_, original, _ := r.attempts()
	if original == "" || snapshot.Parent == nil || snapshot.Parent.TaskKey == "" {
		t.Fatalf("premise: the task of the child its parent's plan binds must start: attempt %q, parent %+v", original, snapshot.Parent)
	}
	parent := snapshot.Parent.Issue
	if _, err := r.w.pool.Exec(r.ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Parent', 'implementing', 1, 'in_progress', '0', 1) on conflict (key) do nothing`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := r.w.pool.Exec(r.ctx, `update issues set tree = $2, parent = $2, stopped_by = $2 where key = $1`, r.issue, parent); err != nil {
		t.Fatal(err)
	}

	recordScratchProtectedMerges(t, r.board.database, scratchProtectedMerge{issue: r.issue, taskKey: slot.Key})
	repository := "/api/v1/projects/LEGION/default-repository"
	dispatchCallAs(t, r.board.base, http.MethodPut, repository, map[string]string{"repo": liveRepo}, nil, asPerson)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]string{
		"name": "verification.md", "content": ":::check{#d1 when=\"default_branch\"}\nThe default branch carries the document.\n:::\n",
	}, &uploaded, asSession)
	if status, answer := dispatchAnswerWith(t, r.board.base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/reviews",
		map[string]any{"state": "approved"}, signedInAsThePerson); status != http.StatusCreated {
		t.Fatalf("premise: the person's approval of the verification of %s: HTTP %d %s", r.issue, status, answer)
	}
	result := func(verdict, observed string) {
		t.Helper()
		status, answer := dispatchAnswerAs(t, r.board.base, http.MethodPost, "/api/v1/issues/"+r.issue+"/results", map[string]any{
			"check": "d1", "verdict": verdict, "commit": parentWaitHead, "observed": observed,
			"negative_control": "A default branch without the document fails the check.",
		}, asPerson)
		if status != http.StatusCreated {
			t.Fatalf("premise: record the %s of d1 on %s: HTTP %d %s", verdict, r.issue, status, answer)
		}
	}
	result("pass", "The default branch carries the document.")
	row, err := r.client.IssueRow(r.ctx, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	closed, err := r.client.RequestClose(r.ctx, r.issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: row.LastSeq})
	if err != nil || closed.Outcome != "closed" {
		t.Fatalf("premise: Dispatch must close the child verified while its grant stands: %+v, %v", closed, err)
	}
	if state, err := r.client.ReadCloseState(r.ctx, r.issue); err != nil || state.Disposition != "verified" {
		t.Fatalf("premise: the close of %s must be verified: %+v, %v", r.issue, state, err)
	}
	result("fail", "The default branch does not carry the document.")
	dispatchCallAs(t, r.board.base, http.MethodPut, repository, map[string]any{"repo": nil}, nil, asPerson)
	r.move("todo")
	if reopened, held := r.read(); !reopened.Open || reopened.Status != "todo" || held.ClosedAt != nil || held.Attempt != original {
		t.Fatalf("premise: the person's todo must reopen the child with the old grant still open: open %t, status %s, slot %+v",
			reopened.Open, reopened.Status, held)
	}

	r.restart()
	r.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return r.w.applyTaskSnapshot(ctx, snapshot, r.client, nil)
	}
	reload := intake.IssueHint{Issue: r.issue, Reload: true}
	for i := 1; i <= 6; i++ {
		err := r.queue.reconcile(r.ctx, reload)
		if i == 1 && (err == nil || !strings.Contains(err.Error(), "waits for its task custody to be released")) {
			t.Fatalf("premise: the first read must wait for the grant the stop holds, got %v", err)
		}
		if _, err := r.w.pool.Exec(r.ctx, "update task_agent_launches set ended_at = coalesce(ended_at, now()), execution_ended_at = coalesce(execution_ended_at, date_trunc('milliseconds', now())) where attempt = $1::uuid", original); err != nil {
			t.Fatal(err)
		}
		_, held := r.read()
		t.Logf("read %d: error %v; closed %t, release %q, attempt %q, stopped by %q", i, err, held.ClosedAt != nil, held.ReleaseID, held.Attempt, r.stoppedBy())
	}
	if _, held := r.read(); r.stoppedBy() != "" || held.ClosedAt == nil && held.Attempt == original {
		t.Errorf("after the person's todo: stopped by %q, grant of the old attempt still open %t", r.stoppedBy(), held.ClosedAt == nil && held.Attempt == original)
	}
}
