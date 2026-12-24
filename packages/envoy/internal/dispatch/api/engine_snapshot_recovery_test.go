package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestALateCommittingLowIDIsAfterTheWatermark(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	older := rig.issue(t, project, "Earlier event ID", nil)
	newer := rig.issue(t, project, "First committed event", nil)
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var low int64
	if err := tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events','id'))`).Scan(&low); err != nil {
		t.Fatal(err)
	}
	change := rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+newer.Key, map[string]any{"status": "todo"})
	requireWorkEngineStatus(t, change, http.StatusOK)
	path := "/api/v2/engine/snapshot?project=" + project
	rig.saySession("worker", project, "worker-session")
	for _, caller := range []string{"missing", "worker", "daemon-" + otherControllerProject} {
		refused := rig.send(t, caller, http.MethodGet, path, nil)
		if refused.Code != http.StatusForbidden && refused.Code != http.StatusUnauthorized {
			t.Fatalf("%s read the project snapshot: HTTP %d: %s", caller, refused.Code, refused.Body)
		}
	}
	snapshot := rig.send(t, "daemon-"+project, http.MethodGet, path, nil)
	requireWorkEngineStatus(t, snapshot, http.StatusOK)
	view := decodeBody[engineevent.EngineSnapshot](t, snapshot)
	if view.Project != project || view.Watermark != 1 || len(view.Issues) != 2 ||
		view.Obligations == nil || view.SessionRequests == nil || view.Plans == nil || view.ArchitectAuthority == nil {
		t.Fatalf("snapshot did not describe the first commit: %s", snapshot.Body)
	}
	if _, err := tx.Exec(ctx, `insert into events (id, issue_key, seq, type, actor, payload, engine_payload, notify)
		overriding system value values ($1,$2,$3,'issue.labels_changed','{"kind":"user","id":"alice"}',
		'{"legion":true,"labels":["legion"]}', '{"run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}',false)`,
		low, older.Key, older.LastSeq+1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	page := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after="+strconv.FormatInt(view.Watermark, 10), nil)
	requireWorkEngineStatus(t, page, http.StatusOK)
	result := decodeBody[struct {
		Events    []engineevent.IssueLabelsChangedEngine `json:"events"`
		NextAfter int64                                  `json:"next_after"`
	}](t, page)
	if len(result.Events) != 1 || result.Events[0].IssueKey != older.Key || result.Events[0].EventSeq != 2 ||
		result.Events[0].EventID != "dispatch-"+strconv.FormatInt(low, 10) || result.NextAfter != 2 {
		t.Fatalf("late commit was skipped or replayed twice: %s", page.Body)
	}
}

