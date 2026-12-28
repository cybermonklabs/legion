package api

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

func recordsNamed(t *testing.T, h *harness, key string, role claim.Role) []string {
	t.Helper()
	var named []string
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, key)
		for _, row := range rows {
			if row.Role == role && row.HandoffRecord != "" {
				named = append(named, row.HandoffRecord)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the phases of %s: %v", key, err)
	}
	return named
}

func TestAnAcceptedReportOfAnUnstagedRunSettlesItsPositionalStepThroughTheCore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	board := &boundReportDispatch{}
	var complete ReportCompleter
	h, _, _ := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, func(opts *Options) {
		board.Client = opts.Dispatch
		opts.Dispatch = board
		complete = NewReportCompleter(*opts)
	})
	implementsWithPullRequest(t, h)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	run := seedEntryRun(t, h, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the change."})
	if run.Mark != record.RunOpen || run.Kept.ID == "" || run.Claim != implementer.token {
		t.Fatalf("implementer run = %+v, want an open run of %s", run, implementer.token)
	}
	worker := h.stored(implementer.token)
	launch := record.ReportLaunch{Issue: key, Run: run.Kept.ID, Launch: worker.Generation, Claim: string(worker.Token),
		Role: string(worker.Role), Session: worker.Session, BindingID: "00000000-0000-4000-8000-000000000001"}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, prepared, err := record.PrepareReportLaunch(ctx, tx, launch); err != nil || !prepared {
			return fmt.Errorf("prepare launch: prepared %t, error %v", prepared, err)
		}
		if acknowledged, err := record.AcknowledgeReportLaunch(ctx, tx, launch); err != nil || !acknowledged {
			return fmt.Errorf("acknowledge launch: acknowledged %t, error %v", acknowledged, err)
		}
		if _, given, err := record.ChooseReportLaunch(ctx, tx, launch); err != nil || !given {
			return fmt.Errorf("give launch: given %t, error %v", given, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	kept, given, err := givenReportLaunchForTest(t.Context(), h, run.Kept.ID)
	if err != nil || !given {
		t.Fatalf("read the given report launch of run %s = %+v, %t, %v", run.Kept.ID, kept, given, err)
	}
	receipt := report.Receipt{
		ID: "00000000-0000-4000-8000-000000000002", Issue: key, Run: kept.Run, Launch: kept.Launch, Session: kept.Session,
		HandoffID: "00000000-0000-4000-8000-000000000003", HandoffVersion: 1, Status: report.Accepted,
		Facts: report.Facts{Summary: "implemented", Commit: headSHA, Body: implementer.report("implement", 1)},
	}
	testerStarts := func() int {
		t.Helper()
		var starts int
		if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester'`, key).Scan(&starts); err != nil {
			t.Fatal(err)
		}
		return starts
	}
	if starts := testerStarts(); starts != 0 {
		t.Fatalf("tester starts before the report = %d, want none", starts)
	}
	for _, read := range []string{"the accepted report", "the same report read again"} {
		if got, reason, err := complete(t.Context(), kept, receipt); got != report.Applied || reason != "" || err != nil {
			t.Fatalf("%s = %q, %q, %v; want applied", read, got, reason, err)
		}
	}
	assertIssuePhase(t, h, phase.Testing)
	if ended := entryRunOf(t, h, key, claim.RoleImplementer); ended.Kept.ID != receipt.Run || ended.Mark != record.RunEnded {
		t.Fatalf("implementer run after the report = %q (%s), want %q ended", ended.Kept.ID, ended.Mark, receipt.Run)
	}
	if named := recordsNamed(t, h, key, claim.RoleImplementer); !slices.Equal(named, []string{receipt.HandoffID}) {
		t.Fatalf("implementer rows name handoffs %q, want only the report's %s", named, receipt.HandoffID)
	}
	if starts := testerStarts(); starts != 1 {
		t.Fatalf("tester starts after the report and its replay = %d, want one", starts)
	}
}

type boundReportDispatch struct {
	dispatch.Client
	dispatch.RunReports
	launch    record.ReportLaunch
	receipt   report.Receipt
	onSubmit  func()
	cancelErr error
}

func (d *boundReportDispatch) SubmitRunReport(_ context.Context, issue, run string, got report.Submission) (report.Receipt, error) {
	want := d.launch
	facts := d.receipt.Facts
	if issue != want.Issue || run != want.Run || got.Launch != want.Launch || got.BindingID != want.BindingID ||
		got.Session != want.Session || got.Summary != facts.Summary || got.Verdict != facts.Verdict || got.Commit != facts.Commit ||
		got.Body != facts.Body || got.ReturnTo != nil || len(got.FailedTasks) != 0 {
		return report.Receipt{}, fmt.Errorf("unexpected report submission for %s/%s: %+v", issue, run, got)
	}
	if d.onSubmit != nil {
		d.onSubmit()
	}
	return d.receipt, nil
}

func (d *boundReportDispatch) CancelReportLaunch(_ context.Context, issue, run string, launch uint64) error {
	if want := d.launch; issue != want.Issue || run != want.Run || launch != want.Launch {
		return fmt.Errorf("unexpected cancellation of %s/%s launch %d", issue, run, launch)
	}
	return d.cancelErr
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
