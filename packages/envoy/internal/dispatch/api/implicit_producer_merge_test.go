package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestImplicitProducerKeepsItsOwnMergeWithAnExplicitNonmergingReview(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	rig.holdSettlementRepository(t)
	rig.serveTaskPullIdentity(settlementRepo, settlementPull+1)
	rig.setPlan(t,
		map[string]any{"id": "producer", "role": "implementer", "agent": "producer-author"},
		map[string]any{"id": "producer-review", "role": "reviewer", "agent": "producer-reader", "merges": false, "attests": []string{"producer"}},
		map[string]any{"id": "sibling", "role": "implementer", "agent": "sibling-author", "merges": true},
		map[string]any{"id": "sibling-review", "role": "reviewer", "agent": "sibling-reader", "merges": false, "attests": []string{"sibling"}},
	)
	pulls := []struct {
		task   string
		number int
		head   string
	}{
		{"producer", settlementPull, taskWorkflowHead},
		{"sibling", settlementPull + 1, lifecycleNextHead},
	}
	attempts := make(map[string]string, len(pulls))
	for _, pull := range pulls {
		writeHead(t, f.database, settlementRepo, pull.number, pull.head, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, settlementRepo, pull.number)
		if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
			where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, pull.number, f.issue.Key); err != nil {
			t.Fatal(err)
		}
		author := f.worker(t, "session-author-"+pull.task)
		attempt := f.take(t, pull.task, f.team)
		f.reportFor(t, attempt, f.confirm(t, attempt, f.team, author), author, report.Facts{
			Summary: "Produced the change", Commit: pull.head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: pull.number},
		})
		attempts[pull.task] = attempt
	}
	gate := NewGateReader(f.served.deps, nil)
	assertProducer := func(number int, attempt string) {
		t.Helper()
		w, err := workflowstore.ReadTaskWorkflow(t.Context(), f.database.Pool, f.issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		if producer := w.MergeProducer(settlementRepo, number); producer == nil || producer.ID != attempt {
			t.Fatalf("pull %d has producer %+v, want attempt %s", number, producer, attempt)
		}
	}
	for _, pull := range pulls {
		assertProducer(pull.number, attempts[pull.task])
		review := pull.task + "-review"
		before, err := gate.ResultsAt(t.Context(), f.issue.Key, pull.head, settlementRepo, "", pull.number)
		if err != nil || !slices.Contains(before.Failing, "task_check:"+review) {
			t.Fatalf("%s lacked its independent review, but its actual gate gave %+v, %v", pull.task, before, err)
		}
		reader := f.worker(t, "session-reader-"+pull.task)
		attempt := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), review))
		binding := uuid.NewString()
		confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "bind the review to its own pull and revision",
			f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
				"team_run": f.team, "session": reader.Token, "binding_id": binding,
				"repository": settlementRepo, "pull_request": pull.number, "revision": pull.head,
				"readiness_revision": f.launchRevision(t, attempt),
			}), http.StatusOK))
		if confirmation.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("%s's confirmation has report route %q, want %q", review, confirmation.ReportWriteRoute, report.DurableWriteRoute)
		}
		placement := confirmation.Placement
		if placement == nil || placement.Repository != settlementRepo || placement.PullRequest != pull.number || placement.Revision != pull.head {
			t.Fatalf("%s got another pull's review placement: %+v", review, placement)
		}
		f.reportFor(t, attempt, binding, reader, report.Facts{Summary: "Read the exact pull head", Commit: pull.head, Verdict: "pass", Body: "{}"})
		after, err := gate.ResultsAt(t.Context(), f.issue.Key, pull.head, settlementRepo, "", pull.number)
		if err != nil || !after.Read || !after.AcceptancePassed || len(after.Failing) != 0 {
			t.Fatalf("%s's approved pull #%d no longer passes with its own producer: %+v, %v", pull.task, pull.number, after, err)
		}
	}
	for _, pull := range pulls {
		assertProducer(pull.number, attempts[pull.task])
		state, err := gate.ResultsAt(t.Context(), f.issue.Key, pull.head, settlementRepo, "", pull.number)
		if err != nil || !state.Read || !state.AcceptancePassed || len(state.Failing) != 0 {
			t.Fatalf("approval of the other pull changed %s's delivery: %+v, %v", pull.task, state, err)
		}
	}
}

func TestCustomPlanWithoutReviewStillNeedsAnIndependentPassToMerge(t *testing.T) {
	f := newTaskSettlementFixture(t)
	const planText = ":::plan_task{#work role=\"implementer\"}\nImplement the change.\n:::\n"
	doc := seedPlanWithStagedAttributes(t, f.handler, f.issue.Key, "plan.md", planText).ID
	wantStatus(t, "select the architect's plan", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
	}), http.StatusOK)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "attribute the exact pull to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)

	author := f.worker(t, "session-author")
	attempt := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), "work"))
	f.reportFor(t, attempt, f.confirmAt(t, attempt, author, taskWorkflowHead), author, report.Facts{
		Summary: "Implemented the change", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})

	gate := NewGateReader(f.served.deps, nil)
	result, err := gate.ResultsAt(t.Context(), f.issue.Key, taskWorkflowHead, settlementRepo, "", settlementPull)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "read the selected plan",
		f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.Source != "owner" || len(snapshot.Plan.Tasks) != 1 || snapshot.Plan.Tasks[0].ID != "work" {
		t.Fatalf("the selected plan is %+v, want the architect's one implementation task", snapshot.Plan)
	}
	for _, slot := range snapshot.Tasks {
		if slot.Role == "reviewer" {
			t.Fatalf("Dispatch created an unplanned review task: %+v", slot)
		}
	}
	if !result.Read || !slices.Equal(result.Failing, []string{"independent_pass:work"}) {
		t.Fatalf("the merge gate read %+v, want only the missing independent pass for work", result)
	}
}
