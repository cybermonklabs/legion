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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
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
	issueLocks  *issuelock.Locks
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
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	rig := &freshSessionRig{t: t, pool: pool, records: records, issue: issue, sup: sup, rt: rt, engine: engine, issueLocks: &issuelock.Locks{}}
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
		Handlers: []intake.Handler{engine}, Log: quietLogger(), IssueLocks: rig.issueLocks,
	}).Handler
	rig.implementer = mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if configure != nil {
		configure(rig)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: rig.implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued})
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
			t.Fatalf("stop with a failed stop write: status %d; body %s", response.Code, response.Body)
		}
		if got := rig.machine.Claim().State; got != supervise.StateQueued {
			t.Fatalf("after stop: machine state %s, want queued", got)
		}
		if response := rig.operator(http.MethodPost, route+"/retry", nil); response.Code != http.StatusAccepted {
			t.Fatalf("retry before the stop's write lands: status %d; body %s", response.Code, response.Body)
		}
		stored, found, err := rig.sup.store.ReadClaim(ctx, rig.implementer)
		if err != nil || !found || stored.State == supervise.StateQueued {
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

func TestAFreshSessionLeavesTheLiveWorkerToReceiveItsReturnedReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		returnedBeforeFresh bool
		loseCustodyReply    bool
	}{
		{name: "accepted receipt"},
		{name: "queued return notice", returnedBeforeFresh: true},
		{name: "lost custody read reply", loseCustodyReply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			freshSessionLeavesReportCustody(t, tc.returnedBeforeFresh, tc.loseCustodyReply)
		})
	}
}

