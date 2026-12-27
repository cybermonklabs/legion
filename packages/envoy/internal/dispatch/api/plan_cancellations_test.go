package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

// An image that keeps answers in workflow_nodes.plan_cancellation_answers keeps every event its
// cancellation write committed, the plan event and each notice. A retry through either plan route
// answers with the original answer and observes each of those events, also after a later plan
// version is selected; a row that keeps no event_ids, as d4c493a1 wrote, replays its plan event.
// Control: this build's own write, which commits the plan event alone, replays that event alone, so
// the comparison tells one event from several.
func TestTaskPlanCancellationReplaysEveryEventItsWriteCommitted(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			replaysEveryEventItsWriteCommitted(t, version)
		})
	}
}

func replaysEveryEventItsWriteCommitted(t *testing.T, version string) {
	ctx := t.Context()
	rig := newTaskWorkflowRig(t)
	keep := map[string]any{"id": "keep", "role": "implementer"}
	drop := map[string]any{"id": "drop", "role": "implementer"}
	rig.setPlan(t, keep, drop)
	plan := uuid.NewString()
	removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
		"cancellations": []map[string]string{{"task": "drop", "reason": "The work is outside this issue's scope."}}}
	put := func(body map[string]any) *httptest.ResponseRecorder {
		route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + plan}}
		return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body}, ""))
	}
	answerOf := func(response string) map[string]any {
		t.Helper()
		var fields map[string]any
		if err := json.Unmarshal([]byte(response), &fields); err != nil {
			t.Fatalf("decode the plan answer %s: %v", response, err)
		}
		delete(fields, "write_recipients")
		return fields
	}
	replay := func(what string, wantBody string, wantEvents []int64) {
		t.Helper()
		again := wantStatus(t, what, put(removal), http.StatusOK)
		if got, want := answerOf(again.Body.String()), answerOf(wantBody); !reflect.DeepEqual(got, want) {
			t.Errorf("%s answered %v, want the original %v", what, got, want)
		}
		var observed []int64
		if recipients := decodeBody[writeRecipientFields](t, again).Recipients; recipients != nil {
			observed = recipients.EventIDs
		}
		if !slices.Equal(observed, wantEvents) {
			t.Errorf("%s observed events %v, want %v", what, observed, wantEvents)
		}
	}
	first := wantStatus(t, "remove the task with its reason", put(removal), http.StatusOK).Body.String()
	var planVersion, planEvent int64
	var body, record []byte
	if err := rig.database.Pool.QueryRow(ctx, `select plan_version, request_body, answer, event_id
		from workflow_plan_cancellation_answers where plan_id = $1`, plan).Scan(&planVersion, &body, &record, &planEvent); err != nil {
		t.Fatalf("read the accepted cancellation: %v", err)
	}
	replay("replay this build's own cancellation", first, []int64{planEvent})

	rekeep := func(what string, statements ...func(pgx.Tx) error) {
		t.Helper()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `delete from workflow_plan_cancellation_answers where plan_id = $1`, plan); err != nil {
			t.Fatalf("clear the row before %s: %v", what, err)
		}
		for _, statement := range statements {
			if err := statement(tx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rekeep("keep the cancellation as d4c493a1's table writer keeps one", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id)
			values ($1, $2, $3, $4, $5)`, plan, planVersion, body, record, planEvent)
		return err
	})
	replay("replay the cancellation a row with no event_ids keeps", first, []int64{planEvent})

	var notice int64
	if err := rig.database.Pool.QueryRow(ctx, `select max(id) from events where issue_key = $1 and id < $2`, rig.issue.Key, planEvent).Scan(&notice); err != nil {
		t.Fatalf("read an earlier event of the issue: %v", err)
	}
	rekeep("keep the cancellation as a column writer keeps one with a notice", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update workflow_nodes
			set plan_cancellation_answers = plan_cancellation_answers ||
			    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb,
			        'event_id', $5::bigint, 'event_ids', to_jsonb($6::bigint[])))
			where kind = 'plan' and id = $1`, plan, planVersion, body, record, planEvent, []int64{planEvent, notice})
		return err
	})
	replay("replay the cancellation the column writer kept", first, []int64{planEvent, notice})
	document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", ":::plan_task{#keep}\nKeep the work.\n:::\n")
	wantStatus(t, "select a new document version under the same plan id", put(map[string]any{
		"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep},
	}), http.StatusOK)
	replay("replay the cancellation after a later plan version", first, []int64{planEvent, notice})
}
