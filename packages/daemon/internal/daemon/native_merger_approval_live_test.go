package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestNativeMergerFirstApproval(t *testing.T) {
	t.Run("existing-pull", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "deps/existing", "existing", false)
	})
	t.Run("carried-import", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "fix/carried", "carried", false)
	})
	t.Run("restart-with-draft", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "deps/restart", "existing", true)
	})
	t.Run("opening-pull", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "deps/opening", "opening", false)
	})
	t.Run("producer-pull", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "", "producer", false)
	})
}

func assertNativeMergerFirstApproval(t *testing.T, branch, kind string, restart bool) {
	t.Helper()
	var head string
	var number int
	var pullID int64
	var database *pgx.Conn
	var legacyHeld atomic.Bool
	legacyHeld.Store(true)
	requireFirstApproval := func(r *tasksRig) {
		t.Helper()
		r.person(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project,
			map[string]any{"gated_steps": []string{"spec"}}, http.StatusOK, nil)
		putOutboxGate(t, r.st.Pool(), r.records, record.DesignGate{
			Issue: r.key, Step: record.DesignStepSpec, ArtifactID: r.specs[r.key], LatestVersion: 1,
		})
	}
	r, client := newObservedAttestationRig(t, func(r *tasksRig) {
		r.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
		r.tune = func(o *overrides) {
			issue, spec := r.key, r.specs[r.key]
			o.dropConsumedEvent = func(fact intake.Fact) bool {
				review, ok := fact.(intake.DispatchArtifact)
				return legacyHeld.Load() && ok && review.Key == issue && review.ArtifactID == spec &&
					review.Kind == intake.DispatchArtifactApproved
			}
			o.holdOutbox = func(row record.OutboxRow) bool {
				return legacyHeld.Load() && row.Issue == issue && row.Kind == record.OutboxKindGateSeed
			}
		}
		if kind == "producer" {
			return
		}
		base := r.repo.Head(t, "main")
		head = r.repo.Commit(t, branch, map[string]string{"change.txt": "existing work\n"}, "Existing work")
		if kind == "opening" {
			database, number = openNativeMergerFixture(t, r, branch, head, base)
		} else {
			database, number = attestationPull(r, branch, head, base)
		}
		requireFirstApproval(r)
		var observed attestationPullObservation
		r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &observed)
		if observed.ID <= 0 || observed.Head.SHA != head {
			t.Fatalf("provider's pull #%d = %+v, want an identified pull at %s", number, observed, head)
		}
		pullID = observed.ID
		if kind == "carried" {
			importReviewedPull(t, r, typedPlanDispatchClient(t, r.cfg), number, pullID, head)
		}
	}, nil)
	source := "default/review"
	if kind == "producer" {
		source, database, number, pullID, head = reportNativeProducer(t, r, client, requireFirstApproval)
	} else if kind != "carried" {
		takeRefusalPlanGrant(r, client)
		role := claim.RoleReviewer
		if kind == "opening" {
			role = "acceptance"
		}
		artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(
			":::plan_task{#accept role=%q merges=\"true\" pull_request=%q}\nReview the existing change.\n:::\n",
			role, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)))
		status, body := r.registerPlan(artifact, 1)
		selected := readTypedPlan(t, client, r.key)
		if kind == "opening" {
			if status != http.StatusConflict || !strings.Contains(body, `"PLAN_REFUSED"`) || !strings.Contains(body, "is already bound to") {
				t.Fatalf("an authored task must not take the pull already bound by the default: HTTP %d %s", status, body)
			}
			source = reportNativeOpeningChecks(t, r, client, selected, number, pullID, head)
		} else {
			if status != http.StatusOK {
				t.Fatalf("the current architect could not select the authored review plan: HTTP %d %s", status, body)
			}
			if plan := selected.Plan; plan == nil || plan.Source != "owner" || plan.ArtifactID == nil || *plan.ArtifactID != artifact ||
				plan.Version == nil || *plan.Version != 1 || len(plan.Tasks) != 1 || plan.Tasks[0].Role != string(role) {
				t.Fatalf("selected plan = %+v, want the architect's version 1 of the review plan", plan)
			}
			source = typedPlanSlot(t, selected, "accept").Key
			reportNativePullCheck(t, r, client, "accept", role, head, number)
		}
		t.Log("native approval fixture: review saved")
	}
	launchCount := func() int {
		n := 0
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleMerger {
				n++
			}
		}
		return n
	}
	var before dispatch.WorkflowTaskSlot
	var eligible, exactPull, approvalRequired, firstUnapproved bool
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		view := readTypedPlan(t, client, r.key)
		eligible, approvalRequired, firstUnapproved = view.Admission.Eligible, view.Approval.Required, !view.Approval.Approved
		exactPull = slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Repository == liveRepo && pull.RepositoryID == attestationRepositoryID &&
				pull.Number == number && pull.PullID == pullID && pull.Head == head && pull.State == "open"
		})
		i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == "merger" && slot.Serves != nil && *slot.Serves == source
		})
		if view.Plan == nil || view.Plan.Generation != 1 || i < 0 {
			return false
		}
		before = view.Tasks[i]
		if before.LaunchReady && (view.FirstMergeApproval == nil || *view.FirstMergeApproval) {
			t.Fatalf("the served ready merger must show that first approval is absent: %v", view.FirstMergeApproval)
		}
		produces := slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.Role == "implementer" || task.Role == "joiner" || task.Type == "implementation" || task.Type == "joining"
		})
		if produces != (kind == "producer") {
			t.Fatalf("selected plan held the wrong source of merge work: %+v", view.Plan.Tasks)
		}
		return eligible && approvalRequired && firstUnapproved && exactPull && before.LaunchReady && before.Attempt != ""
	}) {
		t.Fatalf("native approval fixture: merger setup blocked (eligible=%t exact_pull=%t required=%t unapproved=%t slot=%t taken=%t launch_ready=%t)",
			eligible, exactPull, approvalRequired, firstUnapproved, before.ID != "", before.Attempt != "", before.LaunchReady)
	}
	if got := launchCount(); got != 0 {
		t.Fatalf("%d merger starts before the first approval, want zero", got)
	}
	held := attestationAttempt(t, readTypedPlan(t, client, r.key), before.Attempt)
	if len(held.Launches) != 0 {
		t.Fatalf("the original merger already has a confirmed launch before first approval: %+v", held.Launches)
	}
	if _, err := client.ConfirmTaskLaunch(t.Context(), r.key, held.ID, 1, report.Binding{
		TeamRun: held.TeamRun, BindingID: uuid.NewString(), ReadinessRevision: before.ReadinessRevision,
		Repository: liveRepo, PullRequest: number, Revision: head,
	}); err == nil || !strings.Contains(err.Error(), "the merger waits for first design approval") {
		t.Fatalf("Dispatch did not refuse the exact eligible binding for first design approval: %v", err)
	}
	t.Log("native merger decision: Dispatch refused the exact unapproved binding")
	t.Logf("before approval: attempt %s on pull %d at %s is eligible; zero starts", before.Attempt, number, head)
	unapproved, err := client.IssueRow(t.Context(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	if restart {
		r.d.stop()
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	if approved := r.approval(r.specs[r.key]); approved.state != "approved" || approved.version != 1 {
		t.Fatalf("Dispatch did not record the first approval: %+v", approved)
	}
	if restart {
		writeUnrelatedMergerDraft(t, r)
		basis := readTypedPlan(t, client, r.key).Approval
		if basis.Approved || !slices.ContainsFunc(basis.Cited, func(input dispatch.WorkflowApprovalInput) bool {
			return input.ArtifactID == r.specs[r.key] && input.Version == 2 && !input.Approved
		}) {
			t.Fatalf("want a later unapproved draft before restart, got %+v", basis)
		}
		if launchCount() != 0 {
			t.Fatal("the merger started even though the daemon was stopped")
		}
		r.restartAttestation()
		t.Log("native merger fixture: daemon restarted with a later draft")
	}
	var after dispatch.WorkflowAttempt
	started := testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
		if launchCount() == 0 {
			return false
		}
		view := readTypedPlan(t, client, r.key)
		slot := typedPlanSlot(t, view, before.ID)
		if slot.Attempt != before.Attempt {
			t.Fatalf("approval replaced the original merger attempt %s with %s", before.Attempt, slot.Attempt)
		}
		after = attestationAttempt(t, view, slot.Attempt)
		return len(after.Launches) > 0 && after.Launches[0].Placement != nil
	})
	gates, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the deliberately stale local approval", func(ctx context.Context, tx pgx.Tx) (map[record.DesignStep]record.DesignGate, error) {
		return r.records.GatesOf(ctx, tx, r.key)
	})
	local, exists := gates[record.DesignStepSpec]
	if err != nil || !exists || local.ApprovedVersion != nil || local.EverOpened {
		t.Fatalf("the local copy did not stay closed across the Dispatch approval: %+v, %v", local, err)
	}
	if count := launchCount(); !started || count != 1 || len(after.Launches) != 1 {
		t.Fatalf("Dispatch approved v1, local copy stayed closed: merger starts=%d, confirmed launches=%d; want one start of original attempt %s at %s",
			count, len(after.Launches), before.Attempt, head)
	}
	placement := after.Launches[0].Placement
	if placement.Repository != liveRepo || placement.RepositoryID != attestationRepositoryID ||
		placement.PullRequest != number || placement.PullID != pullID ||
		placement.Revision != head {
		t.Fatalf("merger placement = %+v, want the observed provider identity of %s#%d at %s", placement, liveRepo, number, head)
	}
	t.Log("native merger decision: original attempt started once on the approved head")

	if !restart {
		t.Run("published approval", func(t *testing.T) {
			issue := readIssue(t, r.st.Pool(), r.key)
			if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.EnqueueGateSeed(ctx, tx, r.records, r.key, record.GateSeed{
					ArtifactID: r.specs[r.key], Step: record.DesignStepSpec, Version: 1, Generation: issue.Generation,
				}, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			legacyHeld.Store(false)
			testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the daemon's open design-gate publication for the approved document", func() bool {
				var open bool
				err := database.QueryRow(t.Context(), `
				select p.open_present and coalesce(p.open, false) and g.artifact_id::text = $2
				from design_gate_publications p join design_gates g on g.issue = p.issue
				where p.issue = $1 and g.step = 'spec'`, r.key, r.specs[r.key]).Scan(&open)
				if err != nil && err != pgx.ErrNoRows {
					t.Fatal(err)
				}
				return open
			})
		})

		writeUnrelatedMergerDraft(t, r)
	}
	row, err := client.IssueRow(t.Context(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the daemon to apply the subsequent issue event", func() bool {
		return appliedSeqIn(t, r.st.Pool(), r.key) >= row.LastSeq
	})
	replayTaskIssueEventsAfter(t, r, client, unapproved.LastSeq)
	fresh := readTypedPlan(t, client, r.key)
	kept := typedPlanSlot(t, fresh, before.ID)
	if count := launchCount(); count != 1 || kept.Attempt != before.Attempt ||
		len(attestationAttempt(t, fresh, before.Attempt).Launches) != 1 {
		t.Fatalf("the unrelated draft and exact event replay changed the original merger attempt %s: current=%s, starts=%d", before.Attempt, kept.Attempt, count)
	}
}

