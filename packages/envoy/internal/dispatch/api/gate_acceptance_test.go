package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	results, got := r.readinessAt(t, head, 70)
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

func TestTheMergeBotCarriesAcceptanceAcrossAResolvedBaseConflict(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	accepted, head := h.Origin.SHA("p11"), h.Origin.SHA("p14")
	passOwnerAcceptance(t, r, accepted)
	writeHead(t, r.served.deps.Store, r.repo, 70, head, "open", r.issue)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		var input conflicts.ForwardMergeRequest
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			t.Error(err)
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		if len(input.Pairs) != 1 || input.Pairs[0].From != accepted || input.Pairs[0].To != head {
			t.Errorf("worker pairs = %+v, want %s..%s", input.Pairs, accepted, head)
			http.Error(w, "wrong pair", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: input.Pairs[0], BaseMergesOnly: true, ConflictMerges: []string{head},
		}}})
	}))
	testcleanup.Add(t, worker.Close)
	r.gate.worker = conflicts.NewClient(worker.URL, worker.Client())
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
	results, readErr := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, 70)

	priority := 1
	pr := mergewindow.PullRequest{Number: 70, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}},
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"}, Mergeable: mergewindow.MergeableYes,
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

type acceptanceMintTransport struct {
	base        http.RoundTripper
	scopedMints atomic.Int64
}

func (m *acceptanceMintTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	scoped := false
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") && r.GetBody != nil {
		body, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		var grant struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		err = json.NewDecoder(body).Decode(&grant)
		_ = body.Close()
		if err != nil {
			return nil, err
		}
		scoped = len(grant.RepositoryIDs) == 1 && len(grant.Permissions) == 1 && grant.Permissions["contents"] == "read"
	}
	response, err := m.base.RoundTrip(r)
	if err != nil || !scoped || response.StatusCode != http.StatusCreated || m.scopedMints.Add(1) != 1 {
		return response, err
	}
	// The first scoped token is live but inside GateReader's one-minute renewal margin.
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, err
	}
	answer["expires_at"], err = json.Marshal(time.Now().Add(50 * time.Second))
	if err != nil {
		return nil, err
	}
	body, err = json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	response.ContentLength = int64(len(body))
	response.Header.Del("Content-Length")
	return response, nil
}

func TestTheAcceptanceCarryUsesOnlyARepositoryContentsToken(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	// m_dep merges main into x_one, which forked before main's edits: a real merge of the base, which
	// carries the acceptance of x_one. A merge whose base parent the accepted head already holds
	// merges nothing and carries nothing (conflicts.ForwardMergeAnswer).
	head := h.Origin.SHA("m_dep")
	accepted := h.Origin.Git(t, h.Origin.Clone(t), "rev-parse", head+"^2")
	passOwnerAcceptance(t, r, accepted)
	writeHead(t, r.served.deps.Store, r.repo, 70, head, "open", r.issue)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	testcleanup.Add(t, transport.CloseIdleConnections)
	mints := &acceptanceMintTransport{base: transport}
	r.gate.s.deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: mints}))
	var workerCalls atomic.Int64
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		workerCalls.Add(1)
		var input conflicts.ForwardMergeRequest
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			t.Error(err)
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		if input.FetchToken != "fake merge-window contents token" {
			t.Errorf("acceptance worker received %q; want its repository-scoped contents token", input.FetchToken)
			http.Error(w, "repository-scoped contents token required", http.StatusForbidden)
			return
		}
		answer, err := h.Evaluator.Worker.ForwardMerges(request.Context(), input)
		if err != nil {
			t.Error(err)
			http.Error(w, "forward-merge read failed", http.StatusBadGateway)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	testcleanup.Add(t, worker.Close)
	r.gate.worker = conflicts.NewClient(worker.URL, worker.Client())
	for range 3 {
		requireAcceptanceReadiness(t, r, head, true)
	}
	if got := workerCalls.Load(); got != 3 {
		t.Fatalf("the acceptance path made %d worker calls, want three real carry reads", got)
	}
	if got := mints.scopedMints.Load(); got != 2 {
		t.Fatalf("the acceptance path made %d scoped mints, want the near-expiry mint renewed once and then reused", got)
	}
}
