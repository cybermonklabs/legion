package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskPlanCancellationReplaysTheFirstAnswer(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			keep := map[string]any{"id": "keep", "role": "implementer"}
			drop := map[string]any{"id": "drop", "role": "implementer"}
			rig.setPlan(t, keep, drop)
			// A plan event is a row no issue owns (plan_recorded_test.go), so it is found by the
			// issue its payload names.
			planEvents := func() []recordedEvent[model.PlanRecordedEventPayload] {
				t.Helper()
				awaitBackgroundWrites(t, rig.served)
				return planEventsOf(t, rig.database, rig.issue.Key)
			}
			planned := len(planEvents())
			plan := uuid.NewString()
			const reason = "The work is outside this issue's scope."
			removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
				"cancellations": []map[string]string{{"task": "drop", "reason": reason}}}
			putWithKey := func(body map[string]any, key string) *httptest.ResponseRecorder {
				route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + plan}}
				return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body, Key: key}, ""))
			}
			put := func(body map[string]any) *httptest.ResponseRecorder { return putWithKey(body, "") }
			first := wantStatus(t, "remove the task with its reason", put(removal), http.StatusOK).Body.String()
			before := planEvents()
			if len(before) != planned+1 {
				t.Fatalf("the removal left %d plan events about the issue, want the %d before it and its own", len(before), planned)
			}
			for _, event := range before {
				if event.IssueKey != nil || event.Seq != 0 || event.Notify {
					t.Errorf("plan event %d has issue_key %v, seq %d and notify %t, want a row no issue owns, seq 0, waking nobody",
						event.ID, event.IssueKey, event.Seq, event.Notify)
				}
			}
			if removed := before[planned].Record; removed.ID != plan || removed.Generation != 2 || len(removed.Tasks) != 1 ||
				removed.Tasks[0].ID != "keep" || len(removed.Changed) == 0 {
				t.Errorf("the removal's plan event records plan %s generation %d with %d tasks, changing %v; want plan %s generation 2 holding keep alone",
					removed.ID, removed.Generation, len(removed.Tasks), removed.Changed, plan)
			}
			assertReplay := func() {
				t.Helper()
				again := put(removal)
				if again.Code != http.StatusOK || again.Body.String() != first {
					t.Errorf("an identical cancellation replay answered %d %s, want 200 %s", again.Code, again.Body.String(), first)
				}
			}
			assertReplay()
			if version == "v2" {
				key := uuid.NewString()
				wantStatus(t, "write the exact cancellation with a request key", putWithKey(removal, key), http.StatusOK)
				keyed := wantStatus(t, "replay cancellation through its request key", putWithKey(removal, key), http.StatusOK)
				if !replayed(keyed) || keyed.Body.String() != first {
					t.Errorf("the ordinary keyed cancellation lost its original receipt: %v %s", keyed.Header(), keyed.Body)
				}
			}
			for _, cancellations := range []any{[]map[string]string{{"task": "drop", "reason": "A different reason."}}, nil} {
				changed := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep}}
				if cancellations != nil {
					changed["cancellations"] = cancellations
				}
				answer := put(changed)
				if answer.Code != http.StatusBadRequest || decodeBody[errorBody](t, answer).Code != apicode.PlanInput.Name() {
					t.Errorf("a replay with cancellations %v answered %d %s, want 400 PLAN_INPUT", cancellations, answer.Code, answer.Body.String())
				}
			}
			var stored string
			if err := rig.database.Pool.QueryRow(t.Context(), `select cancel_reason from workflow_task_slots
				where issue_key = $1 and task_id = 'drop' and cancelled`, rig.issue.Key).Scan(&stored); err != nil || stored != reason {
				t.Fatalf("the removed slot holds reason %q (%v), want %q", stored, err, reason)
			}
			if after := planEvents(); len(after) != len(before) {
				t.Errorf("replays left %d plan events, want the original %d", len(after), len(before))
			}
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#keep}\nKeep the work.\n:::\n")
			wantStatus(t, "select a new document version under the same plan id", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep},
			}), http.StatusOK)
			assertReplay()
		})
	}
}