func reportNativeOpeningChecks(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, selected dispatch.WorkflowSnapshot, number int, pullID int64, head string) string {
	t.Helper()
	if origin := selected.OpeningPullRequest; origin == nil || origin.Repository != liveRepo || origin.Number != number ||
		origin.RepositoryID != attestationRepositoryID || origin.PullID != pullID {
		t.Fatalf("the opening pull lost its exact identity: %+v", origin)
	}
	if selected.Plan == nil || selected.Plan.Source != "default" {
		t.Fatalf("the refused rebind displaced the opening pull's default plan: %+v", selected.Plan)
	}
	const acceptance = "acceptance"
	i := slices.IndexFunc(selected.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.Role == acceptance })
	if i < 0 {
		t.Fatalf("the opening default has no owner acceptance: %+v", selected.Plan.Tasks)
	}
	owner := selected.Plan.Tasks[i]
	if owner.Agent != "owner" || owner.Merges == nil || !*owner.Merges || owner.Repository != liveRepo || owner.PullRequest != number {
		t.Fatalf("the opening default did not bind owner acceptance to the original pull: %+v", owner)
	}
	for _, task := range selected.Plan.Tasks[:i] {
		role := claim.Role(task.Role)
		if role != claim.RoleTester && role != claim.RoleReviewer {
			t.Fatalf("the opening default must check the pull without producing work: %+v", task)
		}
		reportNativePullCheck(t, r, client, task.ID, role, head, number)
	}
	reportNativePullCheck(t, r, client, owner.ID, acceptance, head, number)
	return typedPlanSlot(t, readTypedPlan(t, client, r.key), owner.ID).Key
}

