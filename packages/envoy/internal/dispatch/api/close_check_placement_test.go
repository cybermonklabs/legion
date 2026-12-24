package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestVerifiedCloseUsesCheckPlacement(t *testing.T) {
	t.Parallel()
	const (
		repo  = "acme/repo"
		head  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		merge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		later = "cccccccccccccccccccccccccccccccccccccccc"
		newer = "dddddddddddddddddddddddddddddddddddddddd"
	)
	for _, tc := range []struct {
		name, when, result, unmet string
		holdsMerge                bool
		newerMerge                bool
	}{
		{name: "before_merge_at_final_head", when: "before_merge", result: head},
		{name: "before_merge_off_final_head", when: "before_merge", result: later, unmet: "check"},
		{name: "after_merge_on_later_main_commit", when: "after_merge", result: later, holdsMerge: true},
		{name: "after_merge_on_main_without_the_merge", when: "after_merge", result: later, unmet: "after_merge"},
		{name: "after_merge_result_does_not_cover_newest_attributed_merge", when: "after_merge", result: later, holdsMerge: true, newerMerge: true, unmet: "after_merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			rig, caller, key, revision := newWorkLedgerRigOn(t, options)
			ctx := t.Context()
			if _, err := rig.database.Pool.Exec(ctx, `update issues set repo = $2 where key = $1`, key, repo); err != nil {
				t.Fatal(err)
			}
			verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md",
				":::check{#files when=\""+tc.when+"\"}\nThe delivered files are present.\n:::\n")
			approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
			writeKnownMergeOnBase(t, rig.database, repo, 17, head, key, "main", merge)
			writeBranchAnswer(t, rig.database, repo, "main", later, true)
			for _, stmt := range []struct {
				sql  string
				args []any
			}{
				{`insert into repository_protected_bases (repo, base_ref, source) values ($1, 'main', 'github_default')`, []any{repo}},
				{`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1,$2,$3,$4,now())`, []any{repo, later, merge, tc.holdsMerge}},
				{`insert into work_records(issue_key, record_revision) values ($1,1)`, []any{key}},
				{`insert into work_delivery_sets(issue_key, record_revision, verification_version, delivers, pull_requests)
				  values ($1,1,$2,'repository','[{"repo":"acme/repo","number":17,"task_id":"ship","carrier_issue":""}]')`, []any{key, verification.Version.Number}},
				{`insert into work_pr_finalized(issue_key, repo, number, task_id, outcome, merged_commit, base_ref, protected_base)
				  values ($1,$2,17,'ship','merged',$3,'main',true)`, []any{key, repo, merge}},
			} {
				if _, err := rig.database.Pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
					t.Fatal(err)
				}
			}
			if tc.newerMerge {
				writeKnownMergeOnBase(t, rig.database, repo, 18, newer, key, "main", newer)
				if _, err := rig.database.Pool.Exec(ctx, `update pull_request_heads set merged_at=clock_timestamp() where repo=$1 and number=18`, repo); err != nil {
					t.Fatal(err)
				}
				if _, err := rig.database.Pool.Exec(ctx, `insert into commit_holds (repo,commit_sha,merge_sha,holds,checked_at) values ($1,$2,$3,false,now())`,
					repo, later, newer); err != nil {
					t.Fatal(err)
				}
			}
			record := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]string{
				"check": "files", "verdict": "pass", "commit": tc.result, "observed": "The files were present.",
				"negative_control": "Remove the delivered file; the check refuses the incomplete tree.",
			}, "alice")
			requireTaken(t, "record the check", record, http.StatusCreated)
			if tc.unmet == "" {
				check := checkOf(t, readResults(t, rig.handler, key), "files")
				if check.PassStands.Answer != model.PassStandsYes {
					t.Fatalf("the check read must place the positive fixture: %+v", check.PassStands)
				}
			}

			body := workLedgerBody(revision)
			body["expected_record_revision"] = 1
			body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key}}
			response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
			var answer engineevent.EngineHTTPAnswer
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode verified close: HTTP %d %s", response.Code, response.Body)
			}
			if tc.unmet == "" {
				if answer.Answer != "committed" {
					t.Fatalf("verified close = %s; want committed", response.Body)
				}
				return
			}
			var detail engineevent.EngineRequestCloseBasisUnmetResult
			if answer.Answer != "refused" || answer.Reason == nil || *answer.Reason != "close_basis_unmet" ||
				json.Unmarshal(answer.Result, &detail) != nil || !slices.ContainsFunc(detail.Unmet, func(item engineevent.EngineCloseCondition) bool {
				return item.Condition == tc.unmet
			}) {
				t.Fatalf("verified close = %s; want %s unmet", response.Body, tc.unmet)
			}
		})
	}
}

func TestVerifiedCloseRejectsUnknownDeliveryKind(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", "No checks.\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_records(issue_key, record_revision) values ($1,1)`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_delivery_sets(issue_key, record_revision, verification_version, delivers, pull_requests)
		values ($1,1,$2,'Implementation','[]')`, key, verification.Version.Number); err != nil {
		t.Fatal(err)
	}
	body := workLedgerBody(revision)
	body["expected_record_revision"] = 1
	body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key}}
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
	var answer engineevent.EngineHTTPAnswer
	var detail engineevent.EngineRequestCloseBasisUnmetResult
	if json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.Answer != "refused" ||
		answer.Reason == nil || *answer.Reason != "close_basis_unmet" || json.Unmarshal(answer.Result, &detail) != nil ||
		len(detail.Unmet) != 1 || detail.Unmet[0].Condition != "delivery_set" {
		t.Fatalf("verified close = %s; want delivery_set unmet", response.Body)
	}
}
