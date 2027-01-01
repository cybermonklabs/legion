package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestDefaultCheckLaunchUsesTheOpeningPullRequestsExactHead(t *testing.T) {
	t.Parallel()
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const unrelatedHead = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
	const repo = "acme/widgets"
	const number = 41
	opening := &report.ResultPullRequest{Repository: repo, Number: number}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
	merge := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Repository: repo, PullRequest: number}
	rows := []dispatch.WorkflowPull{
		{Repository: "acme/assigned", Number: 17, Head: unrelatedHead},
		{Repository: "acme/other", Number: number, Head: unrelatedHead},
		{Repository: repo, Number: 42, Head: unrelatedHead},
	}
	attempt := dispatch.WorkflowAttempt{PlanID: "selected", Definition: check}
	slot := dispatch.WorkflowTaskSlot{ReadinessRevision: 53}
	for _, tc := range []struct {
		name          string
		source        string
		producesWork  bool
		explicit      bool
		hasOpeningRow bool
		openingHead   string
		wantPlacement report.Binding
	}{
		{name: "default check", source: "default", hasOpeningRow: true, openingHead: head,
			wantPlacement: report.Binding{Repository: repo, PullRequest: number, Revision: head}},
		{name: "unread opening head", source: "default", hasOpeningRow: true,
			wantPlacement: report.Binding{Repository: repo, PullRequest: number}},
		{name: "missing opening row", source: "default",
			wantPlacement: report.Binding{Repository: repo, PullRequest: number}},
		{name: "explicit binding takes precedence", source: "default", explicit: true, hasOpeningRow: true, openingHead: head,
			wantPlacement: report.Binding{Repository: "acme/assigned", PullRequest: 17, Revision: unrelatedHead}},
		{name: "authored plan", source: "owner", hasOpeningRow: true, openingHead: head},
		{name: "default with implementation", source: "default", producesWork: true, hasOpeningRow: true, openingHead: head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := &dispatch.WorkflowPlan{ID: "selected", Source: tc.source, Tasks: []dispatch.WorkflowTask{check, merge}}
			if tc.producesWork {
				plan.Tasks = append(plan.Tasks, dispatch.WorkflowTask{Role: "implementer", Type: "implementation"})
			}
			pulls := append([]dispatch.WorkflowPull{}, rows...)
			if tc.hasOpeningRow {
				pulls = append(pulls, dispatch.WorkflowPull{Repository: "Acme/Widgets", Number: number, Head: tc.openingHead})
			}
			snapshot := dispatch.WorkflowSnapshot{Plan: plan, OpeningPullRequest: opening, PullRequests: pulls}
			attempt := attempt
			if tc.explicit {
				attempt.Definition.Repository, attempt.Definition.PullRequest = "acme/assigned", 17
			}
			got, err := taskLaunchBinding(snapshot, attempt, slot, store.SavedTaskLaunch{}, "review")
			if err != nil || got.Repository != tc.wantPlacement.Repository || got.PullRequest != tc.wantPlacement.PullRequest || got.Revision != tc.wantPlacement.Revision {
				t.Fatalf("launch placement = %s#%d at %q (%v), want %s#%d at %q", got.Repository, got.PullRequest, got.Revision, err,
					tc.wantPlacement.Repository, tc.wantPlacement.PullRequest, tc.wantPlacement.Revision)
			}
		})
	}
}

func TestAnOrdinaryReviewWithACustomProductionTypeUsesThePullHead(t *testing.T) {
	t.Parallel()
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const merge = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
	snapshot := dispatch.WorkflowSnapshot{PullRequests: []dispatch.WorkflowPull{{Repository: "example/widgets", Number: 41, Head: head, Merge: merge}}}
	attempt := dispatch.WorkflowAttempt{TaskKey: "audit", Definition: dispatch.WorkflowTask{
		Role: "reviewer", Type: "production", Repository: "example/widgets", PullRequest: 41,
	}}
	got, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "owner")
	if err != nil || got.Revision != head {
		t.Fatalf("review of a pull at %s binds revision %s (%v), want its head", head, got.Revision, err)
	}
}

