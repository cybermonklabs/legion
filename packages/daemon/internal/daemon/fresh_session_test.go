package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type freshSessionRig struct {
	t           *testing.T
	pool        *store.Pool
	records     record.Store
	issue       record.Issue
	sup         *supervisor
	rt          *fake.Runtime
	engine      *workflow.Engine
	runner      *outbox
	operatorAPI http.Handler
	implementer claim.Token
	machine     *supervise.Machine
	conn        *fake.Conn
}

const (
	oldSession                = "ses-refused"
	oldSessionFile            = "/tmp/ses-refused.jsonl"
	newSession                = "ses-fresh"
	newSessionFile            = "/tmp/ses-fresh.jsonl"
	phaseTask                 = "Continue Workflow. Issue: LEGION-208. Phase: implementing."
	freshSessionOperatorToken = "operator-token"
)

func newFreshSessionRig(t *testing.T, claimWrites *switchStore) *freshSessionRig {
	return newFreshSessionRigWith(t, claimWrites, nil)
}

func newFreshSessionRigWith(t *testing.T, claimWrites *switchStore, configure func(*freshSessionRig)) *freshSessionRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatalf("seed the issue's admission slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store = openOutboxStore(t, pool)
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	rig := &freshSessionRig{t: t, pool: pool, records: records, issue: issue, sup: sup, rt: rt, engine: engine}
	trees := outboxTreeStore(t, pool, issue.Key)
	if claimWrites != nil {
		onTheClaimsStore(sup, trees, true)
		claimWrites.use(trees)
		sup.deps.Store = claimWrites
	}
	workspaceDir := t.TempDir()
	rig.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		stateDir: t.TempDir(), tokens: outboxTokens{}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, now: time.Now,
		trees: trees,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: workspaceDir, Bookmark: "legion/" + issue.Key}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	rig.operatorAPI = api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: sup, BootTokens: api.NewBootTokens(trees), Project: "legion", DispatchProject: "LEGION",
		OperatorToken: freshSessionOperatorToken, Controller: trees, Trees: trees, Releaser: rt, Pool: pool, Record: records,
		Handlers: []intake.Handler{engine}, Log: quietLogger(),
	}).Handler
	rig.implementer = mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if configure != nil {
		configure(rig)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: rig.implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the implementer: %v", err)
	}
	rig.machine = machine
	rig.conn = fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(rig.implementer, rig.conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: rig.implementer}); err != nil {
		t.Fatalf("spawn the implementer: %v", err)
	}
	rig.register(oldSession, oldSessionFile)
	rig.must(supervise.RequestDeliver{Claim: rig.implementer, Task: phaseTask, ID: "outbox:7", Phase: phase.Implementing, Generation: issue.Generation})
	return rig
}

