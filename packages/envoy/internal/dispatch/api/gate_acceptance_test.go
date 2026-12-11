package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func newAcceptanceGateRig(t *testing.T, acceptance bool) (gateRig, *mergewindowtest.Harness) {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, served := resultsGitHubServed(t, map[string]bool{mergewindowtest.Repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "GATE", mergewindowtest.Repo, "The owner's acceptance at a head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n")
	h := mergewindowtest.NewHarness(t, database)
	writeHead(t, database, mergewindowtest.Repo, 70, h.Origin.SHA("p11"), "open", issue.Key)
	deps := served.deps
	deps.GitHub = h.GitHubClient()
	r := gateRig{handler: handler, served: served, gate: NewGateReader(deps, h.Evaluator.Worker), github: github, issue: issue.Key,
		repo: mergewindowtest.Repo, base: h.Origin.SHA("main")}
	steps := []string{"implementer"}
	if acceptance {
		steps = append(steps, "acceptance:owner")
	}
	acceptancePlan(t, r, steps, 1)
	return r, h
}

func acceptancePlan(t *testing.T, r gateRig, steps []string, generation int) {
	t.Helper()
	putPlanRecordOK(t, r.handler, r.issue, uuid.NewString(), map[string]any{
		"actor": daemonSessionOf("GATE"), "generation": generation, "source": "default",
		"tasks": []map[string]any{{"id": "a", "steps": steps, "needs": []string{}}},
	})
}

func passOwnerAcceptance(t *testing.T, r gateRig, head string) string {
	t.Helper()
	daemon := daemonSessionOf("GATE")
	id := startRun(t, r.handler, "GATE", r.issue, "a", "acceptance", 2, 1, at(10))
	putStepOK(t, r.handler, r.issue, id, map[string]any{
		"actor": daemon, "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": at(15),
	})
	if head != "" {
		putCommitsOK(t, r.handler, "/api/v1", r.issue, id, map[string]any{"actor": daemon, "end_commit": head})
	}
	return id
}

func requireAcceptanceReadiness(t *testing.T, r gateRig, head string, ready bool) {
	t.Helper()
	results, got := r.readinessAt(t, head)
	if got.Ready != ready || !ready && string(got.Reason) != "issue_acceptance_not_passed" {
		t.Fatalf("owner acceptance at %s: results=%+v readiness=%+v; want ready=%v and an acceptance-specific refusal when held", head, results, got, ready)
	}
}

func TestTheMergeBotLeavesOutAnIssueWhoseAcceptanceHasNotPassed(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	requireAcceptanceReadiness(t, r, head, false)
	id := passOwnerAcceptance(t, r, "")
	requireAcceptanceReadiness(t, r, head, false)
	putCommitsOK(t, r.handler, "/api/v1", r.issue, id, map[string]any{"actor": daemonSessionOf("GATE"), "end_commit": head})
	requireAcceptanceReadiness(t, r, head, true)
}

func TestTheMergeBotDoesNotCarryAcceptanceAcrossAnOwnCommit(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	accepted := h.Origin.SHA("p11")
	passOwnerAcceptance(t, r, accepted)
	requireAcceptanceReadiness(t, r, accepted, true)
	own := h.Origin.Commit(t, h.Origin.Clone(t), accepted, "change after acceptance", map[string]string{"own.txt": "an own change\n"})
	writeHead(t, r.served.deps.Store, mergewindowtest.Repo, 70, own, "open", r.issue)
	requireAcceptanceReadiness(t, r, own, false)
}

func TestTheMergeBotCarriesAcceptanceAcrossOnlyAMergeOfTheBase(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	accepted := h.Origin.SHA("p11")
	passOwnerAcceptance(t, r, accepted)
	work := h.Origin.Clone(t)
	base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance the base", map[string]string{"base.txt": "a base change\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", accepted)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, head)
	writeHead(t, r.served.deps.Store, mergewindowtest.Repo, 70, head, "open", r.issue)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, mergewindowtest.Repo)
	r.base = base
	requireAcceptanceReadiness(t, r, head, true)
}

func TestTheMergeBotDoesNotHoldAnIssueWithNoAcceptanceStep(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, false)
	head := h.Origin.SHA("p11")
	requireAcceptanceReadiness(t, r, head, true)
	passOwnerAcceptance(t, r, head)
	requireAcceptanceReadiness(t, r, head, true)
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 2)
	requireAcceptanceReadiness(t, r, head, false)
}