func freshSessionLeavesReportCustody(t *testing.T, returnedBeforeFresh, loseCustodyReply bool) {
	t.Helper()
	ctx := t.Context()
	rig, w, client, launch, gitHubReads := newFreshSessionReportRig(t, false)
	original := rig.machine.Claim()
	if original.State != supervise.StateIdle || original.Locator == nil || original.Session != oldSession {
		t.Fatalf("before fresh session: state %s, process %+v, session %q; want the original live idle worker",
			original.State, original.Locator, original.Session)
	}
	sent := make(chan listenerwire.SendRequest, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var msg listenerwire.SendRequest
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.NewDecoder(req.Body).Decode(&msg) != nil {
			t.Errorf("unexpected Envoy request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case sent <- msg:
		default:
			t.Error("Envoy received a duplicate return notice")
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(listener.Close)
	rig.runner.reportSender = notify.New(listener.URL, "").Send
	requestFresh := func() *httptest.ResponseRecorder {
		t.Helper()
		answer := rig.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.implementer)+"/retry", api.RetryRequest{FreshSession: true})
		testwait.Returns(t, "the fresh-session decision", rig.machine.Wait)
		return answer
	}
	wantReportWait := func(answer *httptest.ResponseRecorder) {
		t.Helper()
		if answer.Code != http.StatusAccepted && !((answer.Code == http.StatusConflict || answer.Code == http.StatusServiceUnavailable) &&
			strings.Contains(strings.ToLower(answer.Body.String()), "report")) {
			t.Errorf("fresh session while the report has custody answered %d %s; want a response explaining that the report holds it", answer.Code, answer.Body)
		}
	}
	wantOriginal := func(when string) {
		t.Helper()
		owner, found, err := rig.sup.store.ReadClaim(ctx, rig.implementer)
		if err != nil || !found || owner.State != supervise.StateIdle || owner.Session != launch.Session || owner.Generation != launch.Launch ||
			owner.Locator == nil || owner.Locator.Incarnation != original.Locator.Incarnation {
			t.Errorf("%s: stored worker is %s on session %q, launch %d, process %+v (found %t, err %v); want the original idle worker on %q, launch %d",
				when, owner.State, owner.Session, owner.Generation, owner.Locator, found, err, launch.Session, launch.Launch)
		}
		if stops, spawns, resumes := len(rig.rt.CallsOf("Suspend")), len(rig.rt.CallsOf("Spawn")), len(resumesOf(rig.rt, rig.implementer)); stops != 0 || spawns != 1 || resumes != 0 {
			t.Errorf("%s: %d stops, %d spawns, %d resumes; want the original worker left running", when, stops, spawns, resumes)
		}
	}
	if loseCustodyReply {
		replyLost := errors.New("the Dispatch custody read reply was lost")
		client.readErr = replyLost
		answer := requestFresh()
		if (answer.Code != http.StatusInternalServerError && answer.Code != http.StatusServiceUnavailable) ||
			!strings.Contains(answer.Body.String(), replyLost.Error()) {
			t.Errorf("a lost custody read reply answered %d %s; want the read failure exposed", answer.Code, answer.Body)
		}
		wantOriginal("after the custody read reply was lost")
	}
	due := func(kind record.OutboxKind) record.OutboxRow {
		t.Helper()
		rows, err := store.ReadOnly(ctx, rig.pool, "find the queued report work", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
			return rig.records.DueRows(ctx, tx, w.dispatchProject, rig.issue.Key, []record.OutboxKind{kind}, time.Now())
		})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: found %d rows, want one: %v", kind, len(rows), err)
		}
		return rows[0]
	}
	accepted := client.receipt
	if returnedBeforeFresh {
		retired, err := w.retireBoundReports(ctx, original)
		if err != nil || retired.Waiting != (supervise.ReportWait{Run: launch.Run, Generation: launch.Launch, Receipt: accepted.ID}) {
			t.Fatalf("the first retirement check gave %+v, %v; want recovery of the accepted receipt", retired, err)
		}
	} else {
		wantReportWait(requestFresh())
	}
	wantOriginal("while the original receipt is accepted")
	read := due(record.OutboxKindReportRead)
	if payload, err := record.DecodeOutboxPayload(read); err != nil ||
		payload != (record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: accepted.ID}) {
		t.Fatalf("fresh session queued %+v, %v; want a read of the original accepted receipt %s", payload, err, accepted.ID)
	}
	if err := rig.runner.runRow(ctx, read); err != nil {
		t.Fatalf("process the accepted report: %v", err)
	}
	if got := client.receipt; got.ID != accepted.ID || got.Status != report.Returned ||
		!strings.Contains(got.Reason, "no open pull request") || gitHubReads.Load() != 1 || len(client.cancelled) != 0 {
		t.Fatalf("receipt = %+v, GitHub reads = %d, cancellations = %v; want the original receipt returned after an evidence refusal",
			got, gitHubReads.Load(), client.cancelled)
	}
	if reads := outboxRowsOfKind(t, rig.pool, rig.issue.Key, record.OutboxKindReportRead); reads != 0 {
		t.Fatalf("report read still queued after settlement: %d rows", reads)
	}
	if returnedBeforeFresh {
		wantReportWait(requestFresh())
		wantOriginal("after settlement with the return notice still queued")
	}
	if err := rig.runner.runRow(ctx, due(record.OutboxKindReportReturn)); err != nil {
		t.Fatalf("send the returned report notice: %v", err)
	}
	var identity reportTaskIdentity
	select {
	case got := <-sent:
		text, body, marked := strings.Cut(got.Message, "\n\nTask report identity: ")
		if got.TargetSession != oldSession || got.Role != "" || got.IdempotencyKey != "report-return:"+accepted.ID ||
			!strings.Contains(text, client.receipt.Reason) || !marked || json.Unmarshal([]byte(body), &identity) != nil ||
			identity.Run != launch.Run || identity.Launch != launch.Launch || identity.BindingID != launch.BindingID || identity.AfterReceipt != accepted.ID {
			t.Fatalf("Envoy received %+v; want the return reason and original binding sent to %q", got, oldSession)
		}
	default:
		t.Fatalf("Envoy received no returned-report notice for original session %q, launch %d", oldSession, launch.Launch)
	}
	wantOriginal("after delivering the original receipt's return notice")
	if returns := outboxRowsOfKind(t, rig.pool, rig.issue.Key, record.OutboxKindReportReturn); returns != 0 {
		t.Fatalf("report return still queued after delivery: %d rows", returns)
	}
	if returnedBeforeFresh {
		stopFailed := errors.New("the runtime did not stop the worker")
		rig.rt.FailStop(stopFailed)
		answer := requestFresh()
		if answer.Code != http.StatusInternalServerError || !strings.Contains(answer.Body.String(), stopFailed.Error()) {
			t.Fatalf("fresh session with a refused runtime stop answered %d %s; want the stop failure exposed", answer.Code, answer.Body)
		}
		if worker := rig.machine.Claim(); worker.State != supervise.StateIdle || worker.Session != oldSession ||
			worker.Generation != launch.Launch || worker.Locator == nil || len(rig.rt.CallsOf("Spawn")) != 1 {
			t.Fatalf("after a refused stop the original worker did not keep its session: %+v, runtime calls %v", worker, rig.rt.Methods())
		}
		correction := report.Submission{
			Launch: identity.Launch, Session: oldSession, BindingID: identity.BindingID, AfterReceipt: identity.AfterReceipt,
			Facts: report.Facts{Summary: "The corrected implementation report.", Commit: accepted.Commit, Body: accepted.Body},
		}
		corrected, err := client.SubmitRunReport(ctx, launch.Issue, identity.Run, correction)
		if err != nil || corrected.Status != report.Accepted || corrected.ID == accepted.ID ||
			!corrected.ForLaunch(launch.Issue, launch.Run, launch.Launch, oldSession) {
			t.Fatalf("the original worker's correction after the refused stop = %+v, %v; want a new receipt accepted on its original binding", corrected, err)
		}
		replayed, err := client.SubmitRunReport(ctx, launch.Issue, identity.Run, correction)
		if err != nil || replayed.ID != corrected.ID {
			t.Fatalf("replay of the original worker's correction = %+v, %v; want receipt %s", replayed, err, corrected.ID)
		}
		queued := record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: corrected.ID}
		if _, err := w.enqueueOutbox(ctx, launch.Issue, queued); err != nil {
			t.Fatalf("queue the accepted correction: %v", err)
		}
		if err := rig.runner.runRow(ctx, due(record.OutboxKindReportRead)); err != nil || client.receipt.Status != report.Returned {
			t.Fatalf("settle the correction: receipt %+v, error %v; want it returned", client.receipt, err)
		}
		if err := rig.runner.runRow(ctx, due(record.OutboxKindReportReturn)); err != nil {
			t.Fatalf("send the returned correction: %v", err)
		}
		select {
		case notice := <-sent:
			if notice.TargetSession != oldSession || notice.IdempotencyKey != "report-return:"+corrected.ID {
				t.Fatalf("correction notice = %+v; want receipt %s sent to %s", notice, corrected.ID, oldSession)
			}
		default:
			t.Fatalf("Envoy received no correction notice for %s", oldSession)
		}
		if err := w.readRunReport(ctx, launch.Issue, queued); err != nil ||
			outboxRowsOfKind(t, rig.pool, rig.issue.Key, record.OutboxKindReportReturn) != 0 {
			t.Fatalf("replay of the corrected receipt queued a duplicate notice or answered %v", err)
		}
		rig.rt.FailStop(nil)
	}
	if answer := requestFresh(); answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
		t.Fatalf("fresh session after delivering the notice answered %d %s", answer.Code, answer.Body)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 2 || spawns[1].Spec.Generation != launch.Launch+1 || spawns[1].Spec.ResumeSessionID != "" {
		t.Fatalf("after delivering the notice: starts %+v; want the original launch and one fresh worker", spawns)
	}
}