func (r *freshSessionRig) register(session, file string) {
	r.t.Helper()
	generation := r.machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.implementer, Generation: generation},
		supervise.RequestRegister{Claim: r.implementer, Generation: generation, Session: session, SessionFile: file},
		supervise.RequestReady{Claim: r.implementer, Generation: generation, Session: session},
	} {
		if err := r.machine.Handle(context.Background(), ev); err != nil {
			r.t.Fatalf("boot the implementer: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

func (r *freshSessionRig) must(ev supervise.Event) {
	r.t.Helper()
	if err := r.machine.Handle(context.Background(), ev); err != nil {
		r.t.Fatalf("handle %T: %v", ev, err)
	}
}

func (r *freshSessionRig) operator(method, target string, body any) *httptest.ResponseRecorder {
	r.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			r.t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Authorization", "Bearer "+freshSessionOperatorToken)
	recorder := httptest.NewRecorder()
	r.operatorAPI.ServeHTTP(recorder, request)
	return recorder
}

const refusal400 = "400 invalid_request_error: messages: unexpected role"

func (r *freshSessionRig) refuseTurns(turns int) {
	r.t.Helper()
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
	pending := r.machine.Claim().Pending
	if pending == nil {
		r.t.Fatal("the implementer holds no task for its provider to refuse")
	}
	for turn := 1; turn <= turns; turn++ {
		generation := r.machine.Claim().Generation
		r.must(supervise.StreamTurnStart{Claim: r.implementer})
		r.must(supervise.RequestTurnOutcome{Claim: r.implementer, Generation: generation, Sequence: uint64(turn), Refused: true, Message: refusal400})
		r.must(supervise.StreamTurnEnd{Claim: r.implementer})
		if got := r.machine.Claim(); got.State == supervise.StateFailed {
			r.t.Fatalf("the report of refused turn %d failed the claim (%q); a run of refused turns fails none", turn, got.Failure)
		}
	}
	r.must(supervise.StreamPromptResult{Claim: r.implementer, DeliveryID: pending.ID, AgentInvoked: true,
		Error: "invalid_request_error", HTTPStatus: 400})
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

type told struct{ kind, detail string }

func failureDetail(failure *record.NoticeFailure) string {
	if failure == nil {
		return ""
	}
	return failure.Detail
}

func (r *freshSessionRig) notices() []told {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), "select id, kind, issue, payload from outbox where kind in ('notice', 'controller_notice') order by id")
	if err != nil {
		r.t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	var notices []told
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			r.t.Fatalf("scan a notice row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		switch notice := payload.(type) {
		case record.Notice:
			notices = append(notices, told{kind: string(notice.Kind), detail: failureDetail(notice.Failure)})
		case record.ControllerNotice:
			notices = append(notices, told{kind: string(notice.Kind) + " (controller)", detail: failureDetail(notice.Failure)})
		default:
			r.t.Fatalf("outbox row %d is no notice: %#v", row.ID, payload)
		}
	}
	return notices
}

func (r *freshSessionRig) recordedPhase() (phase.Phase, phase.Phase) {
	r.t.Helper()
	var current phase.Phase
	var from *phase.Phase
	if err := r.pool.QueryRow(context.Background(), "select phase, held_from from issues where key = $1", r.issue.Key).Scan(&current, &from); err != nil {
		r.t.Fatalf("read the issue's phase: %v", err)
	}
	if from == nil {
		return current, ""
	}
	return current, *from
}

func (r *freshSessionRig) wantsTheWorkerDiedAlone() {
	r.t.Helper()
	current, from := r.recordedPhase()
	if current != phase.Implementing || from != "" {
		r.t.Fatalf("after the refusal the issue is in %s held from %q, want implementing, held by nothing", current, from)
	}
	var kinds []string
	for _, notice := range r.notices() {
		kinds = append(kinds, notice.kind)
		if !strings.Contains(notice.detail, "HTTP 400") {
			r.t.Errorf("the %s notice's failure detail says %q, want the status the provider answered in it", notice.kind, notice.detail)
		}
	}
	if want := []string{"worker-died"}; !slices.Equal(kinds, want) {
		r.t.Fatalf("the failure queued %v, want %v", kinds, want)
	}
}

func TestARefusal400FailsTheClaimAndLeavesTheIssueInItsPhase(t *testing.T) {
	t.Parallel()
	rig := newFreshSessionRig(t, nil)

	rig.refuseTurns(1)

	got := rig.machine.Claim()
	if got.State != supervise.StateFailed || got.FailureCause != supervise.CauseProviderError ||
		!strings.Contains(got.Failure, "cannot clear") || !strings.Contains(got.Failure, "HTTP 400") {
		t.Fatalf("the implementer is %s (%q, %q), want it failed by a provider error that cannot clear, naming HTTP 400",
			got.State, got.FailureCause, got.Failure)
	}
	if got.Session != oldSession || got.Pending == nil {
		t.Fatalf("the failed implementer records session %q holding %+v, want its session and the task it owes kept", got.Session, got.Pending)
	}
	rig.wantsTheWorkerDiedAlone()
	if prompts := rig.conn.Prompts(); len(prompts) != 1 {
		t.Fatalf("the implementer was prompted %d times, want once: a provider error that cannot clear sends nothing again", len(prompts))
	}
}

func TestAPluginTurnRefused400FailsTheClaimAndLeavesTheIssueInItsPhase(t *testing.T) {
	t.Parallel()
	rig := newFreshSessionRig(t, nil)
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	pending := rig.machine.Claim().Pending
	if pending == nil {
		t.Fatal("the implementer holds no task to finish before its reminder's turn")
	}
	rig.must(supervise.StreamTurnStart{Claim: rig.implementer})
	rig.must(supervise.StreamTurnEnd{Claim: rig.implementer})
	rig.must(supervise.StreamPromptResult{Claim: rig.implementer, DeliveryID: pending.ID, AgentInvoked: true})
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	if got := rig.machine.Claim(); got.State != supervise.StateIdle || got.Pending != nil {
		t.Fatalf("after its task's turn the implementer is %s holding %+v, want it idle owing nothing", got.State, got.Pending)
	}

	rig.must(supervise.RequestTurnOutcome{Claim: rig.implementer, Generation: rig.machine.Claim().Generation, Sequence: 2,
		Refused: true, Message: refusal400, HTTPStatus: 400, Unprompted: true})
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)

	got := rig.machine.Claim()
	if got.State != supervise.StateFailed || got.FailureCause != supervise.CauseProviderError ||
		!strings.Contains(got.Failure, "cannot clear") || !strings.Contains(got.Failure, "HTTP 400") {
		t.Fatalf("the implementer is %s (%q, %q), want it failed by a provider error that cannot clear, naming HTTP 400",
			got.State, got.FailureCause, got.Failure)
	}
	if got.Session != oldSession {
		t.Fatalf("the failed implementer records session %q, want %q kept for a retry", got.Session, oldSession)
	}
	rig.wantsTheWorkerDiedAlone()
}

func TestTheOperatorsRetryOfARefusedClaimResumesItsSessionWithThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newFreshSessionRig(t, nil)
	ctx := context.Background()
	limit := rig.sup.deps.Limits.LaunchFailures

	rig.refuseTurns(limit)

	if got := rig.machine.Claim(); got.State != supervise.StateFailed || got.Session != oldSession || got.RefusedRun() != limit {
		t.Fatalf("after its refused turns the implementer is %s on session %q with a refused run of %d, want failed with the refused session still recorded and a run of %d",
			got.State, got.Session, got.RefusedRun(), limit)
	}
	rig.wantsTheWorkerDiedAlone()
	spawned := len(rig.rt.CallsOf("Spawn"))

	if _, err := intake.ApplyFact(ctx, rig.pool, "api", "retry:"+rig.issue.Key,
		intake.RestartPhase{Issue: rig.issue.Key, Role: claim.RoleImplementer}, rig.engine); err != nil {
		t.Fatalf("the operator's retry: %v", err)
	}
	for range 3 {
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run what the retry queued: %v", err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)

	if got := rig.machine.Claim(); got.State != supervise.StateLaunching || got.Session != oldSession || got.Abandoned.Session != "" {
		t.Fatalf("after the retry the implementer is %s on session %q, abandoned %+v, want it launching to resume %q",
			got.State, got.Session, got.Abandoned, oldSession)
	}
	if resumes := resumesOf(rig.rt, rig.implementer); len(resumes) != 1 {
		t.Fatalf("the retry resumed %+v, want the recorded session resumed once", resumes)
	}
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != spawned {
		t.Fatalf("the retry spawned %+v, want no new agent", spawns[spawned:])
	}
	rig.register(oldSession, oldSessionFile)
	prompts := rig.conn.Prompts()
	if len(prompts) != 2 || !strings.HasSuffix(prompts[1].Message, phaseTask) || strings.Contains(prompts[1].Message, "abandoned") {
		t.Fatalf("the resumed session was prompted %+v, want it to end with the phase task the claim owes and name no abandoned session", prompts)
	}
}

func TestTheOperatorsRetryAfterAnOwedStopStillStartsItsPhase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	writes := &switchStore{}
	rig := newFreshSessionRig(t, writes)
	route := "/legion/v1/operator/claims/" + string(rig.implementer)

	func() {
		healthy := writes.now()
		writes.use(refusing(healthy, rig.implementer, errors.New("the database did not answer the claim's write")))
		defer writes.use(healthy)
		if response := rig.operator(http.MethodPost, route+"/stop", nil); response.Code != http.StatusInternalServerError {
			t.Fatalf("stop with a failed retirement write: status %d; body %s", response.Code, response.Body)
		}
		if got := rig.machine.Claim().State; got != supervise.StateRetired {
			t.Fatalf("after stop: machine state %s, want retired", got)
		}
		if response := rig.operator(http.MethodPost, route+"/retry", nil); response.Code != http.StatusAccepted {
			t.Fatalf("retry before the retirement write lands: status %d; body %s", response.Code, response.Body)
		}
		stored, found, err := rig.sup.store.ReadClaim(ctx, rig.implementer)
		if err != nil || !found || stored.State == supervise.StateRetired {
			t.Fatalf("after the retry was queued: state %s, found=%t, err=%v; want the stop's write still owed", stored.State, found, err)
		}
		if rows, resumes := outboxRowsOfKind(t, rig.pool, rig.issue.Key, record.OutboxKindSupervise), len(resumesOf(rig.rt, rig.implementer)); rows == 0 || resumes != 0 {
			t.Fatalf("before repairing the stop: %d rows, %d resumptions; want the start queued without a launch", rows, resumes)
		}
	}()
	for range 3 {
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run what the operator's retry queued: %v", err)
		}
	}
	if got, resumes := rig.machine.Claim().State, len(resumesOf(rig.rt, rig.implementer)); got != supervise.StateLaunching || resumes != 1 {
		t.Fatalf("after the operator's retry: state %s, %d resumptions; want the recorded session launched once", got, resumes)
	}
}

