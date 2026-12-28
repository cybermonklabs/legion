package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const headSHA = "c0de0000000000000000000000000000000000ff"

const pushedSHA = "b0de0000000000000000000000000000000000ee"

const forkHeadSHA = "f0f0000000000000000000000000000000000f0f"

type handoffTokens struct{}

func (handoffTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(role) + "-token-for-" + owner, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t handoffTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease := appauth.Lease{Token: string(role) + "-token-for-" + owner + "-read", ExpiresAt: time.Now().Add(time.Hour)}
	return lease, nil
}

func (handoffTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme", "sjawhar"}, nil
}

type handoffGitHub struct {
	url            string
	mu             sync.Mutex
	repo           string
	fail           map[string]int
	pullHead       string
	mergeableState string
	pullState      string
	merged         bool
	pullUpdatedAt  time.Time
	pullFiles      string
	fork           bool
	bearers        []string
	served         []string
}

func newHandoffGitHub(t *testing.T) *handoffGitHub {
	t.Helper()
	g := &handoffGitHub{
		fail: map[string]int{}, repo: "acme/widgets",
		pullFiles: `[{"filename":"src/main.go"}]`,
		pullHead:  headSHA, mergeableState: "clean", pullState: "open", pullUpdatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC),
	}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.bearers = append(g.bearers, r.Header.Get("Authorization"))
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+g.repo+"/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		g.served = append(g.served, path)
		for prefix, status := range g.fail {
			if strings.HasPrefix(path, prefix) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
				return
			}
		}
		switch path {
		case "pulls/42":
			_, _ = fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"ref":"main"},"mergeable_state":%q,"state":%q,"merged":%t,"updated_at":%q}`,
				g.pullHead, g.mergeableState, g.pullState, g.merged, g.pullUpdatedAt.Format(time.RFC3339))
		case "pulls":
			owner, _, _ := strings.Cut(g.repo, "/")
			var listed []string
			if g.fork {
				listed = append(listed, fmt.Sprintf(`{"number":43,"state":"open","html_url":"https://github.com/%s/pull/43","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}`,
					g.repo, forkHeadSHA, owner+"/widgets-fork", g.repo, g.pullUpdatedAt.Format(time.RFC3339)))
			}
			if g.pullState == "open" {
				listed = append(listed, fmt.Sprintf(`{"number":42,"state":"open","html_url":"https://github.com/%s/pull/42","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}`,
					g.repo, g.pullHead, g.repo, g.repo, g.pullUpdatedAt.Format(time.RFC3339)))
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(listed, ","))
		case "pulls/42/files":
			_, _ = io.WriteString(w, g.pullFiles)
		default:
			http.NotFound(w, r)
		}
	}})
	return g
}

func (g *handoffGitHub) set(change func(g *handoffGitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

func (g *handoffGitHub) serves() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.served...)
}

func newHandoffHarness(t *testing.T, github *handoffGitHub, grants *credential.Grants, refusal *intake.Refusal) (*harness, *factRecorder) {
	t.Helper()
	return newHandoffHarnessWith(t, github, grants, refusal, nil)
}

func newHandoffHarnessWith(t *testing.T, github *handoffGitHub, grants *credential.Grants, refusal *intake.Refusal, adjust func(*Options)) (*harness, *factRecorder) {
	t.Helper()
	h := newHarness(t)
	if grants == nil {
		grants = credential.New(nil)
	}
	facts := &factRecorder{refusal: refusal}
	h.handoffs = &statusRecorder{}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: grants, Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: h.handoffs, PluginRelaunchable: true,
		Tokens: handoffTokens{}, GitHubAPI: github.url, HandoffCompleted: facts.completed,
	}
	if adjust != nil {
		adjust(&opts)
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	return h, facts
}

func (c liveClaim) report(word string, attempt int) string {
	return fmt.Sprintf(`{"phase":%q,"attempt":%d,"session":%q}`, word, attempt, c.session)
}

func (h *harness) writtenRecord(body string) dispatch.Handoff {
	h.t.Helper()
	for _, written := range h.handoffs.written {
		if written.body == body {
			return written.record
		}
	}
	h.t.Fatalf("the daemon wrote no handoff record of %s; it wrote %+v", body, h.handoffs.written)
	return dispatch.Handoff{}
}

func newWorkflowHandoffHarness(t *testing.T, github *handoffGitHub, logs io.Writer, adjust ...func(*Options)) *harness {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := handoffEngine()
	h.handoffs = &statusRecorder{}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Dispatch: h.handoffs, Log: slog.New(slog.NewTextHandler(logs, nil)),
		Tokens: handoffTokens{}, GitHubAPI: github.url, Completions: workflowCompletions(h, records, engine),
	}
	for _, change := range adjust {
		change(&opts)
	}
	h.completions = opts.Completions
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	return h
}

func handoffEngine() *workflow.Engine {
	return handoffEngineWithStepAgent(nil)
}

func handoffEngineWithStepAgent(read func(context.Context, pgx.Tx, claim.Token) workflow.StepAgent) *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), StepAgent: read}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
}

func seedIssueAt(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	seedIssueOn(t, h, key, at, "acme/widgets")
}

func seedIssueOn(t *testing.T, h *harness, key string, at phase.Phase, repo string) {
	t.Helper()
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key, Project: testProject, Title: key, Generation: 1, Status: "in_progress",
	}, at)
}