func TestAFreshSessionSettlesAReportAcceptedDuringItsStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		disposition  string
		loseReply    bool
		retryInQueue bool
		expired      bool
	}{
		{name: "lost retirement reply=false", disposition: report.Applied},
		{name: "lost retirement reply=true", disposition: report.Applied, loseReply: true},
		{name: "return to the retained stopped session", disposition: report.Returned},
		{name: "retry while the stopped session's return is queued", disposition: report.Returned, retryInQueue: true},
		{name: "the retained session is still unknown after the notice's retry window", disposition: report.Returned, expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			rig, w, client, launch, _ := newFreshSessionReportRig(t, false)
			original := rig.machine.Claim()
			if original.State != supervise.StateIdle || original.Locator == nil || original.Session != launch.Session {
				t.Fatalf("original worker = %+v; want the live idle launch", original)
			}
			client.receipt.Status = report.Returned
			correction := report.Submission{Launch: launch.Launch, BindingID: launch.BindingID, Session: launch.Session,
				AfterReceipt: client.receipt.ID, Facts: client.receipt.Facts}
			var accepted report.Receipt
			var submitErr error
			lost := errors.New("Dispatch lost the confirmed stop's retirement reply")
			rig.rt.HoldStop(func(loc runtime.Locator) {
				if loc.Incarnation != original.Locator.Incarnation {
					t.Errorf("stopping process %s; want %s", loc.Incarnation, original.Locator.Incarnation)
				}
				accepted, submitErr = client.SubmitRunReport(ctx, launch.Issue, launch.Run, correction)
				if tc.loseReply {
					client.retireErr = lost
				}
			})
			requestFresh := func() *httptest.ResponseRecorder {
				return rig.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.implementer)+"/retry", api.RetryRequest{FreshSession: true})
			}
			answer := requestFresh()
			rig.rt.HoldStop(nil)
			if submitErr != nil || accepted.Status != report.Accepted || !accepted.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
				t.Fatalf("submit during runtime stop = %+v, %v; want a receipt on the original launch", accepted, submitErr)
			}
			if owner := rig.machine.Claim(); !owner.HoldsStoppedReportSession() || owner.Session != launch.Session ||
				owner.Generation != launch.Launch || owner.Locator != nil || len(rig.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("fresh session answered %d %s with claim %+v; want the original stopped and still recorded", answer.Code, answer.Body, owner)
			}
			if tc.loseReply {
				if !strings.Contains(answer.Body.String(), lost.Error()) {
					t.Fatalf("fresh session answered %d %s; want the lost retirement reply exposed", answer.Code, answer.Body)
				}
				answer = requestFresh()
			}
			if !strings.Contains(strings.ToLower(answer.Body.String()), "accepted report") {
				t.Fatalf("fresh session answered %d %s; want the accepted report to hold the replacement", answer.Code, answer.Body)
			}
			rows, err := store.ReadOnly(ctx, rig.pool, "read the report accepted during the stop", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
				return rig.records.DueRows(ctx, tx, "LEGION", launch.Issue, []record.OutboxKind{record.OutboxKindReportRead}, time.Now())
			})
			if err != nil || len(rows) != 1 {
				t.Fatalf("read rows for the accepted receipt: %d, %v; want one", len(rows), err)
			}
			var completions int
			complete := w.completeReport
			w.completeReport = func(ctx context.Context, bound record.ReportLaunch, receipt report.Receipt) (string, string, error) {
				owner, found, err := rig.sup.store.ReadClaim(ctx, rig.implementer)
				if err != nil || !found || owner.Token != original.Token || owner.Generation != launch.Launch || owner.Session != launch.Session ||
					!owner.HoldsStoppedReportSession() || bound.BindingID != launch.BindingID || receipt.ID != accepted.ID {
					return "", "", fmt.Errorf("settlement saw claim %+v, binding %+v, receipt %+v, found %t: %v", owner, bound, receipt, found, err)
				}
				completions++
				if tc.disposition == report.Returned {
					return complete(ctx, bound, receipt)
				}
				return report.Applied, "", nil
			}
			testwait.Returns(t, "settle the receipt without the API holding the issue lock", func() {
				if err := rig.runner.runRow(ctx, rows[0]); err != nil {
					t.Error(err)
				}
			})
			if err := rig.runner.execute(ctx, rows[0]); err != nil || completions != 1 || client.receipt.Status != tc.disposition {
				t.Fatalf("receipt after settlement and replay = %+v, completion calls %d, error %v; want one %s settlement", client.receipt, completions, err, tc.disposition)
			}
			if tc.disposition == report.Returned {
				wantFreshStopReturn(t, rig, launch, client.receipt, requestFresh, tc.retryInQueue, tc.expired)
			}
			if again := requestFresh(); again.Code != http.StatusOK && again.Code != http.StatusAccepted {
				t.Fatalf("fresh retry after settlement answered %d %s", again.Code, again.Body)
			}
			testwait.Returns(t, "the fresh session retry", rig.machine.Wait)
			if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 2 || spawns[1].Spec.Generation != launch.Launch+1 || spawns[1].Spec.ResumeSessionID != "" {
				t.Fatalf("starts after settlement = %+v; want one fresh replacement", spawns)
			}
		})
	}
}