func TestAFreshSessionKeepsTheOriginalWorkerUntilItsRecoveredReportSettles(t *testing.T) {
	t.Parallel()
	for _, freshBeforeRead := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh session requested before report read=%t", freshBeforeRead), func(t *testing.T) {
			ctx := t.Context()
			w := &workflowRuntime{dispatchProject: "LEGION", issueLocks: &issuelock.Locks{}, log: quietLogger()}
			rig := newFreshSessionRigWith(t, &switchStore{}, func(r *freshSessionRig) {
				r.sup.deps.RetireBoundReports = w.retireBoundReports
			})
			testwait.Returns(t, "the implementer's first delivery", rig.machine.Wait)
			original := rig.machine.Claim()
			if original.Session != oldSession || original.Pending == nil || len(rig.conn.Prompts()) != 1 {
				t.Fatalf("the original implementer has not received its task: claim %+v, prompts %+v", original, rig.conn.Prompts())
			}
			run := seedEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer,
				record.RunEntry{Entry: 3, Task: phaseTask}, time.Time{})
			if run.Mark != record.RunOpen || run.Claim != rig.implementer || run.Kept.ID == "" {
				t.Fatalf("implementation run = %+v, want open work for %s", run, rig.implementer)
			}
			operatorSuspend(t, rig.sup, rig.implementer)
			launch := reportLaunch(original, run)
			launch.TaskContext = []byte(`{"phase":"implementing"}`)
			giveReportLaunch(t, rig.pool, launch)
			head := strings.Repeat("a", 40)
			accepted := report.Receipt{ID: "28f8bf62-09bf-4943-9445-64dc5ef99a80", Issue: launch.Issue,
				Run: launch.Run, Launch: launch.Launch, Session: launch.Session, Status: report.Accepted,
				HandoffID: "a1683b0f-f44c-464d-9c8d-7c81afbb5530", HandoffVersion: 1,
				Facts: report.Facts{Summary: "The implementation is finished.", Commit: head, Body: `{"head":"` + head + `"}`}}
			client := &freshSessionReportDispatch{relaunchReportDispatch: relaunchReportDispatch{receipt: accepted},
				readOwner: func(ctx context.Context) (supervise.Claim, bool, error) {
					return rig.sup.store.ReadClaim(ctx, rig.implementer)
				}}
			// Dispatch accepted the implementation evidence while its daemon was away. A real GitHub
			// client will now read the branch and find it has no open pull request, a definite refusal.
			var gitHubReads atomic.Int32
			gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/repos/acme/widgets/pulls" ||
					req.URL.Query().Get("head") != "acme:legion/LEGION-208" || req.URL.Query().Get("state") != "open" {
					t.Errorf("unexpected GitHub lookup: %s %s", req.Method, req.URL)
					http.NotFound(w, req)
					return
				}
				gitHubReads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `[]`)
			}))
			defer gitHub.Close()
			w.pool, w.records, w.dispatch = rig.pool, rig.records, client
			w.completeReport = api.NewReportCompleter(api.Options{
				Pool: rig.pool, Record: rig.records, Project: "legion", Handlers: []intake.Handler{rig.engine},
				Tokens: outboxTokens{}, GitHubAPI: gitHub.URL, Log: quietLogger(),
			})
			rig.runner.readRunReport = w.readRunReport
			w.outboxWake.Store(rig.runner)
			if err := w.recoverReports(ctx); err != nil {
				t.Fatalf("recover the bound launch after daemon boot: %v", err)
			}
			reads, err := store.ReadOnly(ctx, rig.pool, "find the recovered report", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
				return rig.records.DueRows(ctx, tx, "LEGION", rig.issue.Key, []record.OutboxKind{record.OutboxKindReportRead}, time.Now())
			})
			if err != nil || len(reads) != 1 {
				t.Fatalf("boot recovery queued %d report reads, want one: %v", len(reads), err)
			}
			payload, err := record.DecodeOutboxPayload(reads[0])
			if err != nil || payload != (record.RunReportRead{Run: run.Kept.ID, Launch: launch.Launch}) {
				t.Fatalf("recovery queued %+v, %v; want the read of the original run and launch", payload, err)
			}
			requestFresh := func() *httptest.ResponseRecorder {
				answer := rig.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.implementer)+"/retry", api.RetryRequest{FreshSession: true})
				testwait.Returns(t, "the fresh-session decision", rig.machine.Wait)
				return answer
			}
			if freshBeforeRead {
				answer := requestFresh()
				if client.receipt.Status == report.Accepted {
					owner, found, err := rig.sup.store.ReadClaim(ctx, rig.implementer)
					if err != nil || !found || owner.Session != oldSession || rig.machine.Claim().Session != oldSession ||
						len(rig.rt.CallsOf("Spawn")) != 1 || len(resumesOf(rig.rt, rig.implementer)) != 0 {
						t.Errorf("fresh session with an accepted receipt answered %d %s; stored owner %q (found %t, error %v), starts %v; want the old session still owned and no replacement",
							answer.Code, answer.Body, owner.Session, found, err, rig.rt.Methods())
					}
					message := strings.ToLower(answer.Body.String())
					if answer.Code != http.StatusAccepted && !((answer.Code == http.StatusConflict || answer.Code == http.StatusServiceUnavailable) &&
						(strings.Contains(message, "report") || strings.Contains(message, "receipt"))) {
						t.Errorf("response while the report is held: %d %s; want in progress or a refusal explaining the pending report", answer.Code, answer.Body)
					}
				} else if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
					t.Errorf("fresh session after settling its report answered %d %s", answer.Code, answer.Body)
				}
			}
			if client.receipt.Status == report.Accepted {
				if err := rig.runner.execute(ctx, reads[0]); err != nil {
					t.Fatalf("finish reading the recovered receipt: %v", err)
				}
			}
			if got := client.receipt; got.ID != accepted.ID || got.Status != report.Returned ||
				!strings.Contains(got.Reason, "no open pull request") || gitHubReads.Load() != 1 || len(client.cancelled) != 0 {
				t.Fatalf("recovered receipt = %+v, GitHub evidence reads %d, cancelled launches %v; want the same receipt returned with the actual evidence refusal and no cancellation",
					got, gitHubReads.Load(), client.cancelled)
			}

			testwait.Returns(t, "decisions triggered by the returned receipt", rig.machine.Wait)
			if len(rig.rt.CallsOf("Spawn")) == 1 {
				answer := requestFresh()
				if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
					t.Fatalf("fresh session after report settlement answered %d %s", answer.Code, answer.Body)
				}
			}
			spawns := rig.rt.CallsOf("Spawn")
			if len(spawns) != 2 || spawns[1].Spec.Generation != original.Generation+1 || spawns[1].Spec.ResumeSessionID != "" ||
				spawns[1].Spec.ResumeSessionFile != "" || len(resumesOf(rig.rt, rig.implementer)) != 0 {
				t.Fatalf("replacement after report settlement: starts %v, spawns %+v; want one fresh worker", rig.rt.Methods(), spawns)
			}
			rig.register(newSession, newSessionFile)
			if got := rig.machine.Claim(); got.Session != newSession || got.Locator == nil {
				t.Fatalf("the new worker did not register in its own session: %+v", got)
			}
		})
	}
}

