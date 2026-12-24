package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func assertEngineClose(t *testing.T, rig *brokerTokenRig, caller *brokerCaller, origin, target string, revision, recordRevision int64, holder, condition, ref string) {
	t.Helper()
	body := workLedgerBody(revision)
	body["expected_record_revision"] = recordRevision
	body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: target}}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+origin+"/work-record/decisions", holder, body))
	if condition == "" {
		requireWorkEngineStatus(t, response, http.StatusOK)
		return
	}
	if condition == "writer_not_permitted" {
		requireWorkWriterRefused(t, response)
		return
	}
	requireWorkEngineStatus(t, response, http.StatusConflict)
	var answer engineevent.EngineHTTPAnswer
	var unmet engineevent.EngineRequestCloseBasisUnmetResult
	if json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.Reason == nil || *answer.Reason != "close_basis_unmet" ||
		json.Unmarshal(answer.Result, &unmet) != nil || len(unmet.Unmet) != 1 || unmet.Unmet[0].Condition != condition || unmet.Unmet[0].Ref != ref {
		t.Fatalf("expected only %s (%s): %s", condition, ref, response.Body)
	}
}

func TestE5DocumentDeliveryUsesOnlyTheNamedCurrentCheck(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v1/issues/" + key
	doc := func(text string) uploadedArtifact {
		return uploadDocument(t, rig.handler, path, "verification.md", ":::check{#document-delivered when=\"before_merge\"}\n"+text+"\n:::\n")
	}
	check := doc("The approved document is reachable at its published address.")
	approveVersion(t, rig.handler, check.Artifact.ID, "alice", check.Version.Number)
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_records(issue_key,record_revision) values ($1,1)`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `alter table work_delivery_sets add column if not exists delivery_check text`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests,delivery_check)
		values ($1,1,$2,'no_repository_change','[]','document-delivered')`, key, check.Version.Number); err != nil {
		t.Fatal(err)
	}
	close := func(why, ref string) { assertEngineClose(t, rig, caller, key, key, revision, 1, "architect", why, ref) }
	result := func(verdict string) {
		t.Helper()
		requireTaken(t, "record the document check result", dispatchRequest(t, rig.handler, http.MethodPost, path+"/results", map[string]string{
			"check": "document-delivered", "verdict": verdict, "commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			"observed": "Opened the published document.", "negative_control": "The previous document lacks the approved correction.",
		}, "alice"), http.StatusCreated)
	}
	close("delivery", "document-delivered")
	result("fail")
	close("delivery", "document-delivered")
	result("pass")
	check = doc("The approved document and its appendix are reachable at their published addresses.")
	approveVersion(t, rig.handler, check.Artifact.ID, "alice", check.Version.Number)
	if _, err := rig.database.Pool.Exec(ctx, `update work_delivery_sets set verification_version=$2 where issue_key=$1`, key, check.Version.Number); err != nil {
		t.Fatal(err)
	}
	close("delivery", "document-delivered")
	result("pass")
	close("", "")
}

func TestE5RepositoryDeliveryRequiresReadableCurrentProtectedReceipts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, outcome, condition string
		protected, stale         bool
	}{
		{name: "unread", outcome: "unread", condition: "delivery"},
		{name: "open", condition: "delivery"},
		{name: "intermediate", outcome: "merged", condition: "delivery"},
		{name: "stale", outcome: "merged", protected: true, stale: true, condition: "delivery_set"},
		{name: "carrier", outcome: "merged", protected: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, caller, key, revision := newWorkLedgerRig(t)
			carrier := createdIssue(t, "create the carrier", createIssueUnder(t, rig.handler, "WORK", "Carrier of work", "", nil)).Key
			verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", "Delivery is proven by the protected carrier.")
			approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
			ctx := t.Context()
			if _, err := rig.database.Pool.Exec(ctx, `insert into work_records(issue_key,record_revision) values ($1,2)`, key); err != nil {
				t.Fatal(err)
			}
			members := []engineevent.EngineDeliveryPullRequest{{Repo: "acme/repo", Number: 17, TaskID: "ship", CarrierIssue: carrier}}
			if _, err := rig.database.Pool.Exec(ctx, `insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests,invalidated_at_revision)
				values ($1,1,$2,'repository',$3,case when $4 then 2 end)`, key, verification.Version.Number, members, row.stale); err != nil {
				t.Fatal(err)
			}
			if row.outcome != "" {
				if _, err := rig.database.Pool.Exec(ctx, `insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
					values ($1,'acme/repo',17,'ship',$2,case when $2='merged' then repeat('a',40) end,case when $3 then 'main' else 'intermediate' end,$3)`, key, row.outcome, row.protected); err != nil {
					t.Fatal(err)
				}
			}
			ref := "acme/repo#17"
			if row.stale {
				ref = key
			}
			assertEngineClose(t, rig, caller, key, key, revision, 2, "architect", row.condition, ref)
		})
	}
}

func TestE5UnrelatedChildGatesCloseOnlyInRolloutProjects(t *testing.T) {
	t.Parallel()
	for _, rollout := range []bool{true, false} {
		name := "outside"
		var projects []string
		if rollout {
			name, projects = "inside", []string{"WORK"}
		}
		t.Run(name, func(t *testing.T) {
			rig, caller, parent, revision := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: projects})
			child := createdIssue(t, "create unrelated child", createIssueUnder(t, rig.handler, "WORK", "Unrelated request", parent, nil)).Key
			verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", "Delivery is the protected pull request.")
			approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
			for _, statement := range []string{
				`insert into work_records(issue_key,record_revision) values ($1,1)`,
				`insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
				values ($1,1,1,'repository','[{"repo":"acme/repo","number":17,"task_id":"ship","carrier_issue":""}]')`,
				`insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
				values ($1,'acme/repo',17,'ship','merged',repeat('a',40),'main',true)`,
			} {
				if _, err := rig.database.Pool.Exec(t.Context(), statement, parent); err != nil {
					t.Fatal(err)
				}
			}
			why := ""
			if rollout {
				why = "open_child"
			}
			assertEngineClose(t, rig, caller, parent, parent, revision, 1, "architect", why, child)
		})
	}
}
