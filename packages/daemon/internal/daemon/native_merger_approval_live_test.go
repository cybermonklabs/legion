package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNativeMergerFirstApproval(t *testing.T) {
	t.Run("existing-pull", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "deps/existing", false)
	})
	t.Run("carried-import", func(t *testing.T) {
		assertNativeMergerFirstApproval(t, "fix/carried", true)
	})
}

func assertNativeMergerFirstApproval(t *testing.T, branch string, carried bool) {
	t.Helper()
	var head string
	var number int
	var pullID int64
	var database *pgx.Conn
	r, client := newObservedAttestationRig(t, func(r *tasksRig) {
		r.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
		r.person(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project,
			map[string]any{"gated_steps": []string{"spec"}}, http.StatusOK, nil)
		base := r.repo.Head(t, "main")
		head = r.repo.Commit(t, branch, map[string]string{"change.txt": "existing work\n"}, "Existing work")
		database, number = attestationPull(r, branch, head, base)
		var observed attestationPullObservation
		r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &observed)
		if observed.ID <= 0 || observed.Head.SHA != head {
			t.Fatalf("provider's pull #%d = %+v, want an identified pull at %s", number, observed, head)
		}
		pullID = observed.ID
		putOutboxGate(t, r.st.Pool(), r.records, record.DesignGate{
			Issue: r.key, Step: record.DesignStepSpec, ArtifactID: r.specs[r.key], LatestVersion: 1,
		})
		if carried {
			importReviewedPull(t, r, typedPlanDispatchClient(t, r.cfg), number, pullID, head)
		}
	}, nil)
	source := "default/review"
	if !carried {
		takeRefusalPlanGrant(r, client)
		artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(
			":::plan_task{#accept role=\"acceptance\" merges=\"true\" pull_request=%q}\nAccept the existing change.\n:::\n",
			fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)))
		if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
			t.Fatalf("the current architect could not select the authored acceptance plan: HTTP %d %s", status, body)
		}
		selected := readTypedPlan(t, client, r.key)
		if plan := selected.Plan; plan == nil || plan.Source != "owner" || plan.ArtifactID == nil || *plan.ArtifactID != artifact ||
			plan.Version == nil || *plan.Version != 1 || len(plan.Tasks) != 1 || plan.Tasks[0].Role != "acceptance" {
			t.Fatalf("selected plan = %+v, want the architect's version 1 of the acceptance document", plan)
		}
		t.Log("native approval fixture: authored plan selected")
		source = typedPlanSlot(t, selected, "accept").Key
		checker := takeAttestationTask(r, client, "accept", "acceptance", head, number)
		result := checker.submit(t, client, report.Facts{
			Summary: "Accepted the existing change.", Verdict: "pass", Commit: head,
		})
		checker.worker.endTurn()
		if !result.ForLaunch(r.key, checker.start.Run, checker.start.Launch, checker.worker.session) {
			t.Fatalf("acceptance did not report from the existing pull's confirmed launch: %+v", result)
		}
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
	testwait.Eventually(t, "the eligible merger attempt with its exact pull request", func() bool {
		view := readTypedPlan(t, client, r.key)
		i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == "merger" && slot.Serves != nil && *slot.Serves == source
		})
		if view.Plan == nil || view.Plan.Generation != 1 || i < 0 {
			return false
		}
		before = view.Tasks[i]
		if slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.Role == "implementer" || task.Role == "joiner" || task.Type == "implementation" || task.Type == "joining"
		}) {
			t.Fatalf("selected plan contains implementation work: %+v", view.Plan.Tasks)
		}
		return view.Admission.Eligible && view.Approval.Required && !view.Approval.Approved && before.LaunchReady && before.Attempt != "" &&
			slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
				return pull.Repository == liveRepo && pull.RepositoryID == attestationRepositoryID &&
					pull.Number == number && pull.PullID == pullID && pull.Head == head && pull.State == "open"
			})
	})
	if got := launchCount(); got != 0 {
		t.Fatalf("%d merger starts before the first approval, want zero", got)
	}
	if held := attestationAttempt(t, readTypedPlan(t, client, r.key), before.Attempt); len(held.Launches) != 0 {
		t.Fatalf("the original merger already has a confirmed launch before first approval: %+v", held.Launches)
	}
	t.Logf("before approval: attempt %s on pull %d at %s is eligible; zero starts", before.Attempt, number, head)
	unapproved, err := client.IssueRow(t.Context(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	if approved := r.approval(r.specs[r.key]); approved.state != "approved" || approved.version != 1 {
		t.Fatalf("Dispatch did not record the first approval: %+v", approved)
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

	t.Run("published approval", func(t *testing.T) {
		testwait.Eventually(t, "the daemon's open design-gate publication for the approved document", func() bool {
			var open bool
			err := database.QueryRow(t.Context(), `
				select p.open_present and coalesce(p.open, false) and g.artifact_id::text = $2
				from design_gate_publications p join design_gates g on g.issue = p.issue
				where p.issue = $1 and g.step = 'spec'`, r.key, r.specs[r.key]).Scan(&open)
			if err != nil && err != pgx.ErrNoRows {
				t.Fatal(err)
			}
			return open
		}, testwait.Span(5*time.Second))
	})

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
	row, err := client.IssueRow(t.Context(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the daemon to apply the subsequent issue event", func() bool {
		return appliedSeqIn(t, r.st.Pool(), r.key) >= row.LastSeq
	}, testwait.Span(5*time.Second))
	replayTaskIssueEventsAfter(t, r, client, unapproved.LastSeq)
	fresh := readTypedPlan(t, client, r.key)
	kept := typedPlanSlot(t, fresh, before.ID)
	if count := launchCount(); count != 1 || kept.Attempt != before.Attempt ||
		len(attestationAttempt(t, fresh, before.Attempt).Launches) != 1 {
		t.Fatalf("the unrelated draft and exact event replay changed the original merger attempt %s: current=%s, starts=%d", before.Attempt, kept.Attempt, count)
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
