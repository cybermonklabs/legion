package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const twoRequirements = ":::requirement{#r1}\nThe issue page lists every open ask.\n:::\n\n" +
	":::requirement{#r2}\nAn answered ask leaves the list.\n:::\n"

func checkServing(id, serves string) string {
	return ":::check{#" + id + " serves=\"" + serves + "\" surface=\"cli\" run=\"go test ./...\"}\n" +
		"The check that proves it.\n:::\n"
}

func planTaskServing(id, serves string) string {
	return ":::plan_task{#" + id + " serves=\"" + serves + "\"}\nDo the work.\n:::\n"
}

func readCoverage(t *testing.T, handler http.Handler, issueKey string) displaymodel.IssueCoverage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/coverage", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the coverage of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.IssueCoverage](t, response)
}

func requirementOf(t *testing.T, coverage displaymodel.IssueCoverage, blockID string) displaymodel.RequirementCoverage {
	t.Helper()
	for _, requirement := range coverage.Requirements {
		if requirement.BlockID == blockID {
			return requirement
		}
	}
	t.Fatalf("the coverage read holds no requirement %s: %+v", blockID, coverage.Requirements)
	return displaymodel.RequirementCoverage{}
}

func TestCoverageFlagsARequirementWithNoCheckUntilACheckServesIt(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COV", "Coverage", twoRequirements)

	before := readCoverage(t, handler, issue.Key)
	if before.SpecArtifactID != issue.PrimaryArtifactID || before.HasPlan {
		t.Fatalf("coverage = %+v, want the spec's id %s and no plan", before, issue.PrimaryArtifactID)
	}
	if len(before.Requirements) != 2 || before.Requirements[0].BlockID != "r1" || before.Requirements[1].BlockID != "r2" {
		t.Fatalf("requirements = %+v, want r1 then r2 in document order", before.Requirements)
	}
	if got := before.Requirements[0]; got.Ref != "dispatch://"+issue.Key+"/spec#b-r1" || got.Text != "The issue page lists every open ask." {
		t.Fatalf("r1 = %+v, want its spec block reference and its words", got)
	}
	wantGaps := []string{"r1 has no check", "r2 has no check"}
	if !slices.Equal(before.Gaps, wantGaps) {
		t.Fatalf("gaps = %q, want %q", before.Gaps, wantGaps)
	}

	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkServing("k1", "dispatch://"+issue.Key+"/spec#b-r1"))

	after := readCoverage(t, handler, issue.Key)
	if got := requirementOf(t, after, "r1"); got.Checks != 1 || got.PlanTasks != 0 {
		t.Fatalf("r1 after the check = %+v, want one check and no plan task", got)
	}
	if !slices.Equal(after.Gaps, []string{"r2 has no check"}) {
		t.Fatalf("gaps after the check = %q, want r2's alone", after.Gaps)
	}
}

func TestCoverageCountsADescendantsCheckAndFlagsAgainWhenItIsDeleted(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	root := createInteractionIssue(t, handler, "COV", "Root", twoRequirements)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "COV", "title": "Child", "parent": root.Key, "force": true}, "alice"))
	grandchild := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "COV", "title": "Grandchild", "parent": child.Key, "force": true}, "alice"))

	uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md",
		checkServing("k1", "dispatch://"+root.Key+"/spec#b-r1"))
	uploadDocument(t, handler, "/api/v1/issues/"+grandchild.Key, "verification.md",
		checkServing("k2", "dispatch://"+root.Key+"/spec#b-r2"))
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key,
		map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close the grandchild: status=%d body=%s", response.Code, response.Body.String())
	}

	covered := readCoverage(t, handler, root.Key)
	if len(covered.Gaps) != 0 {
		t.Fatalf("gaps with a child's and a closed grandchild's check = %q, want none", covered.Gaps)
	}
	if got := requirementOf(t, covered, "r1"); got.Checks != 1 {
		t.Fatalf("r1 = %+v, want the child's one check", got)
	}

	uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md", "No check here any more.\n")
	after := readCoverage(t, handler, root.Key)
	if !slices.Equal(after.Gaps, []string{"r1 has no check"}) {
		t.Fatalf("gaps after the child's check was deleted = %q, want r1's alone", after.Gaps)
	}
	if got := requirementOf(t, after, "r2"); got.Checks != 1 {
		t.Fatalf("r2 = %+v, want the grandchild's check still counted", got)
	}
}

