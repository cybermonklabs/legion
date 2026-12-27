package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestAResultIsRecordedAgainstACheckNodeWithEveryRefusal(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "without Verification document"
		if legacy {
			name = "alongside Verification document"
		}
		t.Run(name, func(t *testing.T) {
			r := newSettleRig(t)
			parent := conversationSource(t, r, true)
			requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0].Address
			check := createConversationNode(t, r, r.asAlice, map[string]any{
				"op": "create", "kind": "check", "under": parent, "serves": []string{requirement},
				"text": "Count the rows saved by the answer", "fields": map[string]any{"negative_control": "Seed an extra row"},
			}).Nodes[0]
			wantDocument := ""
			wantChecks := 1
			if legacy {
				verification := uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue.Key, "verification.md", twoChecks)
				wantDocument = verification.Artifact.ID
				wantChecks += 2
			}
			verify := func() displaymodel.CheckBlock {
				t.Helper()
				reread := readResults(t, r.handler, r.issue.Key)
				if len(reread.Checks) != wantChecks || reread.VerificationArtifactID != wantDocument {
					t.Fatalf("results have %d checks and artifact %q, want %d and %q", len(reread.Checks), reread.VerificationArtifactID, wantChecks, wantDocument)
				}
				for _, row := range reread.Checks {
					if row.Ref == check.Address {
						if !slices.Equal(row.Serves, []string{requirement}) || len(row.Requirements) != 1 || row.Requirements[0].Text != "Retain ten rows after reload" {
							t.Fatalf("served requirements got %+v and %+v", row.Serves, row.Requirements)
						}
						return row
					}
				}
				t.Fatalf("results lack check %s", check.Address)
				return displaymodel.CheckBlock{}
			}
			verify()
			withoutControl := recordResult(t, r.handler, r.issue.Key, resultBody(check.Address, "pass", headCommit, map[string]any{"negative_control": ""}))
			requireRefusedNaming(t, "refuse before-merge pass without control", withoutControl, http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
			response := recordResult(t, r.handler, r.issue.Key, resultBody(check.Address, "pass", headCommit, map[string]any{"negative_control": "Seed an extra row and see the count check fail"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record result for %s answered %d: %s", check.Address, response.Code, response.Body.String())
			}
			result := decodeBody[recordedResult](t, response).Result
			if result.ID == "" || result.CheckIssueKey != r.issue.Key || result.CheckArtifactID != "" || result.Verdict != "pass" {
				t.Fatalf("unexpected result %+v", result)
			}
			if results := verify().Results; len(results) != 1 || results[0].ID != result.ID {
				t.Fatalf("read back results %+v, want only %s", results, result.ID)
			}
			wrongTarget := recordResult(t, r.handler, r.issue.Key, resultBody(requirement, "pass", headCommit, nil))
			requireRefusedNaming(t, "refuse a requirement as a check", wrongTarget, http.StatusBadRequest, "UNKNOWN_CHECK")
			contradiction := recordResult(t, r.handler, r.issue.Key, resultBody(check.Address, "pass", headCommit, map[string]any{
				"skipped": 1, "negative_control": "Seed an extra row",
			}))
			requireRefusedNaming(t, "refuse a pass with a skipped control", contradiction, http.StatusBadRequest, "RESULT_CONTRADICTS")
		})
	}
}

func TestCoverageListsRequirementNodeGapsAndScopeDrift(t *testing.T) {
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0].Address
	proposed := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0].Address
	read := readCoverage(t, r.handler, r.issue.Key)
	if read.HasPlan || !slices.Equal(read.Gaps, []string{requirement + " has no check", requirement + " has no plan task"}) {
		t.Fatalf("coverage gaps = %v, want those for %s only, with %s still proposed", read.Gaps, requirement, proposed)
	}
	uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue.Key, "plan.md",
		planTaskServing("typed-plan", requirement)+"\n:::plan_task{#orphan-plan}\nConfirm the remaining work.\n:::\n")
	uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue.Key, "choices.md",
		":::decision{#row-choice shaped=\""+requirement+"\"}\nKeep the rows visible.\n:::\n")
	var shaped []string
	for _, decision := range readEntries(t, r.handler, r.issue.Key) {
		for _, link := range decision.Shaped {
			shaped = append(shaped, link.To.Ref)
		}
	}
	if !slices.Equal(shaped, []string{requirement}) {
		t.Fatalf("decision links = %v, want its single shaped requirement %s", shaped, requirement)
	}
	createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "serves": []string{requirement},
		"text": "Count the retained rows", "fields": map[string]any{"negative_control": "Seed an extra row"},
	})
	read = readCoverage(t, r.handler, r.issue.Key)
	if !slices.Equal(read.Gaps, []string{"orphan-plan serves no requirement"}) {
		t.Fatalf("the plan task and check cover the requirement but the other task has no target; got %v", read.Gaps)
	}
	for _, row := range read.Requirements {
		if row.Ref == requirement && row.Checks == 1 && row.PlanTasks == 1 {
			return
		}
	}
	t.Fatalf("missing counts for %s in %+v", requirement, read.Requirements)
}