func reportNativePullCheck(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role, head string, number int) {
	t.Helper()
	checker := takeAttestationTask(r, client, id, role, head, number)
	result := checker.submit(t, client, report.Facts{
		Summary: "The existing change passed its check.", Verdict: "pass", Commit: head, Body: "{}",
	})
	checker.worker.endTurn()
	if !result.ForLaunch(r.key, checker.start.Run, checker.start.Launch, checker.worker.session) {
		t.Fatalf("the %s did not report from the existing pull's confirmed launch: %+v", role, result)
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
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number, RepositoryID: attestationRepositoryID, PullID: observed.ID},
	})
	work.worker.endTurn()
	check := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	check.submit(t, client, report.Facts{Summary: "Reviewed the produced change.", Verdict: "pass", Commit: head})
	check.worker.endTurn()
	return typedPlanSlot(t, readTypedPlan(t, client, r.key), "work").Key, database, number, observed.ID, head
}

func writeUnrelatedMergerDraft(t *testing.T, r *tasksRig) {
	t.Helper()
	var edit struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Additional context; the decision and pull request are unchanged."}}},
		http.StatusOK, &edit)
	if edit.Version == nil || edit.Version.Number != 2 {
		t.Fatalf("the unrelated draft did not write version 2: %+v", edit.Version)
	}
}