type freshSessionReportDispatch struct {
	relaunchReportDispatch
	readOwner func(context.Context) (supervise.Claim, bool, error)
}

func (d *freshSessionReportDispatch) RunReport(_ context.Context, issue, run string) (report.Receipt, error) {
	if issue != d.receipt.Issue || run != d.receipt.Run {
		return report.Receipt{}, fmt.Errorf("read report for %s/%s, want %s/%s", issue, run, d.receipt.Issue, d.receipt.Run)
	}
	return d.receipt, nil
}

func (d *freshSessionReportDispatch) RunReportReceipt(ctx context.Context, issue, run, receipt string) (report.Receipt, error) {
	if receipt != d.receipt.ID {
		return report.Receipt{}, fmt.Errorf("read receipt %s, want %s", receipt, d.receipt.ID)
	}
	return d.RunReport(ctx, issue, run)
}

func (d *freshSessionReportDispatch) ReturnRunReport(ctx context.Context, issue, run, receipt, reason string) error {
	if d.receipt.Status != report.Accepted || issue != d.receipt.Issue || run != d.receipt.Run || receipt != d.receipt.ID {
		return fmt.Errorf("return %s/%s receipt %s, want the accepted receipt %+v", issue, run, receipt, d.receipt)
	}
	owner, found, err := d.readOwner(ctx)
	if err != nil || !found || owner.Session != d.receipt.Session || owner.Generation != d.receipt.Launch {
		return fmt.Errorf("return the report with owner %s at launch %d (found %t, error %v), want %s at launch %d",
			owner.Session, owner.Generation, found, err, d.receipt.Session, d.receipt.Launch)
	}
	return d.relaunchReportDispatch.ReturnRunReport(ctx, issue, run, receipt, reason)
}

