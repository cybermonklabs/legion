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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestARefusedReturnWritesNoHandoffRecord(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	h, tester := lateFailOffItsLine(t)
	written := tester.report("test", 1)
	fail := func(returnTo *int) HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "the widget does not render", Verdict: "fail",
			Report: written, ReturnTo: returnTo}
	}
	refused(t, h.complete(fail(new(1))), http.StatusConflict, "RETURN_REFUSED")
	if writes := handoffWrites(h, root, "test"); len(writes) != 0 {
		t.Fatalf("Dispatch holds %d test records of %s after the core refused the fail, want none: %+v", len(writes), root, writes)
	}

	completion(t, h.complete(fail(nil)))
	writes := handoffWrites(h, root, "test")
	if len(writes) != 1 || writes[0].body != written {
		t.Fatalf("Dispatch holds %d test records of %s once the fail without returnTo was taken, want its one: %+v", len(writes), root, writes)
	}
	if named := recordsNamed(t, h, root, claim.RoleTester); !slices.Equal(named, []string{writes[0].record.ID}) {
		t.Fatalf("the tester's rows of %s name %q, want the taken fail's record %s alone", root, named, writes[0].record.ID)
	}
}

func TestAStaleEntrysRefusalWritesNoHandoffRecord(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, engine, implementer, tester := testingEntered(t)
	enterTestingAgain(t, h, engine, implementer)
	stale := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}
	for _, call := range []string{"the completion", "the same completion sent again"} {
		message := refused(t, h.complete(stale), http.StatusConflict, "HANDOFF_STALE_ENTRY")
		if !strings.Contains(message, "nothing was recorded") || strings.Contains(message, "Dispatch holds") {
			t.Fatalf("%s of the entry behind is refused %q, want the stale entry's words, which say nothing was recorded", call, message)
		}
		if writes := handoffWrites(h, key, "test"); len(writes) != 0 {
			t.Fatalf("Dispatch holds %d test records after %s of the entry behind, want none: %+v", len(writes), call, writes)
		}
	}
	if named := recordsNamed(t, h, key, claim.RoleImplementer); len(named) == 0 {
		t.Fatalf("no implementer row of %s names a record, want each taken round's", key)
	}

	takeStart(t, h, tester.token, key, claim.RoleTester)
	current := tester.report("test", 2)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass on the fix", Verdict: "pass", Report: current}))
	assertIssuePhase(t, h, phase.Reviewing)
	writes := handoffWrites(h, key, "test")
	if len(writes) != 1 || writes[0].body != current {
		t.Fatalf("Dispatch holds %d test records once the current entry's completion was taken, want its one: %+v", len(writes), writes)
	}
	if named := recordsNamed(t, h, key, claim.RoleTester); !slices.Equal(named, []string{writes[0].record.ID}) {
		t.Fatalf("the tester's rows of %s name %q, want the taken completion's record %s alone", key, named, writes[0].record.ID)
	}
}

func TestATakenCompletionWritesOneRecordItsRowNames(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	implementsWithPullRequest(t, h)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	report := implementer.report("implement", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: report}))
	assertIssuePhase(t, h, phase.Testing)
	writes := handoffWrites(h, key, "implement")
	if len(writes) != 1 || writes[0].body != report || writes[0].session != implementer.session {
		t.Fatalf("Dispatch holds %d implement records of %s after the taken completion, want its one, under the implementer's session: %+v", len(writes), key, writes)
	}
	if named := recordsNamed(t, h, key, claim.RoleImplementer); !slices.Equal(named, []string{writes[0].record.ID}) {
		t.Fatalf("the implementer's rows of %s name %q, want the taken completion's record %s", key, named, writes[0].record.ID)
	}
}

func TestARetryOfARefusalItsKeySpentWritesNoRecord(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	h, tester := lateFailOffItsLine(t)
	fail := func() HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "the widget does not render", Verdict: "fail",
			Report: tester.report("test", 1), ReturnTo: new(1)}
	}
	refused(t, h.complete(fail()), http.StatusConflict, "RETURN_REFUSED")
	refused(t, h.complete(fail()), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if writes := handoffWrites(h, root, "test"); len(writes) != 0 {
		t.Fatalf("Dispatch holds %d test records of %s after the refused fail and its retry, want none: %+v", len(writes), root, writes)
	}
}