func TestReasonedDefectTaskCancellationKeepsAParkedIssueStopped(t *testing.T) {
	t.Parallel()
	for _, park := range []struct {
		status, project string
	}{{"backlog", "VCLPB"}, {"icebox", "VCLPI"}} {
		t.Run(park.status, func(t *testing.T) {
			t.Parallel()
			fixture := newCloseRig(t, park.project)
			rig := taskWorkflowRig{routeTour: fixture.routeTour, issue: tourIssue{Key: fixture.issue}, daemon: fixture.daemon}
			person := tourPerson("alice")
			wantStatus(t, "make the labeled issue active",
				rig.call(t, http.MethodPatch, "", person, map[string]any{"status": "in_progress", "labels": []string{"legion"}}), http.StatusOK)
			fixture.protectedMerge(t, 70)
			defect := fixture.seedDefect(t)
			work, keep := closeTask("work", nil), closeTask("keep", nil)
			fix := closeTask("fix", map[string]any{"fixes_defect": defect})
			original := uuid.NewString()
			wantStatus(t, "select the exact defect fix", fixture.putPlan(t, original, map[string]any{
				"tasks": []any{work, keep, fix},
			}), http.StatusOK)

			read := func() issueWorkflowSnapshot {
				t.Helper()
				view := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected workflow",
					rig.call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
				if view.TaskWorkflow == nil || view.Issue != rig.issue.Key || view.Plan == nil {
					t.Fatalf("workflow lacks the selected plan for %s: %+v", rig.issue.Key, view)
				}
				return view
			}
			active := read()
			fixSlot := taskSlotIn(t, *active.TaskWorkflow, "fix")
			keepSlot := taskSlotIn(t, *active.TaskWorkflow, "keep")
			selectedFix := active.Plan.ID == original && slices.ContainsFunc(active.Plan.Tasks, func(task model.PlanTask) bool {
				return task.ID == "fix" && task.FixesDefect == defect
			})
			if active.WorkflowIssueFacts.Status != "in_progress" || !active.Labeled || !active.Admission.Eligible ||
				!selectedFix || fixSlot.Cancelled || fixSlot.Attempt != "" || !keepSlot.Ready {
				t.Fatalf("the active issue must be eligible with the selected defect fix and a ready retained task: %+v, fix %+v, keep %+v", active, fixSlot, keepSlot)
			}
			team := uuid.NewString()
			attempt := rig.take(t, "keep", team)
			worker := rig.worker(t, "session-parked-cancellation")
			rig.confirm(t, attempt, team, worker)
			launchPath := "/runs/" + attempt + "/launches/1?task=keep"
			probeLaunch := func() *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodGet, launchPath, worker, nil)
			}
			eligible := decodeBody[report.TaskLaunchEligibility](t, wantStatus(t, "the retained launch is eligible before the park",
				probeLaunch(), http.StatusOK))
			if !eligible.Eligible {
				t.Fatal("the bound launch must be eligible before the park")
			}
			requireStopped := func(when string) {
				t.Helper()
				refused := wantStatus(t, "the park bars the retained launch "+when, probeLaunch(), http.StatusConflict)
				if code, _ := refusalOf(t, refused); code != apicode.RunReportConflict.Name() {
					t.Fatalf("the parked launch %s was refused with %q, want %s", when, code, apicode.RunReportConflict.Name())
				}
			}

			setIssueStatus(t, rig.handler, rig.issue.Key, park.status)
			parked := read()
			if parked.WorkflowIssueFacts.Status != park.status || !parked.Open || !parked.Labeled || parked.Admission.Eligible {
				t.Fatalf("explicit park left status %q, open=%t, labeled=%t, admission=%+v", parked.WorkflowIssueFacts.Status, parked.Open, parked.Labeled, parked.Admission)
			}
			requireStopped("before cancellation")
			type authority struct {
				stop, cutoff int64
				stopsWork    bool
				attempts     int
				launches     int
			}
			readAuthority := func() authority {
				t.Helper()
				var got authority
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select e.id, e.stops_work, l.team_lifecycle_event_id,
						(select count(*) from workflow_task_attempts where issue_key = l.issue_key),
						(select count(*) from workflow_run_launches where issue_key = l.issue_key)
					from workflow_run_launches l
					cross join lateral (select id, stops_work from workflow_task_issue_lifecycle
						where issue_key = l.issue_key order by seq desc limit 1) e
					where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
					rig.issue.Key, attempt).Scan(&got.stop, &got.stopsWork, &got.cutoff, &got.attempts, &got.launches); err != nil {
					t.Fatalf("read the park event and bound launch: %v", err)
				}
				return got
			}
			before := readAuthority()
			if !before.stopsWork || before.cutoff <= 0 || before.stop <= before.cutoff {
				t.Fatalf("the park must record a stop after the bound launch: %+v", before)
			}

			const reason = "The retry failure came from the fixture."
			replacement := uuid.NewString()
			wantStatus(t, "cancel the selected defect fix while parked", fixture.putPlan(t, replacement, map[string]any{
				"tasks": []any{work, keep}, "cancellations": []map[string]string{{"task": "fix", "reason": reason}},
			}), http.StatusOK)
			after := read()
			cancelled := taskSlotIn(t, *after.TaskWorkflow, "fix")
			if after.Plan.ID != replacement || slices.ContainsFunc(after.Plan.Tasks, func(task model.PlanTask) bool { return task.ID == "fix" }) ||
				cancelled.Key != fixSlot.Key || !cancelled.Cancelled || cancelled.CancelReason == nil || *cancelled.CancelReason != reason ||
				cancelled.Ready || cancelled.LaunchReady || cancelled.Attempt != "" {
				t.Fatalf("stored cancellation of the selected defect fix: plan %s, slot %+v, want plan %s and reason %q",
					after.Plan.ID, cancelled, replacement, reason)
			}
			requireStopped("after cancellation")
			if after.WorkflowIssueFacts.Status != park.status || !after.Open || !after.Labeled || after.Admission.Eligible {
				t.Fatalf("cancellation changed park authority: status %q, open=%t, labeled=%t, admission=%+v",
					after.WorkflowIssueFacts.Status, after.Open, after.Labeled, after.Admission)
			}
			if kept := taskSlotIn(t, *after.TaskWorkflow, "keep"); kept.Attempt != attempt || kept.TeamRun != team || kept.Cancelled || kept.ClosedAt != nil {
				t.Fatalf("cancellation changed the retained task's custody: %+v, want attempt %s and team %s", kept, attempt, team)
			}
			if got := readAuthority(); got != before {
				t.Fatalf("cancellation changed stop or launch records: before %+v, after %+v", before, got)
			}
		})
	}
}