func TestCoverageSaysWhenTheSpecMarksNoRequirements(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COV", "Unmarked", "A spec with prose and no requirement block.\n")

	coverage := readCoverage(t, handler, issue.Key)
	if len(coverage.Requirements) != 0 || !slices.Equal(coverage.Gaps, []string{noRequirementsGap}) {
		t.Fatalf("coverage of an unmarked spec = %+v, want no requirements and %q", coverage, noRequirementsGap)
	}

	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1/coverage", nil, "alice"); response.Code != http.StatusNotFound {
		t.Fatalf("coverage of an issue nobody has: status=%d body=%s, want 404", response.Code, response.Body.String())
	}
}

func TestCoverageListsUnpositionedOrphansAfterPositionedTasks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COV", "Plan with missing positions", "A spec with prose.\n")
	plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md",
		":::plan_task{#a-owed}\nOne task.\n:::\n\n:::plan_task{#z-positioned}\nAnother task.\n:::\n")
	change, err := database.Pool.Exec(t.Context(), `
		update document_blocks set position = null
		where artifact_id = $1 and block_id = 'a-owed'`, plan.Artifact.ID)
	if err != nil || change.RowsAffected() != 1 {
		t.Fatalf("leave one synthetic task without a position: %v, %v", change, err)
	}
	got := readCoverage(t, handler, issue.Key).Gaps
	want := []string{noRequirementsGap, "z-positioned serves no requirement", "a-owed serves no requirement"}
	if !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
}

func TestCoverageFlagsAMissingPlanTaskOnlyOnceTheIssueHasAPlan(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COV", "Planned", twoRequirements)
	spec := "dispatch://" + issue.Key + "/spec"
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkServing("k1", spec+"#b-r1")+"\n"+checkServing("k2", spec+"#b-r2"))

	before := readCoverage(t, handler, issue.Key)
	if before.HasPlan || len(before.Gaps) != 0 {
		t.Fatalf("coverage before the plan = %+v, want no plan and no gap", before)
	}

	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", planTaskServing("t1", spec+"#b-r1"))

	after := readCoverage(t, handler, issue.Key)
	if !after.HasPlan {
		t.Fatalf("coverage after plan.md = %+v, want has_plan", after)
	}
	if got := requirementOf(t, after, "r1"); got.PlanTasks != 1 {
		t.Fatalf("r1 = %+v, want the plan task counted", got)
	}
	if !slices.Equal(after.Gaps, []string{"r2 has no plan task"}) {
		t.Fatalf("gaps with a plan = %q, want r2's missing plan task alone", after.Gaps)
	}
}

type approvalAnswer struct {
	Ask            *model.Ask `json:"ask"`
	Coverage       []string   `json:"coverage"`
	CoverageUnread bool       `json:"coverage_unread"`
}

func requestSpecApproval(t *testing.T, handler http.Handler, artifactID string) approvalAnswer {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests",
		map[string]any{"actor": sessionActor()})
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[approvalAnswer](t, response)
}

func TestApprovalRequestNamesEachRequirementWithNoCheck(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COV", "Approving", twoRequirements)
	spec := "dispatch://" + issue.Key + "/spec"
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", planTaskServing("t1", spec+"#b-r1"))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", checkServing("k1", spec+"#b-r1"))

	answer := requestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if answer.Ask == nil {
		t.Fatalf("the request opened no ask: %+v", answer)
	}
	if !slices.Equal(answer.Coverage, []string{"r2 has no check"}) {
		t.Fatalf("coverage = %q, want r2's missing check alone and no plan-task line", answer.Coverage)
	}
	if gaps := readCoverage(t, handler, issue.Key).Gaps; !slices.Equal(gaps, []string{"r2 has no check", "r2 has no plan task"}) {
		t.Fatalf("the route's gaps = %q, want the missing check and the missing plan task", gaps)
	}

	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkServing("k1", spec+"#b-r1")+"\n"+checkServing("k2", spec+"#b-r2"))
	covered := requestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if len(covered.Coverage) != 0 {
		t.Fatalf("coverage of a covered spec = %q, want none", covered.Coverage)
	}
}

func TestApprovalRequestSaysWhenTheSpecMarksNoRequirements(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COV", "Unmarked", "A spec with prose and no requirement block.\n")

	answer := requestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if answer.Ask == nil {
		t.Fatalf("the request opened no ask: %+v", answer)
	}
	if !slices.Equal(answer.Coverage, []string{noRequirementsGap}) {
		t.Fatalf("coverage = %q, want %q", answer.Coverage, noRequirementsGap)
	}
}

type unreadableSpecDocs struct {
	docs.API
	mu     sync.Mutex
	broken string
	failed int
}

func (d *unreadableSpecDocs) failReads(artifactID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broken = artifactID
}

func (d *unreadableSpecDocs) restoreReads() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broken = ""
	return d.failed
}

