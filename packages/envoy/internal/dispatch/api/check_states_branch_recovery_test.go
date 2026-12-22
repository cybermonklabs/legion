package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func TestCheckStatesRecoverAPreReleaseTaskBranch(t *testing.T) {
	r := newCheckStatesRig(t, checkStatesWithCI)
	if _, err := r.database.Pool.Exec(t.Context(), `update issues set status = 'in_progress' where key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	if heads, err := delivery.TaskCIHeads(t.Context(), r.database.Pool, r.issue); err != nil || len(heads) != 0 {
		t.Fatalf("before recovery the task branch projection is %+v, error %v; want no rows", heads, err)
	}

	branch := "legion/" + r.issue + ".implementation"
	ref := "refs/heads/" + branch
	pushedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	var refReads, jobReads atomic.Int32
	granted := map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var answer any
		switch req.URL.Path {
		case "/app/installations":
			answer = []any{}
		case "/repos/" + ciJobRepository + "/installation":
			answer = map[string]any{"id": 1, "permissions": granted}
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			answer = map[string]any{"token": "ghs_branch_recovery", "expires_at": time.Now().Add(time.Hour), "permissions": granted}
		case "/repos/" + ciJobRepository:
			answer = map[string]any{"id": 4242, "full_name": ciJobRepository}
		case "/repos/" + ciJobRepository + "/git/matching-refs/heads/legion/" + r.issue:
			refReads.Add(1)
			answer = []any{
				map[string]any{"ref": ref, "object": map[string]string{"type": "commit", "sha": eachHeadH2}},
				map[string]any{"ref": ref + "/join", "object": map[string]string{"type": "commit", "sha": eachHeadH1}},
			}
		case "/repos/" + ciJobRepository + "/activity":
			if req.URL.Query().Get("ref") != ref {
				t.Errorf("activity read for %q, want %q", req.URL.Query().Get("ref"), ref)
			}
			answer = []any{map[string]any{"activity_type": "force_push", "ref": ref, "before": eachHeadH1, "after": eachHeadH2, "timestamp": pushedAt}}
		case "/repos/" + ciJobRepository + "/commits/" + eachHeadH2 + "/check-runs":
			jobReads.Add(1)
			answer = map[string]any{"total_count": 1, "check_runs": []any{checkRunAnswer(eachHeadH2, checkStatesJob, 701, "completed", "failure")}}
		case "/repos/" + ciJobRepository + "/commits/" + eachHeadH2 + "/check-suites":
			answer = map[string]any{"total_count": 0, "check_suites": []any{}}
		default:
			t.Errorf("unexpected GitHub request %s %s", req.Method, req.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(github.Close)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.task-branch-recovery", PEM: fixtureAppPEM(t)}, github.URL)
	if err != nil {
		t.Fatal(err)
	}
	pass := r.reconciler(t, client, nil)
	pass.Pass(t.Context())
	published := settleOwed(t, r)
	changes := eventsOfCheck(published, "k3", eachHeadH2)
	if len(changes) != 1 || changes[0].state() != "no" || changes[0].Payload.CICase != "failure" {
		t.Fatalf("the pre-release task branch published %v at its live head %s, want its GitHub job's failure", eventLines(published), eachHeadH2)
	}
	if old := eventsOfCheck(published, "k3", eachHeadH1); len(old) != 0 {
		t.Fatalf("the former head or join branch published a check: %v", eventLines(old))
	}
	var recordedAt time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select pushed_at from check_states_task_branch_heads
		where issue_key = $1 and branch = $2 and head_sha = $3`, r.issue, branch, eachHeadH2).Scan(&recordedAt); err != nil || !recordedAt.Equal(pushedAt) {
		t.Fatalf("seeded push clock %v, error %v; want GitHub activity's clock %v", recordedAt, err, pushedAt)
	}
	pass.Pass(t.Context())
	if refs, jobs := refReads.Load(), jobReads.Load(); refs != 1 || jobs != 1 {
		t.Fatalf("steady state re-read the recovered branch or its CI: %d ref reads and %d job reads; want one each", refs, jobs)
	}
}
