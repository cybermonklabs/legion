package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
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
			before := rig.eventCount(t, rig.issue.Key, model.PlanRecordedEventType)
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
			if after := rig.eventCount(t, rig.issue.Key, model.PlanRecordedEventType); after != before {
				t.Errorf("replays left %d plan events, want the original %d", after, before)
			}
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#keep}\nKeep the work.\n:::\n")
			wantStatus(t, "select a new document version under the same plan id", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep},
			}), http.StatusOK)
			assertReplay()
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
	replay := wantStatus(t, "replay the accepted cancellation", put(input), http.StatusOK)
	if replay.Body.String() != first {
		t.Fatalf("cancellation replay = %s, want original %s", replay.Body.String(), first)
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
		select m.id::text, m.target, g.source_event, e.id,
		       saved.event_id
		from messages m
		join graph_nodes g on g.kind = 'message' and g.id = m.id::text
		join events e on e.type = 'message.created' and e.payload->>'id' = m.id::text
		cross join workflow_plan_cancellation_answers saved
		where saved.plan_id = $1 and saved.plan_version = 0 and m.issue_key is null and strpos(m.body, $2) <> 0
	`, plan, reason).Scan(&messageID, &target, &cause, &noticeEvent, &original); err != nil || original <= 0 || cause != original ||
		target != "session:"+reviewer.Token {
		t.Fatalf("notice = %s to %s, caused by event %d, want reviewer %s and cancellation event %d: %v",
			messageID, target, cause, reviewer.Token, original, err)
	}
	if metadata.Recipients == nil || len(metadata.Recipients.EventIDs) != 2 ||
		metadata.Recipients.EventIDs[0] != original || metadata.Recipients.EventIDs[1] != noticeEvent {
		t.Errorf("cancellation-response-events: got %+v, want plan event %d and notice event %d", metadata.Recipients, original, noticeEvent)
	}
	replayedMetadata := decodeBody[writeRecipientFields](t, replay)
	if replayedMetadata.Recipients == nil || !slices.Equal(replayedMetadata.Recipients.EventIDs, []int64{original, noticeEvent}) {
		t.Errorf("replayed cancellation events: got %+v, want plan event %d and notice event %d", replayedMetadata.Recipients, original, noticeEvent)
	}
	wantRecord := decodeBody[model.PlanRecord](t, firstResponse)
	var legacyRecord model.PlanRecord
	if err := f.database.Pool.QueryRow(t.Context(), `
		select answer from workflow_plan_cancellation_answers where plan_id = $1 and plan_version = 0`,
		plan).Scan(&legacyRecord); err != nil || !reflect.DeepEqual(legacyRecord, wantRecord) {
		t.Fatalf("older reader decoded %+v, want %+v: %v", legacyRecord, wantRecord, err)
	}
	if tag, err := f.database.Pool.Exec(t.Context(), `
		update workflow_plan_cancellation_answers set answer = answer - 'event_ids'
		where plan_id = $1 and plan_version = 0 and answer ? 'event_ids'`, plan); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the stored receipt match the older shape: %v, %v", tag, err)
	}
	legacyReplay := wantStatus(t, "replay a scalar-only cancellation receipt", put(input), http.StatusOK)
	if got := decodeBody[model.PlanRecord](t, legacyReplay); !reflect.DeepEqual(got, wantRecord) {
		t.Errorf("scalar-only replay decoded %+v, want %+v", got, wantRecord)
	}
	legacyMetadata := decodeBody[writeRecipientFields](t, legacyReplay)
	if legacyMetadata.Recipients == nil || !slices.Equal(legacyMetadata.Recipients.EventIDs, []int64{original}) {
		t.Errorf("scalar-only replay events: got %+v, want plan event %d", legacyMetadata.Recipients, original)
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
	eventsBefore := rig.events(t, model.PlanRecordedEventType)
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
		rig.events(t, model.PlanRecordedEventType) != eventsBefore {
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
	if after := rig.events(t, model.PlanRecordedEventType); after != eventsBefore+1 {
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
