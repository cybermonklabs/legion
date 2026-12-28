package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	leftRoot          = "LEGION-310"
	leftChild         = "LEGION-311"
	leftOperatorToken = "operator-token"
	leftTask          = "Continue Workflow. Issue: LEGION-310. Phase: implementing."
)

type leftClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *leftClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *leftClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

type leftRelease struct {
	issue, holder, row string
}

type leftDispatch struct {
	*outboxDispatch
	t            *testing.T
	mu           sync.Mutex
	holders      map[string]dispatch.Claim
	unread       map[string]bool
	gone         map[string]bool
	statuses     map[string]string
	refusedReads map[string]error
	answers      []error
	forbidden    bool
	released     []leftRelease
	deletes      int
	running      func(issue string) string
}

func newLeftDispatch(t *testing.T) *leftDispatch {
	return &leftDispatch{outboxDispatch: &outboxDispatch{}, t: t, holders: map[string]dispatch.Claim{}, unread: map[string]bool{},
		gone: map[string]bool{}, statuses: map[string]string{}, refusedReads: map[string]error{}}
}

func (d *leftDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.refusedReads[key]; err != nil {
		return dispatch.Issue{}, err
	}
	issue := dispatch.Issue{Key: key, Status: d.statuses[key], ClaimUnread: d.unread[key]}
	if holder, held := d.holders[key]; held {
		issue.Claim = &holder
	}
	return issue, nil
}

func (d *leftDispatch) ReleaseClaim(_ context.Context, key string) error {
	row := ""
	if d.running != nil {
		row = d.running(key)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deletes++
	if d.forbidden {
		d.t.Errorf("Dispatch was sent the claim release of %s, held by %s; this case must send none", key, d.holderLocked(key))
	}
	if len(d.answers) > 0 {
		answer := d.answers[0]
		d.answers = d.answers[1:]
		return answer
	}
	holder, held := d.holders[key]
	switch {
	case !held:
		return nil
	case holder.Kind != "session":
		return claimConflict(dispatch.IssueClaimed)
	case holder.ID != dispatch.DaemonSession(key) && !d.gone[holder.ID]:
		return claimConflict(dispatch.IssueClaimed)
	}
	delete(d.holders, key)
	d.released = append(d.released, leftRelease{issue: key, holder: holder.Holder(), row: row})
	return nil
}

func (d *leftDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

func (d *leftDispatch) SetStatusAt(_ context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.statuses[issue.Key] = status
	return dispatch.Issue{Key: issue.Key, Status: status}, nil
}

func (d *leftDispatch) takes(issue, session string) {
	d.t.Helper()
	if !d.claim(issue, dispatch.Claim{Kind: "session", ID: session}) {
		d.t.Fatalf("Dispatch refused %s's claim of %s, held by %s", session, issue, d.holder(issue))
	}
}

func (d *leftDispatch) claim(issue string, actor dispatch.Claim) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	holder, held := d.holders[issue]
	switch {
	case !held, holder == actor:
	case holder.Kind != "session", !d.gone[holder.ID]:
		return false
	}
	d.holders[issue] = actor
	delete(d.unread, issue)
	return true
}

func (d *leftDispatch) forces(issue, user string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holders[issue] = dispatch.Claim{Kind: "user", ID: user}
	delete(d.unread, issue)
}

func (d *leftDispatch) shows(issue string, holder *dispatch.Claim, unread bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.holders, issue)
	if holder != nil {
		d.holders[issue] = *holder
	}
	d.unread[issue] = unread
}

func (d *leftDispatch) ends(session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gone[session] = true
}

func (d *leftDispatch) lives(session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.gone, session)
}

func (d *leftDispatch) answer(answers ...error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers = append(d.answers, answers...)
}

func (d *leftDispatch) refuseReads(issue string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refusedReads[issue] = err
}

func (d *leftDispatch) forbid() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.forbidden = true
}

func (d *leftDispatch) holder(issue string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.holderLocked(issue)
}

func (d *leftDispatch) holderLocked(issue string) string {
	holder, held := d.holders[issue]
	if !held {
		return ""
	}
	return holder.Holder()
}

func (d *leftDispatch) releases() []leftRelease {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.released)
}

func (d *leftDispatch) deleted() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.deletes
}

type leftConn struct {
	*fake.Conn
	mu       sync.Mutex
	onPrompt func()
}

func (c *leftConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	c.mu.Lock()
	hook := c.onPrompt
	c.onPrompt = nil
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return c.Conn.Prompt(ctx, send, message)
}

func (c *leftConn) beforeNextPrompt(hook func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onPrompt = hook
}

type leftSpecs struct {
	mu      sync.Mutex
	claude  map[claim.Token]bool
	rebuilt map[claim.Token]bool
	// placed holds the repository of each claim a task launch placed, which the daemon's launch spec
	// names as the repository of the process it starts.
	placed map[claim.Token]ghrepo.Repository
}

func (s *leftSpecs) SpawnSpec(_ context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var spec runtime.SpawnSpec
	if s.claude[c.Token] {
		spec.Backend = runtime.BackendClaude
	}
	if s.rebuilt[c.Token] {
		spec.Env = map[string]string{runtime.RoleProfileVariable: "rebuilt"}
	}
	spec.Repository = s.placed[c.Token]
	return spec, nil
}

type leftRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	st        *store.Store
	engine    *workflow.Engine
	admission *admit.Admission
	sup       *supervisor
	rt        *fake.Runtime
	specs     *leftSpecs
	runner    *outbox
	clock     *leftClock
	dispatch  *leftDispatch
	api       http.Handler
	logs      *syncBuffer
	seq       int64
	tick      int
	ran       map[string]int64
	suspended map[int64]bool
	conns     map[claim.Token]*leftConn
	task      *leftTaskRun
}

func newLeftRig(t *testing.T) *leftRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := &leftClock{}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: clock.Now}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 4, "LEGION", quietLogger())
	handlers := []intake.Handler{engine, admission}
	st := outboxTreeStore(t, pool, leftRoot)
	st.PublishRoleHolders(nil)
	st.ReleaseLeftSessionClaims(func(string) {})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	specs := &leftSpecs{claude: map[claim.Token]bool{}, rebuilt: map[claim.Token]bool{}}
	sup.store = st
	sup.deps.Store = keptClaimStore{Store: st}
	sup.deps.Specs = specs
	w := &workflowRuntime{pool: pool, records: records, handlers: handlers, log: quietLogger()}
	sup.deps.StepStands = w.stepStands
	sup.deps.RootHears = w.rootHears
	sup.deps.RootTask = w.rootTask
	sup.OnDurableState(w.claimDurableState)
	logs := &syncBuffer{}
	client := newLeftDispatch(t)
	r := &leftRig{t: t, ctx: ctx, pool: pool, records: records, st: st, engine: engine, admission: admission, sup: sup, rt: rt,
		specs: specs, clock: clock, dispatch: client, logs: logs, seq: 10,
		ran: map[string]int64{}, suspended: map[int64]bool{}, conns: map[claim.Token]*leftConn{}}
	client.running = r.runningRelease
	workspaceDir := t.TempDir()
	r.runner = &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", project: "legion",
		records: records, supervisor: sup, dispatch: client, notices: &outboxPublisher{}, handlers: handlers,
		tokens: outboxTokens{}, stateDir: t.TempDir(), now: clock.Now, trees: st, githubAPI: newBranchGitHub(t, rt, branchExists).url,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: workspaceDir, Bookmark: "legion/" + leftRoot}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	r.api = api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: sup, BootTokens: api.NewBootTokens(st), Project: "legion", DispatchProject: "LEGION",
		OperatorToken: leftOperatorToken, Controller: st, Trees: st, Releaser: rt, Pool: pool, Record: records,
		Handlers: handlers, Log: quietLogger(),
		State: &source{store: st, records: records, project: "LEGION", projectToken: "legion", runtime: "tmux", admissionCap: 4,
			startedAt:  time.Now(),
			deployment: func([]sandbox.CacheStatus) capabilities.Deployment { return capabilities.Deployment{} },
			reports:    func() map[claim.Token]capabilities.Report { return nil }},
		StateTransactions: pool,
	}).Handler
	return r
}