func wantFreshStopReturn(t *testing.T, rig *freshSessionRig, launch record.ReportLaunch, receipt report.Receipt,
	requestFresh func() *httptest.ResponseRecorder, retryInQueue, expired bool) {
	t.Helper()
	ctx := t.Context()
	rows, err := store.ReadOnly(ctx, rig.pool, "read the stopped session's return notice", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return rig.records.DueRows(ctx, tx, "LEGION", launch.Issue, []record.OutboxKind{record.OutboxKindReportReturn}, time.Now())
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("stopped session's notice rows after replay = %d, %v; want one", len(rows), err)
	}
	notice, err := record.DecodeOutboxPayload(rows[0])
	if err != nil || notice != (record.ReturnedReport{Role: claim.RoleImplementer, Claim: rig.implementer, Session: launch.Session,
		Run: launch.Run, Launch: launch.Launch, Receipt: receipt.ID, Reason: receipt.Reason}) {
		t.Fatalf("queued notice = %+v, %v; want the exact stopped launch and its receipt", notice, err)
	}
	wantRetained := func() {
		t.Helper()
		answer := requestFresh()
		owner := rig.machine.Claim()
		if !owner.HoldsStoppedReportSession() || owner.Generation != launch.Launch || owner.Session != launch.Session ||
			len(rig.rt.CallsOf("Spawn")) != 1 || !strings.Contains(strings.ToLower(answer.Body.String()), "report") {
			t.Fatalf("fresh retry while the return is queued answered %d %s with claim %+v; want the original stopped session kept for its notice",
				answer.Code, answer.Body, owner)
		}
	}
	if retryInQueue {
		wantRetained()
	}
	sent := make(chan listenerwire.SendRequest, 1)
	var notKnown atomic.Bool
	notKnown.Store(retryInQueue)
	var unavailable atomic.Bool
	unavailable.Store(expired)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var msg listenerwire.SendRequest
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || json.NewDecoder(req.Body).Decode(&msg) != nil {
			t.Errorf("unexpected Envoy request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case sent <- msg:
		default:
			t.Error("Envoy received a duplicate return notice")
		}
		if unavailable.Swap(false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if expired || notKnown.Swap(false) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.NoLiveSessionRefusal{
				Error: "no live session " + launch.Session, State: "gone",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(listenerwire.SendResponse{Recipient: msg.TargetSession, State: "stopped"})
	}))
	t.Cleanup(listener.Close)
	rig.runner.reportSender = notify.New(listener.URL, "").Send
	if expired {
		now := rows[0].CreatedAt.Add(31 * 24 * time.Hour)
		rig.runner.now = func() time.Time { return now }
		for attempt, wantPending := range []int{1, 0} {
			if err := rig.runner.runRow(ctx, rows[0]); err != nil {
				t.Fatalf("send %d after the notice's retry window: %v", attempt+1, err)
			}
			select {
			case got := <-sent:
				if got.TargetSession != launch.Session || got.IdempotencyKey != "report-return:"+receipt.ID {
					t.Fatalf("send after the retry window = %+v; want the original session and receipt", got)
				}
			default:
				t.Fatal("the send after the retry window did not reach Envoy")
			}
			if pending := outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn); pending != wantPending {
				t.Fatalf("send %d after the retry window keeps %d return rows; want %d", attempt+1, pending, wantPending)
			}
			if wantPending != 0 {
				wantRetained()
				now = now.Add(time.Hour)
			}
		}
		return
	}
	if retryInQueue {
		now := rows[0].CreatedAt.Add(29 * 24 * time.Hour)
		rig.runner.now = func() time.Time { return now }
		if err := rig.runner.runRow(ctx, rows[0]); err != nil {
			t.Fatalf("run the notice before Envoy knows the stopped session: %v", err)
		}
		select {
		case got := <-sent:
			if got.TargetSession != launch.Session || got.Role != "" || got.IdempotencyKey != "report-return:"+receipt.ID {
				t.Fatalf("the unacknowledged send named the wrong session or receipt: %+v", got)
			}
		default:
			t.Fatal("the first stopped-session send did not reach Envoy")
		}
		if pending := outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn); pending != 1 {
			t.Fatalf("after an Envoy refusal the stopped session holds %d notice rows; want one retry", pending)
		}
		wantRetained()
		now = now.Add(time.Hour)
	}
	if err := rig.runner.runRow(ctx, rows[0]); err != nil {
		t.Fatalf("deliver the stopped session's notice: %v", err)
	}
	select {
	case got := <-sent:
		text, body, marked := strings.Cut(got.Message, "\n\nTask report identity: ")
		var identity reportTaskIdentity
		if got.TargetSession != launch.Session || got.Role != "" || got.ConnectedOnly || got.Handoff == nil || *got.Handoff ||
			got.IdempotencyKey != "report-return:"+receipt.ID || !strings.Contains(text, receipt.Reason) ||
			!marked || json.Unmarshal([]byte(body), &identity) != nil || identity.Run != launch.Run ||
			identity.Launch != launch.Launch || identity.BindingID != launch.BindingID || identity.AfterReceipt != receipt.ID {
			t.Fatalf("Envoy received %+v; want direct custody of the correction for stopped session %s, launch %d and receipt %s",
				got, launch.Session, launch.Launch, receipt.ID)
		}
	default:
		t.Fatalf("Envoy received no return notice for the retained stopped session %s, launch %d; rows left %d",
			launch.Session, launch.Launch, outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn))
	}
	if rows := outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn); rows != 0 {
		t.Fatalf("Envoy acknowledged the notice, but %d return rows remain", rows)
	}
}