func seedPullRequest(t *testing.T, h *harness, key, head string) {
	t.Helper()
	seedPullRequestAt(t, h, key, head, time.Time{})
}

func seedPullRequestAt(t *testing.T, h *harness, key, head string, at time.Time) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, HeadSHA: head, HeadUpdatedAt: at,
		})
	})
	if err != nil {
		t.Fatalf("seed the pull request of %s: %v", key, err)
	}
}

func (h *harness) complete(req HandoffCompleteRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", req, nil)
}

func (h *harness) completeRaw(grant, members string) *httptest.ResponseRecorder {
	h.t.Helper()
	encoded, err := json.Marshal(grant)
	if err != nil {
		h.t.Fatalf("encode the grant: %v", err)
	}
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", fmt.Sprintf(`{"grantId":%s,"verdict":""%s}`, encoded, members), nil)
}

func refused(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) string {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var failure Failure
	decodeInto(t, recorder, &failure)
	if failure.Code != code || failure.Error == "" {
		t.Fatalf("failure = %+v, want code %s and a sentence", failure, code)
	}
	return failure.Error
}

func refusedSaying(t *testing.T, recorder *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	if got := refused(t, recorder, status, code); got != message {
		t.Fatalf("the %s refusal says %q, want %q", code, got, message)
	}
}

func completion(t *testing.T, recorder *httptest.ResponseRecorder) HandoffCompleteResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("handoff = %d: %s", recorder.Code, recorder.Body)
	}
	var response HandoffCompleteResponse
	decodeInto(t, recorder, &response)
	return response
}

func lastCompletion(t *testing.T, facts *factRecorder) intake.HandoffComplete {
	t.Helper()
	recorded := facts.recorded()
	if len(recorded) == 0 {
		t.Fatal("no fact reached the intake")
	}
	fact, ok := recorded[len(recorded)-1].(intake.HandoffComplete)
	if !ok {
		t.Fatalf("the fact recorded is %T, want a completion", recorded[len(recorded)-1])
	}
	return fact
}

func handoffRecord(t *testing.T, h *harness, key string) (phase.Phase, *record.PhaseRow, *record.PullRequest) {
	t.Helper()
	var at phase.Phase
	var pr *record.PullRequest
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(context.Background(), tx, key)
		if err != nil {
			return err
		}
		at = issue.Phase
		pr, err = records.PullRequestOnBranch(context.Background(), tx, key, claim.IssueBranch(key))
		return err
	}); err != nil {
		t.Fatalf("read the records of %s: %v", key, err)
	}
	return at, phaseRowOf(t, h, key, claim.RoleImplementer), pr
}