func (r *leftRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	applyFact(r.t, r.pool, "test", id, fact, r.engine, r.admission)
}

func (r *leftRig) admitPass() {
	r.t.Helper()
	r.tick++
	r.apply(fmt.Sprintf("tick-%d", r.tick), intake.ControllerTick{})
}

func (r *leftRig) nextSeq() int64 {
	r.seq++
	return r.seq
}

func (r *leftRig) put(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, issue)
}

func (r *leftRig) issue(key string) record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, key)
	if got == nil {
		r.t.Fatalf("%s is not recorded", key)
	}
	return *got
}

// move applies a Dispatch status event as the daemon's task path hands it to the workflow. For a handed-over
// root that has run, that path first reads the root's Dispatch history since its last recorded event and finds
// no close it did not see (task_admission.go), and the workflow takes a park or a todo of such a root only with
// that read (Engine.TaskRootStatusWaitsForHistory).
func (r *leftRig) move(key, status string) {
	r.t.Helper()
	recorded := r.issue(key)
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: r.nextSeq(), Type: "issue.updated", Status: status,
		Title: recorded.Title, Rank: recorded.Rank, HandedOver: recorded.HandedOver}
	if recorded.Parent != nil {
		fact.Parent = *recorded.Parent
	} else if recorded.HandedOver && recorded.TaskRootNeedsHistory(fact.Seq) {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
	}
	r.apply(fmt.Sprintf("move:%s:%s:%d", key, status, fact.Seq), fact)
}

func (r *leftRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	if _, known := r.conns[token]; !known {
		conn := &leftConn{Conn: fake.NewConn()}
		r.conns[token] = conn
		r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
	}
	return token
}

func (r *leftRig) machine(token claim.Token) *supervise.Machine {
	r.t.Helper()
	machine, found := r.sup.Machine(token)
	if !found {
		r.t.Fatalf("the supervisor holds no claim %s", token)
	}
	return machine
}

func (r *leftRig) must(token claim.Token, ev supervise.Event) {
	r.t.Helper()
	machine := r.machine(token)
	if err := machine.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for %s: %v", ev, token, err)
	}
	testwait.Returns(r.t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *leftRig) settle() {
	for token := range r.conns {
		if machine, found := r.sup.Machine(token); found {
			testwait.Returns(r.t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
		}
	}
}

func (r *leftRig) launch(issue, tree string, role claim.Role) claim.Token {
	r.t.Helper()
	token := r.token(issue, role)
	if _, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role,
		State: supervise.StateQueued}); err != nil {
		r.t.Fatalf("create the claim %s: %v", token, err)
	}
	r.must(token, supervise.RequestSpawn{Claim: token})
	return token
}

func (r *leftRig) bringUp(token claim.Token, session string) {
	r.t.Helper()
	machine := r.machine(token)
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: session, SessionFile: leftSessionFile(session)},
		supervise.RequestReady{Claim: token, Generation: launch, Session: session},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s on %s: %v", ev, token, session, err)
		}
	}
	testwait.Returns(r.t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); !supervise.SaidReady(got.State) || got.Session != session {
		r.t.Fatalf("%s after its ready is %s on %q, want a claim that can be prompted on %s", token, got.State, got.Session, session)
	}
	r.dispatch.lives(session)
}

func leftSessionFile(session string) string { return "/tmp/" + session + ".jsonl" }

func (r *leftRig) takeTask(token claim.Token) {
	r.t.Helper()
	machine := r.machine(token)
	pending := machine.Claim().Pending
	if pending == nil {
		return
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: token, DeliveryID: pending.ID},
		supervise.StreamTurnEnd{Claim: token},
		supervise.StreamPromptResult{Claim: token, DeliveryID: pending.ID, AgentInvoked: true},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
	testwait.Returns(r.t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *leftRig) failTask(token claim.Token) {
	r.t.Helper()
	machine := r.machine(token)
	testwait.Returns(r.t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
	pending := machine.Claim().Pending
	if pending == nil {
		r.t.Fatalf("%s holds no task for its provider to refuse", token)
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: token, DeliveryID: pending.ID},
		supervise.StreamPromptResult{Claim: token, DeliveryID: pending.ID, AgentInvoked: true, Error: "invalid_request_error",
			HTTPStatus: http.StatusBadRequest},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
	testwait.Returns(r.t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); got.State != supervise.StateFailed {
		r.t.Fatalf("%s after its provider's refusal is %s, want it failed", token, got.State)
	}
}

func (r *leftRig) outboxRows(query string, args ...any) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, query, args...)
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		var kind string
		err := row.Scan(&out.ID, &kind, &out.Issue, &out.Payload)
		out.Kind = record.OutboxKind(kind)
		return out, err
	})
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	return read
}

func (r *leftRig) runLifecycle(row record.OutboxRow) bool {
	r.t.Helper()
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	switch err := r.runner.execute(r.ctx, row); {
	case errors.Is(err, wait.ErrWaiting):
		r.settle()
		return false
	case err != nil:
		r.t.Fatalf("run the %s row %d of %s: %v", row.Kind, row.ID, row.Issue, err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		r.t.Fatalf("finish the %s row %d of %s: %v", row.Kind, row.ID, row.Issue, err)
	}
	r.settle()
	return true
}

func (r *leftRig) runStarts(issue string, role claim.Role) {
	r.t.Helper()
	key := issue + "/" + string(role)
	queued := r.outboxRows(`select id, kind, issue, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2 and id > $3 order by id`,
		issue, string(role), r.ran[key])
	if len(queued) == 0 {
		r.t.Fatalf("no %s start row of %s past row %d: the path queued none", role, issue, r.ran[key])
	}
	for _, row := range queued {
		if r.runLifecycle(row) {
			r.ran[key] = row.ID
		}
	}
}

func (r *leftRig) runSuspends(issue string) {
	r.t.Helper()
	for _, row := range r.outboxRows(`select id, kind, issue, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session' order by id`, issue) {
		if r.suspended[row.ID] {
			continue
		}
		if r.runLifecycle(row) {
			r.suspended[row.ID] = true
		}
	}
}

func (r *leftRig) releases() {
	r.t.Helper()
	due, err := r.runner.listDue(r.ctx, "", []record.OutboxKind{record.OutboxKindClaimRelease}, r.clock.Now().UTC())
	if err != nil {
		r.t.Fatalf("list the due claim releases: %v", err)
	}
	for _, row := range due {
		if err := r.runner.runRow(r.ctx, row); err != nil {
			r.t.Fatalf("run the claim release row %d of %s: %v", row.ID, row.Issue, err)
		}
	}
}

func (r *leftRig) later() {
	r.t.Helper()
	r.clock.advance(fault.BackoffMost + time.Second)
	r.releases()
}

func (r *leftRig) drain() {
	r.t.Helper()
	for range 10 {
		due, err := r.runner.listDue(r.ctx, "", nil, r.clock.Now().UTC())
		if err != nil {
			r.t.Fatalf("list the due outbox rows: %v", err)
		}
		if len(due) == 0 {
			return
		}
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("drain the outbox: %v", err)
		}
		r.settle()
	}
}

