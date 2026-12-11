package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/logtest"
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
	t.Run("no plan", func(t *testing.T) {
		r := newGateRig(t, "# Verification\n")
		plan, err := workflowstore.NewestPlan(t.Context(), r.served.deps.Store.Pool, r.issue)
		if err != nil || plan != nil {
			t.Fatalf("no-plan fixture has plan=%+v, error=%v; want no plan", plan, err)
		}
		requireAcceptanceReadiness(t, r, headCommit, true)
	})
	t.Run("default plan without acceptance", func(t *testing.T) {
		r, h := newAcceptanceGateRig(t, false)
		head := h.Origin.SHA("p11")
		requireAcceptanceReadiness(t, r, head, true)
		passOwnerAcceptance(t, r, head)
		requireAcceptanceReadiness(t, r, head, true)
		acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 2)
		requireAcceptanceReadiness(t, r, head, false)
	})
}

func TestTheMergeBotLeavesOutAHeadWhenItsAcceptanceReadFails(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	id := passOwnerAcceptance(t, r, head)
	requireAcceptanceReadiness(t, r, head, true)

	// Make this issue's acceptance record unreadable by the actual step decoder, leaving the
	// plan and its passed result/end commit intact. No production read hook is replaced.
	pool := r.served.deps.Store.Pool
	tag, err := pool.Exec(t.Context(), `
		update workflow_nodes set attributes = jsonb_set(attributes, '{role}', '17'::jsonb)
		where kind = 'step' and id = $1`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make acceptance step %s unreadable: rows=%d error=%v", id, tag.RowsAffected(), err)
	}
	results, readErr := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base)

	priority := 1
	pr := mergewindow.PullRequest{Number: 70, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}},
		SuccessfulChecks: []string{mergebot.CIOKCheck}, Mergeable: mergewindow.MergeableYes,
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: r.issue, Project: "GATE", Priority: &priority, BoardRank: "a"}}
	var passAt time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
		t.Fatal(err)
	}
	now := passAt
	records := mergebotstore.New(pool)
	var logged logtest.Buffer
	bot := &mergebot.Bot{Modes: mergebot.Modes{r.repo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{r.repo: 4},
		Store: records, Results: r.gate.ResultsAt, Now: func() time.Time { return now },
		Log: slog.New(slog.NewJSONHandler(&logged, nil))}
	bot.OnEvaluation(t.Context(), r.repo, mergewindow.Snapshot{Repo: r.repo, DefaultBranch: "main", BaseSHA: r.base,
		PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{PassAt: passAt, Judgement: storetest.Judgement(t, pool, passAt),
		Admissions: []mergewindow.Admission{{Number: 70, Head: head, Kind: mergewindow.Free}}})
	// Process the pending judgement without starting the unrelated outcome-read work.
	now = now.Add(mergebot.ActiveFor + time.Second)
	bot.Step(t.Context())
	group, held, err := records.LastGroup(t.Context(), r.repo)
	if err != nil || !held || len(group.Members) != 0 || len(group.LeftOut) != 1 ||
		group.LeftOut[0].Number != 70 || group.LeftOut[0].Reason != mergebot.LeftOutFactNotRead ||
		group.LeftOut[0].Fact != mergebot.LeftOutFactIssueResults || results.Read || results.AcceptancePassed || readErr == nil {
		t.Fatalf("failed acceptance read: results=%+v read_error=%v group=%+v held=%v store_error=%v; want no member, no accepted fact and fact_not_read/issue_results",
			results, readErr, group, held, err)
	}
	var decodeErr *json.UnmarshalTypeError
	if !errors.As(readErr, &decodeErr) || decodeErr.Field != "role" || decodeErr.Value != "number" {
		t.Fatalf("acceptance read failed with %v; want the injected step-role decoding error", readErr)
	}
	t.Logf("acceptance read error: %v; recorded reason=%s fact=%s; bot log: %s",
		readErr, group.LeftOut[0].Reason, group.LeftOut[0].Fact, logged.String())
}
