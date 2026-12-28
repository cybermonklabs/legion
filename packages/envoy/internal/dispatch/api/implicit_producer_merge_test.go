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
	rig.setPlan(t,
		map[string]any{"id": "producer", "role": "implementer", "agent": "producer-author"},
		map[string]any{"id": "producer-review", "role": "reviewer", "agent": "producer-reader", "merges": false, "attests": []string{"producer"}},
		map[string]any{"id": "sibling", "role": "implementer", "agent": "sibling-author", "merges": true},
		map[string]any{"id": "sibling-review", "role": "reviewer", "agent": "sibling-reader", "merges": false, "attests": []string{"sibling"}},
	)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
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
		placement := decodeBody[report.Confirmation](t, wantStatus(t, "bind the review to its own pull and revision",
			f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, map[string]any{
				"team_run": f.team, "session": reader.Token, "binding_id": binding,
				"repository": settlementRepo, "pull_request": pull.number, "revision": pull.head,
				"readiness_revision": f.launchRevision(t, attempt),
			}), http.StatusOK)).Placement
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
