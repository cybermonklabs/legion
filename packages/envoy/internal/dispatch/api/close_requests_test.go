package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into issue_engine_state (issue_key, mode)
		values ($1, $2) on conflict (issue_key) do update set mode=excluded.mode`, key, mode); err != nil {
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
		select (e.payload->'payload'->'verification_version') = 'null'::jsonb,
		       (p.payload->'payload'->'verification_version') = 'null'::jsonb
		from events e join engine_events p on p.owner_event_id=e.id
		where e.issue_key=$1 and e.type='issue.close_basis'`, key).Scan(&architectNull, &engineNull); err != nil || !architectNull || !engineNull {
		t.Fatalf("unapproved close basis must publish null verification_version to both readers: %t, %t, %v", architectNull, engineNull, err)
	}
}

func TestRefusedClosePublishesBasisWithoutRolledBackSessionRequest(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", "The protected merge delivers the work.\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	seedReviewCloseDelivery(t, rig, key, verification.Version.Number)
	body := workLedgerBody(revision)
	body["expected_record_revision"] = 1
	body["actions"] = []any{
		map[string]any{
			"action_id": uuid.NewString(), "kind": "session_request", "task_id": "implementation",
			"role": "implementer", "model": nil, "work_label": "Build", "agent_key": nil,
			"brief": "Start another task.", "inputs": []string{},
			"checkout": map[string]any{"repo": "test/example", "ref": "main", "commit": nil, "base": nil, "copy_key": "shared", "pod_key": "isolated"},
		},
		engineevent.EngineCloseAction{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key},
	}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
	requireTaken(t, "close is refused by the attempted session request", response, http.StatusConflict)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, response)
	var result engineevent.EngineRequestCloseBasisUnmetResult
	if answer.Answer != "refused" || answer.Reason == nil || *answer.Reason != "close_basis_unmet" ||
		json.Unmarshal(answer.Result, &result) != nil || len(result.Unmet) != 1 || result.Unmet[0].Condition != "request" {
		t.Fatalf("refusal did not report the request that blocked the attempt: %s", response.Body)
	}
	var requestExists, storedHolds, factHolds bool
	var storedUnmet, factUnmet []engineevent.EngineCloseCondition
	var storedRevision int64
	err := rig.database.Pool.QueryRow(t.Context(), `select
		exists(select from work_session_requests where request_id=$2),
		b.holds, b.work_record_revision, b.unmet, (e.payload->'payload'->>'holds')::boolean, e.payload->'payload'->'unmet'
		from issue_close_basis b join lateral (
			select payload from events where issue_key=b.issue_key and type='issue.close_basis' order by seq desc limit 1
		) e on true where b.issue_key=$1`, key, result.Unmet[0].Ref).
		Scan(&requestExists, &storedHolds, &storedRevision, &storedUnmet, &factHolds, &factUnmet)
	if err != nil || requestExists || !storedHolds || storedRevision != 1 || len(storedUnmet) != 0 || !factHolds || len(factUnmet) != 0 {
		t.Fatalf("the request exists=%t; stored basis holds=%t, revision=%d, unmet=%v; persisted fact holds=%t, unmet=%v; error=%v",
			requestExists, storedHolds, storedRevision, storedUnmet, factHolds, factUnmet, err)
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
	first := close()
	assertUnmet(first, "delivery", "request", "after_merge")
	var event json.RawMessage
	if err := rig.database.Pool.QueryRow(ctx, `select payload from events where issue_key=$1 and type='issue.close_basis' order by seq desc limit 1`, key).Scan(&event); err != nil {
		t.Fatal(err)
	}
	var schema any
	if err := json.Unmarshal([]byte(engineevent.EventJSONSchema), &schema); err != nil {
		t.Fatal(err)
	}
	const schemaURL = "https://dispatch.example/engine-events.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource(schemaURL, schema); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct {
		definition string
		payload    []byte
	}{
		{"EngineRequestAnswerPayload", body},
		{"issue.close_basis.architect", event},
	} {
		validator, err := compiler.Compile(schemaURL + "#/$defs/" + probe.definition)
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := json.Unmarshal(probe.payload, &value); err != nil {
			t.Fatal(err)
		}
		if err := validator.Validate(value); err != nil {
			t.Errorf("%s rejects producer output: %v\n%s", probe.definition, err, probe.payload)
		}
	}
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
	var holds bool
	if err := rig.database.Pool.QueryRow(ctx, `select holds from issue_close_basis where issue_key=$1`, key).Scan(&holds); err != nil || !holds {
		t.Errorf("the check result did not refresh close basis: holds=%t (%v)", holds, err)
	}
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
		if result == "cancelled" && reason == nil {
			requireTaken(t, "cancellation without a reason is outside the contract", response, http.StatusBadRequest)
			return engineevent.EngineHTTPAnswer{}
		}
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
	post("architect", "cancelled", nil)
	if answer := post("architect", "cancelled", &reason); answer.Answer != "committed" {
		t.Fatalf("the managing parent's cancellation did not commit: %+v", answer)
	}
	var status, disposition, recordedReason string
	if err := rig.database.Pool.QueryRow(t.Context(), `select status,
		(select payload->'payload'->>'reason' from engine_events where issue_key=$1 and owner_event_id is null and type='issue.status_changed' order by event_seq desc limit 1),
		(select payload->'actions'->0->>'reason' from work_decisions where issue_key=$2)
		from issues where key=$1`, child, parent).Scan(&status, &disposition, &recordedReason); err != nil ||
		status != "done" || disposition != "cancelled_by_parent" || recordedReason != reason {
		t.Fatalf("child cancellation returned status=%q disposition=%q reason=%q: %v", status, disposition, recordedReason, err)
	}
}