func newFreshSessionReportRig(t *testing.T, suspend bool, configure ...func(*freshSessionRig, *workflowRuntime)) (*freshSessionRig, *workflowRuntime, *freshSessionReportDispatch, record.ReportLaunch, *atomic.Int32) {
	t.Helper()
	w := &workflowRuntime{dispatchProject: "LEGION", log: quietLogger()}
	rig := newFreshSessionRigWith(t, &switchStore{}, func(r *freshSessionRig) {
		r.sup.deps.CheckBoundReports = w.checkBoundReports
		r.sup.deps.RetireBoundReports = w.retireBoundReports
		for _, setup := range configure {
			setup(r, w)
		}
	})
	w.issueLocks = rig.issueLocks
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
	if suspend {
		if err := rig.machine.Handle(t.Context(), supervise.RequestStop{Claim: rig.implementer, By: supervise.AskedByOperator, Asked: true}); err != nil {
			t.Fatalf("stop the original report worker: %v", err)
		}
	} else {
		rig.must(supervise.StreamTurnStart{Claim: rig.implementer})
		rig.must(supervise.StreamTurnEnd{Claim: rig.implementer})
		rig.must(supervise.StreamPromptResult{Claim: rig.implementer, DeliveryID: original.Pending.ID, AgentInvoked: true})
		testwait.Returns(t, "the end of the implementer's turn", rig.machine.Wait)
	}
	launch := reportLaunch(original, run)
	launch.TaskContext = []byte(`{"phase":"implementing"}`)
	giveReportLaunch(t, rig.pool, launch)
	head := strings.Repeat("a", 40)
	accepted := report.Receipt{ID: "28f8bf62-09bf-4943-9445-64dc5ef99a80", Issue: launch.Issue,
		Run: launch.Run, Launch: launch.Launch, Session: launch.Session, Status: report.Accepted,
		HandoffID: "a1683b0f-f44c-464d-9c8d-7c81afbb5530", HandoffVersion: 1,
		Facts: report.Facts{Summary: "The implementation is finished.", Commit: head, Body: `{"head":"` + head + `"}`}}
	client := &freshSessionReportDispatch{relaunchReportDispatch: relaunchReportDispatch{receipt: accepted}, launch: launch,
		readOwner: func(ctx context.Context) (supervise.Claim, bool, error) {
			return rig.sup.store.ReadClaim(ctx, rig.implementer)
		}}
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
	t.Cleanup(gitHub.Close)
	w.pool, w.records, w.dispatch = rig.pool, rig.records, client
	w.completeReport = api.NewReportCompleter(api.Options{
		Pool: rig.pool, Record: rig.records, Project: "legion", Handlers: []intake.Handler{rig.engine},
		Tokens: outboxTokens{}, GitHubAPI: gitHub.URL, Log: quietLogger(),
	})
	rig.runner.readRunReport = w.readRunReport
	w.outboxWake.Store(rig.runner)
	return rig, w, client, launch, &gitHubReads
}