func TestTaskPlanCancellationNotifiesOnlyTheCancelledLaunch(t *testing.T) {
	testTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}}
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"), testTask)
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	reviewer := f.worker(t, tourRecipient)
	tester := f.worker(t, "session-retained-tester")
	architect := f.worker(t, "session-uninvolved-architect")
	review, test := f.take(t, "review", f.team), f.take(t, "test", f.team)
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	f.confirmAt(t, test, tester, taskWorkflowHead)
	plan := uuid.NewString()
	const reason = "Independent testing supplies the remaining evidence.\nRetire this review."
	input := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{joinedTask(), testTask},
		"cancellations": []map[string]string{{"task": "review", "reason": reason}}}
	put := func(body map[string]any) *httptest.ResponseRecorder {
		return f.call(t, http.MethodPut, "/plans/"+plan, f.daemon, body)
	}
	countNotices := func() int {
		t.Helper()
		var count int
		if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from messages where strpos(body, $1) <> 0`, reason).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	wantStatus(t, "refuse a reason naming the retained tester", put(withFields(input, map[string]any{
		"cancellations": []map[string]string{{"task": "test", "reason": reason}},
	})), http.StatusBadRequest)
	if count := countNotices(); count != 0 {
		t.Fatalf("the refused cancellation wrote %d notices", count)
	}
	firstResponse := wantStatus(t, "select the plan cancelling the reviewer", put(input), http.StatusOK)
	first := firstResponse.Body.String()
	metadata := decodeBody[writeRecipientFields](t, firstResponse)
	if replay := wantStatus(t, "replay the accepted cancellation", put(input), http.StatusOK).Body.String(); replay != first {
		t.Fatalf("cancellation replay = %s, want original %s", replay, first)
	}
	if metadata.Recipients == nil || len(metadata.Recipients.EventIDs) != 2 {
		t.Fatalf("the accepted cancellation named %+v, want its plan event and its notice event", metadata.Recipients)
	}
	planEvents := f.eventCount(t, f.issue.Key, model.PlanRecordedEventType)
	replay := decodeBody[writeRecipientFields](t, wantStatus(t, "replay the cancellation for its committed ids", put(input), http.StatusOK))
	if replay.Recipients == nil || !slices.Equal(replay.Recipients.EventIDs, metadata.Recipients.EventIDs) {
		t.Fatalf("the replay named %+v, want the accepted write's %+v", replay.Recipients, metadata.Recipients)
	}
	if _, err := f.database.Pool.Exec(t.Context(),
		`update workflow_plan_cancellation_answers set event_ids = '{}' where plan_id = $1`, plan); err != nil {
		t.Fatal(err)
	}
	single := decodeBody[writeRecipientFields](t, wantStatus(t, "replay an answer stored before event_ids", put(input), http.StatusOK))
	if single.Recipients == nil || !slices.Equal(single.Recipients.EventIDs, metadata.Recipients.EventIDs[:1]) {
		t.Fatalf("the replay of a single-id answer named %+v, want only the plan event %v", single.Recipients, metadata.Recipients.EventIDs[:1])
	}
	if again := f.eventCount(t, f.issue.Key, model.PlanRecordedEventType); again != planEvents {
		t.Fatalf("the replays left %d plan events, want the accepted write's %d", again, planEvents)
	}
	if notices := countNotices(); notices != 1 {
		t.Fatalf("the replays left %d reason notices, want one", notices)
	}
	if slot := taskSlotIn(t, f.workflow(t), "review"); !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason {
		t.Fatalf("cancelled slot = %+v, want its exact reason", slot)
	}
	facts := report.Facts{Summary: "A review after cancellation", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
	late := decodeBody[report.Receipt](t, wantStatus(t, "record the cancelled reviewer's late report",
		f.submit(t, review, reviewBinding, reviewer, facts), http.StatusOK))
	if late.Status != report.Historical {
		t.Fatalf("late review = %+v, want a historical receipt", late)
	}
	if kept := taskAttemptIn(t, f.workflow(t), test); !kept.Current || kept.LatestLaunch() == nil ||
		kept.LatestLaunch().Retired || kept.LatestLaunch().Session != tester.Token {
		t.Fatalf("retained tester = %+v, want its original active launch", kept)
	}
	if count := countNotices(); count != 1 {
		t.Fatalf("cancellation wrote %d reason notices, want one", count)
	}
	var messageID, target string
	var original, cause, noticeEvent int64
	if err := f.database.Pool.QueryRow(t.Context(), `
		select m.id::text, m.target, g.source_event, e.id, a.event_id
		from messages m
		join graph_nodes g on g.kind = 'message' and g.id = m.id::text
		join events e on e.type = 'message.created' and e.payload->>'id' = m.id::text
		cross join workflow_plan_cancellation_answers a
		where a.plan_id = $1 and a.plan_version = 0 and m.issue_key is null and strpos(m.body, $2) <> 0
	`, plan, reason).Scan(&messageID, &target, &cause, &noticeEvent, &original); err != nil || original <= 0 || cause != original ||
		target != "session:"+reviewer.Token {
		t.Fatalf("notice = %s to %s, caused by event %d, want reviewer %s and cancellation event %d: %v",
			messageID, target, cause, reviewer.Token, original, err)
	}
	if metadata.Recipients == nil || len(metadata.Recipients.EventIDs) != 2 ||
		metadata.Recipients.EventIDs[0] != original || metadata.Recipients.EventIDs[1] != noticeEvent {
		t.Errorf("cancellation-response-events: got %+v, want plan event %d and notice event %d", metadata.Recipients, original, noticeEvent)
	}
	route := f.requireMounted(t, http.MethodGet, "/messages/{id}")
	read := func(caller tourCaller) *httptest.ResponseRecorder {
		return f.serve(f.request(t, route, tourRequest{
			Path: map[string]string{"id": messageID}, Query: url.Values{"session": {caller.Token}}, As: caller,
		}, ""))
	}
	message := decodeBody[model.Message](t, wantStatus(t, "read the committed notice as the reviewer", read(reviewer), http.StatusOK))
	if message.ID != messageID || message.Target == nil || *message.Target != target ||
		message.Body != "Task `review` was cancelled. Reason: "+reason {
		t.Fatalf("reviewer's direct notice = %+v", message)
	}
	for _, other := range []tourCaller{tester, architect} {
		answer := read(other)
		if answer.Code != http.StatusNotFound && answer.Code != http.StatusForbidden {
			t.Fatalf("unaddressed session %s read the cancellation notice: %d %s", other.Token, answer.Code, answer.Body.String())
		}
	}
}

func TestCancelAllTaskPlanAllowsVerifiedCloseWithAnAgreedPass(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLCAP")
	prepareCancelAllClose(t, rig)
	rig.record(t, "k1", "pass", headCommit)
	rig.passStands(t, "k1", model.PassStandsYes)
	selectCancelAllPlan(t, rig)
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	if mark := rig.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("issue.closed mark = %+v, want verified delivery after cancellation", mark)
	}
}

func TestCancelAllTaskPlanKeepsAnAgreedPendingCheckOpen(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLCAQ")
	prepareCancelAllClose(t, rig)
	selectCancelAllPlan(t, rig)
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckPending, "k1")
	if rig.status(t) == "done" || rig.events(t, "issue.closed") != 0 {
		t.Fatal("the cancellation closed the issue with an agreed check still pending")
	}
}

func prepareCancelAllClose(t *testing.T, rig closeRig) {
	t.Helper()
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	rig.seedAttempt(t, "delivered", uuid.NewString(), uuid.NewString(), `{"repository":"`+closeRepo+`","number":70}`)
}

func selectCancelAllPlan(t *testing.T, rig closeRig) {
	t.Helper()
	prior, plan := uuid.NewString(), uuid.NewString()
	wantStatus(t, "select the two remaining tasks", rig.putPlan(t, prior, map[string]any{
		"tasks": []any{closeTask("keep", nil), closeTask("drop", nil)},
	}), http.StatusOK)
	cancellations := []planTaskCancellation{
		{Task: "keep", Reason: "The protected merge already delivers the change."},
		{Task: "drop", Reason: "The agreed check still applies without this task."},
	}
	eventsBefore := len(planEventsOf(t, rig.database, rig.issue))
	for _, invalid := range []struct {
		name string
		body map[string]any
	}{
		{"omitted tasks", map[string]any{"cancellations": cancellations}},
		{"null tasks", map[string]any{"tasks": nil, "cancellations": cancellations}},
		{"positional steps", map[string]any{"tasks": []any{map[string]any{"id": "keep", "steps": []string{"implementer"}}}, "cancellations": cancellations}},
		{"missing cancellation", map[string]any{"tasks": []any{}, "cancellations": cancellations[:1]}},
	} {
		wantStatus(t, invalid.name, rig.putPlan(t, plan, invalid.body), http.StatusBadRequest)
	}
	if selected, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue); err != nil || selected == nil || selected.ID != prior ||
		len(planEventsOf(t, rig.database, rig.issue)) != eventsBefore {
		t.Fatalf("refused amendments changed the selected plan or wrote an event: %+v, %v", selected, err)
	}
	input := map[string]any{"tasks": []any{}, "cancellations": cancellations}
	first := wantStatus(t, "select the explicit empty plan", rig.putPlan(t, plan, input), http.StatusOK)
	if record := decodeBody[model.PlanRecord](t, first); record.ID != plan || record.Tasks == nil || len(record.Tasks) != 0 {
		t.Fatalf("cancel-all returned %+v, want plan %s with an empty tasks array", record, plan)
	}
	if replay := wantStatus(t, "repeat the cancellation", rig.putPlan(t, plan, input), http.StatusOK); replay.Body.String() != first.Body.String() {
		t.Fatalf("cancellation replay = %s, want the original %s", replay.Body, first.Body)
	}
	if after := len(planEventsOf(t, rig.database, rig.issue)); after != eventsBefore+1 {
		t.Fatalf("cancel-all and replay wrote %d plan events, want one", after-eventsBefore)
	}
	selected, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue)
	if err != nil || !selected.TaskForm() || selected.ID != plan || selected.Tasks == nil || len(selected.Tasks) != 0 {
		t.Fatalf("stored selection = %+v (%v), want native plan %s with an empty tasks array", selected, err, plan)
	}
	route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.issue + "/workflow"}}
	snapshot := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected workflow",
		rig.serve(rig.request(t, route, tourRequest{As: rig.daemon}, "")), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != plan || snapshot.Plan.Tasks == nil || len(snapshot.Plan.Tasks) != 0 {
		t.Fatalf("workflow has plan %+v, want plan %s with an empty tasks array", snapshot.Plan, plan)
	}
	for _, cancellation := range cancellations {
		slot := taskSlotIn(t, *snapshot.TaskWorkflow, cancellation.Task)
		if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != cancellation.Reason || slot.Ready || slot.LaunchReady {
			t.Fatalf("task %s = %+v, want a cancelled slot with its original reason and no work ready", cancellation.Task, slot)
		}
	}
	if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].Task != "delivered" || len(snapshot.PullRequests) != 1 ||
		snapshot.PullRequests[0].Number != 70 || !snapshot.PullRequests[0].Protected {
		t.Fatalf("cancel-all changed prior delivery or added work: attempts %+v, pull requests %+v", snapshot.Attempts, snapshot.PullRequests)
	}
}
