package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestWholeIssueDependencyRequiresTheAcceptedDeliverySubject(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, example := range []struct {
		name    string
		changed bool
		carried bool
	}{
		{name: "exact reported head"},
		{name: "pull request advanced after the report", changed: true},
		{name: "merge gate proved the advanced head", changed: true, carried: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			const repo = "acme/widgets"
			base := strings.Repeat("b", 40)
			tour := newRouteTour(t)
			activateQualifiedNeedFixture(t, tour.database)
			source := newDependencyPlanIssue(t, tour, "deliver")
			source.serveTaskPullIdentity(repo, 42)
			repositoryID, pullID := testPullIDs(repo, 42)
			waiter := newDependencyPlanIssue(t, tour, "wait")
			setDefaultRepository(t, tour.handler, legionProjectOf(source.issue.Key), repo)
			ctx := t.Context()
			if _, err := tour.database.Pool.Exec(ctx, `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, base); err != nil {
				t.Fatal(err)
			}
			producer := graphTask("deliver")
			producer["merges"] = true
			wantStatus(t, "select a separately merging task", tour.serve(source.selection(t, uuid.NewString(), 2, producer)), http.StatusOK)
			wantStatus(t, "select a whole-issue need", tour.serve(waiter.selection(t, uuid.NewString(), 2,
				graphTask("wait", "dispatch://"+source.issue.Key))), http.StatusOK)
			wasReported := taskWorkflowHead
			actual := wasReported
			if example.changed {
				actual = strings.Repeat("c", 40)
			}
			merge := strings.Repeat("d", 40)
			observePull := func(head, merged string) delivery.PullRequestHead {
				now := time.Now().UTC()
				pull := delivery.PullRequestHead{
					Repo: repo, Number: 42, HeadSHA: head, HeadRef: "work/delivery", BaseRef: "main",
					PullRepositoryID: repositoryID, PullRequestID: pullID,
					State: "open", IssueKey: &source.issue.Key, AttributionComplete: true, AttributionSource: "title",
					VerifiedHeadRepository: repo, EventAt: &now, CheckedAt: &now,
				}
				if merged != "" {
					pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merged, &now
				}
				return pull
			}
			writePull := func(pull delivery.PullRequestHead, broker *events.Broker) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(ctx, tour.database.Pool, broker, pull); err != nil {
					t.Fatal(err)
				}
			}
			writePull(observePull(wasReported, ""), nil)
			team := uuid.NewString()
			key := selectedDependencyTaskPath(t, source, "deliver")
			grant := decodeBody[taskTakeResult](t, wantStatus(t, "take original deliverable", source.call(t, http.MethodPost,
				"/tasks/"+key+"/take", source.daemon, takeTaskBody(team, uuid.NewString(), source.revision(t, "deliver"))), http.StatusOK))
			worker := source.worker(t, "session-delivery-subject")
			binding := source.confirm(t, grant.Attempt, team, worker)
			receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the original reported commit", source.submit(t, grant.Attempt, binding, worker, report.Facts{
				Summary: "Produced the deliverable", Commit: wasReported, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: 42},
			}), http.StatusOK))
			if example.carried {
				writePull(observePull(actual, ""), nil)
				gate := NewGateReader(tour.served.deps, nil)
				snapshot, err := gate.s.readIssueWorkflow(ctx, source.issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				w := snapshot.TaskWorkflow
				evidence := taskGateResult{snapshot: w, sourceTask: "deliver", carried: []string{receipt.ID},
					basis: w.EvidenceBasis(repo, 42, []string{receipt.ID})}
				if err := gate.recordTaskCarry(ctx, source.issue.Key, repo, 42, base, actual, evidence, true); err != nil {
					t.Fatalf("record the original report's checked head at the protected base: %v", err)
				}
			}
			landed := observePull(actual, merge)
			writePull(landed, nil)
			waiting := func() workflowstore.TaskSlot {
				t.Helper()
				for _, slot := range readDependencyWorkflow(t, waiter.taskWorkflowRig).Tasks {
					if slot.ID == "wait" && !slot.Cancelled {
						return slot
					}
				}
				t.Fatal("the selected waiting task is absent")
				return workflowstore.TaskSlot{}
			}
			if slot := waiting(); slot.Ready {
				t.Fatalf("a pull head without finalization released the whole-issue wait: %+v", slot)
			}
			writePull(landed, tour.served.deps.Events)
			finalized := dependencyEventAfter(t, tour, source.issue.Key, delivery.FinalizedEventType, 0)
			var payload delivery.PullRequestFinalizedEventPayload
			if err := tour.database.Pool.QueryRow(ctx, `select payload from events where id = $1`, finalized).Scan(&payload); err != nil ||
				payload != (delivery.PullRequestFinalizedEventPayload{
					Repository: repo, Number: 42, Head: actual, Merge: merge, Base: "main", State: "merged", Protected: true,
				}) {
				t.Fatalf("finalization %d = %+v, want the exact protected merge: %v", finalized, payload, err)
			}
			before := waiting()
			if example.changed && !example.carried {
				if before.Ready || len(before.DependencyInputs) != 0 {
					t.Fatalf("the unreported merged head %s released the wait for accepted commit %s: %+v", actual, wasReported, before)
				}
				return
			}
			if !before.Ready || len(before.DependencyInputs) != 1 || before.DependencyInputs[0].Attempt != grant.Attempt ||
				before.DependencyInputs[0].Revision != merge || before.DependencyInputs[0].Evidence != strconv.FormatInt(finalized, 10) {
				t.Fatalf("the exact protected delivery did not release the wait on attempt %s: %+v", grant.Attempt, before)
			}
			tx, err := tour.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tour.served.deps.Events.Append(ctx, tx, issueOwner(source.issue.Key).event(
				delivery.FinalizedEventType, delivery.FinalizedEventActor, payload)); err != nil {
				t.Fatalf("store a replay of the real finalization: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if after := waiting(); !after.Ready || !slices.Equal(before.DependencyInputs, after.DependencyInputs) {
				t.Fatalf("identical replay changed the observed dependency from %+v to %+v", before.DependencyInputs, after.DependencyInputs)
			}
		})
	}
}

func TestTaskDependencyKeepsAcceptedLegacyPassUntilBlockersChange(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	legacyBlocker := rig.routeTour.issue(t)
	wantStatus(t, "finish an earlier blocker under the legacy board rules", dispatchRequest(t, rig.handler, http.MethodPatch,
		"/api/v2/issues/"+legacyBlocker.Key, map[string]string{"status": "done"}, "alice"), http.StatusOK)
	wantStatus(t, "declare the legacy prerequisite", rig.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string][]string{"blocked_by": {legacyBlocker.Key}}), http.StatusOK)
	issue, attempt, binding := rig.issue.Key, uuid.NewString(), uuid.NewString()
	worker := rig.worker(t, "session-legacy-blocked-work")
	rig.writeStep(t, rig.issue, attempt, implementerStart(daemonSessionOf(legionProjectOf(issue))))
	wantStatus(t, "bind the earlier step launch", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	accepted := decodeBody[report.Receipt](t, wantStatus(t, "accept original work before import", rig.submit(t, attempt, binding, worker,
		report.Facts{Summary: "Finished under the legacy dependency rule", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
	importID, planID := uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{graphTask("change"), graphTask("new-work")}},
		"attempts": []map[string]any{{"id": attempt, "task": "change", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/change"}}}}},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	check := func(pass, newWorkReady bool) {
		t.Helper()
		current := readDependencyWorkflow(t, rig)
		var found bool
		for _, got := range current.Attempts {
			if got.ID == attempt && got.Report != nil && got.Report.ID == accepted.ID && len(got.Definition.DependencyInputs) == 0 {
				found = true
				if got.PassStands != pass {
					t.Fatalf("legacy accepted attempt %s standing = %t, want %t (current=%t decision=%q)",
						attempt, got.PassStands, pass, got.Current, got.Decision)
				}
			}
		}
		if !found {
			t.Fatal("the actual accepted legacy receipt did not survive import")
		}
		found = false
		for _, slot := range current.Tasks {
			if slot.ID == "new-work" {
				found = true
				if slot.Ready != newWorkReady {
					t.Fatalf("new work ready = %t, want %t", slot.Ready, newWorkReady)
				}
			}
		}
		if !found {
			t.Fatal("the selected new task was missing")
		}
	}
	check(true, false)
	newBlocker := rig.routeTour.issue(t)
	wantStatus(t, "change the declared blocker after the accepted result", rig.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string][]string{"blocked_by": {newBlocker.Key}}), http.StatusOK)
	check(false, false)
	wantStatus(t, "remove the changed blocker", rig.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string][]string{"blocked_by": {}}), http.StatusOK)
	check(false, true)
}

func TestPlanDependencyNotifiesOnlyRetainedLocalWaiter(t *testing.T) {
	tour := newRouteTour(t)
	issue := newDependencyPlanIssue(t, tour, "target", "unused", "wait", "leave", "independent")
	wait := graphTask("wait", issue.need("target"))
	leave := graphTask("leave", issue.need("unused"))
	independent := graphTask("independent")
	wantStatus(t, "select two same-issue qualified waits", tour.serve(issue.selection(t, uuid.NewString(), 2,
		graphTask("target"), graphTask("unused"), wait, leave, independent)), http.StatusOK)
	path := selectedDependencyTaskPath(t, issue, "independent")
	team := uuid.NewString()
	held := decodeBody[taskTakeResult](t, wantStatus(t, "hold independent work", issue.call(t, http.MethodPost,
		"/tasks/"+path+"/take", issue.daemon, takeTaskBody(team, uuid.NewString(), issue.revision(t, "independent"))), http.StatusOK))
	wantStatus(t, "remove both targets and one consumer", tour.serve(issue.selection(t, uuid.NewString(), 3, wait, independent)), http.StatusOK)
	current := readDependencyWorkflow(t, issue.taskWorkflowRig)
	seen := make(map[string]bool)
	for _, slot := range current.Tasks {
		seen[slot.ID] = true
		switch slot.ID {
		case "wait":
			if slot.Ready || slot.Cancelled {
				t.Fatalf("the surviving local consumer did not stay waiting: %+v", slot)
			}
		case "independent":
			if slot.Attempt != held.Attempt || slot.TeamRun != team || slot.Cancelled || !slot.LaunchReady {
				t.Fatalf("the independent grant changed during target removal: %+v", slot)
			}
		}
	}
	if !seen["wait"] || !seen["independent"] {
		t.Fatalf("selected waiter or independent grant missing from snapshot: %v", seen)
	}
	var notices []string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(e.payload->>'body'), '{}'::text[])
		from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
	`, issue.issue.Key, "role:"+legionRoleTokenOf(issue.issue.Key, "architect")).Scan(&notices); err != nil ||
		len(notices) != 1 || !strings.Contains(notices[0], issue.need("target")) || strings.Contains(notices[0], issue.need("unused")) {
		t.Fatalf("durable notices = %v, err=%v, want one for the retained dependency on %s", notices, err, issue.need("target"))
	}
}
