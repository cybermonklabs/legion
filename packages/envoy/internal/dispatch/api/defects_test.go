package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func defectRequest(task, sessionRequest *string) engineevent.EngineDefectRequest {
	return engineevent.EngineDefectRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, AuthorityEpoch: new(int64(1)),
		TaskID: task, SessionRequestID: sessionRequest, CheckID: new("smoke"),
		Summary: "The smoke check failed.", EvidenceLink: "https://example.com/results/42",
	}
}

func defectOutcome(t *testing.T, response *httptest.ResponseRecorder) engineevent.EngineRequestDefectResult {
	t.Helper()
	requireWorkEngineStatus(t, response, http.StatusOK)
	var answer engineevent.EngineHTTPAnswer
	var defect engineevent.EngineRequestDefectResult
	if json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.Answer != "committed" ||
		json.Unmarshal(answer.Result, &defect) != nil || !validWorkUUID(defect.DefectID) {
		t.Fatalf("not a committed defect: %s", response.Body)
	}
	return defect
}

func TestEngineDefectHoldsCloseUntilAuthorizedWithdrawal(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	ctx := t.Context()
	path := "/api/v2/issues/" + key
	post := func(path, who string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(caller.presenting(t, http.MethodPost, path, who, body))
	}
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md",
		":::check{#smoke when=\"after_merge\"}\nThe smoke check passes on the delivered commit.\n:::\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_records(issue_key,record_revision) values ($1,1)`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
		values ($1,1,$2,'repository','[{"repo":"acme/repo","number":17,"task_id":"ship","carrier_issue":""}]')`, key, verification.Version.Number); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
		values ($1,'acme/repo',17,'ship','merged',$2,'main',true)`, key, commit); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "record the holding check", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]string{
		"check": "smoke", "verdict": "pass", "commit": commit, "observed": "The delivered commit passed.",
	}, "alice"), http.StatusCreated)
	request := defectRequest(new("ship"), nil)
	first := post(path+"/defects", "architect", request)
	defect := defectOutcome(t, first)
	if defect.ObligationID == nil {
		t.Fatal("the defect has no obligation")
	}
	requireSameWorkAnswer(t, first, post(path+"/defects", "architect", request))
	requireWorkWriterRefused(t, post(path+"/defects", "worker", request))
	var recorded, obligations, withdrawn int
	counts := func(wantOpen, wantWithdrawn int) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(ctx, `select
			(select count(*) from events where issue_key=$1 and type='defect.recorded'),
			(select count(*) from work_obligations where addressed_issue=$1 and kind='defect' and source_id=$2 and state='open'),
			(select count(*) from issue_defects where issue_key=$1 and defect_id=$2::text::uuid and state='withdrawn')`, key, defect.DefectID).
			Scan(&recorded, &obligations, &withdrawn); err != nil || recorded != 1 || obligations != wantOpen || withdrawn != wantWithdrawn {
			t.Fatalf("recorded=%d open obligations=%d withdrawals=%d: %v", recorded, obligations, withdrawn, err)
		}
	}
	counts(1, 0)
	closeIssue := func() *httptest.ResponseRecorder {
		body := workLedgerBody(revision)
		body["expected_record_revision"] = 1
		body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key}}
		return post(path+"/work-record/decisions", "architect", body)
	}
	blocked := closeIssue()
	requireWorkEngineStatus(t, blocked, http.StatusConflict)
	var answer engineevent.EngineHTTPAnswer
	var unmet engineevent.EngineRequestCloseBasisUnmetResult
	if json.Unmarshal(blocked.Body.Bytes(), &answer) != nil || answer.Reason == nil || *answer.Reason != "close_basis_unmet" ||
		json.Unmarshal(answer.Result, &unmet) != nil || len(unmet.Unmet) != 1 || unmet.Unmet[0].Condition != "defect" || unmet.Unmet[0].Ref != defect.DefectID {
		t.Fatalf("close did not identify the sole remaining defect: %s", blocked.Body)
	}
	withdrawal := engineevent.EngineDefectWithdrawRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, AuthorityEpoch: new(int64(1)), Reason: "invalid"}
	withdrawPath := path + "/defects/" + defect.DefectID + "/withdraw"
	requireWorkWriterRefused(t, post(withdrawPath, "worker", withdrawal))
	counts(1, 0)
	removed := post(withdrawPath, "architect", withdrawal)
	requireWorkEngineStatus(t, removed, http.StatusOK)
	requireSameWorkAnswer(t, removed, post(withdrawPath, "architect", withdrawal))
	counts(0, 1)
	requireWorkEngineStatus(t, closeIssue(), http.StatusOK)
}