func TestAChangedRetryOfARefusalItsKeySpentIsAnsweredAlreadyRecorded(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	h, tester := lateFailOffItsLine(t)
	fail := func(report string) HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "the widget does not render", Verdict: "fail",
			Report: report, ReturnTo: new(1)}
	}
	refused(t, h.complete(fail(tester.report("test", 1))), http.StatusConflict, "RETURN_REFUSED")
	refused(t, h.complete(fail(tester.report("test", 2))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if writes := handoffWrites(h, root, "test"); len(writes) != 0 {
		t.Fatalf("Dispatch holds %d test records of %s after the refused fail and its changed retry, want none: %+v", len(writes), root, writes)
	}
}

func TestAChangedRetryOfAnUnspentRefusalIsJudgedAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, engine, implementer, tester := testingEntered(t)
	enterTestingAgain(t, h, engine, implementer)
	stale := func(report string) HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: report}
	}
	refused(t, h.complete(stale(tester.report("test", 1))), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	refused(t, h.complete(stale(tester.report("test", 2))), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	if writes := handoffWrites(h, key, "test"); len(writes) != 0 {
		t.Fatalf("Dispatch holds %d test records after the stale completion and its changed retry, want none: %+v", len(writes), writes)
	}
}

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

func TestARefusalAfterTheRecordNamesTheRecordAndLogsIt(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, engine, implementer, tester := testingEntered(t)

	enteredAgain := false
	h.handoffs.beforeHandoff = func(write dispatch.HandoffWrite) {
		if write.Phase != "test" || enteredAgain {
			return
		}
		enteredAgain = true
		enterTestingAgain(t, h, engine, implementer)
	}
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	if !enteredAgain {
		t.Fatal("the route wrote no test record, want the one the core's judgment let it write")
	}
	writes := handoffWrites(h, key, "test")
	if len(writes) != 1 {
		t.Fatalf("Dispatch holds %d test records, want the one written between the judgment and the apply: %+v", len(writes), writes)
	}
	wrote := writes[0].record
	for _, want := range []string{"nothing was recorded", wrote.ID, "version 1", "the workflow did not take that record"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal after the record says %q, want it to say %q", message, want)
		}
	}
	if named := recordsNamed(t, h, key, claim.RoleTester); slices.Contains(named, wrote.ID) {
		t.Fatalf("the tester's rows of %s name %q, want none to name %s, which the workflow did not take", key, named, wrote.ID)
	}
	if lines := h.serverLog.lines(refusedAfterRecordLine, "issue="+key, "handoffId="+wrote.ID, "handoffVersion=1", "code=HANDOFF_STALE_ENTRY"); len(lines) != 1 {
		t.Fatalf("the server logged %d lines %q for %s's record %s, want one:\n%s", len(lines), refusedAfterRecordLine, key, wrote.ID, h.serverLog.String())
	}
	if lines := h.serverLog.lines(refusedAfterRecordLine); len(lines) != 1 {
		t.Fatalf("the server logged %d lines %q, want the one of the race alone:\n%s", len(lines), refusedAfterRecordLine, h.serverLog.String())
	}
}

const refusedAfterRecordLine = "api: the workflow refused a completion after its handoff record was written"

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

func enterTestingAgain(t *testing.T, h *harness, engine *workflow.Engine, implementer liveClaim) {
	t.Helper()
	const key = "LEGION-208"
	if result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "api", "move-back", intake.BackwardMove{Issue: key,
		Requester: claim.RoleTester, To: phase.Implementing, Reason: "the fix does not cover the empty list"}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the tester's move back = %+v, %v", result.Refusal, err)
	}
	takeStart(t, h, implementer.token, key, claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "covered the empty list", Commit: headSHA,
		Report: implementer.report("implement", 2)}))
	assertIssuePhase(t, h, phase.Testing)
}

func testingEntered(t *testing.T) (*harness, *workflow.Engine, liveClaim, liveClaim) {
	t.Helper()
	h, engine, _ := newEntryHarness(t)
	implementer, tester := enterTesting(t, h)
	return h, engine, implementer, tester
}