func TestCurrentArchitectAuthorityAndRequestDigestAreFenced(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	rig.broker.Says("foreign-daemon", liveDaemonTokenOf(caller.jkt, "OTHER"))
	path := "/api/v2/issues/" + key
	authority := engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: revision, AuthorityEpoch: 2, SessionAttempt: uuid.NewString()}
	postAuthority := func(token string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/architect-authority", token, authority))
	}
	for _, token := range []string{"worker", "foreign-daemon"} {
		refused := postAuthority(token)
		if refused.Code != http.StatusForbidden && refused.Code != http.StatusNotFound {
			t.Fatalf("%s wrote architect authority: HTTP %d: %s", token, refused.Code, refused.Body)
		}
	}
	unproven := dispatchRequest(t, rig.handler, http.MethodPost, path+"/architect-authority", authority, "alice")
	requireWorkEngineStatus(t, unproven, http.StatusForbidden)
	accepted := postAuthority("daemon")
	requireWorkEngineStatus(t, accepted, http.StatusOK)
	requireSameWorkAnswer(t, accepted, postAuthority("daemon"))
	var answers int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
		where issue_key=$1 and type='request.answered' and engine_payload->'payload'->>'request_id'=$2
		and engine_payload->'payload'->>'request_kind'='architect_authority'
		and engine_payload->'payload'->>'answer'='committed'`, key, authority.RequestID).Scan(&answers); err != nil || answers != 1 {
		t.Fatalf("engine journal has %d committed answers for %s, want one after replay (%v)", answers, authority.RequestID, err)
	}
	post := func(body map[string]any) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", body))
	}
	assertRefused := func(response *httptest.ResponseRecorder, expected string) {
		t.Helper()
		requireWorkEngineStatus(t, response, http.StatusConflict)
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Reason == nil || *answer.Reason != expected {
			t.Fatalf("wanted %s, got %s", expected, response.Body)
		}
	}
	old := workLedgerBody(revision)
	old["authority_epoch"] = 1
	assertRefused(post(old), "authority_stale")
	active := workLedgerBody(revision)
	active["authority_epoch"] = 2
	committed := post(active)
	requireWorkEngineStatus(t, committed, http.StatusOK)
	requireSameWorkAnswer(t, committed, post(active))
	active["expected_record_revision"] = 1
	assertRefused(post(active), "request_id_reused")
}

func TestEngineSnapshotKeepsLaterEligibilityGoalAndPlanSectionsEmpty(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	issue := rig.issue(t, project, "An eligible original plan", nil)
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set labels=array['LEGION'] where key=$1`, issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into delivery_rank_project_revisions (project_key, revision)
		values ($1, 8) on conflict (project_key) do update set revision=excluded.revision`, project); err != nil {
		t.Fatal(err)
	}
	appendFact := func(kind, payload string) {
		t.Helper()
		_, err := rig.database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, engine_payload, notify)
			select key, (select coalesce(max(seq),0)+1 from events where issue_key=key), $2, '{"kind":"system","id":"test"}', $3::jsonb,
				jsonb_build_object('run_epoch',run_epoch,'mode',mode,'mode_epoch',mode_epoch,'payload',$3::jsonb),false
			from issues where key=$1`, issue.Key, kind, payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	goal := uuid.NewString()
	appendFact("issue.eligibility_changed", `{"eligible":true,"eligibility_revision":8}`)
	appendFact("issue.goal_opened", `{"goal_id":"`+goal+`","opened_at":"2026-12-15T12:00:00Z"}`)
	appendFact("work.plan_selected", `{"plan_revision":3,"tasks":[{"task_id":"original","needs":[],"merges":false,"sub_owner":null,"steps":[]}]}`)
	read := func() engineevent.EngineSnapshot {
		t.Helper()
		resp := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/snapshot?project="+project, nil)
		requireWorkEngineStatus(t, resp, http.StatusOK)
		got := decodeBody[engineevent.EngineSnapshot](t, resp)
		if len(got.Issues) != 1 {
			t.Fatalf("missing snapshot issue: %s", resp.Body)
		}
		return got
	}
	got := read()
	if got.Rank.RankRevision != 0 || got.Rank.OrderedKeys == nil || len(got.Rank.OrderedKeys) != 0 {
		t.Fatalf("snapshot included board rank before the admission rank slice: %+v", got.Rank)
	}
	if !got.Issues[0].Legion || got.Issues[0].Eligible || got.Issues[0].EligibilityRevision != 0 ||
		got.Issues[0].GoalID != nil || got.Issues[0].GoalOpenedAt != nil || got.Plans == nil || len(got.Plans) != 0 {
		t.Fatalf("snapshot treated later-slice facts as current data or lost the case-folded label: %+v", got)
	}
}

