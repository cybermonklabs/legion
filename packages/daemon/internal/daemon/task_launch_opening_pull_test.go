package daemon

import (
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
			got := taskLaunchBinding(snapshot, attempt, slot, store.SavedTaskLaunch{}, "review")
			if got.Repository != tc.wantPlacement.Repository || got.PullRequest != tc.wantPlacement.PullRequest || got.Revision != tc.wantPlacement.Revision {
				t.Fatalf("launch placement = %s#%d at %q, want %s#%d at %q", got.Repository, got.PullRequest, got.Revision,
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
	if got := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "owner").Revision; got != head {
		t.Fatalf("review of a pull at %s binds revision %s, want its head", head, got)
	}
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