func phaseRowOf(t *testing.T, h *harness, key string, role claim.Role) *record.PhaseRow {
	t.Helper()
	var found *record.PhaseRow
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(context.Background(), tx, key)
		for _, row := range rows {
			if row.Role == role {
				found = &row
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the phases of %s: %v", key, err)
	}
	return found
}

func TestUnboundHandoffRequiresAnImportedClaim(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	answer := h.complete(HandoffCompleteRequest{
		GrantID: implementer.grant(t),
		Summary: "implemented",
		Commit:  headSHA,
		Report:  implementer.report("implement", 2),
	})
	if answer.Code != http.StatusConflict {
		t.Errorf("handoff for an unimported claim = %d %s, want conflict", answer.Code, answer.Body)
	}
	assertIssuePhase(t, h, phase.Implementing)
	assertNoStagedHandoff(t, h, key)
	if writes := h.handoffs.written; len(writes) != 0 {
		t.Errorf("handoff for an unimported claim wrote %+v, want no report", writes)
	}
	if served := github.serves(); len(served) != 0 {
		t.Errorf("handoff for an unimported claim read GitHub endpoints %v", served)
	}
}

func TestAPlanRatingDoesNotLetAnUnimportedClaimComplete(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	answer := h.complete(HandoffCompleteRequest{
		GrantID:    implementer.grant(t),
		Summary:    "implemented",
		Commit:     headSHA,
		Report:     implementer.report("implement", 2),
		PlanRating: new(3),
		PlanReason: new("The plan fit the work."),
	})
	if answer.Code != http.StatusConflict {
		t.Errorf("rated handoff for an unimported claim = %d %s, want conflict", answer.Code, answer.Body)
	}
	assertIssuePhase(t, h, phase.Implementing)
	if writes := h.handoffs.written; len(writes) != 0 {
		t.Errorf("rated handoff for an unimported claim wrote %+v, want no report", writes)
	}
	if served := github.serves(); len(served) != 0 {
		t.Errorf("rated handoff for an unimported claim read GitHub endpoints %v", served)
	}
}

func TestAnImportedLaunchDoesNotRestageAnAcceptedLegacyReport(t *testing.T) {
	t.Parallel()
	for _, sealed := range []bool{false, true} {
		t.Run(fmt.Sprintf("sealed=%t", sealed), func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			const key, attempt = "LEGION-208", "4ba073b6-6dda-4e4e-aec2-04aee6742c24"
			seedIssueAt(t, h, key, phase.Reviewing)
			worker := newLiveClaim(t, h, key, claim.RoleReviewer)
			generation := seedImportedHandoffClaim(t, h, worker, claim.RoleReviewer, attempt)
			body := worker.report("review", 2)
			at := time.Now()
			// The released writer retained the review before the decision arrived.
			// Its run, and therefore the captured launch, can still be open.
			if _, err := h.store.Pool().Exec(t.Context(), `
				update task_workflow_imports set legacy = jsonb_set(
					jsonb_set(jsonb_set(legacy, '{runs,0,entry}', '1'), '{runs,0,started_at}', to_jsonb($5::timestamptz)),
					'{phases}', jsonb_build_array(jsonb_build_object(
						'step_task', 'default', 'step_place', 1, 'entry', 1, 'role', 'reviewer', 'claim', $2::text,
						'handoff_session', $3::text, 'handoff_commit', $4::text, 'completed_at', $5::timestamptz,
						'handoff_record', '3ee813a5-bad3-4cd5-a214-d9907c4412dd', 'handoff_version', 1,
						'handoff_report', $6::text, 'summary', 'reviewed')))
				where issue = $1`, key, worker.token, worker.session, headSHA, at, body); err != nil {
				t.Fatal(err)
			}
			if sealed {
				if _, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports set payload = jsonb_build_object('attempts',
					jsonb_build_array(jsonb_build_object('id', $2::text, 'current', true, 'launches',
						jsonb_build_array(jsonb_build_object('number', $3::bigint, 'session', $4::text, 'agent_key', $5::text)))))
					where issue = $1`, key, attempt, generation, worker.session, worker.token); err != nil {
					t.Fatal(err)
				}
			}
			answer := h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "reviewed", Commit: headSHA, Report: body})
			refused(t, answer, http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			changed := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "a different review", Commit: headSHA, Report: body}
			refused(t, h.complete(changed), http.StatusConflict, retryChangedCode)
			assertNoStagedHandoff(t, h, key)
		})
	}
}

func TestAnImportedReplayIsJudgedByTheRecordThatKeepsEachFact(t *testing.T) {
	t.Parallel()
	h, _, facts := newEntryHarness(t)
	const key, attempt = "LEGION-208", "4ba073b6-6dda-4e4e-aec2-04aee6742c24"
	seedIssueAt(t, h, key, phase.Testing)
	seedPullRequest(t, h, key, headSHA)
	seedEntry(t, h, key, claim.RoleTester, 1)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test "+key, 1, 1)
	generation := seedImportedHandoffClaim(t, h, tester, claim.RoleTester, attempt)
	body := tester.report("test", 1)
	at := time.Now()
	// The released writer kept this failing report while the tester's run,
	// and so the captured launch, was still open.
	if _, err := h.store.Pool().Exec(t.Context(), `
		update task_workflow_imports set legacy = jsonb_set(
			jsonb_set(jsonb_set(legacy, '{runs,0,entry}', '1'), '{runs,0,started_at}', to_jsonb($5::timestamptz)),
			'{phases}', jsonb_build_array(jsonb_build_object(
				'step_task', 'default', 'step_place', 1, 'entry', 1, 'role', 'tester', 'claim', $2::text,
				'handoff_session', $3::text, 'handoff_commit', $4::text, 'completed_at', $5::timestamptz,
				'handoff_record', '3ee813a5-bad3-4cd5-a214-d9907c4412dd', 'handoff_version', 1,
				'handoff_report', $6::text, 'summary', 'tests fail', 'verdict', 'fail')))
		where issue = $1`, key, tester.token, tester.session, headSHA, at, body); err != nil {
		t.Fatal(err)
	}
	earlier := HandoffCompleteRequest{Summary: "tests fail", Verdict: "fail", Commit: headSHA, Report: body,
		ReturnTo: new(1), FailedTasks: []string{"default"}}
	refusedAs := func(code string, change func(*HandoffCompleteRequest)) {
		t.Helper()
		again := earlier
		again.GrantID, again.FailedTasks = tester.grant(t), slices.Clone(earlier.FailedTasks)
		if change != nil {
			change(&again)
		}
		refused(t, h.complete(again), http.StatusConflict, code)
	}

	// The archived phase row keeps neither returnTo nor failedTasks, and the
	// earlier writer has taken no completion at this place yet.
	refusedAs("HANDOFF_NO_RUN", nil)
	refusedAs("HANDOFF_NO_RUN", func(r *HandoffCompleteRequest) { r.FailedTasks = nil })
	refusedAs("HANDOFF_NO_RUN", func(r *HandoffCompleteRequest) { r.ReturnTo = nil })
	refusedAs(retryChangedCode, func(r *HandoffCompleteRequest) { r.Summary = "tests still fail" })
	refusedAs(retryChangedCode, func(r *HandoffCompleteRequest) { r.Verdict, r.ReturnTo, r.FailedTasks = "pass", nil, nil })

	seedPositionalHandoff(t, h, tester, claim.RoleTester, earlier)
	refusedAs("HANDOFF_ALREADY_RECORDED", nil)
	refusedAs(retryChangedCode, func(r *HandoffCompleteRequest) { r.FailedTasks = []string{"another"} })
	refusedAs(retryChangedCode, func(r *HandoffCompleteRequest) { r.ReturnTo = new(2) })
	refusedAs(retryChangedCode, func(r *HandoffCompleteRequest) { r.ReturnTo, r.FailedTasks = nil, nil })
	refusedAs(retryChangedCode, func(r *HandoffCompleteRequest) { r.Summary = "tests still fail" })

	// The same claim in another process is not the archived launch.
	archivedProcess := func(generation uint64, session string) {
		t.Helper()
		if _, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports set legacy = jsonb_set(jsonb_set(legacy,
			'{claims,0,generation}', to_jsonb($2::bigint)), '{claims,0,session}', to_jsonb($3::text)) where issue = $1`,
			key, generation, session); err != nil {
			t.Fatalf("set the archived launch's process: %v", err)
		}
	}
	archivedProcess(generation+1, tester.session)
	refusedAs("HANDOFF_NO_RUN", nil)
	archivedProcess(generation, "ses_another_process")
	refusedAs("HANDOFF_NO_RUN", nil)
	archivedProcess(generation, tester.session)
	moved := earlier
	moved.GrantID = tester.grant(t)
	tag, err := h.store.Pool().Exec(t.Context(), `update claims set generation = generation + 1 where token = $1 and generation = $2`, tester.token, generation)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance the persisted process generation: %s (%v)", tag, err)
	}
	refused(t, h.complete(moved), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")

	assertNoStagedHandoff(t, h, key)
	for _, fact := range facts.recorded() {
		if completed, ok := fact.(intake.HandoffComplete); ok && completed.Role == claim.RoleTester {
			t.Fatalf("a replay of the imported launch reached the old phase writer: %+v", completed)
		}
	}
}

// seedPositionalHandoff records that the earlier positional writer took this
// completion from the claim at its current place, under the key it gave it.
func seedPositionalHandoff(t *testing.T, h *harness, worker liveClaim, role claim.Role, earlier HandoffCompleteRequest) {
	t.Helper()
	location := completionLocation{pool: h.store.Pool(), records: record.NewStore(), project: testProject}
	grant := credential.Grant{Issue: worker.issue, Claim: worker.token, Role: role}
	key, place, current, err := location.positionalHandoff(t.Context(), grant, h.stored(worker.token), earlier)
	if err != nil || !current || place == "" || key == place {
		t.Fatalf("the earlier writer's key for %s = %q at %q, current %t (%v); want a key with returnTo or failedTasks at the claim's place",
			worker.token, key, place, current, err)
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(ctx, tx, "api", key)
		return err
	}); err != nil {
		t.Fatalf("record the earlier writer's completion: %v", err)
	}
}

func TestTheImportedReportCannotStageAfterItsProcessGenerationMoves(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	const key, attempt = "LEGION-208", "4ba073b6-6dda-4e4e-aec2-04aee6742c24"
	seedIssueAt(t, h, key, phase.Implementing)
	worker := newLiveClaim(t, h, key, claim.RoleImplementer)
	generation := seedImportedHandoffClaim(t, h, worker, claim.RoleImplementer, attempt)
	request := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "implemented", Commit: headSHA, Report: worker.report("implement", 2)}
	// Persist the new generation without a new launch. The in-memory snapshot
	// and its request grant still name the original process.
	tag, err := h.store.Pool().Exec(t.Context(), `update claims set generation = generation + 1 where token = $1 and generation = $2`, worker.token, generation)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance the persisted process generation: %s (%v)", tag, err)
	}
	refused(t, h.complete(request), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	assertNoStagedHandoff(t, h, key)
}