func importReviewedPull(t *testing.T, r *tasksRig, writer *dispatch.HTTPClient, number int, pullID int64, head string) {
	t.Helper()
	const session = "carried-review-session"
	team, attempt := uuid.NewString(), uuid.NewString()
	pull := &report.ResultPullRequest{Repository: liveRepo, Number: number, RepositoryID: attestationRepositoryID, PullID: pullID}
	input := dispatch.TaskWorkflowImport{
		TeamRun: team, ID: uuid.NewString(),
		Plan: &dispatch.TaskImportPlan{
			WorkflowPlan: dispatch.WorkflowPlan{ID: uuid.NewString(), Generation: 1, Source: "default", Group: "owner"},
			Tasks: []dispatch.TaskImportPlanTask{{WorkflowTask: dispatch.WorkflowTask{
				ID: "review", Role: "reviewer", Type: "review", Merges: new(true), Needs: []string{},
			}, Text: "Review the carried change."}},
		},
		Attempts: []dispatch.TaskImportAttempt{{
			ID: attempt, TeamRun: team, Task: "review", Current: true, Decision: "pass",
			Launches: []dispatch.TaskImportLaunch{{
				BindingID: uuid.NewString(),
				WorkflowLaunch: dispatch.WorkflowLaunch{Number: 1, Session: session, Agent: "carried-reviewer", Retired: true,
					Placement: &report.Placement{
						Workspace: "issue", PlaceKey: "legion/" + r.key, Repository: liveRepo, RepositoryID: attestationRepositoryID,
						PullRequest: number, PullID: pullID, Revision: head,
					}},
			}},
			Report: &report.Receipt{ID: uuid.NewString(), Issue: r.key, Run: attempt, Launch: 1, Session: session,
				Status: report.Applied, Facts: report.Facts{Verdict: "pass", Commit: head, PullRequest: pull, Summary: "Reviewed the carried change."}},
		}},
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := writer.ImportTaskWorkflow(t.Context(), r.key, body)
	if err != nil || got.ID != input.ID || got.Plan != input.Plan.ID {
		t.Fatalf("import the original review with no implementation task: %+v, %v", got, err)
	}
}
