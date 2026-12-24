package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestVerifiedCloseRefusesAnEmptyDeliverySet(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			testEmptyCloseRefusal(t, mode)
		})
	}
}

func testEmptyCloseRefusal(t *testing.T, mode string) {
	t.Helper()
	rig, caller, key, revision := newWorkLedgerRig(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set mode=$2 where key=$1`, key, mode); err != nil {
		t.Fatal(err)
	}
	body := workLedgerBody(revision)
	body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key}}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Answer != "refused" || answer.Reason == nil || *answer.Reason != "close_basis_unmet" {
		t.Fatalf("close without delivery = HTTP %d %s; want a durable close_basis_unmet answer", response.Code, response.Body)
	}
	var status string
	if err := rig.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, key).Scan(&status); err != nil || status == "done" {
		t.Fatalf("refused close changed the issue's status to %q: %v", status, err)
	}
	var architectNull, engineNull bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (payload->'payload'->'verification_version') = 'null'::jsonb,
		       (engine_payload->'payload'->'verification_version') = 'null'::jsonb
		from events where issue_key=$1 and type='issue.close_basis'`, key).Scan(&architectNull, &engineNull); err != nil || !architectNull || !engineNull {
		t.Fatalf("unapproved close basis must publish null verification_version to both readers: %t, %t, %v", architectNull, engineNull, err)
	}
}

func TestCloseBasisNamesBothPendingCheckAndOpenMergerRequest(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md",
		":::check{#files when=\"after_merge\"}\nThe delivered files are present on main.\n:::\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	ctx := t.Context()
	request := uuid.NewString()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`insert into work_records(issue_key,record_revision) values ($1,1)`, []any{key}},
		{`insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
		  values ($1,1,$2,'repository','[{"repo":"acme/repo","number":17,"task_id":"ship","carrier_issue":""}]')`,
			[]any{key, verification.Version.Number}},
		{`insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
		  values ($1,'acme/repo',17,'ship','merged',$2,'infra-x/branch',false)`, []any{key, commit}},
		{`insert into work_session_requests(request_id,issue_key,task_id,role,state)
		  values ($1,$2,'ship','merger','running')`, []any{request, key}},
	} {
		if _, err := rig.database.Pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	close := func() engineevent.EngineHTTPAnswer {
		t.Helper()
		body := workLedgerBody(revision)
		body["expected_record_revision"] = 1
		body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key}}
		response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Answer == "" {
			t.Fatalf("verified close = HTTP %d %s", response.Code, response.Body)
		}
		return answer
	}
	assertUnmet := func(answer engineevent.EngineHTTPAnswer, expected ...string) {
		t.Helper()
		var result engineevent.EngineRequestCloseBasisUnmetResult
		if answer.Reason == nil || *answer.Reason != "close_basis_unmet" ||
			json.Unmarshal(answer.Result, &result) != nil || len(result.Unmet) != len(expected) {
			t.Fatalf("want %v; close answered %+v, result = %s", expected, answer, answer.Result)
		}
		for i, rule := range expected {
			if result.Unmet[i].Condition != rule {
				t.Fatalf("unmet = %+v; want %v", result.Unmet, expected)
			}
		}
	}
	assertUnmet(close(), "delivery", "request", "after_merge")
	if _, err := rig.database.Pool.Exec(ctx, `update work_pr_finalized set base_ref='main', protected_base=true where issue_key=$1`, key); err != nil {
		t.Fatal(err)
	}
	assertUnmet(close(), "request", "after_merge")
	if _, err := rig.database.Pool.Exec(ctx, `update work_session_requests set state='reported' where request_id=$1`, request); err != nil {
		t.Fatal(err)
	}
	assertUnmet(close(), "after_merge")
	record := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]string{
		"check": "files", "verdict": "pass", "commit": commit, "observed": "Delivered files were present.",
	}, "alice")
	requireTaken(t, "record the after-merge check", record, http.StatusCreated)
	if _, err := rig.database.Pool.Exec(ctx, `update work_session_requests set state='running' where request_id=$1`, request); err != nil {
		t.Fatal(err)
	}
	assertUnmet(close(), "request")
	if _, err := rig.database.Pool.Exec(ctx, `update work_session_requests set state='reported' where request_id=$1`, request); err != nil {
		t.Fatal(err)
	}
	if answer := close(); answer.Answer != "committed" {
		t.Fatalf("fulfilled close basis: %+v; result %s", answer, answer.Result)
	}
}