func TestManagingParentCannotCancelAChildInAnUnlistedPrivateProject(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	createTestProject(t, rig.handler, "OTHER")
	child := createdIssue(t, "create child in the other project",
		createIssueUnder(t, rig.handler, "OTHER", "Child across projects", parent, nil)).Key
	run := func(expected int) *httptest.ResponseRecorder {
		t.Helper()
		body := workLedgerBody(revision)
		body["actions"] = []engineevent.EngineCloseAction{{
			ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: child,
			Reason: new("The parent takes the work."),
		}}
		answer := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body))
		requireTaken(t, "managing parent writes against the child's scope", answer, expected)
		return answer
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility='private' where key='OTHER'`); err != nil {
		t.Fatal(err)
	}
	if denied := run(http.StatusForbidden); !strings.Contains(denied.Body.String(), "PROJECT_SCOPE") {
		t.Fatalf("cross-project close did not get the project scope refusal: %s", denied.Body)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility='public' where key='OTHER'`); err != nil {
		t.Fatal(err)
	}
	run(http.StatusOK)
}

func TestEngineCloseTakesCrossProjectCursorsInKeyOrder(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	createTestProject(t, rig.handler, "OTHER")
	higher := createdIssue(t, "create the local child",
		createIssueUnder(t, rig.handler, "WORK", "Local child", parent, nil)).Key
	lower := createdIssue(t, "create the other child",
		createIssueUnder(t, rig.handler, "OTHER", "Other child", parent, nil)).Key
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `insert into project_event_seq (project,last) values ('WORK',0),('OTHER',0) on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var cursor int64
	if err := holder.QueryRow(ctx, `select last from project_event_seq where project='OTHER' for update`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	body := workLedgerBody(revision)
	actions := make([]engineevent.EngineCloseAction, 0, 2)
	for _, target := range []string{higher, lower} {
		actions = append(actions, engineevent.EngineCloseAction{ActionID: uuid.NewString(), Kind: "close",
			Result: "cancelled", TargetIssue: target, Reason: new("The parent takes the work.")})
	}
	body["actions"] = actions
	request := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.serve(request) }()
	joined := false
	defer func() {
		_ = holder.Rollback(ctx)
		if !joined {
			testwait.Receive(t, "close finishes after cursor release", done)
		}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if err := holder.QueryRow(ctx, `select last from project_event_seq where project='WORK' for update nowait`).Scan(&cursor); err != nil {
		t.Fatalf("close took WORK before it could take OTHER: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	received := testwait.Receive(t, "close both children", done)
	joined = true
	requireTaken(t, "cancel both children", received, http.StatusOK)
}

func TestEngineCloseWaitsForDependencyLockOnlyForListedTargetOrAncestor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, ancestor, child string
		wait                  bool
	}{
		{name: "unlisted branch", child: "WORK"},
		{name: "listed target", child: "OTHER", wait: true},
		{name: "listed ancestor", ancestor: "OTHER", child: "WORK", wait: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, caller, parent, revision := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"OTHER"}})
			if row.ancestor != "" {
				grandparent := createTestIssue(t, rig.handler, row.ancestor, "Listed ancestor")
				response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"parent": grandparent}, "alice")
				requireTaken(t, "attach parent below the listed ancestor", response, http.StatusOK)
				revision = int64(readIssueDetail(t, rig.handler, parent).LastSeq)
			} else if row.child != "WORK" {
				createTestProject(t, rig.handler, row.child)
			}
			child := createdIssue(t, "create the close target",
				createIssueUnder(t, rig.handler, row.child, "Child", parent, nil)).Key
			ctx := t.Context()
			gate, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if err := lockDeploymentIssueDependencies(ctx, gate); err != nil {
				t.Fatal(err)
			}
			handler, pid := oneConnectionHandler(t, rig.deps)
			body := workLedgerBody(revision)
			body["actions"] = []engineevent.EngineCloseAction{{
				ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: child,
				Reason: new("The parent takes the work."),
			}}
			request := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				done <- response
			}()
			response, finished := storetest.WaitForQueuedBehind(t, gate, pid, done)
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if !finished {
				response = testwait.Receive(t, "close after dependency lock release", done)
			}
			requireTaken(t, "cancel the child", response, http.StatusOK)
			if waited := !finished; waited != row.wait {
				t.Errorf("waited for deployment dependency lock=%t, want %t", waited, row.wait)
			}
		})
	}
}

func TestEngineCloseRechecksAncestorLocksAfterTheParentMoves(t *testing.T) {
	t.Parallel()
	var watched string
	entered, release := make(chan struct{}), make(chan struct{})
	rig, caller, parent, revision := newWorkLedgerRigOn(t, testServerOptions{
		parentStatusRuleProjects: []string{"OTHER"},
		afterIssueLoad: func(_ context.Context, key string) {
			if key == watched {
				close(entered)
				<-release
			}
		},
	})
	ancestor := createTestIssue(t, rig.handler, "OTHER", "Listed ancestor")
	watched = createdIssue(t, "create the target under an unlisted root",
		createIssueUnder(t, rig.handler, "WORK", "Child", parent, nil)).Key
	ctx := t.Context()
	move, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer move.Rollback(ctx)
	if err := lockDeploymentIssueDependencies(ctx, move); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(ctx, move, store.IssueOwner(ancestor), store.IssueOwner(parent)); err != nil {
		t.Fatal(err)
	}
	body := workLedgerBody(revision)
	body["actions"] = []engineevent.EngineCloseAction{{
		ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: watched,
		Reason: new("The parent takes the work."),
	}}
	request := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.serve(request) }()
	defer func() {
		_ = move.Rollback(ctx)
		close(release)
		requireTaken(t, "cancel the target after its parent moves", testwait.Receive(t, "close after reparenting", done), http.StatusOK)
	}()
	storetest.WaitForLockWaiters(t, move, 1)
	if _, err := move.Exec(ctx, `update issues set parent_key=$2 where key=$1`, parent, ancestor); err != nil {
		t.Fatal(err)
	}
	if err := move.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "close loads the target under its final locks", entered)
	probe, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback(ctx)
	var deploymentFree bool
	err = probe.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`).Scan(&deploymentFree)
	if err != nil || deploymentFree {
		t.Errorf("the moved chain's deployment dependency lock was free=%t (%v)", deploymentFree, err)
	}
	owners, err := store.TryLockOwners(ctx, probe, store.IssueOwner(ancestor))
	if err != nil || len(owners) != 0 {
		t.Errorf("the close did not hold the new ancestor's owner lock: free=%v (%v)", owners, err)
	}
}