func TestEnginePostStepRolesReportDefectsUsingTheirProvedAttempt(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"retro", "merger"} {
		t.Run(role, func(t *testing.T) {
			rig, caller, key, revision := newWorkLedgerRig(t)
			rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
			for _, session := range []string{"replacement", "foreign"} {
				token := liveNamedToken(caller.jkt)
				token.Session, token.Projects = session, []string{"WORK"}
				if session == "foreign" {
					token.Projects = []string{"OUTSIDE"}
				}
				rig.broker.Says(session, token)
			}
			path := "/api/v2/issues/" + key
			post := func(route, who string, body any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.serve(caller.presenting(t, http.MethodPost, path+route, who, body))
			}
			decision := workLedgerBody(revision)
			action := func(role string) map[string]any {
				return map[string]any{
					"action_id": uuid.NewString(), "kind": "session_request", "task_id": "ship", "role": role,
					"model": nil, "work_label": "Delivered work", "agent_key": nil,
					"brief": "Review the delivered work.", "inputs": []string{},
					"checkout": map[string]any{"repo": "acme/repo", "ref": "main", "commit": nil, "base": nil, "copy_key": "shared", "pod_key": "isolated"},
				}
			}
			decision["actions"] = []any{action(role), action("implementer")}
			response := post("/work-record/decisions", "architect", decision)
			requireWorkEngineStatus(t, response, http.StatusOK)
			var answer engineevent.EngineHTTPAnswer
			var decided engineevent.EngineRequestWorkDecisionResult
			if json.Unmarshal(response.Body.Bytes(), &answer) != nil || json.Unmarshal(answer.Result, &decided) != nil ||
				len(decided.Actions) != 2 || decided.Actions[0].RequestID == nil || len(decided.StepRequests) != 0 {
				t.Fatalf("the post-step request did not produce one role request and no plan step: %s", response.Body)
			}
			request := decided.Actions[0].RequestID
			current := rig.serve(caller.presenting(t, http.MethodGet, path+"/work-record", "architect", nil))
			requireWorkEngineStatus(t, current, http.StatusOK)
			var record engineevent.EngineWorkRecord
			if json.Unmarshal(current.Body.Bytes(), &record) != nil || len(record.Tasks) != 1 ||
				len(record.Tasks[0].Steps) != 1 || record.Tasks[0].Steps[0].Role != "implementer" ||
				len(record.Tasks[0].OpenRequests) != 2 || len(record.SessionRequests) != 2 {
				t.Fatalf("the %s is an open request, not a planned step: %s", role, current.Body)
			}
			body := defectRequest(new("ship"), request)
			body.AuthorityEpoch = nil
			receipt := func(who, session, attempt, state string) *httptest.ResponseRecorder {
				return post("/session-facts", who, engineevent.EngineSessionFactRequest{
					RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
					RequestIDOfSession: request, SessionAttempt: attempt, SessionID: &session, AgentKey: new("post-step"), Role: role, State: state, Cause: state,
				})
			}
			attempt := uuid.NewString()
			requireWorkEngineStatus(t, receipt("daemon", "replacement", uuid.NewString(), "running"), http.StatusOK)
			requireWorkWriterRefused(t, post("/defects", "replacement", body))
			requireWorkEngineStatus(t, receipt("daemon", "worker", attempt, "starting"), http.StatusOK)
			requireWorkWriterRefused(t, post("/defects", "worker", body))
			requireWorkEngineStatus(t, receipt("daemon", "replacement", attempt, "running"), http.StatusOK)
			requireWorkWriterRefused(t, post("/defects", "replacement", body))
			requireWorkEngineStatus(t, receipt("daemon", "worker", attempt, "running"), http.StatusOK)
			requireWorkEngineStatus(t, post("/defects", "foreign", body), http.StatusNotFound)
			requireWorkWriterRefused(t, post("/defects", "daemon", body))
			first := post("/defects", "worker", body)
			defect := defectOutcome(t, first)
			requireWorkWriterRefused(t, post("/defects", "replacement", body))
			var reporter, task string
			if err := rig.database.Pool.QueryRow(t.Context(), `select reporter->>'session', task_id from issue_defects where defect_id=$1`, defect.DefectID).Scan(&reporter, &task); err != nil || reporter != "worker" || task != "ship" {
				t.Fatalf("defect reporter=%q task=%q: %v", reporter, task, err)
			}
			withdrawPath := "/defects/" + defect.DefectID + "/withdraw"
			withdraw := engineevent.EngineDefectWithdrawRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, Reason: "duplicate"}
			requireWorkWriterRefused(t, post(withdrawPath, "replacement", withdraw))
			requireWorkEngineStatus(t, post(withdrawPath, "worker", withdraw), http.StatusOK)
			next := uuid.NewString()
			requireWorkEngineStatus(t, receipt("daemon", "replacement", next, "starting"), http.StatusOK)
			requireWorkEngineStatus(t, receipt("daemon", "replacement", next, "running"), http.StatusOK)
			body.RequestID = uuid.NewString()
			requireWorkWriterRefused(t, post("/defects", "worker", body))
			defectOutcome(t, post("/defects", "replacement", body))
			report := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
				SessionRequestID: *request, SessionAttempt: &next, Outcome: "done", WorkRound: 1, Summary: "Checked delivered work.",
				Attests: []string{}, FailedTasks: []string{}}
			report.Evidence.PullRequests = []engineevent.EnginePullRequestHead{}
			requireWorkWriterRefused(t, post("/work-record/reports", "worker", report))
			requireWorkEngineStatus(t, post("/work-record/reports", "replacement", report), http.StatusOK)
			var credited string
			if err := rig.database.Pool.QueryRow(t.Context(), `select payload->'author'->>'session' from work_reports where report_id=$1 and state='credited'`, report.RequestID).Scan(&credited); err != nil || credited != "replacement" {
				t.Fatalf("report credited to %q: %v", credited, err)
			}
		})
	}
}

