package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestCancelledCloseReportsOnlyOpenChildren(t *testing.T) {
	t.Parallel()
	rig, caller, root, revision := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"WORK"}})
	child := createdIssue(t, "create the child", createIssueUnder(t, rig.handler, "WORK", "Child", root, nil)).Key
	grandchild := createdIssue(t, "create the grandchild", createIssueUnder(t, rig.handler, "WORK", "Grandchild", child, nil)).Key
	send := func() *httptest.ResponseRecorder {
		body := workLedgerBody(revision)
		body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: child, Reason: new("Cancel the branch.")}}
		return rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+root+"/work-record/decisions", "architect", body))
	}
	reply := send()
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, reply)
	var result engineevent.EngineRequestCloseBasisUnmetResult
	if answer.Reason == nil || *answer.Reason != "close_basis_unmet" || json.Unmarshal(answer.Result, &result) != nil ||
		len(result.Unmet) != 1 || result.Unmet[0].Condition != "open_child" || result.Unmet[0].Ref != grandchild {
		t.Errorf("cancellation should name only its open grandchild: %s", reply.Body)
	}
	var full bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select not holds
		and unmet @> $2::jsonb and unmet @> $3::jsonb from issue_close_basis where issue_key=$1`,
		child, `[{"condition":"delivery_set"}]`, `[{"condition":"open_child"}]`).Scan(&full); err != nil || !full {
		t.Fatalf("full cancellation basis not stored: %t (%v)", full, err)
	}
	setIssueStatus(t, rig.handler, grandchild, "done")
	requireTaken(t, "the cancellation succeeds after the last child closes", send(), http.StatusOK)
}

func TestParentBasisTracksTheChildLifecycle(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"WORK"}})
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", "The protected merge delivers the work.\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	seedReviewCloseDelivery(t, rig, parent, verification.Version.Number)
	child := createdIssue(t, "create the child", createIssueUnder(t, rig.handler, "WORK", "Child", parent, nil)).Key
	check := func(step string, want bool) {
		t.Helper()
		var got bool
		err := rig.database.Pool.QueryRow(t.Context(), `select holds from issue_close_basis where issue_key=$1`, parent).Scan(&got)
		if err != nil || got != want {
			t.Errorf("%s: parent's holds = %t (%v); want %t", step, got, err, want)
		}
	}
	check("create", false)
	setIssueStatus(t, rig.handler, child, "done")
	check("close", true)
	setIssueStatus(t, rig.handler, child, "todo")
	check("reopen", false)
	requireTaken(t, "remove the parent", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": nil}, "alice"), http.StatusOK)
	check("reparent", true)

	if _, err := rig.database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,visibility)
		values ('PRIV','Private','alice','private')`); err != nil {
		t.Fatal(err)
	}
	const hidden = "PRIV-1"
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
		values ($1,'PRIV',1,'Private child',$2,'{"kind":"user","id":"alice"}','U')`, hidden, parent); err != nil {
		t.Fatal(err)
	}
	body := workLedgerBody(revision)
	body["expected_record_revision"] = 1
	body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: parent}}
	reply := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body))
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, reply)
	var result engineevent.EngineRequestCloseBasisUnmetResult
	if answer.Reason == nil || *answer.Reason != "close_basis_unmet" || json.Unmarshal(answer.Result, &result) != nil ||
		len(result.Unmet) != 1 || result.Unmet[0].Condition != "open_child" || result.Unmet[0].Ref != "hidden" {
		t.Fatalf("private child must block the close without naming either issue: %s", reply.Body)
	}
	var stored []engineevent.EngineCloseCondition
	if err := rig.database.Pool.QueryRow(t.Context(), `select unmet from issue_close_basis where issue_key=$1`, parent).Scan(&stored); err != nil ||
		len(stored) != 1 || stored[0].Condition != "open_child" || stored[0].Ref != "hidden" {
		t.Fatalf("private child leaked into persisted close basis: %+v (%v)", stored, err)
	}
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

func TestProjectlessCustodianCannotCancelOrSettleAnUnseenChild(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{"private", "public"} {
		t.Run(visibility, func(t *testing.T) {
			t.Parallel()
			rig, caller, parent, revision := newWorkLedgerRigOn(t, testServerOptions{documentClock: clocktest.Held()})
			token := liveJobPublicToken(caller.jkt)
			token.Session = "architect"
			rig.broker.Says("public-architect", token)
			createTestProject(t, rig.handler, "OTHER")
			child := createdIssue(t, "create the cross-project child",
				createIssueUnder(t, rig.handler, "OTHER", "Child", parent, nil)).Key
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+child, "decision.md", closeDecision).Artifact.ID
			if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility=$1 where key='OTHER'`, visibility); err != nil {
				t.Fatal(err)
			}
			read := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/issues/"+child, "public-architect", nil))
			wantRead, wantClose := http.StatusOK, http.StatusOK
			if visibility == "private" {
				wantRead, wantClose = http.StatusNotFound, http.StatusForbidden
			}
			requireTaken(t, "check the public token's view of the child", read, wantRead)
			body := workLedgerBody(revision)
			body["actions"] = []engineevent.EngineCloseAction{{
				ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: child,
				Reason: new("The parent takes the work."),
			}}
			response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "public-architect", body))
			var closed bool
			var askState string
			err := rig.database.Pool.QueryRow(t.Context(), `select status='done',
				coalesce((select state::text from asks where issue_key=$1 and block_artifact_id=$2 and block_id='close-decision'),'')
				from issues where key=$1`, child, document).Scan(&closed, &askState)
			if err != nil || closed != (visibility == "public") ||
				(visibility == "public" && askState != "resolved") || (visibility == "private" && askState != "") {
				t.Errorf("%s child: closed=%t, ask state=%q, error=%v", visibility, closed, askState, err)
			}
			requireTaken(t, "cancel the child only when the credential sees it", response, wantClose)
		})
	}
}