func TestManagingParentNeedsAReasonToCancelInsteadOfVerifyingChild(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	child := createdIssue(t, "create child under the managing parent",
		createIssueUnder(t, rig.handler, "WORK", "Unfinished child", parent, nil)).Key
	post := func(holder, result string, reason *string) engineevent.EngineHTTPAnswer {
		t.Helper()
		body := workLedgerBody(revision)
		body["actions"] = []engineevent.EngineCloseAction{{
			ActionID: uuid.NewString(), Kind: "close", Result: result, TargetIssue: child, Reason: reason,
		}}
		response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", holder, body))
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Answer == "" {
			t.Fatalf("close result: HTTP %d %s", response.Code, response.Body)
		}
		return answer
	}
	checkRefused := func(answer engineevent.EngineHTTPAnswer, reason string) {
		t.Helper()
		if answer.Answer != "refused" || answer.Reason == nil || *answer.Reason != reason {
			t.Fatalf("close result %+v; want refusal %s", answer, reason)
		}
	}
	reason := "The parent will do this work instead."
	checkRefused(post("worker", "cancelled", &reason), "writer_not_permitted")
	checkRefused(post("architect", "verified", nil), "close_basis_unmet")
	checkRefused(post("architect", "cancelled", nil), "writer_not_permitted")
	var lastSeq int
	if err := rig.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key=$1`, child).Scan(&lastSeq); err != nil {
		t.Fatal(err)
	}
	answer := post("architect", "cancelled", &reason)
	var decision engineevent.EngineRequestWorkDecisionResult
	if answer.Answer != "committed" || json.Unmarshal(answer.Result, &decision) != nil || decision.DecisionID == "" {
		t.Fatalf("the managing parent's cancellation did not commit: %+v", answer)
	}
	history := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", child, lastSeq), nil, "alice")
	requireTaken(t, "read the child's ordinary close history", history, http.StatusOK)
	legacy := decodeBody[[]struct {
		Seq  int    `json:"seq"`
		Type string `json:"type"`
	}](t, history)
	if len(legacy) != 1 || legacy[0].Type != "issue.closed" || legacy[0].Seq != lastSeq+1 {
		t.Errorf("ordinary close history after %d: %+v; want just issue.closed at %d", lastSeq, legacy, lastSeq+1)
	}
	var status, recordedReason string
	var fact engineevent.IssueStatusChangedEngine
	if err := rig.database.Pool.QueryRow(t.Context(), `select status,
		(select engine_payload from events where engine_issue_key=$1 and type='issue.status_changed'),
		(select payload->'actions'->0->>'reason' from work_decisions where decision_id=$2)
		from issues where key=$1`, child, decision.DecisionID).Scan(&status, &fact, &recordedReason); err != nil {
		t.Fatal(err)
	}
	if status != "done" || recordedReason != reason {
		t.Errorf("child cancellation returned status=%q reason=%q; want done and %q", status, recordedReason, reason)
	}
	if fact.IssueKey != child || fact.Revision != int64(lastSeq+1) ||
		fact.Payload.Reason != "cancelled_by_parent" || fact.Payload.WriterKind != "architect" ||
		fact.Payload.RequestID == nil || *fact.Payload.RequestID != decision.DecisionID {
		t.Errorf("close fact = %+v; want the child, revision %d, and architect cancellation %s", fact, lastSeq+1, decision.DecisionID)
	}
}