func (r *leftRig) runningRelease(issue string) string {
	rows, err := r.pool.Query(context.Background(), `select coalesce(payload->>'session', '') from outbox
		where kind = $1 and issue = $2 and lease_until is not null`, string(record.OutboxKindClaimRelease), issue)
	if err != nil {
		r.t.Errorf("read the claim release running for %s: %v", issue, err)
		return ""
	}
	running, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(running) != 1 {
		r.t.Errorf("the claim release rows of %s under a lease name sessions %q (%v), want the one row that sent the DELETE", issue, running, err)
		return ""
	}
	return running[0]
}

type leftQueued struct {
	issue, session string
	attempts       int
}

func (r *leftRig) queuedReleases() []leftQueued {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select issue, coalesce(payload->>'session', ''), attempts from outbox where kind = $1 order by id`,
		string(record.OutboxKindClaimRelease))
	if err != nil {
		r.t.Fatalf("read the queued claim releases: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (leftQueued, error) {
		var q leftQueued
		return q, row.Scan(&q.issue, &q.session, &q.attempts)
	})
	if err != nil {
		r.t.Fatalf("read the queued claim releases: %v", err)
	}
	return queued
}

func (r *leftRig) queuedFor(session string) *leftQueued {
	r.t.Helper()
	for _, q := range r.queuedReleases() {
		if q.session == session {
			return &q
		}
	}
	return nil
}

func (r *leftRig) unqueue(session string) {
	r.t.Helper()
	tag, err := r.pool.Exec(r.ctx, `delete from outbox where kind = $1 and payload->>'session' = $2`,
		string(record.OutboxKindClaimRelease), session)
	if err != nil {
		r.t.Fatalf("take away the claim release of %s: %v", session, err)
	}
	if tag.RowsAffected() > 1 {
		r.t.Fatalf("the claim write that left %s behind queued %d claim releases naming it, want at most one", session, tag.RowsAffected())
	}
}

func (r *leftRig) call(method, target string, body any, bearer string) *httptest.ResponseRecorder {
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
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	recorder := httptest.NewRecorder()
	r.api.ServeHTTP(recorder, request)
	r.settle()
	return recorder
}

func (r *leftRig) operator(token claim.Token, action string, body any, want ...int) {
	r.t.Helper()
	recorder := r.call(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, body, leftOperatorToken)
	if !slices.Contains(want, recorder.Code) {
		r.t.Fatalf("legion claims %s of %s = %d, want one of %v; body %s", action, token, recorder.Code, want, recorder.Body)
	}
}

func (r *leftRig) controllerFreshSession(issue string, role claim.Role) {
	r.t.Helper()
	minted := r.call(http.MethodPost, "/legion/v1/grants", map[string]any{}, leftOperatorToken)
	if minted.Code != http.StatusOK {
		r.t.Fatalf("the controller grant = %d; body %s", minted.Code, minted.Body)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(minted.Body.Bytes(), &grant); err != nil {
		r.t.Fatalf("decode the controller grant: %v", err)
	}
	recorder := r.call(http.MethodPost, "/legion/v1/claims/fresh-session",
		api.ClaimRequest{GrantID: grant.GrantID, Issue: issue, Role: string(role)}, "")
	if recorder.Code != http.StatusOK {
		r.t.Fatalf("the controller's fresh_session on %s's %s = %d, want 200; body %s", issue, role, recorder.Code, recorder.Body)
	}
}

func (r *leftRig) claimLeft(key string) map[string]any {
	r.t.Helper()
	recorder := r.call(http.MethodGet, "/legion/v1/issues/"+key+"/record", nil, leftOperatorToken)
	if recorder.Code != http.StatusOK {
		r.t.Fatalf("the record of %s = %d, want 200; body %s", key, recorder.Code, recorder.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		r.t.Fatalf("decode the record of %s: %v", key, err)
	}
	served, named := body["claimLeft"]
	if !named || served == nil {
		return nil
	}
	entry, ok := served.(map[string]any)
	if !ok {
		r.t.Fatalf("the record of %s serves claimLeft %#v, want an object", key, served)
	}
	return entry
}

func (r *leftRig) recordClaimLeft(issue string, left record.ClaimLeft) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().RecordClaimLeft(ctx, tx, issue, &left)
	}); err != nil {
		r.t.Fatalf("record the claim %s left of %s: %v", left.Holder, issue, err)
	}
}

func (r *leftRig) wantReleasedBy(issue, holder, row string) {
	r.t.Helper()
	if got := r.dispatch.holder(issue); got != "" {
		lines := loggedLines(r.t, r.logs.String(), claimUnattributedLine)
		r.t.Fatalf("Dispatch shows %s claimed by %s after the release rows ran, want no claim; the executor logged %q %d times: %v",
			issue, got, claimUnattributedLine, len(lines), lines)
	}
	want := leftRelease{issue: issue, holder: holder, row: row}
	if got := r.dispatch.releases(); !slices.Contains(got, want) {
		r.t.Fatalf("Dispatch released %+v, want %+v among them", got, want)
	}
}

func (r *leftRig) wantNoUnattributedLine() {
	r.t.Helper()
	if lines := loggedLines(r.t, r.logs.String(), claimUnattributedLine); len(lines) != 0 {
		r.t.Fatalf("a claim release logged %q %d times, want never: %v", claimUnattributedLine, len(lines), lines)
	}
}

func (r *leftRig) admitRoot(session string) claim.Token {
	r.t.Helper()
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 5})
	token := r.token(leftRoot, claim.RoleArchitect)
	r.admitPass()
	if got := r.issue(leftRoot); got.Status != "in_progress" || got.Generation != 1 {
		r.t.Fatalf("the admitted root = %+v, want generation 1 running", got)
	}
	r.runStarts(leftRoot, claim.RoleArchitect)
	r.bringUp(token, session)
	r.takeTask(token)
	return token
}

func (r *leftRig) addChild(session string) claim.Token {
	r.t.Helper()
	parent := leftRoot
	r.put(record.Issue{Key: leftChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Parent: &parent, Title: "child", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B",
		LastDispatchSeq: 5})
	holdSlot(r.t, r.pool, leftChild)
	token := r.launch(leftChild, leftRoot, claim.RoleArchitect)
	r.bringUp(token, session)
	return token
}

func (r *leftRig) implementing(session string) claim.Token {
	r.t.Helper()
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	r.takeTask(token)
	return token
}

const (
	leftTaskKey     = "implement"
	leftTaskAttempt = "3f6b8d2a-71c4-4e09-a5d3-9c2e4b1f7a60"
	leftTaskRepo    = "acme/widgets"
)

// leftTaskDispatch is Dispatch's task side for the left rig: it grants the one task of leftRoot and
// confirms each launch of it in the issue's own workspace.
type leftTaskDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	mu        sync.Mutex
	team      string
	placement report.Placement
	retired   []uint64
}

func (d *leftTaskDispatch) TakeTask(_ context.Context, issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != leftRoot || task != leftTaskKey || input.TeamRun == "" || input.RequestID == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected task take: issue=%s task=%s input=%+v", issue, task, input)
	}
	d.team = input.TeamRun
	return dispatch.TaskGrant{Task: task, Attempt: leftTaskAttempt, TeamRun: d.team}, nil
}

func (d *leftTaskDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != leftRoot || attempt != leftTaskAttempt || binding.TeamRun != d.team || binding.BindingID == "" ||
		number > 1 && !slices.Contains(d.retired, number-1) {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d: binding=%+v retired=%v", number, binding, d.retired)
	}
	placement := d.placement
	return report.Confirmation{Placement: &placement}, nil
}

func (d *leftTaskDispatch) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != leftRoot || attempt != leftTaskAttempt {
		return report.Retirement{}, fmt.Errorf("unexpected retirement of %s attempt %s launch %d", issue, attempt, number)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}

// leftTaskRun is the implementer's task in the task workflow: Dispatch's snapshot of leftRoot with the
// task's one attempt, the slot the daemon reads, and the workflow runtime that launches it.
type leftTaskRun struct {
	w        *workflowRuntime
	client   *leftTaskDispatch
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
}

// taskImplementing gives the implementer of leftRoot a task as the daemon's task workflow does: the
// daemon takes the task in Dispatch, admits the worker's claim for the task's first launch and starts
// its process, and once the worker is ready on session it delivers the task through that launch. The
// worker then takes a turn on it.
func (r *leftRig) taskImplementing(session string) claim.Token {
	r.t.Helper()
	r.implementingRecord()
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = r.st.HasTaskClaim, r.st.TaskProcessHeld
	client := &leftTaskDispatch{placement: report.Placement{Workspace: "issue", PlaceKey: leftRoot, Repository: leftTaskRepo}}
	r.task = &leftTaskRun{client: client,
		w: &workflowRuntime{pool: r.pool, records: r.records, bootStore: r.st, dispatch: client, dispatchProject: "LEGION",
			projectID: "legion", outbox: r.runner, log: quietLogger()},
		snapshot: dispatch.WorkflowSnapshot{Issue: leftRoot, Project: "LEGION", Open: true},
		slot:     dispatch.WorkflowTaskSlot{Key: leftTaskKey, Ready: true, ReadinessRevision: 1}}
	token := r.token(leftRoot, claim.RoleImplementer)
	r.specs.mu.Lock()
	r.specs.placed = map[claim.Token]ghrepo.Repository{token: ghrepo.MustParse(leftTaskRepo)}
	r.specs.mu.Unlock()
	r.reconcileTask("take the implementer's task in Dispatch")
	team, err := r.st.TaskTeamRun(r.ctx, leftRoot)
	if err != nil || team == "" || team != client.team {
		r.t.Fatalf("the team run of %s's task custody = %q (%v), want the run Dispatch granted, %q", leftRoot, team, err, client.team)
	}
	r.task.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: leftTaskAttempt, TaskKey: leftTaskKey, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: leftTaskKey, Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer),
			Repository: leftTaskRepo}}}
	r.task.slot = dispatch.WorkflowTaskSlot{Key: leftTaskKey, TeamRun: team, Attempt: leftTaskAttempt, LaunchReady: true, ReadinessRevision: 2}
	r.reconcileTask("start the implementer's first launch")
	r.launched(1)
	r.bringUp(token, session)
	r.reconcileTask("deliver the implementer's task through its launch")
	if got := r.machine(token).Claim(); got.Pending == nil || got.Pending.TaskLaunch == nil || got.Pending.TaskLaunch.Launch != 1 {
		r.t.Fatalf("%s ready on %s is %s at generation %d in %v and holds %+v, want the task of its first launch; the launch is %+v",
			token, session, got.State, got.Generation, got.WorkingRepository, got.Pending, r.latestLaunch())
	}
	r.takeTask(token)
	return token
}

func (r *leftRig) reconcileTask(stage string) {
	r.t.Helper()
	if err := r.task.w.launchSelectedTask(r.ctx, r.task.snapshot, r.task.slot); err != nil {
		r.t.Fatalf("%s: %v", stage, err)
	}
	r.settle()
}

func (r *leftRig) latestLaunch() store.SavedTaskLaunch {
	r.t.Helper()
	latest, found, err := r.st.LatestTaskLaunch(r.ctx, leftRoot, leftTaskKey, leftTaskAttempt)
	if err != nil || !found {
		r.t.Fatalf("read the implementer's latest task launch: found %t, %v", found, err)
	}
	return latest
}

// launched checks that the task's latest launch is number, bound to a process, and shows it in
// Dispatch's snapshot as the launch Dispatch confirmed, with each earlier launch retired.
func (r *leftRig) launched(number uint64) {
	r.t.Helper()
	if latest := r.latestLaunch(); latest.Launch != number || latest.ProcessGeneration == 0 {
		c, _ := r.sup.Machine(latest.Claim)
		var held supervise.Claim
		if c != nil {
			held = c.Claim()
		}
		r.t.Fatalf("the implementer's latest task launch is %d at process generation %d, want launch %d bound to a process; the claim is %s at generation %d on %q, ended %+v",
			latest.Launch, latest.ProcessGeneration, number, held.State, held.Generation, held.Session, held.ProcessEnded)
	}
	attempt := &r.task.snapshot.Attempts[0]
	for i := range attempt.Launches {
		attempt.Launches[i].Retired = true
	}
	placement := r.task.client.placement
	attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: number, Placement: &placement})
}

// relaunch is the task workflow's start of the implementer's next process: the daemon's reconcile of
// the task retires the launch whose process ended and starts the next launch.
func (r *leftRig) relaunch() {
	r.t.Helper()
	before := r.latestLaunch()
	r.reconcileTask(fmt.Sprintf("relaunch the implementer's task after launch %d", before.Launch))
	r.launched(before.Launch + 1)
}

func (r *leftRig) deliver(token claim.Token) {
	r.t.Helper()
	r.must(token, supervise.RequestDeliver{Claim: token, Task: leftTask, ID: "outbox:7", Phase: phase.Implementing, Generation: 1})
}

func (r *leftRig) seedClaim(c supervise.Claim) {
	r.t.Helper()
	r.token(c.Issue, c.Role)
	holdSessionName(r.t, r.pool, c.Project, c.Session, string(c.Token))
	if _, _, err := createPinnedForTest(r.t, r.sup, r.ctx, c); err != nil {
		r.t.Fatalf("create the claim %s: %v", c.Token, err)
	}
}

func (r *leftRig) wantLeftBehind(token claim.Token, session string) {
	r.t.Helper()
	got := r.machine(token).Claim()
	if got.Session == session || got.Abandoned.Session != session {
		r.t.Fatalf("%s records session %q and abandoned %q, want %s left behind", token, got.Session, got.Abandoned.Session, session)
	}
}

type leftTree struct {
	rig     *leftRig
	issue   string
	token   claim.Token
	session string
	made    int
}

func (tr *leftTree) newSession() string {
	tr.made++
	return fmt.Sprintf("ses-%s-%d", strings.ToLower(tr.issue), tr.made)
}

func leftTreeOf(r *leftRig, issue string) *leftTree {
	r.t.Helper()
	tr := &leftTree{rig: r, issue: issue}
	if issue == leftRoot {
		tr.session = tr.newSession()
		tr.token = r.admitRoot(tr.session)
		return tr
	}
	r.admitRoot("ses-root-architect")
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutGate(ctx, tx, openSpecGate(leftRoot, 1))
	}); err != nil {
		r.t.Fatalf("open the design gate of %s: %v", leftRoot, err)
	}
	tr.session = tr.newSession()
	tr.token = r.addChild(tr.session)
	return tr
}

func (tr *leftTree) freshSession() (left string) {
	tr.rig.t.Helper()
	left = tr.session
	tr.rig.controllerFreshSession(tr.issue, claim.RoleArchitect)
	tr.rig.wantLeftBehind(tr.token, left)
	tr.session = tr.newSession()
	tr.rig.bringUp(tr.token, tr.session)
	return left
}

func (tr *leftTree) moveOut(status string) {
	tr.rig.t.Helper()
	tr.rig.move(tr.issue, status)
	if got := tr.rig.issue(tr.issue); !record.Stopped(got) {
		tr.rig.t.Fatalf("%s moved to %s is %+v, want it out of the workflow", tr.issue, status, got)
	}
	tr.rig.runSuspends(tr.issue)
	tr.rig.dispatch.ends(tr.session)
}

func (tr *leftTree) readmit() {
	r := tr.rig
	r.t.Helper()
	before := r.issue(tr.issue).Generation
	r.move(tr.issue, "todo")
	r.admitPass()
	if got := r.issue(tr.issue); got.Generation != before+1 || record.Stopped(got) {
		r.t.Fatalf("%s set back to todo = %+v, want generation %d in the workflow", tr.issue, got, before+1)
	}
	r.runStarts(tr.issue, claim.RoleArchitect)
	r.bringUp(tr.token, tr.session)
	r.takeTask(tr.token)
}

type leftHolder struct {
	name    string
	moveOut func(tr *leftTree, status string) string
}

var leftHolders = []leftHolder{
	{"the claim's current session", func(tr *leftTree, status string) string {
		held := tr.session
		tr.rig.dispatch.takes(tr.issue, held)
		tr.moveOut(status)
		tr.rig.releases()
		tr.rig.wantReleasedBy(tr.issue, "session:"+held, "")
		return held
	}},
	{"a session a fresh session left behind in this generation, its own release refused until after the move", func(tr *leftTree, status string) string {
		r := tr.rig
		held := tr.session
		r.dispatch.takes(tr.issue, held)
		left := tr.freshSession()
		r.releases()
		for range 7 {
			r.later()
		}
		waiting := r.queuedFor(left)
		heldBeforeTheMove := r.dispatch.holder(tr.issue)
		tr.moveOut(status)
		r.dispatch.ends(left)
		r.releases()
		r.wantReleasedBy(tr.issue, "session:"+left, "")
		if waiting == nil || waiting.attempts < 8 {
			r.t.Fatalf("the release of %s before the move was %+v, want it queued and refused on its holder until then", left, waiting)
		}
		if heldBeforeTheMove != "session:"+left {
			r.t.Fatalf("Dispatch showed %s claimed by %q while %s lived, want it kept", tr.issue, heldBeforeTheMove, left)
		}
		if r.queuedFor(left) == nil {
			r.t.Fatalf("the release of %s ran before the move's: the move's row did not meet its claim", left)
		}
		r.later()
		if waiting := r.queuedFor(left); waiting != nil {
			r.t.Fatalf("the release of %s is still queued (%+v) after the claim went, want it ended", left, waiting)
		}
		return left
	}},
	{"a session claim_sessions holds for a claim of the tree, with no release queued for it", func(tr *leftTree, status string) string {
		r := tr.rig
		held := tr.session
		r.dispatch.takes(tr.issue, held)
		left := tr.freshSession()
		r.unqueue(left)
		r.dispatch.ends(left)
		tr.moveOut(status)
		r.releases()
		r.wantReleasedBy(tr.issue, "session:"+left, "")
		return left
	}},
}

func TestAMoveOutOfTheWorkflowReleasesTheClaimOfItsOwnTreesSessionInEveryGeneration(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		for _, issue := range []string{leftRoot, leftChild} {
			for _, holder := range leftHolders {
				kind := "a root"
				if issue == leftChild {
					kind = "a child"
				}
				t.Run(fmt.Sprintf("%s moved to %s, held by %s", kind, status, holder.name), func(t *testing.T) {
					t.Parallel()
					r := newLeftRig(t)
					tr := leftTreeOf(r, issue)
					for generation := uint64(1); generation <= 2; generation++ {
						if generation == 2 {
							tr.readmit()
						}
						held := holder.moveOut(tr, status)
						if got := r.issue(tr.issue).Generation; got != generation {
							t.Fatalf("the move out of generation %d left %s at generation %d", generation, tr.issue, got)
						}
						if got := r.dispatch.holder(tr.issue); got != "" {
							t.Fatalf("generation %d: Dispatch shows %s claimed by %s, which %s held, after the release rows ran; want no claim",
								generation, tr.issue, got, held)
						}
					}
					r.wantNoUnattributedLine()
				})
			}
		}
	}
}

type leftArm struct {
	name           string
	set            func(r *leftRig)
	run            func(r *leftRig)
	holder, logged string
}

func (r *leftRig) queueRelease(payload record.ClaimRelease) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, claimIssue, payload, r.clock.Now()))
}

func (r *leftRig) seedReleaseTree(child record.Issue) {
	r.t.Helper()
	r.put(claimReleaseRoot())
	r.put(child)
	seedSessionClaim(r.t, r.pool, "architect-claim", "legion", claimTree, claimTree, claimTreeSession)
	seedSessionClaim(r.t, r.pool, "other-tree-claim", "legion", "LEGION-9", "LEGION-9", "ses-elsewhere")
	seedControllerClaim(r.t, r.pool, "legion", claimControllerSession)
}

var leftArms = map[record.ClaimLeftReason][]leftArm{
	record.ClaimLeftUnread: {{name: "Dispatch shows a claim and names no actor for it", set: func(r *leftRig) {
		r.dispatch.shows(claimIssue, nil, true)
		r.queueRelease(record.ClaimRelease{})
	}, logged: claimUnreadLine}},
	record.ClaimLeftPerson: {{name: "a person holds the claim", set: func(r *leftRig) {
		r.dispatch.forces(claimIssue, "alice")
		r.queueRelease(record.ClaimRelease{})
	}, holder: "user:alice"}},
	record.ClaimLeftDaemon: {{name: "the daemon's own session holds the claim", set: func(r *leftRig) {
		r.dispatch.takes(claimIssue, dispatch.DaemonSession(claimIssue))
		r.queueRelease(record.ClaimRelease{})
	}, holder: "session:" + dispatch.DaemonSession(claimIssue)}},
	record.ClaimLeftController: {{name: "a session the project controller's claim recorded holds the claim", set: func(r *leftRig) {
		r.dispatch.takes(claimIssue, claimControllerSession)
		r.queueRelease(record.ClaimRelease{})
	}, holder: "session:" + claimControllerSession}},
	record.ClaimLeftOtherTree: {{name: "the current session of another tree's claim holds the claim", set: func(r *leftRig) {
		r.dispatch.takes(claimIssue, "ses-elsewhere")
		r.queueRelease(record.ClaimRelease{})
	}, holder: "session:ses-elsewhere"}},
	record.ClaimLeftUnattributed: {{name: "a session no claim of the project recorded holds the claim", set: func(r *leftRig) {
		r.dispatch.takes(claimIssue, "ses-stranger")
		r.queueRelease(record.ClaimRelease{})
	}, holder: "session:ses-stranger", logged: claimUnattributedLine}},
	record.ClaimLeftOperatorTree: {{name: "the operator holds the issue's tree", set: func(r *leftRig) {
		openTreeUnderOperator(r.t, r.pool)
		r.dispatch.takes(claimIssue, claimTreeSession)
		r.queueRelease(record.ClaimRelease{})
	}, holder: "session:" + claimTreeSession}},
	record.ClaimLeftIssueRuns: {{name: "the move's row runs after the issue is in the workflow again", set: func(r *leftRig) {
		readmitted := parkedIssue()
		readmitted.Status, readmitted.Phase, readmitted.Generation = "todo", phase.Admitted, 2
		r.put(readmitted)
		r.dispatch.takes(claimIssue, claimTreeSession)
		r.queueRelease(record.ClaimRelease{})
	}, holder: "session:" + claimTreeSession}},
	record.ClaimLeftWorksNow: {{name: "the left session's row: a claim of the tree records that session as its current session again", set: func(r *leftRig) {
		seedSessionClaim(r.t, r.pool, "planner-claim", "legion", claimTree, claimIssue, "ses-taken-again")
		r.dispatch.takes(claimIssue, "ses-taken-again")
		r.queueRelease(record.ClaimRelease{Session: "ses-taken-again"})
	}, holder: "session:ses-taken-again"}},
	record.ClaimLeftHeldAnHour: {{name: "Dispatch refuses the release 409 ISSUE_CLAIMED for an hour", set: func(r *leftRig) {
		r.dispatch.takes(claimIssue, claimTreeSession)
		r.queueRelease(record.ClaimRelease{})
	}, run: func(r *leftRig) {
		r.releases()
		if left := r.claimLeft(claimIssue); left != nil {
			r.t.Fatalf("a release waiting on its holder within the hour wrote claimLeft %v, want none yet", left)
		}
		r.clock.advance(time.Hour)
		r.releases()
	}, holder: "session:" + claimTreeSession, logged: claimGaveUpLine}},
	record.ClaimLeftRefused: {
		{name: "Dispatch refuses the read for good", set: func(r *leftRig) {
			r.dispatch.takes(claimIssue, claimTreeSession)
			r.dispatch.refuseReads(claimIssue, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound})
			r.queueRelease(record.ClaimRelease{})
		}, logged: claimRefusedLine},
		{name: "Dispatch refuses the release for good", set: func(r *leftRig) {
			r.dispatch.takes(claimIssue, claimTreeSession)
			r.dispatch.ends(claimTreeSession)
			r.dispatch.answer(&dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound})
			r.queueRelease(record.ClaimRelease{})
		}, holder: "session:" + claimTreeSession, logged: claimRefusedLine},
	},
}

func TestEachClaimAReleaseLeavesIsReadInTheRecordWithItsReason(t *testing.T) {
	t.Parallel()
	for _, reason := range record.ClaimLeftReasons() {
		arms, named := leftArms[reason]
		if !named {
			t.Errorf("no arm here leaves a claim for the reason %q", reason)
			continue
		}
		for _, arm := range arms {
			t.Run(string(reason)+": "+arm.name, func(t *testing.T) {
				t.Parallel()
				r := newLeftRig(t)
				r.seedReleaseTree(parkedIssue())
				arm.set(r)
				before := r.clock.Now()
				if arm.run != nil {
					arm.run(r)
				} else {
					r.releases()
				}
				after := r.clock.Now()
				left := r.claimLeft(claimIssue)
				if left == nil {
					t.Fatalf("the record of %s names no claimLeft, want the reason %q", claimIssue, reason)
				}
				if left["reason"] != string(reason) {
					t.Fatalf("claimLeft names the reason %v, want %q", left["reason"], reason)
				}
				if holder, named := left["holder"]; arm.holder == "" && named || arm.holder != "" && holder != arm.holder {
					t.Fatalf("claimLeft names the holder %v, want %q", holder, arm.holder)
				}
				wantLeftAt(t, left, before, after)
				executorLoggedOnce(t, r.logs, arm.logged)
			})
		}
	}

	earlier := record.ClaimLeft{Holder: "user:alice", Reason: record.ClaimLeftPerson, At: time.Now().Add(-time.Hour).UTC()}
	for _, tc := range []struct {
		name string
		set  func(r *leftRig)
	}{
		{"a release that takes the claim clears the entry an earlier release wrote", func(r *leftRig) {
			r.dispatch.takes(claimIssue, claimTreeSession)
			r.dispatch.ends(claimTreeSession)
		}},
		{"a release that finds no claim clears the entry an earlier release wrote", func(*leftRig) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			r.seedReleaseTree(parkedIssue())
			r.recordClaimLeft(claimIssue, earlier)
			if left := r.claimLeft(claimIssue); left == nil || left["reason"] != string(record.ClaimLeftPerson) {
				t.Fatalf("the record of %s names claimLeft %v before the release, want the earlier entry", claimIssue, left)
			}
			tc.set(r)
			r.queueRelease(record.ClaimRelease{})
			r.releases()
			if left := r.claimLeft(claimIssue); left != nil {
				t.Fatalf("the record of %s names claimLeft %v after the release, want it cleared", claimIssue, left)
			}
			executorLoggedOnce(t, r.logs, "")
		})
	}
}

func wantLeftAt(t *testing.T, left map[string]any, before, after time.Time) {
	t.Helper()
	served, _ := left["at"].(string)
	at, err := time.Parse(time.RFC3339Nano, served)
	if err != nil {
		t.Fatalf("claimLeft names the time %v, want an RFC 3339 time: %v", left["at"], err)
	}
	if at.Before(before.Add(-time.Second)) || at.After(after.Add(time.Second)) {
		t.Fatalf("claimLeft names the time %s, want the executor's clock during the run, %s to %s", at, before, after)
	}
}

func TestAMoveToBacklogReleasesTheClaimOfTheArchitectSessionAFreshSessionReplaced(t *testing.T) {
	t.Parallel()
	const s1, s2 = "ses-3108-first", "ses-3108-second"
	r := newLeftRig(t)
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 5})
	architect := r.token(leftRoot, claim.RoleArchitect)
	r.admitPass()
	r.runStarts(leftRoot, claim.RoleArchitect)
	r.bringUp(architect, s1)
	r.dispatch.takes(leftRoot, s1)

	r.failTask(architect)
	r.dispatch.ends(s1)
	r.controllerFreshSession(leftRoot, claim.RoleArchitect)
	r.wantLeftBehind(architect, s1)
	r.bringUp(architect, s2)
	r.failTask(architect)
	r.dispatch.ends(s2)

	r.move(leftRoot, "backlog")
	if got := r.issue(leftRoot); !record.Stopped(got) {
		t.Fatalf("the root moved to backlog = %+v, want it out of the workflow", got)
	}
	r.releases()
	r.clock.advance(4 * time.Second)
	r.move(leftRoot, "todo")
	r.admitPass()
	if got := r.issue(leftRoot); got.Generation != 2 || record.Stopped(got) {
		t.Fatalf("the root set back to todo = %+v, want generation 2 in the workflow", got)
	}

	var heldAtTheTask *string
	r.conns[architect].beforeNextPrompt(func() {
		held := r.dispatch.holder(leftRoot)
		heldAtTheTask = &held
	})
	r.drain()
	r.bringUp(architect, s2)
	if heldAtTheTask == nil {
		t.Fatalf("the generation-2 architect was sent no task; prompts %+v", r.conns[architect].Prompts())
	}
	if *heldAtTheTask == "session:"+s1 {
		lines := loggedLines(t, r.logs.String(), claimUnattributedLine)
		t.Fatalf("Dispatch still showed %s claimed by %s when the generation-2 architect's first task was sent; the executor logged %q %d times: %v",
			leftRoot, *heldAtTheTask, claimUnattributedLine, len(lines), lines)
	}
	r.wantReleasedBy(leftRoot, "session:"+s1, s1)
	r.wantNoUnattributedLine()
}

func TestAClaimReleaseLeavesTheClaimOfTheSessionThatWorksTheIssueNow(t *testing.T) {
	t.Parallel()

	t.Run("the issue is re-admitted before the move's row runs, and its architect works in the session that holds the claim", func(t *testing.T) {
		t.Parallel()
		r := newLeftRig(t)
		tr := leftTreeOf(r, leftRoot)
		r.dispatch.forbid()
		r.dispatch.takes(leftRoot, tr.session)
		r.move(leftRoot, "backlog")
		r.move(leftRoot, "todo")
		r.admitPass()
		if got := r.issue(leftRoot); got.Generation != 2 || record.Stopped(got) {
			t.Fatalf("the root set back to todo = %+v, want generation 2 in the workflow", got)
		}
		r.drain()
		r.bringUp(tr.token, tr.session)
		if got := r.dispatch.holder(leftRoot); got != "session:"+tr.session {
			t.Fatalf("Dispatch shows %s claimed by %q, want the claim of %s, whose architect works the issue now", leftRoot, got, tr.session)
		}
		left := r.claimLeft(leftRoot)
		if left == nil || left["reason"] != string(record.ClaimLeftIssueRuns) || left["holder"] != "session:"+tr.session {
			t.Fatalf("the record of %s names claimLeft %v, want %s left with the reason %s", leftRoot, left, tr.session, record.ClaimLeftIssueRuns)
		}
		if n := r.dispatch.deleted(); n != 0 {
			t.Fatalf("Dispatch was sent %d claim releases, want none", n)
		}
	})

	t.Run("a fresh session leaves a session behind, and the new session claims the issue before the left session's row runs", func(t *testing.T) {
		t.Parallel()
		r := newLeftRig(t)
		tr := leftTreeOf(r, leftRoot)
		r.dispatch.forbid()
		r.dispatch.takes(leftRoot, tr.session)
		left := tr.freshSession()
		r.dispatch.ends(left)
		r.dispatch.takes(leftRoot, tr.session)
		earlier := record.ClaimLeft{Holder: "user:alice", Reason: record.ClaimLeftPerson, At: time.Now().Add(-time.Hour).UTC()}
		r.recordClaimLeft(leftRoot, earlier)
		before := r.claimLeft(leftRoot)
		if before == nil {
			t.Fatalf("the record of %s names no claimLeft after the earlier entry was written", leftRoot)
		}
		r.releases()
		if r.queuedFor(left) != nil {
			t.Fatalf("the release of %s is still queued after its run, want it ended", left)
		}
		if got := r.dispatch.holder(leftRoot); got != "session:"+tr.session {
			t.Fatalf("Dispatch shows %s claimed by %q, want the new session %s's claim kept", leftRoot, got, tr.session)
		}
		if after := r.claimLeft(leftRoot); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Fatalf("the left session's row judged the new session's claim: claimLeft %v, want the earlier entry %v kept", after, before)
		}
		if n := r.dispatch.deleted(); n != 0 {
			t.Fatalf("Dispatch was sent %d claim releases, want none", n)
		}
	})

	t.Run("the left session's name is a claim of the tree's current session again before its row runs", func(t *testing.T) {
		t.Parallel()
		r := newLeftRig(t)
		tr := leftTreeOf(r, leftRoot)
		r.dispatch.forbid()
		r.dispatch.takes(leftRoot, tr.session)
		left := tr.freshSession()
		r.operator(tr.token, "release-names", nil, http.StatusOK)
		child := r.addChild(left)
		if got := r.machine(child).Claim().Session; got != left {
			t.Fatalf("the child's architect records %q, want %s, the freed name", got, left)
		}
		r.releases()
		if got := r.dispatch.holder(leftRoot); got != "session:"+left {
			t.Fatalf("Dispatch shows %s claimed by %q, want %s's claim kept", leftRoot, got, left)
		}
		claimLeft := r.claimLeft(leftRoot)
		if claimLeft == nil || claimLeft["reason"] != string(record.ClaimLeftWorksNow) || claimLeft["holder"] != "session:"+left {
			t.Fatalf("the record of %s names claimLeft %v, want %s left with the reason %s", leftRoot, claimLeft, left, record.ClaimLeftWorksNow)
		}
		if n := r.dispatch.deleted(); n != 0 {
			t.Fatalf("Dispatch was sent %d claim releases, want none", n)
		}
	})
}

type leftPath struct {
	name  string
	leave func(r *leftRig) (claim.Token, string)
}

var leftPaths = []leftPath{
	{"startFresh, for a session no store holds any more (SessionLossGone)", func(r *leftRig) (claim.Token, string) {
		token := r.taskImplementing("ses-gone")
		r.dispatch.takes(leftRoot, "ses-gone")
		r.must(token, supervise.RequestEnd{Claim: token})
		r.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume ses-gone: %w", runtime.ErrSessionFileMissing)})
		r.relaunch()
		if !slices.ContainsFunc(r.rt.CallsOf("Resume"), func(c fake.Call) bool { return c.Spec.ResumeSessionID == "ses-gone" }) {
			r.t.Fatalf("the relaunch tried no resume of ses-gone, want the resume the runtime refused; it called %+v", r.rt.CallsOf("Resume"))
		}
		return token, "ses-gone"
	}},
	{"startFresh, for a session the pod's launcher could not look up by its id (SessionLossNotResumedByID)", func(r *leftRig) (claim.Token, string) {
		token := r.token(leftRoot, claim.RoleImplementer)
		r.implementingRecord()
		r.seedClaim(supervise.Claim{Token: token, Project: "legion", Tree: leftRoot, Issue: leftRoot, Role: claim.RoleImplementer,
			State: supervise.StateQueued, Session: "ses-by-id", AgentResumeGeneration: 1})
		r.dispatch.takes(leftRoot, "ses-by-id")
		r.rt.RefuseLookupByID = true
		r.must(token, supervise.RequestSpawn{Claim: token})
		return token, "ses-by-id"
	}},
	{"startFresh, for a Claude Code session recorded with no transcript file (SessionLossClaudeNoFile)", func(r *leftRig) (claim.Token, string) {
		token := r.token(leftRoot, claim.RoleImplementer)
		r.implementingRecord()
		r.specs.mu.Lock()
		r.specs.claude[token] = true
		r.specs.mu.Unlock()
		r.seedClaim(supervise.Claim{Token: token, Project: "legion", Tree: leftRoot, Issue: leftRoot, Role: claim.RoleImplementer,
			State: supervise.StateQueued, Session: "ses-claude"})
		r.dispatch.takes(leftRoot, "ses-claude")
		r.must(token, supervise.RequestSpawn{Claim: token})
		return token, "ses-claude"
	}},
	{"startFresh, for a Claude Code session whose last launch ran another role profile (SessionLossProfileChanged)", func(r *leftRig) (claim.Token, string) {
		token := r.token(leftRoot, claim.RoleImplementer)
		r.implementingRecord()
		r.specs.mu.Lock()
		r.specs.claude[token], r.specs.rebuilt[token] = true, true
		r.specs.mu.Unlock()
		r.seedClaim(supervise.Claim{Token: token, Project: "legion", Tree: leftRoot, Issue: leftRoot, Role: claim.RoleImplementer,
			State: supervise.StateQueued, Session: "ses-profile", SessionFile: leftSessionFile("ses-profile")})
		r.dispatch.takes(leftRoot, "ses-profile")
		r.must(token, supervise.RequestSpawn{Claim: token})
		return token, "ses-profile"
	}},
	{"retry's fresh session, from RequestRetry{FreshSession} of a RestartPhase fact", func(r *leftRig) (claim.Token, string) {
		token := r.taskImplementing("ses-restarted")
		r.dispatch.takes(leftRoot, "ses-restarted")
		r.operator(token, "stop", nil, http.StatusOK)
		r.apply("restart-fresh", intake.RestartPhase{Issue: leftRoot, Role: claim.RoleImplementer, FreshSession: true, Claim: token})
		r.runStarts(leftRoot, claim.RoleImplementer)
		r.relaunch()
		return token, "ses-restarted"
	}},
	{"retry's fresh session, from RequestAskedRetry{FreshSession}", func(r *leftRig) (claim.Token, string) {
		token := r.taskImplementing("ses-asked")
		r.dispatch.takes(leftRoot, "ses-asked")
		r.operator(token, "stop", nil, http.StatusOK)
		r.must(token, supervise.RequestAskedRetry{Claim: token, FreshSession: true, By: supervise.AskedByOperator})
		r.relaunch()
		return token, "ses-asked"
	}},
	{"the table's forgetSession, from the operator's legion claims retry --fresh-session", func(r *leftRig) (claim.Token, string) {
		token := r.taskImplementing("ses-retried")
		r.dispatch.takes(leftRoot, "ses-retried")
		r.operator(token, "stop", nil, http.StatusOK)
		r.operator(token, "retry", api.RetryRequest{FreshSession: true}, http.StatusOK, http.StatusAccepted)
		r.relaunch()
		return token, "ses-retried"
	}},
	{"the table's forgetSession, from the controller's fresh_session", func(r *leftRig) (claim.Token, string) {
		token := r.taskImplementing("ses-controller-fresh")
		r.dispatch.takes(leftRoot, "ses-controller-fresh")
		r.controllerFreshSession(leftRoot, claim.RoleImplementer)
		r.relaunch()
		return token, "ses-controller-fresh"
	}},
}

func (r *leftRig) implementingRecord() {
	r.t.Helper()
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5})
	holdSlot(r.t, r.pool, leftRoot)
}

type leftControllerPath struct {
	name string
	take func(r *leftRig) string
}

func (r *leftRig) controller(c supervise.Claim, maxAge time.Duration) claim.Token {
	r.t.Helper()
	token := claim.ControllerToken("legion")
	r.sup.deps.ControllerSessionMaxAge = maxAge
	c.Token, c.Project, c.Role, c.Generation, c.SessionFile = token, "legion", claim.RoleController, 1, leftSessionFile(c.Session)
	if c.State != supervise.StateFailed {
		c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31999:999999",
			Tmux: &runtime.TmuxLocator{Window: "@99", Pane: "%99"}}
	}
	conn := &leftConn{Conn: fake.NewConn()}
	r.conns[token] = conn
	r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
	holdSessionName(r.t, r.pool, "legion", c.Session, string(token))
	if _, _, err := createPinnedForTest(r.t, r.sup, r.ctx, c); err != nil {
		r.t.Fatalf("create the controller's claim: %v", err)
	}
	return token
}

func (r *leftRig) controllerDies(token claim.Token) {
	r.t.Helper()
	c := r.machine(token).Claim()
	r.must(token, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}})
}

var leftControllerPaths = []leftControllerPath{
	{"replaceEndedSession, the controller's second launch in a row ended before it finished a turn", func(r *leftRig) string {
		const old = "ses-controller-ended"
		token := r.controller(supervise.Claim{State: supervise.StateIdle, Session: old, LastTurnStart: time.Now().Add(-2 * time.Hour),
			LastTurnEnd: time.Now().Add(-time.Hour), SessionRun: supervise.SessionRun{TurnFinished: true, Ends: 1,
				Endings: []string{"its process died after the controller was ready: exit 1"}}}, 0)
		r.controllerDies(token)
		r.wantLeftBehind(token, old)
		return old
	}},
	{"replaceAgedSession, the controller's session older than its age at a relaunch", func(r *leftRig) string {
		old := sessionAged(time.Now(), 73*time.Hour)
		token := r.controller(supervise.Claim{State: supervise.StateIdle, Session: old, LastTurnStart: time.Now().Add(-2 * time.Hour),
			LastTurnEnd: time.Now().Add(-time.Hour), SessionRun: supervise.SessionRun{TurnFinished: true}}, 72*time.Hour)
		r.controllerDies(token)
		r.wantLeftBehind(token, old)
		return old
	}},
	{"the controller keeper's RequestRetry{FreshSession: true}, the resume of its session held for another claim", func(r *leftRig) string {
		const taken = "ses-controller-taken"
		holdSessionName(r.t, r.pool, "legion", taken, string(mustClaimToken(r.t, "LEGION-943", claim.RoleImplementer)))
		token := r.controller(supervise.Claim{State: supervise.StateFailed, Session: taken}, 0)
		k := newControllerKeeper(r.ctx, r.sup, "legion", time.Minute, 0, quietLogger())
		clock := time.Now()
		k.now = func() time.Time { return clock }
		for range 2 {
			if err := k.keep(); err != nil {
				r.t.Fatalf("the keeper's look: %v", err)
			}
			clock = clock.Add(time.Hour)
		}
		r.settle()
		r.wantLeftBehind(token, taken)
		return taken
	}},
}

func TestASessionTheDaemonLeavesBehindHasItsClaimReleased(t *testing.T) {
	t.Parallel()
	for _, path := range leftPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			token, left := path.leave(r)
			r.wantLeftBehind(token, left)
			if got := r.issue(leftRoot); record.Stopped(got) {
				t.Fatalf("the path took %s out of the workflow (%+v), want it running", leftRoot, got)
			}
			if got := r.dispatch.holder(leftRoot); got != "session:"+left {
				t.Fatalf("Dispatch shows %s claimed by %q after the path, want %s's claim", leftRoot, got, left)
			}
			if r.queuedFor(left) == nil {
				t.Fatalf("the path queued no claim release naming %s; queued %+v", left, r.queuedReleases())
			}
			r.dispatch.ends(left)
			r.releases()
			r.wantReleasedBy(leftRoot, "session:"+left, left)
			if left := r.claimLeft(leftRoot); left != nil {
				t.Fatalf("the record of %s names claimLeft %v after the release took the claim, want none", leftRoot, left)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		holds func(r *leftRig, token claim.Token) string
	}{
		{"a person's claim stays", func(r *leftRig, _ claim.Token) string {
			r.dispatch.forces(leftRoot, "alice")
			return "user:alice"
		}},
		{"the new session's claim stays", func(r *leftRig, token claim.Token) string {
			r.bringUp(token, "ses-new-agent")
			r.dispatch.takes(leftRoot, "ses-new-agent")
			return "session:ses-new-agent"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			token := r.taskImplementing("ses-held-before")
			r.dispatch.takes(leftRoot, "ses-held-before")
			r.controllerFreshSession(leftRoot, claim.RoleImplementer)
			r.relaunch()
			r.wantLeftBehind(token, "ses-held-before")
			r.dispatch.ends("ses-held-before")
			if r.queuedFor("ses-held-before") == nil {
				t.Fatalf("the fresh session queued no claim release naming ses-held-before; queued %+v", r.queuedReleases())
			}
			holder := tc.holds(r, token)
			r.dispatch.forbid()
			r.releases()
			if got := r.dispatch.holder(leftRoot); got != holder {
				t.Fatalf("Dispatch shows %s claimed by %q after the left session's release ran, want %s's claim kept", leftRoot, got, holder)
			}
			if r.queuedFor("ses-held-before") != nil {
				t.Fatalf("the release of ses-held-before is still queued after its run, want it ended")
			}
		})
	}

	for _, path := range leftControllerPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			left := path.take(r)
			if queued := r.queuedReleases(); len(queued) != 0 {
				t.Fatalf("the controller's claim left %s behind and queued the claim releases %+v, want none: its claim has no issue", left, queued)
			}
		})
	}
}