func enterTesting(t *testing.T, h *harness) (liveClaim, liveClaim) {
	t.Helper()
	const key = "LEGION-208"
	implementsWithPullRequest(t, h)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	takeStart(t, h, tester.token, key, claim.RoleTester)
	return implementer, tester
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

func TestDirectAndLegacyHandoffsShareOneDaemonCompletion(t *testing.T) {
	t.Parallel()
	f := newBoundReportFixture(t)
	waiting := make(chan string, 1)
	f.locks.Waiting = func(issue string) { waiting <- issue }
	receipt := f.dispatch.receipt
	req := HandoffCompleteRequest{GrantID: f.tester.grant(t), Summary: receipt.Summary,
		Verdict: receipt.Verdict, Commit: receipt.Commit, Report: receipt.Body}

	forwarded, confirm := make(chan struct{}), make(chan struct{})
	f.dispatch.onSubmit = func() {
		close(forwarded)
		<-confirm
	}
	defer func() {
		select {
		case <-confirm:
		default:
			close(confirm)
		}
	}()
	legacy := make(chan *httptest.ResponseRecorder, 1)
	go func() { legacy <- f.h.complete(req) }()
	select {
	case <-forwarded:
	case answer := <-legacy:
		t.Fatalf("legacy completion never submitted the bound report: %d %s", answer.Code, answer.Body)
	case <-time.After(10 * time.Second):
		t.Fatal("legacy completion did not forward the report")
	}
	direct := make(chan error, 1)
	go func() {
		unlock := f.locks.Lock(receipt.Issue)
		defer unlock()
		got, reason, err := f.completer(t.Context(), f.dispatch.launch, receipt)
		if got != report.Applied || reason != "" || err != nil {
			err = fmt.Errorf("direct receipt consumption = %q, %q, %v; want applied", got, reason, err)
		}
		direct <- err
	}()
	expectReportReaderWait(t, waiting, receipt.Issue)
	close(confirm)
	completion(t, <-legacy)
	if err := <-direct; err != nil {
		t.Fatal(err)
	}
	f.assertApplied(t)
}

func TestDirectReportCanApplyBeforeTheLegacyForwardCompletes(t *testing.T) {
	t.Parallel()
	f := newBoundReportFixture(t)
	receipt := f.dispatch.receipt
	req := HandoffCompleteRequest{GrantID: f.tester.grant(t), Summary: receipt.Summary,
		Verdict: receipt.Verdict, Commit: receipt.Commit, Report: receipt.Body}
	waiting := make(chan string, 1)
	f.locks.Waiting = func(issue string) { waiting <- issue }
	releaseReader := sync.OnceFunc(f.locks.Lock(receipt.Issue))
	defer releaseReader()
	legacy := make(chan *httptest.ResponseRecorder, 1)
	go func() { legacy <- f.h.complete(req) }()
	expectReportReaderWait(t, waiting, receipt.Issue)
	f.consume(t, report.Applied)
	releaseReader()
	completion(t, <-legacy)
	f.assertApplied(t)
}

func expectReportReaderWait(t *testing.T, waiting <-chan string, issue string) {
	t.Helper()
	select {
	case queued := <-waiting:
		if queued != issue {
			t.Fatalf("a completion waited on issue %s, want %s", queued, issue)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("a completion did not wait for the shared lock of %s", issue)
	}
}

func TestAnAcceptedReportCannotAdvanceAStoppedTask(t *testing.T) {
	t.Parallel()
	t.Run("current task", func(t *testing.T) {
		f := newBoundReportFixture(t)
		f.consume(t, report.Applied)
		f.assertApplied(t)
	})
	t.Run("stopped task", func(t *testing.T) {
		f := newBoundReportFixture(t)
		key := f.dispatch.launch.Issue
		architect := newLiveClaim(t, f.h, key, claim.RoleArchitect)
		stopped := stopTask(f.h, architect.grant(t), key, f.task)
		if stopped.Code != http.StatusOK {
			t.Fatalf("stop task %s = %d %s, want 200", f.task, stopped.Code, stopped.Body)
		}
		if launch, found, err := givenReportLaunchForTest(t.Context(), f.h, f.dispatch.launch.Run); err != nil || found {
			t.Fatalf("read the stopped run's bound launch = %+v, %t, %v; want no live binding", launch, found, err)
		}

		f.consume(t, "")

		assertIssuePhase(t, f.h, phase.Held)
		var state record.TaskState
		if err := f.h.store.Pool().QueryRow(t.Context(), `select state from plan_tasks
			where issue = $1 and generation = 1 and task = $2`, key, f.task).Scan(&state); err != nil {
			t.Fatalf("read the stopped task: %v", err)
		}
		if state != record.TaskStopped {
			t.Fatalf("task %s after the accepted receipt was read = %s, want stopped", f.task, state)
		}
		if run := entryRunOf(t, f.h, key, claim.RoleTester); run.Kept.ID != f.dispatch.launch.Run || run.Mark != record.RunEnded {
			t.Fatalf("tester run after the accepted receipt = %q (%s), want %q still ended", run.Kept.ID, run.Mark, f.dispatch.launch.Run)
		}
		if named := recordsNamed(t, f.h, key, claim.RoleTester); len(named) != 0 {
			t.Fatalf("stopped tester's rows name handoffs %q, want none", named)
		}
		if starts := f.reviewerStarts(t); len(starts) != 0 {
			t.Fatalf("stopped task queued reviewer starts %v, want none", starts)
		}
		f.assertNoExtraLegacyHandoff(t)
	})
	t.Run("Dispatch unavailable during stop", func(t *testing.T) {
		f := newBoundReportFixture(t)
		f.dispatch.cancelErr = fmt.Errorf("Dispatch is unavailable")
		launch := f.dispatch.launch
		architect := newLiveClaim(t, f.h, launch.Issue, claim.RoleArchitect)
		stopped := stopTask(f.h, architect.grant(t), launch.Issue, f.task)
		if stopped.Code != http.StatusOK || stopped.Header().Get("Legion-Task-Stop-Warning") == "" {
			t.Fatalf("stop without Dispatch = %d %s, warning %q, want 200 with retirement still pending",
				stopped.Code, stopped.Body, stopped.Header().Get("Legion-Task-Stop-Warning"))
		}
		var pending int
		if err := f.h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
			where issue = $1 and kind = 'report_read' and payload->>'run' = $2
			and (payload->>'launch')::bigint = $3 and payload->>'cancel' = 'true'`,
			launch.Issue, launch.Run, launch.Launch).Scan(&pending); err != nil || pending != 1 {
			t.Fatalf("queued retirement for the stopped launch = %d, %v; want one durable retirement", pending, err)
		}
		f.consume(t, "")
		assertIssuePhase(t, f.h, phase.Held)
	})
	t.Run("Dispatch no longer holds the exact launch", func(t *testing.T) {
		f := newBoundReportFixture(t)
		f.dispatch.cancelErr = &dispatch.Error{Status: http.StatusNotFound, Code: "RUN_REPORT_NOT_FOUND"}
		launch := f.dispatch.launch
		architect := newLiveClaim(t, f.h, launch.Issue, claim.RoleArchitect)
		stopped := stopTask(f.h, architect.grant(t), launch.Issue, f.task)
		if stopped.Code != http.StatusOK || stopped.Header().Get("Legion-Task-Stop-Warning") != "" {
			t.Fatalf("stop with no remote binding = %d %s, warning %q, want 200 with retirement confirmed",
				stopped.Code, stopped.Body, stopped.Header().Get("Legion-Task-Stop-Warning"))
		}
		if _, found, err := givenReportLaunchForTest(t.Context(), f.h, launch.Run); err != nil || found {
			t.Fatalf("read stopped launch = %t, %v, want no live local binding", found, err)
		}
	})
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

type boundReportFixture struct {
	h         *harness
	tester    liveClaim
	task      string
	dispatch  *boundReportDispatch
	locks     *issuelock.Locks
	completer ReportCompleter
}

func newBoundReportFixture(t *testing.T) boundReportFixture {
	t.Helper()
	board := &boundReportDispatch{}
	locks := &issuelock.Locks{}
	var complete ReportCompleter
	h, _, _ := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, func(opts *Options) {
		board.Client = opts.Dispatch
		opts.Dispatch = board
		opts.IssueLocks = locks
		complete = NewReportCompleter(*opts)
	})
	_, tester := enterTesting(t, h)
	key := tester.issue
	run := entryRunOf(t, h, key, claim.RoleTester)
	if run.Mark != record.RunOpen || !run.Kept.Reportable || run.Kept.ID == "" || run.Claim != tester.token {
		t.Fatalf("tester run = %+v, want an open, reportable run for %s", run, tester.token)
	}
	worker := h.stored(tester.token)
	launch := record.ReportLaunch{Issue: key, Run: run.Kept.ID, Launch: worker.Generation, Claim: string(worker.Token),
		Role: string(worker.Role), Session: worker.Session, BindingID: "00000000-0000-4000-8000-000000000001"}
	ctx := t.Context()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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
	kept, given, err := givenReportLaunchForTest(ctx, h, run.Kept.ID)
	if err != nil || !given {
		t.Fatalf("read the given report launch of run %s = %+v, %t, %v", run.Kept.ID, kept, given, err)
	}
	board.launch = kept
	board.receipt = report.Receipt{
		ID: "00000000-0000-4000-8000-000000000002", Issue: key, Run: kept.Run, Launch: kept.Launch, Session: kept.Session,
		HandoffID: "00000000-0000-4000-8000-000000000003", HandoffVersion: 1, Status: report.Accepted,
		Facts: report.Facts{Summary: "tests pass", Verdict: "pass", Commit: headSHA, Body: tester.report("test", 1)},
	}
	f := boundReportFixture{h: h, tester: tester, task: run.Ref.Task().String(), dispatch: board, locks: locks, completer: complete}
	if starts := f.reviewerStarts(t); len(starts) != 0 {
		t.Fatalf("reviewer starts before the receipt is consumed = %v, want none", starts)
	}
	return f
}

func (f boundReportFixture) consume(t *testing.T, want string) {
	t.Helper()
	got, reason, err := f.completer(t.Context(), f.dispatch.launch, f.dispatch.receipt)
	if got != want || reason != "" || err != nil {
		t.Fatalf("consume receipt %s = %q, %q, %v; want status %q and no error", f.dispatch.receipt.ID, got, reason, err, want)
	}
}

func (f boundReportFixture) assertApplied(t *testing.T) int64 {
	t.Helper()
	key, receipt := f.dispatch.launch.Issue, f.dispatch.receipt
	assertIssuePhase(t, f.h, phase.Reviewing)
	if named := recordsNamed(t, f.h, key, claim.RoleTester); !slices.Equal(named, []string{receipt.HandoffID}) {
		t.Fatalf("tester rows name handoffs %q, want only the receipt's %s", named, receipt.HandoffID)
	}
	if run := entryRunOf(t, f.h, key, claim.RoleTester); run.Kept.ID != receipt.Run || run.Mark != record.RunEnded {
		t.Fatalf("tester run = %q (%s), want %q ended", run.Kept.ID, run.Mark, receipt.Run)
	}
	f.assertNoExtraLegacyHandoff(t)
	starts := f.reviewerStarts(t)
	if len(starts) != 1 {
		t.Fatalf("reviewer starts of task %s = %v, want exactly one", f.task, starts)
	}
	_, start := queuedStart(t, f.h, key, claim.RoleReviewer)
	next := entryRunOf(t, f.h, key, claim.RoleReviewer)
	if start.PlanTask != f.task || next.Mark != record.RunOpen || next.Ref.Task().String() != f.task ||
		start.Entry == 0 || start.Entry != next.Entry.Entry {
		t.Fatalf("reviewer start %+v does not name the open reviewer run %+v of task %s", start, next, f.task)
	}
	return starts[0]
}

func (f boundReportFixture) reviewerStarts(t *testing.T) []int64 {
	t.Helper()
	rows, err := f.h.store.Pool().Query(t.Context(), `select id from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'reviewer'
		order by id`, f.dispatch.launch.Issue)
	if err != nil {
		t.Fatalf("read reviewer starts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("scan reviewer starts: %v", err)
	}
	return ids
}

func (f boundReportFixture) assertNoExtraLegacyHandoff(t *testing.T) {
	t.Helper()
	if writes := f.h.handoffs.written; len(writes) != 1 || writes[0].phase != "implement" {
		t.Fatalf("legacy handoffs = %+v, want only the implementation handoff from setup", writes)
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
