package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	if got, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "owner"); err != nil || got.Revision != head {
		t.Fatalf("review of a pull at %s binds revision %s (%v), want its head", head, got.Revision, err)
	}
}

func TestJoinedCheckLaunchUsesTheInputThatContainsTheOthers(t *testing.T) {
	t.Parallel()
	const (
		id1      = "00000000-0000-4000-8000-000000000001"
		id2      = "00000000-0000-4000-8000-000000000002"
		id3      = "00000000-0000-4000-8000-000000000003"
		bID      = "00000000-0000-4000-8000-000000000004"
		newAID   = "00000000-0000-4000-8000-000000000005"
		noHead   = "00000000-0000-4000-8000-000000000006"
		dHead    = "daaa7ea4919b09d87d4eded8c9fd40ff2636f666"
		cHead    = "caaa7ea4919b09d87d4eded8c9fd40ff2636f666"
		aHead    = "aaaa7ea4919b09d87d4eded8c9fd40ff2636f666"
		newAHead = "eaaa7ea4919b09d87d4eded8c9fd40ff2636f666"
	)
	source := func(id, task, head string, inputs ...dispatch.WorkflowInput) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, Task: task, Inputs: inputs,
			Report: &report.Receipt{Facts: report.Facts{Commit: head}}}
	}
	for _, order := range [][3]string{{id1, id2, id3}, {id1, id3, id2}, {id2, id1, id3}, {id2, id3, id1}, {id3, id1, id2}, {id3, id2, id1}} {
		aID, cID, dID := order[0], order[1], order[2]
		returnedA := source(newAID, "a", newAHead)
		returnedA.Previous, returnedA.Current = aID, true
		snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{
			source(dID, "d", dHead, dispatch.WorkflowInput{Attempt: cID}),
			source(cID, "c", cHead, dispatch.WorkflowInput{Attempt: aID}),
			source(aID, "a", aHead), source(bID, "b", aHead), returnedA, source(noHead, "documentation", ""),
		}}
		for _, tc := range []struct {
			name, want, refusal string
			ids                 []string
			prior               *dispatch.WorkflowLaunch
		}{
			{name: "joins every input", ids: []string{aID, cID, dID}, want: dHead},
			{name: "a newer result cannot stand in for a recorded input", ids: []string{newAID, cID, dID}, refusal: "inputs a, c, d"},
			{name: "two independent inputs with different revisions", ids: []string{aID, newAID}, refusal: "different revisions"},
			{name: "two independent inputs with one revision", ids: []string{aID, bID}, want: aHead},
			{name: "join covers the shared revision", ids: []string{aID, bID, cID, dID}, want: dHead},
			{name: "input with no reported commit", ids: []string{aID, noHead}, want: aHead},
			{name: "single input", ids: []string{cID}, want: cHead},
			{name: "a replacement retains its placement", ids: []string{aID, cID, dID}, want: aHead,
				prior: &dispatch.WorkflowLaunch{Number: 1, Retired: true, Placement: &report.Placement{Revision: aHead}}},
			{name: "an unserved placement can be replaced", ids: []string{aID, cID, dID}, want: dHead,
				prior: &dispatch.WorkflowLaunch{Number: 1, Retired: true, EndResult: report.CheckoutMismatch, Placement: &report.Placement{Revision: aHead}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inputs := make([]dispatch.WorkflowInput, 0, len(tc.ids))
				for _, id := range tc.ids {
					inputs = append(inputs, dispatch.WorkflowInput{Attempt: id, Attests: true})
				}
				slices.SortFunc(inputs, func(a, b dispatch.WorkflowInput) int { return cmp.Compare(a.Attempt, b.Attempt) })
				for _, role := range []string{"reviewer", "tester"} {
					check := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{ID: "check", Role: role}, Inputs: inputs}
					saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: 1}}
					if tc.prior != nil {
						check.Launches = []dispatch.WorkflowLaunch{*tc.prior}
						saved.Launch = 2
					}
					got, err := taskLaunchBinding(snapshot, check, dispatch.WorkflowTaskSlot{}, saved, role)
					if got.Revision != tc.want || got.PullRequest != 0 ||
						(tc.refusal == "" && err != nil || tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal))) {
						t.Errorf("attempt IDs %v: %s binds pull %d at %q (%v), want no pull, revision %q and refusal %q",
							order, role, got.PullRequest, got.Revision, err, tc.want, tc.refusal)
					}
				}
			})
		}
	}
}