func TestAFreshSessionKeepsTheOriginalWorkerUntilItsRecoveredReportSettles(t *testing.T) {
	t.Parallel()
	for _, freshBeforeRead := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh session requested before report read=%t", freshBeforeRead), func(t *testing.T) {
			ctx := t.Context()
			rig, w, client, launch, gitHubReads := newFreshSessionReportRig(t, true)
			original, accepted := rig.machine.Claim(), client.receipt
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
			if err != nil || payload != (record.RunReportRead{Run: launch.Run, Launch: launch.Launch}) {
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
				if err := rig.runner.runRow(ctx, reads[0]); err != nil {
					t.Fatalf("finish reading the recovered receipt: %v", err)
				}
			}
			if got := client.receipt; got.ID != accepted.ID || got.Status != report.Returned ||
				!strings.Contains(got.Reason, "no open pull request") || gitHubReads.Load() != 1 || len(client.cancelled) != 0 {
				t.Fatalf("recovered receipt = %+v, GitHub evidence reads %d, cancelled launches %v; want the same receipt returned with the actual evidence refusal and no cancellation",
					got, gitHubReads.Load(), client.cancelled)
			}
			wantFreshStopReturn(t, rig, launch, client.receipt, requestFresh, false, false)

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

func TestOrdinaryRetryKeepsTheReturnedReceiptUntilItsNoticeIsSent(t *testing.T) {
	t.Parallel()
	clock := &hourClock{}
	rig, w, client, launch, gitHubReads := newFreshSessionReportRig(t, true, func(r *freshSessionRig, _ *workflowRuntime) {
		r.sup.deps.Clock = clock
	})
	ctx := t.Context()
	original := client.receipt
	read := record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: original.ID}
	if err := w.readRunReport(ctx, launch.Issue, read); err != nil {
		t.Fatal(err)
	}
	if got := client.receipt; got.ID != original.ID || got.Status != report.Returned ||
		!strings.Contains(got.Reason, "no open pull request") || gitHubReads.Load() != 1 {
		t.Fatalf("the original report was not returned through the normal handler: %+v", got)
	}
	firstProbe := clock.Now().Add(rig.sup.deps.Timeouts.Probe)
	request := supervise.RequestAskedRetry{Claim: rig.implementer, By: supervise.AskedByOperator}
	if err := rig.machine.Handle(ctx, request); err != nil && !strings.Contains(err.Error(), "report") {
		t.Fatalf("ordinary retry while the return is pending: %v", err)
	}
	testwait.Returns(t, "the ordinary retry while the notice is pending", rig.machine.Wait)
	if owner := rig.machine.Claim(); owner.Session != launch.Session || owner.Generation != launch.Launch ||
		len(resumesOf(rig.rt, rig.implementer)) != 0 || len(rig.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("ordinary retry crossed the return notice: claim %+v, runtime calls %v", owner, rig.rt.Methods())
	}
	wantFreshStopReturn(t, rig, launch, client.receipt, nil, false, false)
	// Drive the retry already owed by the first request, not a new operator request.
	clock.passTheHold(firstProbe)
	testwait.Returns(t, "the original session's retry after notice acknowledgement", rig.machine.Wait)
	resumes := resumesOf(rig.rt, rig.implementer)
	if owner := rig.machine.Claim(); len(resumes) != 1 || len(rig.rt.CallsOf("Spawn")) != 1 ||
		resumes[0].Spec.ResumeSessionID != launch.Session || owner.Session != launch.Session || owner.Generation != launch.Launch+1 {
		t.Fatalf("acknowledged return did not release one retry of the exact session: claim %+v, runtime %v, resumes %+v", owner, rig.rt.Methods(), resumes)
	}
}