func TestTheOperatorsFreshSessionRetryOfAStoppedWorkerStartsANewSessionWithThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newFreshSessionRig(t, nil)
	ctx := context.Background()
	route := "/legion/v1/operator/claims/" + string(rig.implementer)

	if recorder := rig.operator(http.MethodPost, route+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateRetired || got.Session != oldSession {
		t.Fatalf("after the operator's stop the implementer is %s on session %q, want it retired with its session still recorded", got.State, got.Session)
	}
	if current, from := rig.recordedPhase(); current != phase.Implementing || from != "" {
		t.Fatalf("after the operator's stop the issue is in %s held from %q, want implementing and not held: a stop is not a death", current, from)
	}

	recorder := rig.operator(http.MethodPost, route+"/retry", api.RetryRequest{FreshSession: true})
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry --fresh-session of the stopped implementer = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	for range 3 {
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run what the retry queued: %v", err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)

	if got := rig.machine.Claim(); got.State != supervise.StateLaunching || got.Session != "" || got.SessionFile != "" {
		t.Fatalf("after the retry the implementer is %s on session %q (%s), want it launching with no session to resume", got.State, got.Session, got.SessionFile)
	}
	if resumes := resumesOf(rig.rt, rig.implementer); len(resumes) != 0 {
		t.Fatalf("the retry resumed %+v, want the stopped session left alone", resumes)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 2 || spawns[1].Spec.ResumeSessionFile != "" {
		t.Fatalf("the retry's launch = %+v, want a spawn resuming no session file", spawns)
	}
	rig.register(newSession, newSessionFile)
	if got := rig.machine.Claim(); got.Session != newSession || got.Session == oldSession {
		t.Fatalf("the retried implementer registered session %q, want the new %q", got.Session, newSession)
	}
	prompts := rig.conn.Prompts()
	if len(prompts) != 2 || !strings.HasSuffix(prompts[1].Message, phaseTask) {
		t.Fatalf("the new session was prompted %+v, want it to end with its phase's task", prompts)
	}
	wantsAbandonment(t, prompts[1].Message, "`legion claims forget-session`")
}

func wantsAbandonment(t *testing.T, prompt, why string) {
	t.Helper()
	for _, want := range []string{
		oldSession, "abandoned", why,
		"legion/" + "LEGION-208", "dispatch handoff-read --issue LEGION-208 --phase", "(plan, implement, test, review)",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the fresh session's first prompt does not name %q:\n%s", want, prompt)
		}
	}
}