func TestCheckLaunchSelectsUndeliveredWorkWhenAnInputHasLanded(t *testing.T) {
	t.Parallel()
	const deliveredHead = "aaaa7ea4919b09d87d4eded8c9fd40ff2636f666"
	const unmergedHead = "baaa7ea4919b09d87d4eded8c9fd40ff2636f666"
	for _, tc := range []struct {
		name, want   string
		bIsDelivered bool
	}{
		{name: "one undelivered input", want: unmergedHead},
		{name: "both inputs delivered", want: deliveredHead, bIsDelivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{
				{ID: "1", Task: "b", Delivered: tc.bIsDelivered, Report: &report.Receipt{Facts: report.Facts{Commit: unmergedHead}}},
				{ID: "2", Task: "a", Delivered: true, Report: &report.Receipt{Facts: report.Facts{Commit: deliveredHead}}},
			}}
			check := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer"},
				Inputs: []dispatch.WorkflowInput{{Attempt: "1", Attests: true}, {Attempt: "2", Attests: true}}}
			got, err := taskLaunchBinding(snapshot, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "reviewer")
			if err != nil || got.Revision != tc.want {
				t.Fatalf("the review binds %q (%v), want %s", got.Revision, err, tc.want)
			}
		})
	}
}

func TestCheckLaunchUsesTheReportingRepositoryOfAForkInput(t *testing.T) {
	t.Parallel()
	fork := "fork/widgets"
	const upstream = "upstream/widgets"
	const forkHead = "1111111111111111111111111111111111111111"
	const otherHead = "2222222222222222222222222222222222222222"
	snapshot := dispatch.WorkflowSnapshot{Repository: &fork, Attempts: []dispatch.WorkflowAttempt{
		{ID: "a", Task: "fork-work", Definition: dispatch.WorkflowTask{Repository: fork},
			Report:   &report.Receipt{Launch: 1, Facts: report.Facts{Commit: forkHead, PullRequest: &report.ResultPullRequest{Repository: upstream, Number: 7}}},
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Repository: fork, Revision: forkHead}}}},
		{ID: "b", Task: "other-work", Definition: dispatch.WorkflowTask{Repository: "another/widgets"},
			Report:   &report.Receipt{Launch: 1, Facts: report.Facts{Commit: otherHead}},
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Repository: "another/widgets", Revision: otherHead}}}},
	}}
	check := dispatch.WorkflowAttempt{Task: "test", Definition: dispatch.WorkflowTask{Role: "tester"},
		Inputs: []dispatch.WorkflowInput{{Attempt: "a", Attests: true}}}
	t.Run("upstream pull does not change the checkout", func(t *testing.T) {
		binding, err := taskLaunchBinding(snapshot, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
		if err != nil || binding.Repository != fork || binding.PullRequest != 0 || binding.Revision != forkHead {
			t.Fatalf("fork work binds %s#%d at %q (%v), want %s without a pull at %s",
				binding.Repository, binding.PullRequest, binding.Revision, err, fork, forkHead)
		}
	})
	t.Run("a real second repository is refused", func(t *testing.T) {
		check := check
		check.Inputs = append(check.Inputs, dispatch.WorkflowInput{Attempt: "b", Attests: true})
		binding, err := taskLaunchBinding(snapshot, check, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "tester")
		if binding.Revision != "" || err == nil || !strings.Contains(err.Error(), "different repositories") {
			t.Fatalf("work from two checkouts binds %q (%v), want a refusal naming the repository conflict", binding.Revision, err)
		}
	})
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
			!strings.Contains(err.Error(), "different revisions and none contains the others") {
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
		if got.Revision != "" || err == nil || !strings.Contains(err.Error(), "different revisions and none contains the others") {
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
	const renamed = "acme/widgets-renamed"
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
		{"repository":"acme/widgets","number":41,"head":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","state":"open","repository_id":102,"pull_id":786},
		{"repository":"acme/widgets-renamed","number":41,"head":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","state":"open","repository_id":102,"pull_id":785}
	]`), &snapshot.PullRequests); err != nil {
		t.Fatal(err)
	}
	client.repository = renamed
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
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.ReviewHead != head || calls[0].Spec.Repository.String() != renamed {
		t.Fatalf("confirming the original pull ID produced %+v, want one launch on %s#41 at %s", calls, renamed, head)
	}
	if len(client.requested) != 3 || client.requested[0].Repository != "acme/widgets" ||
		client.requested[1].Repository != "acme/widgets" || client.requested[2].Repository != renamed {
		t.Fatalf("confirmation names = %v, want the opening name for each first confirmation and the returned name before start", client.requested)
	}
}

func TestPlannedCheckLaunchUsesDispatchsConfirmedRenamedPull(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, roleType string
		attests              []string
	}{
		{name: "reviewer", role: "reviewer", roleType: "review"},
		{name: "repository role with attests", role: "audit", attests: []string{"build"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlannedLaunchUsesRenamedPull(t, tc.role, tc.roleType, tc.attests)
		})
	}
}

func TestReturnedImplementerUsesDispatchsConfirmedRenamedPull(t *testing.T) {
	t.Parallel()
	checkPlannedLaunchUsesRenamedPull(t, "implementer", "implementation", nil)
}

func TestReadyImplementerRestartsOnlyForItsOwnRenamedPull(t *testing.T) {
	t.Parallel()
	const original, other, number = "acme/widgets", "acme/other", 41
	const pushedHead = "cccccccccccccccccccccccccccccccccccccccc"
	for _, tc := range []struct {
		name                             string
		renamed, push, takeover, foreign bool
		olderDispatch, missingProof      bool
	}{
		{name: "same name on older Dispatch", olderDispatch: true},
		{name: "same name on current Dispatch"},
		{name: "same head after rename", renamed: true},
		{name: "pushed head after rename", renamed: true, push: true},
		{name: "old name taken by a different pull", renamed: true, takeover: true},
		{name: "renamed pull has no own-repository proof", renamed: true, missingProof: true},
		{name: "confirmation returns a foreign pull", renamed: true, foreign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st, r := t.Context(), taskCustodyTestStore(t), newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Specs = custodyPlacementSpecs{}
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			const agent, task = "same-worker", "work"
			token, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			prior, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project,
				Tree: custodyTestIssue, Issue: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			r.conns.Register(token, fake.NewConn())
			place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: original}
			definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation",
				Agent: agent, Repository: original, PullRequest: number}
			spawn := withTaskLaunch(ctx, taskLaunchSpec{Definition: definition, Placement: place})
			if err := prior.Handle(spawn, supervise.RequestSpawn{Claim: token}); err != nil {
				t.Fatal(err)
			}
			r.sayReady(token, prior)
			held := prior.Claim()
			previous := recordReadyTaskLaunch(t, st, held, definition, &place)
			previous.Current = false
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 6)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			pulls := []dispatch.WorkflowPull{
				{Repository: original, Number: number, Head: pacedLaunchHead, State: "open", RepositoryID: 102, PullID: 785},
				{Repository: other, Number: number, Head: pushedHead, State: "open", RepositoryID: 200, PullID: 900},
			}
			repository, revision := original, pacedLaunchHead
			wantSession, wantRevision, wantRestarts := held.Session, pacedLaunchHead, 0
			if tc.renamed {
				repository = other
				if tc.push {
					revision = pushedHead
				}
				projectedHead := revision
				if tc.missingProof {
					projectedHead = ""
				}
				pulls = append(pulls[:1], dispatch.WorkflowPull{
					Repository: other, Number: number, Head: projectedHead, State: "open", RepositoryID: 102, PullID: 785})
				wantSession, wantRevision, wantRestarts = "", "", 1
			}
			if tc.takeover {
				pulls[0].RepositoryID, pulls[0].PullID = 200, 900
			}
			client := &openingPullConfirmationClient{
				taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
				repositoryID:               102, pullID: 785, repository: repository, revision: revision,
			}
			if tc.foreign {
				client.repositoryID, client.pullID = 200, 900
			}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
				projectID: r.project, outbox: &outbox{supervisor: r.sup}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, PullRequests: pulls,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
					Definition: definition, Current: true, Previous: previous.ID}, previous}}
			if !tc.olderDispatch {
				// Add the field as wire data so the regression also runs against the previous daemon.
				raw, err := json.Marshal(map[string]any{"bound_pull": report.ResultPullRequest{
					Repository: repository, Number: number, RepositoryID: 102, PullID: 785}})
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &snapshot.Attempts[0]); err != nil {
					t.Fatal(err)
				}
			}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, Role: "implementer", TeamRun: take.TeamRun,
				Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			err = w.launchSelectedTask(ctx, snapshot, slot)
			if tc.foreign {
				if !errors.Is(err, store.ErrTaskCustodyChanged) || len(client.requested) != 1 {
					t.Fatalf("foreign confirmation returned %v after %d requests, want custody refusal after one", err, len(client.requested))
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.missingProof && len(client.requested) != 0 {
				t.Fatalf("confirmed an unproved renamed pull: %+v", client.requested)
			}
			if tc.missingProof || tc.foreign {
				if calls := len(r.rt.CallsOf("Stop")) + len(r.rt.CallsOf("Resume")); calls != 0 {
					t.Fatalf("the daemon restarted the ready worker without proof (%d calls)", calls)
				}
				return
			}
			if len(client.requested) == 0 || client.requested[0].Session != wantSession || client.requested[0].Repository != original {
				t.Fatalf("confirmations = %+v, want a binding with session %q", client.requested, wantSession)
			}
			if got := client.requested[0].Revision; got != wantRevision {
				t.Fatalf("first confirmation revision = %q, want %q", got, wantRevision)
			}
			stops, resumes := r.rt.CallsOf("Stop"), r.rt.CallsOf("Resume")
			if spawns := len(r.rt.CallsOf("Spawn")); spawns != 1 || len(stops) != wantRestarts || len(resumes) != wantRestarts {
				t.Fatalf("starts = %d, stops = %d, resumes = %d, want one initial start and %d restart(s)", spawns, len(stops), len(resumes), wantRestarts)
			}
			if tc.renamed {
				if len(client.requested) != 2 || client.requested[1].Repository != repository || client.requested[1].Revision != revision {
					t.Fatalf("confirmations = %+v, want the original name followed by the confirmed repository and head", client.requested)
				}
				if resumes[0].Spec.Repository.String() != repository || resumes[0].Spec.ReviewHead != revision {
					t.Fatalf("resumed on %s at %s, want %s at %s", resumes[0].Spec.Repository.String(), resumes[0].Spec.ReviewHead, repository, revision)
				}
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatal(err)
				}
				if stops, resumes := len(r.rt.CallsOf("Stop")), len(r.rt.CallsOf("Resume")); stops != 1 || resumes != 1 {
					t.Fatalf("after repeating launch: stops = %d, resumes = %d, want one restart", stops, resumes)
				}
			} else if len(client.requested) != 1 {
				t.Fatalf("same-name launch made %d confirmations, want one exact confirmation", len(client.requested))
			}
		})
	}
}

func checkPlannedLaunchUsesRenamedPull(t *testing.T, role, roleType string, attests []string) {
	t.Helper()
	const original, renamed = "acme/widgets", "acme/widgets-renamed"
	const head, replacementHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666", "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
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
		repositoryID:               102, pullID: 785, repository: renamed, revision: head,
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	check := dispatch.WorkflowTask{ID: "review", Role: role, Type: roleType, Attests: attests, Repository: original, PullRequest: 41}
	former := dispatch.WorkflowPull{Repository: original, Number: 41, Head: replacementHead, State: "open", RepositoryID: 103, PullID: 786}
	if role == "implementer" {
		former.Head, former.RepositoryID, former.PullID = "", 102, 785
	}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check}},
		PullRequests: []dispatch.WorkflowPull{
			former,
			{Repository: renamed, Number: 41, Head: head, State: "open", RepositoryID: 102, PullID: 785},
		},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
			TeamRun: take.TeamRun, Definition: check, Current: true, Previous: "older-attempt"}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", Role: role, TeamRun: take.TeamRun,
		Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if len(client.requested) != 2 || client.requested[0].Repository != original || client.requested[0].Revision != "" ||
		client.requested[1].Repository != renamed || client.requested[1].Revision != head {
		t.Fatalf("confirmations = %+v, want a named pull read followed by exact confirmation of the returned placement", client.requested)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.Repository.String() != renamed || calls[0].Spec.ReviewHead != head {
		t.Fatalf("task start = %+v, want one launch on %s#41 at %s", calls, renamed, head)
	}
}

func TestAFreshReviewProcessHoldsOnlyForAClosedPull(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const oldHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const newHead = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
	for _, tc := range []struct {
		name   string
		state  string
		boot   bool
		next   bool
		live   bool
		moved  bool
		reopen bool
		starts int
	}{
		{name: "unfinished", state: "closed"},
		{name: "after boot", state: "closed", boot: true},
		{name: "next launch number", state: "closed", next: true},
		{name: "already running", state: "closed", live: true, starts: 1},
		{name: "old pull still open", state: "open", starts: 1},
		{name: "old pull merged", state: "merged", starts: 1},
		{name: "open pull moved to a new head", state: "open", moved: true, starts: 1},
		{name: "closed pull reopens", state: "closed", reopen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
			token := mustClaimToken(t, custodyTestIssue, claim.RoleReviewer)
			key := claim.TaskLaunch{Issue: custodyTestIssue, Task: "review", Attempt: custodyTestAttempt, Launch: 1}
			saved, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, token)
			if err != nil {
				t.Fatal(err)
			}
			if tc.next {
				if err := st.EndUnstartedTaskLaunch(ctx, saved); err != nil {
					t.Fatal(err)
				}
			}
			if tc.boot {
				c := supervise.Claim{Token: token, Project: r.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
					Role: claim.RoleReviewer, State: supervise.StateQueued}
				if err := st.AdmitTaskClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
				if _, err := r.sup.restore(ctx, []supervise.Claim{c}); err != nil {
					t.Fatal(err)
				}
			}
			placement := &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
				Repository: repo, PullRequest: 41, Revision: oldHead}
			client := &retainedReviewConfirmation{placement: placement}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
				projectID: "legion", outbox: &outbox{supervisor: r.sup}}
			check := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}
			repository := repo
			snapshot := dispatch.WorkflowSnapshot{
				Issue: custodyTestIssue, Project: "LEGION", Open: true, Repository: &repository,
				Plan: &dispatch.WorkflowPlan{ID: "selected", Source: "owner", Tasks: []dispatch.WorkflowTask{check}},
				PullRequests: []dispatch.WorkflowPull{
					{Repository: repo, Number: 41, Head: oldHead, State: tc.state},
					{Repository: repo, Number: 42, Head: newHead, State: "open"},
				},
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", PlanID: "selected",
					TeamRun: take.TeamRun, Definition: check, Current: true,
					Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: placement, Retired: tc.next}}}},
			}
			slot := dispatch.WorkflowTaskSlot{Key: "review", Role: "reviewer", TeamRun: take.TeamRun,
				Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if tc.moved {
				snapshot.PullRequests[0].Head = newHead
			}
			if tc.live {
				snapshot.PullRequests[0].State = "open"
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatal(err)
				}
				snapshot.PullRequests[0].State = "closed"
			}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatal(err)
			}
			calls := r.rt.CallsOf("Spawn")
			if len(calls) != tc.starts {
				t.Fatalf("runtime started %d processes, want %d with the old pull %s", len(calls), tc.starts, tc.state)
			}
			if tc.starts == 1 && calls[0].Spec.ReviewHead != oldHead {
				t.Fatalf("review head = %q, want %s", calls[0].Spec.ReviewHead, oldHead)
			}
			if tc.next {
				latest, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
				if err != nil || !found || latest.Launch != 2 {
					t.Fatalf("latest launch = %+v, found %t, error %v, want launch 2", latest, found, err)
				}
			}
			if tc.reopen {
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatal(err)
				}
				if got := len(r.rt.CallsOf("Spawn")); got != 0 {
					t.Fatalf("a second closed snapshot started %d processes, want none", got)
				}
			}
			notices := noticesOfKind(t, st.Pool(), custodyTestIssue, "pr-closed-unmerged")
			if tc.state == "closed" && !tc.live {
				if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, repo+"#41") {
					t.Fatalf("the closed pull produced notices %+v, want one for the architect naming %s#41", notices, repo)
				}
			} else if len(notices) != 0 {
				t.Fatalf("the running or startable review produced closure notices %+v", notices)
			}
			if tc.reopen {
				snapshot.PullRequests[0].State = "open"
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatal(err)
				}
				if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.ReviewHead != oldHead {
					t.Fatalf("reopening the pull produced starts %+v, want one at %s", calls, oldHead)
				}
				if got := noticesOfKind(t, st.Pool(), custodyTestIssue, "pr-closed-unmerged"); len(got) != 1 {
					t.Fatalf("reopening the pull left %d closure notices, want the original one", len(got))
				}
			}
		})
	}
}

type retainedReviewConfirmation struct {
	taskConfirmationTestClient
	dispatch.RunReports
	placement *report.Placement
}

func (c *retainedReviewConfirmation) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{Placement: c.placement, ReportWriteRoute: "reports"}, nil
}

func (*retainedReviewConfirmation) EndTaskCheckoutMismatch(context.Context, claim.TaskLaunch, claim.TaskLaunchProof) (report.Retirement, error) {
	return report.Retirement{}, nil
}

type openingPullConfirmationClient struct {
	taskConfirmationTestClient
	repositoryID, pullID int64
	repository, revision string
	requested            []report.Binding
}

func (c *openingPullConfirmationClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.requested = append(c.requested, binding)
	if !strings.EqualFold(binding.Repository, "acme/widgets") && !strings.EqualFold(binding.Repository, c.repository) ||
		c.revision != "" && binding.Revision != "" && binding.Revision != c.revision {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	}
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement.RepositoryID, confirmed.Placement.PullID = c.repositoryID, c.pullID
		if c.repository != "" {
			confirmed.Placement.Repository = c.repository
		}
		if c.revision != "" {
			confirmed.Placement.Revision = c.revision
		}
	}
	return confirmed, err
}