func TestTaskLaunchBindsTheJoinThatConsumedItsAttestedInputs(t *testing.T) {
	t.Parallel()
	const headA = "1111111111111111111111111111111111111111"
	const headB = "2222222222222222222222222222222222222222"
	const joined = "3333333333333333333333333333333333333333"
	repo := "example/widgets"
	inputs := dispatch.WorkflowSnapshot{Repository: &repo, Attempts: []dispatch.WorkflowAttempt{
		{ID: "a", Definition: dispatch.WorkflowTask{Role: "implementer"}, Report: &report.Receipt{Facts: report.Facts{Commit: headA}}},
		{ID: "b", Definition: dispatch.WorkflowTask{Role: "implementer"}, Report: &report.Receipt{Facts: report.Facts{Commit: headB}}},
		{ID: "join", Definition: dispatch.WorkflowTask{Role: "joiner"}, Report: &report.Receipt{Facts: report.Facts{Commit: joined}},
			Inputs: []dispatch.WorkflowInput{{Attempt: "a"}, {Attempt: "b"}}},
	}}
	for _, role := range []string{"tester", "reviewer"} {
		for _, order := range [][]string{{"join", "a", "b"}, {"b", "join", "a"}, {"a", "b", "join"}} {
			check := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{Role: role}}
			for _, id := range order {
				check.Inputs = append(check.Inputs, dispatch.WorkflowInput{Attempt: id, Attests: true})
			}
			got, err := taskLaunchBinding(inputs, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, role)
			if err != nil || got.Repository != repo || got.Revision != joined {
				t.Errorf("%s with attested inputs %v binds %s at %s (%v), want %s at the joined revision %s", role, order, got.Repository, got.Revision, err, repo, joined)
			}
		}
	}
	check := dispatch.WorkflowAttempt{Task: "test", Definition: dispatch.WorkflowTask{Role: "tester"}}
	check.Inputs = []dispatch.WorkflowInput{{Attempt: "join"}, {Attempt: "a", Attests: true}, {Attempt: "b", Attests: true}}
	t.Run("needed join", func(t *testing.T) {
		got, err := taskLaunchBinding(inputs, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
		if err != nil || got.Repository != repo || got.PullRequest != 0 || got.Revision != joined {
			t.Fatalf("tester needing join and attesting a and b binds %s#%d at %s (%v), want %s without a pull at %s",
				got.Repository, got.PullRequest, got.Revision, err, repo, joined)
		}
	})
	t.Run("no covering input", func(t *testing.T) {
		check := check
		check.Inputs = check.Inputs[1:]
		got, err := taskLaunchBinding(inputs, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
		if got.Revision != "" || err == nil || !strings.Contains(err.Error(), `task "test" attests inputs a, b`) ||
			!strings.Contains(err.Error(), "no unique saved revision that covers them") {
			t.Fatalf("tester with divergent inputs a and b binds %q (%v), want a refusal naming the task, inputs and cause", got.Revision, err)
		}
	})
	t.Run("incomparable covering inputs", func(t *testing.T) {
		snapshot := inputs
		second := inputs.Attempts[2]
		second.ID = "second-join"
		second.Report = &report.Receipt{Facts: report.Facts{Commit: "4444444444444444444444444444444444444444"}}
		snapshot.Attempts = append(snapshot.Attempts, second)
		check := check
		check.Inputs = append(check.Inputs, dispatch.WorkflowInput{Attempt: second.ID})
		got, err := taskLaunchBinding(snapshot, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
		if got.Revision != "" || err == nil || !strings.Contains(err.Error(), "no unique saved revision that covers them") {
			t.Fatalf("tester needing two incomparable joins binds %q (%v), want a refusal naming the lack of a unique revision", got.Revision, err)
		}
	})
}

func TestDefaultCheckLaunchWaitsForTheOpeningPullRequestHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
	acceptance := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Repository: "acme/widgets", PullRequest: 41}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan:               &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check, acceptance}},
		OpeningPullRequest: &report.ResultPullRequest{Repository: "acme/widgets", Number: 41},
		PullRequests:       []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 41}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
			TeamRun: take.TeamRun, Definition: check, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", Role: "reviewer", TeamRun: take.TeamRun,
		Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("the opening pull request has no recorded head, but the runtime started %d processes", len(calls))
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || client.confirmations != 0 || found && launch.ProcessGeneration != 0 {
		t.Fatalf("launch after reading an unread head = %+v, %t, %v, want no confirmed launch or process", launch, found, err)
	}
	snapshot.PullRequests[0].Head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	slot.ReadinessRevision, client.acceptedRevision = 7, 7
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("after reading the opening pull request's head, the runtime started %d processes, want one", len(calls))
	}
}

func TestDefaultCheckDoesNotStartOnAReplacementPullAtTheSameHead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const repositoryID, pullID = 102, 785
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = custodyPlacementSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &openingPullConfirmationClient{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		repositoryID:               repositoryID, pullID: pullID + 1,
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(`{
		"opening_pull_request":{"repository":"acme/widgets","number":41,"repository_id":102,"pull_id":785},
		"pull_requests":[{"repository":"acme/widgets","number":41,"head":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","state":"open","repository_id":102,"pull_id":786}]
	}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Issue, snapshot.Project, snapshot.Open = custodyTestIssue, "LEGION", true
	snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check}}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
		TeamRun: take.TeamRun, Definition: check, Current: true}}
	slot := dispatch.WorkflowTaskSlot{Key: "review", Role: "reviewer", TeamRun: take.TeamRun,
		Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 || client.confirmations != 0 {
		t.Fatalf("a replacement pull at the same repository, number and head caused %d confirmations and %d spawns, want neither",
			client.confirmations, len(calls))
	}
	if err := json.Unmarshal([]byte(`[
		{"repository":"acme/widgets","number":41,"head":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","state":"open","repository_id":102,"pull_id":785}
	]`), &snapshot.PullRequests); err != nil {
		t.Fatal(err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("Dispatch replaced the pull during confirmation: error %v, want changed custody", err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 || client.confirmations != 1 {
		t.Fatalf("the substituted first confirmation caused %d confirmations and %d spawns, want one confirmation and no spawn",
			client.confirmations, len(calls))
	}
	client.pullID = pullID
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.ReviewHead != head {
		t.Fatalf("restoring %s#41 with the original pull id produced %+v, want one launch at %s", repo, calls, head)
	}
}

type openingPullConfirmationClient struct {
	taskConfirmationTestClient
	repositoryID, pullID int64
}

func (c *openingPullConfirmationClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement.RepositoryID, confirmed.Placement.PullID = c.repositoryID, c.pullID
	}
	return confirmed, err
}
