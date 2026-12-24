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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

// The completion route writes a completion's handoff record to Dispatch only once the workflow core
// has judged that it takes the completion (answerCompletion): a completion the core refuses for
// what the issue holds when it is sent leaves no record in Dispatch, which every refusal's "nothing
// was recorded" says.

// A tester's fail that names a step its task cannot return to is refused RETURN_REFUSED, its key
// spent, and Dispatch takes no record of its report. The same fail without returnTo, a new key, is
// taken, and Dispatch holds that completion's record alone, which the tester's row names.
func TestARefusedReturnWritesNoHandoffRecord(t *testing.T) {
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

// A tester's completion of the testing entry behind the one the phase is on (the scenario of
// TestAStaleEntrysCompletionDoesNotTakeTheNextTestingPhases) is refused HANDOFF_STALE_ENTRY, its key
// unspent, with the words it always had, and Dispatch takes no record of its report, nor when the
// same call is made again and judged again. The new entry's completion, a report of its own, is
// taken, and Dispatch holds its record alone, which the tester's row names.
func TestAStaleEntrysRefusalWritesNoHandoffRecord(t *testing.T) {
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

// The control of the two above: a completion the core takes writes its handoff record once, under
// its key, and the core's row of the step names that record.
func TestATakenCompletionWritesOneRecordItsRowNames(t *testing.T) {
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

// A refusal the core spent (RETURN_REFUSED) marks its key processed, so the same completion sent
// again is answered HANDOFF_ALREADY_RECORDED; that retry writes no record either, since none was
// written for the refusal, and a write now would be the refused completion's first record.
func TestARetryOfARefusalItsKeySpentWritesNoRecord(t *testing.T) {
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

// The same refused fail sent again with another report, under the key the core spent on its
// refusal, is answered HANDOFF_ALREADY_RECORDED, as the identical retry is: no record holds that
// key to tell the reports apart, since none was written for the refusal (answerKeyApplied). Dispatch
// still holds no record.
func TestAChangedRetryOfARefusalItsKeySpentIsAnsweredAlreadyRecorded(t *testing.T) {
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

// A tester's completion of the testing entry behind the one the phase is on is refused
// HANDOFF_STALE_ENTRY, which leaves its key unspent, and the same call sent again with another
// report is judged again: no record holds the key, so Dispatch has no first report to refuse it by
// (HANDOFF_RETRY_CHANGED), and the core refuses it HANDOFF_STALE_ENTRY on its own. Dispatch still
// holds no test record.
func TestAChangedRetryOfAnUnspentRefusalIsJudgedAgain(t *testing.T) {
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

// Two copies of one implementer completion share a key (the same commit, no verdict) and carry two
// reports. The second copy is sent first, and while it reads GitHub the first copy is sent and
// answered whole, after the second copy read its key as unapplied. One copy is taken and the other
// is refused HANDOFF_RETRY_CHANGED, as a changed retry of a taken completion is, and Dispatch holds
// one implement record.
func TestAChangedCopyRacingItsFirstIsRefusedRetryChanged(t *testing.T) {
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
		Handlers: []intake.Handler{engine}, Completions: h.completions, Dispatch: h.handoffs,
		Acceptance: engine, AcceptanceRetryWait: time.Millisecond,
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

// The race the judgment leaves open: the core judges that it takes the tester's completion of the
// testing entry it serves, and while Dispatch takes the record the tester's own move back and the
// implementer's next round enter testing again. The apply that follows refuses the completion
// HANDOFF_STALE_ENTRY, and the refusal names the record the route wrote and says that the workflow
// did not take it; the route logs one line naming the issue and that record, so how often it
// happens is counted.
func TestARefusalAfterTheRecordNamesTheRecordAndLogsIt(t *testing.T) {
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

// refusedAfterRecordLine is the message of the line the route logs for a completion the workflow
// refused after the route wrote its handoff record.
const refusedAfterRecordLine = "api: the workflow refused a completion after its handoff record was written"

// implementsWithPullRequest records LEGION-208 in implementing with its pull request open at head.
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

// enterTestingAgain is the tester's move back to implementing and the implementer's next round,
// which takes LEGION-208 into testing again, on its next entry, while the tester's claim still
// serves the entry before it.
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

// testingEntered is LEGION-208's implementer's round, which takes it into testing, and its tester
// taking that entry's task. It answers the harness, the engine, the implementer and the tester.
func testingEntered(t *testing.T) (*harness, *workflow.Engine, liveClaim, liveClaim) {
	t.Helper()
	const key = "LEGION-208"
	h, engine, _ := newEntryHarness(t)
	implementsWithPullRequest(t, h)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	takeStart(t, h, tester.token, key, claim.RoleTester)
	return h, engine, implementer, tester
}

// handoffWrites is each handoff record of word on issue the harness's Dispatch holds, in the order
// it took them.
func handoffWrites(h *harness, issue, word string) []writtenHandoff {
	var of []writtenHandoff
	for _, w := range h.handoffs.written {
		if w.issue == issue && w.phase == word {
			of = append(of, w)
		}
	}
	return of
}

// recordsNamed is the handoff record each of role's phases rows on key names, those that name one.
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