func TestReportReturnReachesADeadWorkerWithARetainedLocator(t *testing.T) {
	t.Parallel()
	rig, w, client, launch, _ := newFreshSessionReportRig(t, false)
	ctx := t.Context()
	live := rig.machine.Claim()
	if err := rig.machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *live.Locator, Kind: runtime.Gone, At: time.Now(), Displaced: true,
	}}); err != nil {
		t.Fatal(err)
	}
	held := rig.machine.Claim()
	if held.Locator == nil || held.ProcessEndedAt().IsZero() || held.Session != launch.Session || held.Generation != launch.Launch ||
		len(resumesOf(rig.rt, rig.implementer)) != 0 {
		t.Fatalf("fixture has no dead process with its original locator and session: %+v", held)
	}
	receipt := client.receipt
	if err := w.readRunReport(ctx, launch.Issue, record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: receipt.ID}); err != nil &&
		(!errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "return notice")) {
		t.Fatal(err)
	}
	if client.receipt.Status != report.Returned || client.receipt.ID != receipt.ID {
		t.Fatalf("the report was not returned: %+v", client.receipt)
	}
	wantFreshStopReturn(t, rig, launch, client.receipt, nil, false, false)
}

func TestOrdinaryRetirementKeepsTheReturnThatCommitsAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"legacy Dispatch", "return-aware Dispatch", "unidentified legacy receipt"} {
		t.Run(mode, func(t *testing.T) {
			rig, workflow, first, launch, _ := newFreshSessionReportRig(t, true)
			accepted := first.receipt
			returned := accepted
			returned.Status, returned.Reason = report.Returned, "Dispatch returned the exact report before retirement."
			base := "/api/v2/issues/" + launch.Issue + "/runs/" + launch.Run
			launchPath := fmt.Sprintf("%s/launches/%d", base, launch.Launch)
			var retired atomic.Bool
			var afterRetirement atomic.Int32
			producer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodGet && req.URL.Path == base+"/report":
					receipt := accepted
					if retired.Load() {
						afterRetirement.Add(1)
						receipt = returned
						if mode == "unidentified legacy receipt" {
							receipt.Session = "not-the-original-session"
						}
					}
					_ = json.NewEncoder(w).Encode(receipt)
				case req.Method == http.MethodDelete && req.URL.Path == launchPath:
					// The earlier return commits after the first read but before retirement sees the report.
					retired.Store(true)
					if mode == "return-aware Dispatch" {
						_ = json.NewEncoder(w).Encode(report.Retirement{ReturnChecked: true, ReturnedReceipt: &returned})
					} else {
						_, _ = io.WriteString(w, `{}`)
					}
				default:
					t.Errorf("unexpected Dispatch call: %s %s", req.Method, req.URL)
					http.NotFound(w, req)
				}
			}))
			t.Cleanup(producer.Close)
			workflow.dispatch = dispatch.New(producer.URL, 0, nil)
			claim := rig.machine.Claim()
			result, err := workflow.retireBoundReports(t.Context(), claim)
			if !retired.Load() || err == nil || result.Waiting != (supervise.ReportWait{}) {
				t.Fatalf("retirement = %+v, %v; want to preserve local custody after the earlier return", result, err)
			}
			if mode == "unidentified legacy receipt" {
				if !strings.Contains(err.Error(), "different session") || outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn) != 0 {
					t.Fatalf("the wrong-session legacy receipt queued a notice or was silently accepted: %v", err)
				}
				return
			}
			if !strings.Contains(err.Error(), "return notice") ||
				mode == "legacy Dispatch" && afterRetirement.Load() != 1 ||
				mode == "return-aware Dispatch" && afterRetirement.Load() != 0 {
				t.Fatalf("retirement did not use the exact return evidence: %v, recovery reads %d", err, afterRetirement.Load())
			}
			wantFreshStopReturn(t, rig, launch, returned, nil, false, false)
			if _, err := workflow.retireBoundReports(t.Context(), claim); err != nil ||
				outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn) != 0 {
				t.Fatalf("retirement replay repeated the notice or refused the delivered return: %v", err)
			}
		})
	}
}