func TestAReproposedCheckStaysDue(t *testing.T) {
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	check := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "serves": []string{requirement.Address},
		"text": "Count the retained rows", "fields": map[string]any{"negative_control": "Seed an extra row"},
	}).Nodes[0]
	response := recordResult(t, r.handler, r.issue.Key, resultBody(check.Address, "pass", headCommit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record settled check result: %d %s", response.Code, response.Body.String())
	}
	before := readResultsAt(t, r.handler, r.issue.Key, headCommit).Checks
	if len(before) != 1 || before[0].PassStands.Answer != "yes" {
		t.Fatalf("settled check must first have a standing pass: %+v", before)
	}
	reopened := r.asAlice(http.MethodPost, statePath(r.issue.Key, check.Address, "state"), map[string]any{
		"state": "proposed", "revision": check.Revision,
	})
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen check: %d %s", reopened.Code, reopened.Body.String())
	}
	rows := readResultsAt(t, r.handler, r.issue.Key, headCommit).Checks
	if len(rows) != 1 || rows[0].Ref != check.Address || rows[0].State != "proposed" ||
		len(rows[0].Results) != 1 || rows[0].PassStands.Answer == "yes" {
		t.Fatalf("reopened check must stay listed without an effective pass: %+v", rows)
	}
	coverage := readCoverage(t, r.handler, r.issue.Key)
	if !slices.Contains(coverage.Gaps, requirement.Address+" has no check") {
		t.Fatalf("the proposed check must not cover its requirement: %v", coverage.Gaps)
	}
}

func TestARemovedParentOrServedNodeIsMarkedNotDropped(t *testing.T) {
	r := newSettleRig(t)
	comment := r.asAlice(http.MethodPost, "/api/v1/issues/"+r.issue.Key+"/comments", map[string]any{"body": "Keep ten rows."})
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: %d %s", comment.Code, comment.Body.String())
	}
	sourceID := decodeBody[struct{ ID string }](t, comment).ID
	parent := "dispatch://" + r.issue.Key + "/comment/" + sourceID
	first := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	second := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "requirement", "under": parent, "text": "Confirm the exact count",
	}).Nodes[0]
	check := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "serves": []string{first.Address},
		"text": "Count the retained rows", "fields": map[string]any{"negative_control": "Seed an extra row"},
	}).Nodes[0]
	response := recordResult(t, r.handler, r.issue.Key, resultBody(check.Address, "pass", headCommit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record result: %d %s", response.Code, response.Body.String())
	}
	createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "set", "node": check.Address, "revision": check.Revision, "serves": []string{second.Address},
	})
	results := readResults(t, r.handler, r.issue.Key).Checks
	if len(results) != 1 || !slices.Equal(results[0].Serves, []string{second.Address}) ||
		len(results[0].Requirements) != 1 || results[0].Requirements[0].Text != "Confirm the exact count" ||
		len(results[0].Results) != 1 || results[0].Results[0].CheckWordsMoved == nil || !*results[0].Results[0].CheckWordsMoved {
		t.Fatalf("relinked check must keep the old result and mark its basis changed: %+v", results)
	}
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "delete", "node": second.Address})
	deleted := r.asAlice(http.MethodDelete, "/api/v1/comments/"+sourceID, nil)
	if deleted.Code < 200 || deleted.Code >= 300 {
		t.Fatalf("delete comment: %d %s", deleted.Code, deleted.Body.String())
	}
	results = readResults(t, r.handler, r.issue.Key).Checks
	if len(results) != 1 || results[0].Parent == nil || !results[0].Parent.Removed ||
		!slices.Equal(results[0].RemovedServes, []string{second.Address}) ||
		len(results[0].Requirements) != 1 || !results[0].Requirements[0].Removed ||
		len(results[0].Results) != 1 {
		t.Fatalf("removals must leave the check, link and result visible: %+v", results)
	}
	coverage := readCoverage(t, r.handler, r.issue.Key)
	if len(coverage.Requirements) != 1 || coverage.Requirements[0].Ref != first.Address ||
		coverage.Requirements[0].Parent == nil || !coverage.Requirements[0].Parent.Removed {
		t.Fatalf("coverage must retain the surviving requirement and mark its source removed: %+v", coverage)
	}
}