func TestEngineLateCheckDefectAddressesOnlyAnOpenManagingParent(t *testing.T) {
	t.Parallel()
	for _, parentState := range []string{"in_progress", "done", ""} {
		t.Run("parent="+parentState, func(t *testing.T) {
			rig, caller, parent, _ := newWorkLedgerRig(t)
			key := parent
			if parentState != "" {
				key = createdIssue(t, "create child", createIssueUnder(t, rig.handler, "WORK", "Delivered child", parent, nil)).Key
				if _, err := rig.database.Pool.Exec(t.Context(), `update issues set status=$2 where key=$1`, parent, parentState); err != nil {
					t.Fatal(err)
				}
			}
			path := "/api/v1/issues/" + key
			version := uploadDocument(t, rig.handler, path, "verification.md",
				":::check{#deployed when=\"after_merge\"}\nThe delivered change works in production.\n:::\n")
			approveVersion(t, rig.handler, version.Artifact.ID, "alice", version.Version.Number)
			if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_records(issue_key,record_revision) values ($1,1)`, key); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `update issues set status='done', mode='a2', closed_at=now() where key=$1`, key); err != nil {
				t.Fatal(err)
			}
			result := func(verdict string) {
				t.Helper()
				requireTaken(t, "record the late result", dispatchRequest(t, rig.handler, http.MethodPost, path+"/results", map[string]string{
					"check": "deployed", "verdict": verdict, "commit": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"observed": "Recorded production result.",
				}, "alice"), http.StatusCreated)
			}
			result("pass")
			result("fail")
			var defects, addressed, total int
			if err := rig.database.Pool.QueryRow(t.Context(), `select
				(select count(*) from events where type='defect.recorded' and issue_key=$1),
				(select count(*) from work_obligations where kind='defect' and addressed_issue=$2 and subject_issue=$1),
				(select count(*) from work_obligations where kind='defect')`, key, parent).
				Scan(&defects, &addressed, &total); err != nil {
				t.Fatal(err)
			}
			want := 0
			if parentState == "in_progress" {
				want = 1
			}
			if defects != 1 || addressed != want || total != want {
				t.Fatalf("late fail: %d defect events, %d addressed to parent, %d total obligations; want 1, %d, %d", defects, addressed, total, want, want)
			}
			var status string
			if err := rig.database.Pool.QueryRow(t.Context(), `select status from issues where key=$1`, key).Scan(&status); err != nil || status != "done" {
				t.Fatalf("late defect revived %s to %q: %v", key, status, err)
			}
			if parentState == "" {
				requireTaken(t, "person reopens the root", dispatchRequest(t, rig.handler, http.MethodPatch, path, map[string]string{
					"status": "todo",
				}, "alice"), http.StatusOK)
				response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/issues/"+key+"/work-record", "architect", nil))
				requireWorkEngineStatus(t, response, http.StatusOK)
				var record engineevent.EngineWorkRecord
				if json.Unmarshal(response.Body.Bytes(), &record) != nil || len(record.Obligations) != 1 ||
					record.Obligations[0].Kind != "defect" || record.Obligations[0].AddressedIssue != key {
					t.Fatalf("next architect's work record omitted the retained defect: %s", response.Body)
				}
			}
		})
	}
}

func TestPersonCanRecordAndWithdrawAnEngineDefect(t *testing.T) {
	t.Parallel()
	rig, _, key, _ := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key + "/defects"
	defect := defectOutcome(t, dispatchRequest(t, rig.handler, http.MethodPost, path, defectRequest(nil, nil), "alice"))
	removed := dispatchRequest(t, rig.handler, http.MethodPost, path+"/"+defect.DefectID+"/withdraw",
		engineevent.EngineDefectWithdrawRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, Reason: "invalid"}, "alice")
	requireWorkEngineStatus(t, removed, http.StatusOK)
}

func TestAWorkDecisionStillChecksTheRunBeforeTheHolder(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	body := workLedgerBody(revision)
	body["run_epoch"] = 2
	reply := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "worker", body))
	requireWorkEngineStatus(t, reply, http.StatusConflict)
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(reply.Body.Bytes(), &answer); err != nil || answer.Reason == nil || *answer.Reason != "run_epoch_stale" {
		t.Fatalf("work decision changed its refusal order: %s", reply.Body)
	}
}

func TestLegacyDefectImportKeepsExistingEvidenceAndWithdrawals(t *testing.T) {
	t.Parallel()
	rig, caller, key, _ := newWorkLedgerRig(t)
	s := &server{deps: rig.deps}
	type legacyImporter interface {
		importLegacyDefectExport(context.Context, string, io.Reader) error
	}
	importer, ok := any(s).(legacyImporter)
	if !ok {
		t.Fatal("Dispatch cannot import an export containing existing open and withdrawn defects")
	}
	export := `{"source":"legion-daemon","project":"WORK","defects":[
		{"id":1,"issue":"` + key + `","run_epoch":1,"task_id":"ship","check_id":"smoke",
		 "reporter":{"session":"worker","agent_key":"legacy-merger","role":"merger"},"summary":"Pending legacy fault.",
		 "evidence_link":"https://example.com/legacy/1","recorded_at":"2000-01-02T00:00:00Z","state":"open"},
		{"id":2,"issue":"` + key + `","run_epoch":1,"task_id":"ship","check_id":"smoke",
		 "reporter":{"session":"old-retro","agent_key":"legacy-retro","role":"retro"},"summary":"Superseded legacy fault.",
		 "evidence_link":"https://example.com/legacy/2","recorded_at":"2000-01-02T00:00:00Z","state":"withdrawn",
		 "withdrawn_at":"2000-01-03T00:00:00Z","withdraw_reason":"Obsolete."}]}`
	for range 2 {
		if err := importer.importLegacyDefectExport(t.Context(), "WORK", strings.NewReader(export)); err != nil {
			t.Fatal(err)
		}
	}
	var openID, withdrawnBy, reason string
	var obligations, recorded int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select defect_id::text from issue_defects where issue_key=$1 and reporter->>'session'='worker'
		 and task_id='ship' and evidence_link='https://example.com/legacy/1' and state='open'),
		(select reporter->>'session' from issue_defects where issue_key=$1 and state='withdrawn' and evidence_link='https://example.com/legacy/2'),
		(select withdraw_reason from issue_defects where issue_key=$1 and state='withdrawn'),
		(select count(*) from work_obligations where addressed_issue=$1 and kind='defect' and state='open'),
		(select count(*) from issue_defects where issue_key=$1)`, key).
		Scan(&openID, &withdrawnBy, &reason, &obligations, &recorded); err != nil ||
		!validWorkUUID(openID) || withdrawnBy != "old-retro" || reason != "Obsolete." || obligations != 1 || recorded != 2 {
		t.Fatalf("import: open=%q historical reporter=%q reason=%q open obligations=%d rows=%d: %v", openID, withdrawnBy, reason, obligations, recorded, err)
	}
	body := engineevent.EngineDefectWithdrawRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, Reason: "fixed"}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/defects/"+openID+"/withdraw", "worker", body))
	requireWorkEngineStatus(t, response, http.StatusOK)
}

func TestClosedChildDefectReachesParentDuringReviewAndRetro(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"needs_review", "retro"} {
		t.Run(status, func(t *testing.T) {
			rig, _, parent, _ := newWorkLedgerRig(t)
			child := createdIssue(t, "create the managed child", createIssueUnder(t, rig.handler, "WORK", "Completed child", parent, nil)).Key
			if _, err := rig.database.Pool.Exec(t.Context(), `update issues set status=$2 where key=$1`, parent, status); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `update issues set status='done', closed_at=clock_timestamp() where key=$1`, child); err != nil {
				t.Fatal(err)
			}
			defect := defectOutcome(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+child+"/defects", defectRequest(nil, nil), "alice"))
			if defect.ObligationID == nil {
				t.Fatalf("the %s parent did not receive the closed child's defect", status)
			}
			var addressed, subject string
			if err := rig.database.Pool.QueryRow(t.Context(), `select addressed_issue, subject_issue from work_obligations where obligation_id=$1`, *defect.ObligationID).Scan(&addressed, &subject); err != nil || addressed != parent || subject != child {
				t.Fatalf("defect address=%q subject=%q, want %q and %q: %v", addressed, subject, parent, child, err)
			}
		})
	}
}