func assertNoStagedHandoff(t *testing.T, h *harness, issue string) {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from task_workflow_import_reports
		where issue = $1`, issue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("staged %d reports for %s (%v), want none", count, issue, err)
	}
}

type handoffRecordsWithoutPlan struct {
	record.Store
	planUnavailable atomic.Bool
}

func (s *handoffRecordsWithoutPlan) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.StoredPlan, error) {
	if s.planUnavailable.Load() {
		return nil, errors.New("the positional plan reader is unavailable")
	}
	return s.Store.Plan(ctx, tx, issue, generation)
}

func seedImportedHandoffClaim(t *testing.T, h *harness, worker liveClaim, role claim.Role, attempt string) uint64 {
	t.Helper()
	held, ok := h.supervisor.Machine(worker.token)
	if !ok || held.Claim().Generation == 0 {
		t.Fatalf("the test %s has no process generation", role)
	}
	generation := held.Claim().Generation
	run := store.LegacyTaskRun{Generation: 1, Task: "default", Kind: "step", Place: 1, Starts: 2,
		Claim: string(worker.token), Role: string(role), State: "open"}
	run.Record.ID = attempt
	legacy, err := json.Marshal(store.LegacyTaskSource{
		Runs:   []store.LegacyTaskRun{run},
		Claims: []store.LegacyTaskClaim{{Token: string(worker.token), Session: worker.session, Generation: generation}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Pool().Exec(t.Context(), `
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', '9d774929-dd26-4dee-b6ea-32ea949b3da7', 1,
			jsonb_build_array(jsonb_build_object('id', 'retained', 'generation', 1, 'legacy_task', 'default', 'legacy_place', 1, 'role', $3::text)),
			$2::jsonb)`, worker.issue, legacy, role); err != nil {
		t.Fatalf("retain the imported %s: %v", role, err)
	}
	return generation
}

func TestHandoffCompleteWithReadyTrueIsRefused(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)

	message := refused(t, h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(t), "summary": "READY", "verdict": "", "ready": true, "commit": headSHA,
	}, nil), http.StatusBadRequest, "READY_RETIRED")
	if message != readyRetired {
		t.Fatalf("the refusal is %q, want %q", message, readyRetired)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refused READY = %#v, want none", got)
	}
}

func TestHandoffCompleteWithReadyNotABooleanIsRefused(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)

	message := refused(t, h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(t), "summary": "READY", "verdict": "", "ready": "true", "commit": headSHA,
	}, nil), http.StatusBadRequest, "")
	for _, want := range []string{"invalid request body", "HandoffCompleteRequest.ready", "of type bool"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal is %q, want it to say %q", message, want)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refused ready of a string = %#v, want none", got)
	}
}

// The completion route no longer reads an implementer's pull request; the
// positional report consumer does, at the report's exact head. A report
// whose read fails waits for evidence and is held by nothing.
func TestAHeldCompletionWaitsForAPullRequestAtItsOwnHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		opened string
	}{
		{"a pull request opened at another head", pushedSHA},
		{"a pull request opened at the held commit", headSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusBadGateway })
			var completeLegacy ReportCompleter
			h := newWorkflowHandoffHarness(t, github, io.Discard, func(o *Options) { completeLegacy = NewReportCompleter(*o) })
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			launch := portBLaunch(t, h, implementer)
			receipt := func(id, commit string, version int) report.Receipt {
				return portBReceipt(launch, id, "5b0e7c1a-8f2d-4c3e-9a61-2d7f0b4e8c13", version, HandoffCompleteRequest{
					Summary: "implemented", Commit: commit, Report: implementer.report("implement", version)})
			}
			first := receipt("0c6f2b8e-3d1a-4e57-b9c4-71a5e0d2f836", headSHA, 1)

			status, reason, err := completeLegacy(t.Context(), launch, first)
			portBWaitsForEvidence(t, h, first.ID, status, reason, err)
			if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil && row.HandoffCommit != "" || pr != nil {
				t.Fatalf("after the report GitHub failed the read for, LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with nothing recorded",
					at, row, pr)
			}

			github.set(func(g *handoffGitHub) {
				delete(g.fail, "pulls")
				g.pullHead = tc.opened
			})
			status, reason, err = completeLegacy(t.Context(), launch, first)
			if tc.opened == headSHA {
				if status != report.Applied || reason != "" || err != nil {
					t.Fatalf("the report at %s once #42 is open there = %q, %q, %v; want applied", headSHA, status, reason, err)
				}
				if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != headSHA ||
					pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != headSHA {
					t.Fatalf("after the report at %s on #42 open there, LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s on #42 open at %s",
						headSHA, at, row, pr, headSHA, headSHA)
				}
				return
			}
			if status != report.Returned || err != nil || !strings.Contains(reason, "#42") ||
				!strings.Contains(reason, "at head "+pushedSHA) || !strings.Contains(reason, "commit "+headSHA) {
				t.Fatalf("the report at %s while #42 is open at %s = %q, %q, %v; want it returned naming #42 and both heads", headSHA, pushedSHA, status, reason, err)
			}
			if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil && row.HandoffCommit != "" || pr != nil {
				t.Fatalf("after the returned report at %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with nothing recorded",
					headSHA, at, row, pr)
			}

			second := receipt("9e41d7a3-5c08-4b2f-8e6d-3a9c1f70b254", pushedSHA, 2)
			if status, reason, err := completeLegacy(t.Context(), launch, second); status != report.Applied || reason != "" || err != nil {
				t.Fatalf("the report at %s, #42's head, = %q, %q, %v; want applied", pushedSHA, status, reason, err)
			}
			if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != pushedSHA || row.HandoffVersion != 2 ||
				pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != pushedSHA {
				t.Fatalf("after the report at %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s, the report's version 2, on #42 open at %s",
					pushedSHA, at, row, pr, pushedSHA, pushedSHA)
			}
		})
	}
}

// The completion route no longer reads an implementer's pull request, so no
// completion is held for the recorded pull request to reach its commit. The
// positional report consumer's report waits for evidence instead.
func TestAnUnreadCompletionWaitsForTheRecordedPullRequestToReachItsCommit(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusBadGateway })
	var completeLegacy ReportCompleter
	h := newWorkflowHandoffHarness(t, github, io.Discard, func(o *Options) { completeLegacy = NewReportCompleter(*o) })
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", pushedSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	launch := portBLaunch(t, h, implementer)
	receipt := portBReceipt(launch, "2d8a5f61-7b3c-4e09-a1d4-6c2e9f8b0a37", "8c3d1e5f-0a2b-4d6c-9e7f-1b3a5c7d9e02", 1,
		HandoffCompleteRequest{Summary: "implemented", Commit: headSHA, Report: implementer.report("implement", 1)})

	status, reason, err := completeLegacy(t.Context(), launch, receipt)
	portBWaitsForEvidence(t, h, receipt.ID, status, reason, err)
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil && row.HandoffCommit != "" || pr == nil || pr.HeadSHA != pushedSHA {
		t.Fatalf("after the report at %s GitHub failed the read for, LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with nothing recorded and #42 still at %s",
			headSHA, at, row, pr, pushedSHA)
	}

	applyEntryFact(t, h, handoffEngine(), "synchronize", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208",
		Base: "main", Before: pushedSHA, HeadSHA: headSHA, UpdatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil && row.HandoffCommit != "" || pr == nil || pr.HeadSHA != headSHA {
		t.Fatalf("after #42 moved to %s with no completion held, LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with nothing recorded and #42 at %s",
			headSHA, at, row, pr, headSHA)
	}

	github.set(func(g *handoffGitHub) { delete(g.fail, "pulls") })
	if status, reason, err := completeLegacy(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
		t.Fatalf("the report at %s once GitHub serves #42 there = %q, %q, %v; want applied", headSHA, status, reason, err)
	}
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.HeadSHA != headSHA {
		t.Fatalf("after the report at %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s on #42 at %s",
			headSHA, at, row, pr, headSHA, headSHA)
	}
}

func recordPullRequest(t *testing.T, h *harness, state record.PullRequestState) {
	t.Helper()
	recorded := record.PullRequest{State: state, Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headSHA, Failing: []string{}}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(context.Background(), tx, recorded)
	}); err != nil {
		t.Fatalf("record the %s pull request: %v", state, err)
	}
}

func TestHandoffCompleteHoldsTheReportToItsRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		request    HandoffCompleteRequest
	}{
		{name: "a record the worker wrote", code: "HANDOFF_RECORD_RETIRED",
			request: HandoffCompleteRequest{Report: `{"note":"planned"}`, HandoffID: new("00000000-0000-0000-0000-000000000001"), HandoffVersion: new(1)}},
		{name: "a record named by an empty id and version 0", code: "HANDOFF_RECORD_RETIRED",
			request: HandoffCompleteRequest{Report: `{"note":"planned"}`, HandoffID: new(""), HandoffVersion: new(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", phase.Planning)
			planner := newLiveClaim(t, h, "LEGION-208", claim.RolePlanner)
			request := tc.request
			request.GrantID, request.Summary = planner.grant(t), "planned"
			refused(t, h.complete(request), http.StatusBadRequest, tc.code)
			if got := recordedCompletions(t, h, claim.RolePlanner); got != 0 || len(h.handoffs.written) != 0 {
				t.Fatalf("the refused completion left %d planner completions recorded and wrote %+v, want neither", got, h.handoffs.written)
			}
		})
	}
}

var checkOpenedAt = time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)

const checkLookID = "SEEDEDLOOKIDOFLOOKTWOABCDE"

func seedCheck(t *testing.T, h *harness, key string, role claim.Role, closed, last bool) {
	t.Helper()
	opened := checkOpenedAt
	woke := opened.Add(time.Hour)
	check := record.ProductionCheck{
		Issue: key, Project: testProject, Tree: key, Repo: "acme/widgets", Number: 42, MergeSHA: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0",
		OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Role: role, Looks: 2, LookOpen: true, LookWakeAt: &woke,
		LastWakeKind: "check wake", LastWakeDetail: "the deploy of the merge commit", LastWakeAt: &woke, Last: last,
		LookID: checkLookID, LookIDLook: 2, LookIDOpenedAt: opened,
	}
	if closed {
		check.LookOpen, check.ClosedAt, check.Outcome = false, &woke, record.CheckRecorded
	}
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(context.Background(), tx, check)
	})
	if err != nil {
		t.Fatalf("seed the production check of %s: %v", key, err)
	}
}

var checkWakeAt = time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)

func sameCheckReport(got, want intake.CheckReport) bool {
	if (got.WakeAt == nil) != (want.WakeAt == nil) || (got.WakeAt != nil && !got.WakeAt.Equal(*want.WakeAt)) {
		return false
	}
	if !got.OpenedAt.Equal(want.OpenedAt) {
		return false
	}
	got.WakeAt, want.WakeAt = nil, nil
	got.OpenedAt, want.OpenedAt = time.Time{}, time.Time{}
	return got == want
}

func lastCheckReport(t *testing.T, facts *factRecorder) intake.CheckReport {
	t.Helper()
	recorded := facts.recorded()
	if len(recorded) == 0 {
		t.Fatal("no fact reached the intake")
	}
	fact, ok := recorded[len(recorded)-1].(intake.CheckReport)
	if !ok {
		t.Fatalf("the fact recorded is %T, want a check report", recorded[len(recorded)-1])
	}
	return fact
}

func TestHandoffCompleteRecordsACheckReportOfTheOpenLookWithoutACommit(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)
	token := implementer.token
	h.handoffs.issues = map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "done", LastSeq: 29}}

	for _, verdict := range []string{"pending", "fail", "pass"} {
		report := HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked: " + verdict, Verdict: verdict, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}
		want := intake.CheckReport{Issue: "LEGION-208", Claim: token, Look: 2, OpenedAt: checkOpenedAt, Verdict: verdict, Summary: "looked: " + verdict}
		if verdict == "pending" {
			report.WakeAt, want.WakeAt = &checkWakeAt, &checkWakeAt
		}
		if verdict == "fail" {
			want.ResultFloor = 29
		}
		completion(t, h.complete(report))
		if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
			t.Fatalf("check report = %+v, want %+v", got, want)
		}
	}
	if got := facts.recorded(); len(got) != 3 {
		t.Fatalf("facts = %#v, want the three reports", got)
	}
	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked again", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "HANDOFF_ALREADY_RECORDED"); !strings.Contains(message, "look 2") {
		t.Fatalf("refusal = %q, want it to name the look", message)
	}
	if got := facts.recorded(); len(got) != 3 {
		t.Fatalf("facts = %#v, want the repeated report deduplicated", got)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if len(github.bearers) != 0 {
		t.Fatalf("GitHub was called %d times for a check report, want never", len(github.bearers))
	}
}

func TestHandoffCompleteRefusesACheckReportWithoutOneOfTheThreeVerdicts(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)

	for _, verdict := range []string{"", "maybe"} {
		if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: verdict, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusBadRequest, "CHECK_VERDICT_REQUIRED"); message != "a production check report names a verdict of pass, pending or fail" {
			t.Fatalf("refusal of verdict %q = %q, want the three named", verdict, message)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
}

func TestHandoffCompleteRefusesALooksCallWhereNoCheckIsOpen(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	implementer.worksLook(t, 2, checkOpenedAt)

	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "CHECK_NOT_OPEN"); !strings.Contains(message, "no open production check opened at") {
		t.Fatalf("refusal with no check = %q", message)
	}
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, true, false)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "CHECK_NOT_OPEN")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
}

func TestHandoffCompleteTakesAReportOnALaterChecksLookAsANewFact(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	put := func(check record.ProductionCheck) {
		t.Helper()
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(context.Background(), tx, check)
		}); err != nil {
			t.Fatalf("put the production check: %v", err)
		}
	}
	opened := time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)
	first := record.ProductionCheck{
		Issue: "LEGION-208", Project: testProject, Tree: "LEGION-208", Repo: "acme/widgets", Number: 42, MergeSHA: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0",
		OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Role: claim.RoleImplementer, Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0", LastWakeAt: &opened,
		LookID: "FIRSTCHECKLOOKONEABCDEFGHI", LookIDLook: 1, LookIDOpenedAt: opened,
	}
	put(first)
	implementer.worksLook(t, 1, opened)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no production carries the merge yet", Verdict: "pending", WakeAt: &checkWakeAt, CheckOpenedAt: &opened, LookID: first.LookID}))
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("facts after the first check's report = %#v, want one", got)
	}

	closed := opened.Add(2 * time.Hour)
	first.LookOpen, first.ClosedAt, first.Outcome = false, &closed, record.CheckNotRun
	put(first)
	reopened := opened.Add(24 * time.Hour)
	second := first
	second.MergeSHA, second.OpenedAt, second.BoundAt = "f00dfeedf00dfeedf00dfeedf00dfeedf00dfeed", reopened, reopened.Add(336*time.Hour)
	second.Looks, second.LookOpen, second.LookWakeAt = 1, true, &reopened
	second.LastWakeDetail, second.LastWakeAt = second.MergeSHA, &reopened
	second.ClosedAt, second.Outcome = nil, ""
	second.LookID, second.LookIDOpenedAt = "SECONDCHECKLOOKONEABCDEFGH", reopened
	put(second)
	implementer.worksLook(t, 1, reopened)

	answer := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no production carries the rerun's merge yet", Verdict: "pending", WakeAt: &checkWakeAt, CheckOpenedAt: &reopened, LookID: second.LookID})
	if answer.Code != http.StatusOK {
		t.Fatalf("the rerun's first look reported pending = %d: %s; want it taken as the second check's own report, not the first check's", answer.Code, answer.Body)
	}
	want := intake.CheckReport{Issue: "LEGION-208", Claim: implementer.token, Look: 1, OpenedAt: reopened, Verdict: "pending", Summary: "no production carries the rerun's merge yet", WakeAt: &checkWakeAt}
	if got := facts.recorded(); len(got) != 2 || !sameCheckReport(lastCheckReport(t, facts), want) {
		t.Fatalf("facts after the second check's report = %#v, want the first check's report and then %+v", got, want)
	}
}

func recordedCheck(t *testing.T, h *harness, key string) record.ProductionCheck {
	t.Helper()
	var check *record.ProductionCheck
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = record.NewStore().NewestProductionCheck(ctx, tx, key)
		return err
	}); err != nil || check == nil {
		t.Fatalf("read the production check of %s = %v, %v", key, check, err)
	}
	return *check
}

func checkEvents(t *testing.T, h *harness, key string) int {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "check:"+key+":%").Scan(&count); err != nil {
		t.Fatalf("count the check reports of %s the intake processed: %v", key, err)
	}
	return count
}

func TestACheckReportOfAPendingWithoutAWakeIsRefusedAndTheSameReportWithOneIsRecorded(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no deploy carries the merge", Verdict: "pending", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
		http.StatusBadRequest, "CHECK_WAKE_REQUIRED")
	if !strings.Contains(message, "wakeAt") || !strings.Contains(message, "look 2 stays open") {
		t.Fatalf("refusal = %q, want it to name wakeAt and say the look stays open", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
	if got := checkEvents(t, h, "LEGION-208"); got != 0 {
		t.Fatalf("processed check events = %d, want none: the refusal is written before the fact is applied", got)
	}
	if check := recordedCheck(t, h, "LEGION-208"); !check.Open() || !check.LookOpen || check.Looks != 2 {
		t.Fatalf("the check after the refusal = %+v, want it open at look 2 with the look open", check)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no deploy carries the merge", Verdict: "pending", WakeAt: &checkWakeAt, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	want := intake.CheckReport{Issue: "LEGION-208", Claim: implementer.token, Look: 2, OpenedAt: checkOpenedAt, Verdict: "pending", Summary: "no deploy carries the merge", WakeAt: &checkWakeAt}
	if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
		t.Fatalf("the report sent again = %+v, want %+v", got, want)
	}
	if got := checkEvents(t, h, "LEGION-208"); got != 1 {
		t.Fatalf("processed check events = %d, want the recorded report's one", got)
	}
}

func TestACheckReportNamingAWakeWhereNoLookFollowsIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		last    bool
		parked  bool
	}{
		{name: "a pass", verdict: "pass"},
		{name: "a fail", verdict: "fail"},
		{name: "a pending on the last look", verdict: "pending", last: true},
		{name: "a pending on the last look while its issue is parked", verdict: "pending", last: true, parked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			if tc.parked {
				recordtest.Seed(t, h.store.Pool(), record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: "LEGION-208", Project: testProject, Title: "LEGION-208", Generation: 1, Status: "backlog"}, phase.Verifying)
			} else {
				seedIssueAt(t, h, "LEGION-208", phase.Done)
			}
			seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, tc.last)
			implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)

			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: tc.verdict, WakeAt: &checkWakeAt, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
				http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED")
			if !strings.Contains(message, "wakeAt") {
				t.Fatalf("refusal of %s = %q, want it to name the field", tc.name, message)
			}
			if tc.parked && (!strings.Contains(message, "resume") || strings.Contains(message, "not run")) {
				t.Fatalf("refusal of %s = %q, want it to say the issue's resume starts the last look again, not that the check closes as not run", tc.name, message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none", got)
			}
			if got := checkEvents(t, h, "LEGION-208"); got != 0 {
				t.Fatalf("processed check events = %d, want none", got)
			}
		})
	}
}

func TestACheckReportFromAnotherRoleIsRefusedAndTheChecksOwnRolesIsRecorded(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	before := recordedCheck(t, h, "LEGION-208")

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
		http.StatusConflict, "CHECK_ROLE_MISMATCH")
	if !strings.Contains(message, "tester") || !strings.Contains(message, "implementer") {
		t.Fatalf("refusal = %q, want both roles named", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
	if got := recordedCheck(t, h, "LEGION-208"); !reflect.DeepEqual(got, before) {
		t.Fatalf("the check after another role's report = %+v, want it unchanged: %+v", got, before)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "driven in production", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	want := intake.CheckReport{Issue: "LEGION-208", Claim: tester.token, Look: 2, OpenedAt: checkOpenedAt, Verdict: "pass", Summary: "driven in production"}
	if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
		t.Fatalf("the check's own role's report = %+v, want %+v", got, want)
	}
}

type turnClock struct {
	stillClock
	mu     sync.Mutex
	timers []*turnTimer
}

type turnTimer struct {
	clock *turnClock
	after time.Duration
	f     func()
	done  bool
}

func (c *turnClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &turnTimer{clock: c, after: d, f: f}
	c.timers = append(c.timers, timer)
	return timer
}

func (t *turnTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	return true
}

func (c *turnClock) fire(after time.Duration) int {
	c.mu.Lock()
	var due []*turnTimer
	for _, timer := range c.timers {
		if !timer.done && timer.after == after {
			timer.done = true
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		timer.f()
	}
	return len(due)
}

func untaskedClaim(t *testing.T, h *harness, issue string, role claim.Role) liveClaim {
	t.Helper()
	token, boot := h.launch(issue, role)
	session := "ses_" + string(role) + "_" + issue
	registration := h.registered(boot, session)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	return liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
}

func holdingTask(t *testing.T, h *harness, c liveClaim, task supervise.RequestDeliver) {
	t.Helper()
	machine, ok := h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	task.Claim = c.token
	if err := machine.Handle(context.Background(), task); err != nil {
		t.Fatalf("deliver %s to %s: %v", task.ID, c.token, err)
	}
	held := machine.Claim()
	if held.Pending == nil || !held.Pending.DeliveredAt.IsZero() || !held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the pending task = %+v, want it held unacknowledged and unconfirmed", held.Pending)
	}
	if run, entry := held.ServingRun(), held.ServingEntry(held.Role); run != task.Generation || entry != task.Entry {
		t.Fatalf("the claim serves run %d and entry %d, want the held task's %d and %d", run, entry, task.Generation, task.Entry)
	}
}

func TestTwoClaimsOfOneRoleCompleteUnderKeysOfTheirOwn(t *testing.T) {
	t.Parallel()
	keyed := credential.Grant{Issue: "LEGION-209", Role: claim.RoleTester, Claim: "legion-legion-legion-209-implementer"}
	own := credential.Grant{Issue: "LEGION-209", Role: claim.RoleTester, Claim: "legion-legion-legion-209-tester"}
	if completionWho(keyed) == completionWho(own) {
		t.Fatalf("key a's agent and the tester's own claim both complete as %q, want a key each", completionWho(own))
	}
	for _, grant := range []credential.Grant{own, {Issue: "LEGION-209", Role: claim.RoleTester}} {
		if got := completionWho(grant); got != "tester" {
			t.Fatalf("the claim %q of the tester completes as %q, want the key it had, tester", grant.Claim, got)
		}
	}
	if got := completionWho(keyed); got != "tester@implementer" {
		t.Fatalf("key a's agent completes as %q, want tester@implementer", got)
	}
}