type freshSessionReportDispatch struct {
	relaunchReportDispatch
	launch    record.ReportLaunch
	after     string
	readOwner func(context.Context) (supervise.Claim, bool, error)
	readErr   error
	retireErr error
}

func (d *freshSessionReportDispatch) RetireReportLaunch(ctx context.Context, issue, run string, launch uint64) (report.Retirement, error) {
	retired, err := d.relaunchReportDispatch.RetireReportLaunch(ctx, issue, run, launch)
	if d.retireErr != nil {
		lost := d.retireErr
		d.retireErr = nil
		return report.Retirement{}, lost
	}
	return retired, err
}

func (d *freshSessionReportDispatch) RunReport(_ context.Context, issue, run string) (report.Receipt, error) {
	if d.readErr != nil {
		lost := d.readErr
		d.readErr = nil
		return report.Receipt{}, lost
	}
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

func (d *freshSessionReportDispatch) SubmitRunReport(_ context.Context, issue, run string, input report.Submission) (report.Receipt, error) {
	launch := d.launch
	if issue != launch.Issue || run != launch.Run || input.Launch != launch.Launch ||
		input.Session != launch.Session || input.BindingID != launch.BindingID {
		return report.Receipt{}, errors.New("the correction does not name the original launch binding")
	}
	if input.AfterReceipt == d.after && d.after != "" {
		if !input.Facts.SameAs(d.receipt.Facts) {
			return report.Receipt{}, errors.New("the replay changes the receipt's facts")
		}
		return d.receipt, nil
	}
	if d.retired {
		return report.Receipt{}, errors.New("the run or launch is not current: Dispatch retired the original binding")
	}
	if input.AfterReceipt != d.receipt.ID || d.receipt.Status != report.Returned {
		return report.Receipt{}, errors.New("the correction must name the latest returned receipt")
	}
	d.after = input.AfterReceipt
	d.receipt = report.Receipt{Issue: issue, Run: run, Launch: input.Launch, Session: input.Session, Status: report.Accepted,
		ID: "28f8bf62-09bf-4943-9445-64dc5ef99a81", Facts: input.Facts,
		HandoffID: "a1683b0f-f44c-464d-9c8d-7c81afbb5531", HandoffVersion: 1}
	return d.receipt, nil
}

func (d *freshSessionReportDispatch) ApplyRunReport(_ context.Context, issue, run, receipt string) error {
	if d.receipt.Status != report.Accepted || issue != d.receipt.Issue || run != d.receipt.Run || receipt != d.receipt.ID {
		return fmt.Errorf("apply %s/%s receipt %s; want accepted receipt %+v", issue, run, receipt, d.receipt)
	}
	d.receipt.Status = report.Applied
	return nil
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
	if got := rig.machine.Claim(); got.State != supervise.StateQueued || got.Session != oldSession {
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
	wantsAbandonment(t, prompts[1].Message, "retried it in a new session")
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
