package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTaskMergerReadsDispatchApprovalNotPositionalGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, snapshot string
		generated      bool
		want           taskgraph.Answer
		positional     bool
	}{
		{"first approval", `{"issue":"LEGION-1","first_merge_approval":true}`, true, taskgraph.Yes, false},
		{"awaiting approval", `{"issue":"LEGION-1","first_merge_approval":false}`, true, taskgraph.No, false},
		{"older Dispatch", `{"issue":"LEGION-1"}`, true, taskgraph.No, true},
		{"positional merger", `{"issue":"LEGION-1","first_merge_approval":true}`, false, taskgraph.No, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var snapshot dispatch.WorkflowSnapshot
			if err := json.Unmarshal([]byte(tc.snapshot), &snapshot); err != nil {
				t.Fatal(err)
			}
			slot := dispatch.WorkflowTaskSlot{LaunchReady: true, Role: string(claim.RoleMerger)}
			if tc.generated {
				slot.Key, slot.Serves = "generated/merger/1/accept", new("accept")
			}
			pool := refusedDialPool(t)
			pool.Close()
			start := taskStart{
				w:        &workflowRuntime{outbox: &outbox{pool: pool}},
				snapshot: snapshot, slot: slot, role: claim.RoleMerger, found: true,
			}
			err := start.readMergeGate(t.Context())
			if tc.positional && (err == nil || !strings.Contains(err.Error(), "read workflow issue LEGION-1")) {
				t.Fatalf("the positional gate did not read its own record: %v", err)
			}
			if !tc.positional && err != nil {
				t.Fatalf("the generated merger read the unavailable positional gate instead of Dispatch's approval: %v", err)
			}
			if got := start.facts.Left.MayMerge; got != tc.want {
				t.Fatalf("merge gate = %v, want %v", got, tc.want)
			}
		})
	}
}

func openNativeMergerFixture(t *testing.T, r *tasksRig, branch, head, base string) (*pgx.Conn, int) {
	t.Helper()
	const title = "Review the pull request that opened the issue"
	var observed attestationPullObservation
	r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"head": branch, "base": "main", "title": title,
	}, http.StatusCreated, &observed)
	if observed.Number <= 0 || observed.ID <= 0 || observed.Head.SHA != head || observed.UpdatedAt.IsZero() {
		t.Fatalf("the opening pull has no exact provider observation: %+v", observed)
	}
	database := attestationProvider(r)
	var opened struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": title, "spec": "The opening change needs a design review.",
		"external": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, observed.Number), "force": true,
	}, http.StatusCreated, &opened)
	if opened.Key == "" || opened.PrimaryArtifactID == "" {
		t.Fatalf("creating the issue from its pull did not write the issue and Spec: %+v", opened)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	r.person(http.MethodPatch, "/api/v1/issues/"+opened.Key, map[string]any{
		"status": "in_progress", "labels": []string{"legion"},
	}, http.StatusOK, &opened.createdIssue)
	r.issues[0] = walkIssue{key: opened.Key, title: title, number: r.issues[0].number + 1}
	r.on(opened.Key)
	r.specs[opened.Key] = opened.PrimaryArtifactID
	r.seedAdmitted(opened.Rank, opened.LastSeq)
	recordAttestationPull(r, database, observed.Number, observed.ID, title, branch, head, base, observed.UpdatedAt)
	return database, observed.Number
}

func reportNativeProducer(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, requireFirstApproval func(*tasksRig)) (string, *pgx.Conn, int, int64, string) {
	t.Helper()
	takeRefusalPlanGrant(r, client)
	artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1,
		":::plan_task{#work role=\"implementer\" merges=\"true\" workspace=\"worktree\"}\nImplement the change.\n:::\n\n"+
			fmt.Sprintf(":::plan_task{#review role=\"reviewer\" attests=%q}\nReview the produced change.\n:::\n",
				"dispatch://"+r.key+"/artifact/plan-md#b-work"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the architect's producer plan: HTTP %d %s", status, body)
	}
	base := r.repo.Head(t, "main")
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	match := briefBranch.FindStringSubmatch(work.message)
	if len(match) != 2 {
		t.Fatalf("the producer did not receive a branch: %q", work.message)
	}
	branch := match[1]
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "produced work\n"}, "Produce work")
	database, number := attestationPull(r, branch, head, base)
	var observed attestationPullObservation
	r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &observed)
	if observed.ID <= 0 || observed.Head.SHA != head {
		t.Fatalf("the produced pull has no exact provider observation: %+v", observed)
	}
	requireFirstApproval(r)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number, RepositoryID: attestationRepositoryID, PullID: observed.ID},
	})
	work.worker.endTurn()
	check := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	check.submit(t, client, report.Facts{Summary: "Reviewed the produced change.", Verdict: "pass", Commit: head, Body: "{}"})
	check.worker.endTurn()
	return typedPlanSlot(t, readTypedPlan(t, client, r.key), "work").Key, database, number, observed.ID, head
}
