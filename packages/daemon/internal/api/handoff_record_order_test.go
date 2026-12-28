package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAChangedCopyRacingItsFirstIsRefusedRetryChanged(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h := newHarness(t)
	h.handoffs = &statusRecorder{}
	github := newHandoffGitHub(t)
	target, err := url.Parse(github.url)
	if err != nil {
		t.Fatalf("parse the GitHub stand-in's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	var inject func()
	fired := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		run := inject
		inject = nil
		if run != nil {
			fired++
		}
		mu.Unlock()
		if run != nil {
			run()
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	records := record.NewStore()
	cfg := workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}
	engine := workflow.New(records, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.completions = workflowCompletions(h, records, engine)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      cfg.Steps,
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Completions: h.completions, Dispatch: h.handoffs, Acceptance: engine,
		Tokens: handoffTokens{}, GitHubAPI: proxy.URL, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	implementsWithPullRequest(t, h)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	first, second := implementer.report("implement", 1), implementer.report("implement", 2)
	firstGrant, secondGrant := implementer.grant(t), implementer.grant(t)
	var firstAnswer *httptest.ResponseRecorder
	mu.Lock()
	inject = func() {
		answer := h.requestUnsettled(http.MethodPost, "/legion/v1/handoff/complete",
			HandoffCompleteRequest{GrantID: firstGrant, Summary: "implemented", Commit: headSHA, Report: first}, nil)
		mu.Lock()
		firstAnswer = answer
		mu.Unlock()
	}
	mu.Unlock()
	secondAnswer := h.complete(HandoffCompleteRequest{GrantID: secondGrant, Summary: "implemented", Commit: headSHA, Report: second})
	mu.Lock()
	ran, firstCopy := fired, firstAnswer
	mu.Unlock()
	if ran != 1 || firstCopy == nil {
		t.Fatalf("the first copy was not sent while the second read GitHub: the hook ran %d times", ran)
	}
	codeOf := func(r *httptest.ResponseRecorder) string {
		if r.Code == http.StatusOK {
			return "200"
		}
		var failure Failure
		_ = json.Unmarshal(r.Body.Bytes(), &failure)
		return failure.Code
	}
	got := []string{codeOf(firstCopy), codeOf(secondAnswer)}
	if !slices.Contains(got, "200") || !slices.Contains(got, "HANDOFF_RETRY_CHANGED") {
		t.Fatalf("the two copies were answered %v (first %d %s, second %d %s), want one taken (200) and the other refused HANDOFF_RETRY_CHANGED",
			got, firstCopy.Code, firstCopy.Body, secondAnswer.Code, secondAnswer.Body)
	}
	if writes := handoffWrites(h, key, "implement"); len(writes) != 1 {
		t.Fatalf("Dispatch holds %d implement records of %s, want 1: %+v", len(writes), key, writes)
	}
}

func implementsWithPullRequest(t *testing.T, h *harness) {
	t.Helper()
	const key = "LEGION-208"
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: testProject, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + key, HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
}

func handoffWrites(h *harness, issue, word string) []writtenHandoff {
	var of []writtenHandoff
	for _, w := range h.handoffs.written {
		if w.issue == issue && w.phase == word {
			of = append(of, w)
		}
	}
	return of
}

func givenReportLaunchForTest(ctx context.Context, h *harness, run string) (record.ReportLaunch, bool, error) {
	var launch record.ReportLaunch
	var found bool
	err := store.TransactWith(ctx, h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, found, err = record.GivenReportLaunch(ctx, tx, run)
		return err
	})
	return launch, found, err
}