func (d *unreadableSpecDocs) Text(ctx context.Context, artifactID string) (string, error) {
	d.mu.Lock()
	broken := d.broken != "" && artifactID == d.broken
	if broken {
		d.failed++
	}
	d.mu.Unlock()
	if broken {
		return "", errors.New("the document this test stands on is unreadable")
	}
	return d.API.Text(ctx, artifactID)
}

func TestApprovalRequestGoesThroughWhenTheCoverageReadFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	broken := &unreadableSpecDocs{API: served.deps.Docs}
	served.deps.Docs = broken
	issue := createInteractionIssue(t, handler, "COVF", "Unread coverage", twoRequirements)

	broken.failReads(issue.PrimaryArtifactID)
	answer := requestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if failed := broken.restoreReads(); failed == 0 {
		t.Fatalf("the request never read the spec's rendering, so no coverage read failed: %+v", answer)
	}
	if answer.Ask == nil {
		t.Fatalf("the request opened no ask when the coverage read failed: %+v", answer)
	}
	if !answer.CoverageUnread || len(answer.Coverage) != 0 {
		t.Fatalf("answer = %+v, want coverage_unread with no gap lines", answer)
	}
	if read := readApproval(t, handler, issue.PrimaryArtifactID); read.Approval == nil || read.Approval.State != "awaiting" {
		t.Fatalf("spec approval after the request = %#v, want awaiting", read.Approval)
	}

	again := requestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if again.CoverageUnread || !slices.Equal(again.Coverage, []string{"r1 has no check", "r2 has no check"}) {
		t.Fatalf("answer after the read recovered = %+v, want both requirements' missing checks", again)
	}
}

func TestMixedPlanCoversBothStorageKinds(t *testing.T) {
	t.Parallel()
	handler, db, _, s := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "MXD", "One plan", twoRequirements)
	path := "/api/v1/issues/" + issue.Key
	legacy := "dispatch://" + issue.Key + "/spec#b-r1"
	uploadDocument(t, handler, path, "verification.md", checkServing("stored", legacy))
	check := writeAuthoredCheck(t, handler, issue.Key, nil)
	before := readCoverage(t, handler, issue.Key)
	if before.HasPlan || len(before.Requirements) != 3 || !slices.Equal(before.Gaps, []string{"r2 has no check", before.Requirements[2].Ref + " has no plan task"}) {
		t.Fatalf("coverage before the plan: %+v", before)
	}
	answer := requestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if answer.CoverageUnread || !slices.Equal(answer.Coverage, []string{"r2 has no check"}) {
		t.Fatalf("the approval reader lost its credential or mixed the two requirement kinds: %+v", answer)
	}
	graph := before.Requirements[2]
	if !strings.HasPrefix(graph.Ref, "dispatch://requirement/") || graph.Checks != 1 {
		t.Fatalf("missing graph requirement served by %s: %+v", check, graph)
	}
	uploadDocument(t, handler, path, "plan.md", planTaskServing("shared", legacy+" "+graph.Ref))
	first := readCoverage(t, handler, issue.Key)
	for _, id := range []string{"r1", graph.BlockID} {
		if got := requirementOf(t, first, id); got.Checks != 1 || got.PlanTasks != 1 || len(got.Gaps) != 0 {
			t.Fatalf("shared task lost a current target: %+v", got)
		}
	}
	if !slices.Equal(first.Gaps, []string{"r2 has no check", "r2 has no plan task"}) {
		t.Fatalf("wrong gaps in the mixed issue: %v", first.Gaps)
	}
	// A transaction sees its own deletion even if the committed snapshot
	// has not advanced. Rolling back must not put that view in the next read.
	ctx := t.Context()
	checkCount := func(q queryer, want int) {
		t.Helper()
		got, err := s.issueCoverage(ctx, q, model.BrowserActor("alice"), issue.Key, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n := requirementOf(t, got, graph.BlockID).PlanTasks; n != want {
			t.Fatalf("shared links = %d, want %d", n, want)
		}
	}
	checkCount(db.Pool, 1)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from block_refs where kind='serves' and to_kind='requirement' and to_id=$1`, graph.BlockID); err != nil {
		t.Fatal(err)
	}
	checkCount(tx, 0)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	checkCount(db.Pool, 1)
	uploadDocument(t, handler, path, "plan.md", planTaskServing("shared", legacy))
	second := readCoverage(t, handler, issue.Key)
	if got := requirementOf(t, second, graph.BlockID); got.Checks != 1 || got.PlanTasks != 0 || !slices.Equal(got.Gaps, []string{noPlanTaskReason}) {
		t.Fatalf("kept a removed graph link: %+v", got)
	}
	if got := requirementOf(t, second, "r1"); got.Checks != 1 || got.PlanTasks != 1 || len(got.Gaps) != 0 {
		t.Fatalf("the edit removed a legacy link: %+v", got)
	}
}
