package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

func TestEngineCloseSettlesUnindexedAsksBeforeTheWrite(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"verified", "cancelled"} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			rig, caller, issue, revision := newWorkLedgerRigOn(t, testServerOptions{documentClock: clocktest.Held()})
			target := issue
			body := workLedgerBody(revision)
			action := engineevent.EngineCloseAction{ActionID: uuid.NewString(), Kind: "close", Result: disposition}
			if disposition == "cancelled" {
				target = createdIssue(t, "create the child", createIssueUnder(t, rig.handler, "WORK", "Child", issue, nil)).Key
				action.Reason = new("The parent does the work.")
			} else {
				verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", "The protected merge delivers the work.\n")
				approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
				seedReviewCloseDelivery(t, rig, issue, verification.Version.Number)
				body["expected_record_revision"] = 1
			}
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+target, "decision.md", closeDecision).Artifact.ID
			if id := findBlockAsk(t, rig.handler, target, document, "close-decision"); id != "" {
				t.Fatalf("fixture already settled its ask: %s", id)
			}
			action.TargetIssue = target
			body["actions"] = []engineevent.EngineCloseAction{action}
			response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", "architect", body))
			requireTaken(t, "close the issue with an unindexed ask", response, http.StatusOK)
			var ask string
			if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key=$1 and block_artifact_id=$2 and block_id='close-decision'`, target, document).Scan(&ask); err != nil {
				t.Fatalf("close did not credit the document ask before withdrawing it: %v", err)
			}
			if row := readBlockAsk(t, rig.handler, ask); row.State != "resolved" || row.Resolution == nil {
				t.Fatalf("credited ask was not withdrawn: %+v", row)
			}
		})
	}
}

func seedReviewCloseDelivery(t *testing.T, rig *brokerTokenRig, issue string, version int) {
	t.Helper()
	ctx := t.Context()
	for _, row := range []struct {
		q    string
		args []any
	}{
		{`insert into work_records(issue_key,record_revision) values ($1,1)`, []any{issue}},
		{`insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests) values ($1,1,$2,'repository','[{"repo":"acme/widgets","number":31,"task_id":"ship","carrier_issue":"WORK-1"}]')`, []any{issue, version}},
		{`insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base) values ($1,'acme/widgets',31,'ship','merged','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','main',true)`, []any{issue}},
	} {
		if _, err := rig.database.Pool.Exec(ctx, row.q, row.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEngineClosePersistsEveryOpenChildInItsRefusal(t *testing.T) {
	t.Parallel()
	rig, caller, issue, revision := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"WORK"}})
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", "The protected merge delivers the work.\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	seedReviewCloseDelivery(t, rig, issue, verification.Version.Number)
	first := createdIssue(t, "first open child", createIssueUnder(t, rig.handler, "WORK", "First", issue, nil)).Key
	second := createdIssue(t, "second open child", createIssueUnder(t, rig.handler, "WORK", "Second", issue, nil)).Key
	body := workLedgerBody(revision)
	body["expected_record_revision"] = 1
	body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: issue}}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", "architect", body))
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Reason == nil || *answer.Reason != "close_basis_unmet" {
		t.Fatalf("close with open children: HTTP %d %s", response.Code, response.Body)
	}
	var result engineevent.EngineRequestCloseBasisUnmetResult
	if err := json.Unmarshal(answer.Result, &result); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, item := range result.Unmet {
		got[item.Ref] = item.Condition
	}
	if len(got) != 2 || got[first] != "open_child" || got[second] != "open_child" {
		t.Fatalf("incomplete close conditions: %s", answer.Result)
	}
	var stored bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists(select from engine_requests where request_id=$1 and reason='close_basis_unmet')`, body["request_id"]).Scan(&stored); err != nil || !stored {
		t.Fatalf("refusal not durable: %v (%v)", stored, err)
	}
	for _, child := range []string{first, second} {
		setIssueStatus(t, rig.handler, child, "done")
	}
	body["request_id"] = uuid.NewString()
	requireTaken(t, "the close succeeds when the children are done", rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", "architect", body)), http.StatusOK)
}

func TestInvalidEngineCloseBodyIsRefusedBeforePreflight(t *testing.T) {
	t.Parallel()
	rig, caller, issue, revision := newWorkLedgerRig(t)
	for _, test := range []struct {
		id, result string
		reason     *string
	}{
		{"not-a-uuid", "verified", nil},
		{uuid.NewString(), "cancelled", new(" \t ")},
	} {
		body := workLedgerBody(revision)
		body["request_id"] = test.id
		body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: test.result, TargetIssue: issue, Reason: test.reason}}
		response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", "architect", body))
		requireTaken(t, "refuse invalid close wire data", response, http.StatusBadRequest)
	}
}