func TestEngineSnapshotReadsTheStoredModeState(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	issue := rig.issue(t, project, "Default and draining mode states", nil)
	readModeState := func() string {
		t.Helper()
		reply := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/snapshot?project="+project, nil)
		requireWorkEngineStatus(t, reply, http.StatusOK)
		view := decodeBody[engineevent.EngineSnapshot](t, reply)
		if len(view.Issues) != 1 || view.Issues[0].IssueKey != issue.Key {
			t.Fatalf("snapshot did not include exactly %s: %s", issue.Key, reply.Body)
		}
		return view.Issues[0].ModeState
	}
	if got := readModeState(); got != "active" {
		t.Fatalf("new issue mode state = %q, want active", got)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into issue_mode_states (issue_key,mode_state) values ($1,'draining')`, issue.Key); err != nil {
		t.Fatal(err)
	}
	if got := readModeState(); got != "draining" {
		t.Fatalf("snapshot mode state = %q, want the stored draining state", got)
	}
}

func TestEngineSnapshotCarriesOnlyTheCurrentMarkedA1Close(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	daemon := "daemon-" + project
	makeIssue := func(title string) string {
		t.Helper()
		issue := rig.issue(t, project, title, map[string]any{"labels": []string{"legion"}})
		requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+issue.Key,
			map[string]any{"status": "in_progress"}), http.StatusOK)
		return issue.Key
	}
	marked, person, unmarked, earlier := makeIssue("Marked close"), makeIssue("Person close"),
		makeIssue("Unmarked daemon close"), makeIssue("Earlier marked close")
	markClose := func(issue string) string {
		t.Helper()
		id := uuid.NewString()
		reply := rig.send(t, daemon, http.MethodPost, markedStatusWritePath("v2", issue), map[string]any{
			"status": "done", "expected_sequence": issueLastSeq(t, rig.database, issue), "write_id": id,
		})
		requireWorkEngineStatus(t, reply, http.StatusOK)
		return id
	}
	id := markClose(marked)
	markClose(earlier)
	closeAsPerson := func(issue string) {
		t.Helper()
		requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+issue,
			map[string]any{"status": "done"}), http.StatusOK)
	}
	closeAsPerson(person)
	requireWorkEngineStatus(t, rig.send(t, daemon, http.MethodPatch, "/api/v2/issues/"+unmarked,
		map[string]any{"status": "done"}), http.StatusOK)
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+earlier,
		map[string]any{"status": "todo"}), http.StatusOK)
	closeAsPerson(earlier)

	reply := rig.send(t, daemon, http.MethodGet, "/api/v2/engine/snapshot?project="+project, nil)
	requireWorkEngineStatus(t, reply, http.StatusOK)
	view := decodeBody[struct {
		Issues []struct {
			Key     string  `json:"issue_key"`
			Status  string  `json:"status"`
			WriteID *string `json:"a1_close_write_id"`
		} `json:"issues"`
	}](t, reply)
	if len(view.Issues) != 4 {
		t.Fatalf("snapshot includes %d issues, want all four: %s", len(view.Issues), reply.Body)
	}
	for _, issue := range view.Issues {
		if issue.Status != "done" || (issue.Key == marked && (issue.WriteID == nil || *issue.WriteID != id)) ||
			(issue.Key != marked && issue.WriteID != nil) {
			t.Errorf("snapshot of %s answered %+v, want done with only %s carrying %s", issue.Key, issue, marked, id)
		}
	}
}

func TestEngineSnapshotOmitsTheArchitectGrantOfAStoppedRun(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	daemon := "daemon-" + project
	issue := rig.issue(t, project, "Architect grant at a stop", nil)
	issuePath := "/api/v2/issues/" + issue.Key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, issuePath, map[string]any{"status": "in_progress"}), http.StatusOK)
	fact := engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: int64(issueLastSeq(t, rig.database, issue.Key)), AuthorityEpoch: 2, SessionAttempt: uuid.NewString()}
	requireWorkEngineStatus(t, rig.send(t, daemon, http.MethodPost, issuePath+"/architect-authority", fact), http.StatusOK)
	snapshot := func() engineevent.EngineSnapshot {
		t.Helper()
		reply := rig.send(t, daemon, http.MethodGet, "/api/v2/engine/snapshot?project="+project, nil)
		requireWorkEngineStatus(t, reply, http.StatusOK)
		return decodeBody[engineevent.EngineSnapshot](t, reply)
	}
	if view := snapshot(); len(view.ArchitectAuthority) != 1 || view.ArchitectAuthority[0].IssueKey != issue.Key ||
		view.ArchitectAuthority[0].SessionAttempt != fact.SessionAttempt || view.ArchitectAuthority[0].AuthorityEpoch != fact.AuthorityEpoch {
		t.Fatalf("grant missing before stop: %+v", view.ArchitectAuthority)
	}
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, issuePath, map[string]any{"status": "backlog"}), http.StatusOK)
	view := snapshot()
	if len(view.Issues) != 1 || view.Issues[0].RunEpoch != fact.RunEpoch+1 || len(view.ArchitectAuthority) != 0 {
		t.Fatalf("snapshot after stop: issues %+v, active architect grants %+v", view.Issues, view.ArchitectAuthority)
	}
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, issuePath, map[string]any{"status": "todo"}), http.StatusOK)
	fact.RequestID, fact.SessionAttempt = uuid.NewString(), uuid.NewString()
	fact.RunEpoch++
	fact.AuthorityEpoch++
	fact.ExpectedRevision = int64(issueLastSeq(t, rig.database, issue.Key))
	requireWorkEngineStatus(t, rig.send(t, daemon, http.MethodPost, issuePath+"/architect-authority", fact), http.StatusOK)
	if got := snapshot().ArchitectAuthority; len(got) != 1 || got[0].SessionAttempt != fact.SessionAttempt ||
		got[0].AuthorityEpoch != fact.AuthorityEpoch {
		t.Fatalf("snapshot did not replace the retired grant with the new run's grant: %+v", got)
	}
}
