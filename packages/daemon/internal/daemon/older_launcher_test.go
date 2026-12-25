package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	olderLauncherProject      = "legion"
	olderLauncherIssue        = "LEGION-4108"
	olderLauncherSession      = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	olderLauncherSessionFile  = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-4108--/2026-11-19T22-12-27-829Z_01a1f5de-4835-7667-b005-e99e3e17edd3.jsonl"
	olderLauncherOther        = "019a9f3e-2c41-7b5d-8e60-4f1a2b3c4d5e"
	olderLauncherOtherFile    = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-4108--/2026-11-20T08-41-03-117Z_019a9f3e-2c41-7b5d-8e60-4f1a2b3c4d5e.jsonl"
	olderLauncherFresh        = "019aa0b1-6d72-7c3e-9f18-2a5b6c7d8e9f"
	olderLauncherFreshFile    = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-4108--/2026-11-20T09-05-44-302Z_019aa0b1-6d72-7c3e-9f18-2a5b6c7d8e9f.jsonl"
	olderLauncherNotFoundExit = `the role's process exited 1: Error: Session "` + olderLauncherSession + `" not found.`
	recreatedWords            = "may have been recreated since the session last ran"
	sessionForgottenKind      = "session-forgotten"
)

var forgetForbidden = []string{"lost", "no session store", "no store holds", "found nowhere"}

var ohMyPisResumeByID = regexp.MustCompile(`Oh My Pi[^.]*\bresum[a-z]*\b[^.]*\bid\b`)

func forgetTextFaults(text string) []string {
	var faults []string
	if !strings.Contains(text, olderLauncherSession) {
		faults = append(faults, "does not name the session "+olderLauncherSession)
	}
	if !strings.Contains(text, "launcher") {
		faults = append(faults, "does not name the pod's launcher")
	}
	if !ohMyPisResumeByID.MatchString(text) {
		faults = append(faults, "does not name Oh My Pi's resume of the session by its id")
	}
	faults = append(faults, forbiddenIn(text)...)
	return faults
}

func forbiddenIn(text string) []string {
	var faults []string
	lower := strings.ToLower(text)
	for _, banned := range forgetForbidden {
		if strings.Contains(lower, banned) {
			faults = append(faults, fmt.Sprintf("says %q", banned))
		}
	}
	return faults
}

type builtSpecs struct {
	specs
	mu    sync.Mutex
	built []supervise.Claim
}

func (s *builtSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	s.mu.Lock()
	s.built = append(s.built, c)
	s.mu.Unlock()
	return s.specs.SpawnSpec(ctx, c)
}

func (s *builtSpecs) last(t *testing.T) supervise.Claim {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.built) == 0 {
		t.Fatal("no spec was built")
	}
	return s.built[len(s.built)-1]
}

type olderLauncherRig struct {
	t           *testing.T
	ctx         context.Context
	pool        *store.Pool
	st          *store.Store
	sup         *supervisor
	rt          *fake.Runtime
	clock       *heldClock
	specs       *builtSpecs
	token       claim.Token
	machine     *supervise.Machine
	workflowLog *syncBuffer
	runner      *outbox
	notices     *holderPublisher
	dispatch    *noticeDispatch

	mu   sync.Mutex
	told []supervise.SessionLoss
}

func newOlderLauncherRig(t *testing.T, failures int) *olderLauncherRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	token := mustClaimToken(t, olderLauncherIssue, claim.RoleImplementer)
	seedWorkflowTree(t, dsn, olderLauncherProject, record.Issue{
		Key: olderLauncherIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: olderLauncherIssue, Title: "A session recorded with no file", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, supervise.Claim{
		Token: token, Project: olderLauncherProject, Tree: olderLauncherIssue, Issue: olderLauncherIssue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: olderLauncherSession,
		Budgets:          supervise.Budgets{LaunchFailures: failures},
		TurnOutcomes:     []supervise.TurnOutcome{{Generation: 1, Sequence: 1, Refused: true, Message: "overloaded"}},
		ProviderErrorRun: 2,
	})

	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	clock := &heldClock{}
	rt := fake.NewRuntime()
	rt.Now = clock.Now
	rt.RefuseLookupByID = true
	conns := fake.NewConns()
	conns.Register(token, fake.NewConn())
	records := record.NewStore()
	workflowLog := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(workflowLog, nil))
	engine := workflow.New(records, workflow.Config{Project: olderLauncherProject, Repositories: testRepositories}, log, workflowtest.Core)
	w := &workflowRuntime{pool: pool, records: records, log: log, handlers: []intake.Handler{engine}}

	r := &olderLauncherRig{t: t, ctx: pg.Worker(ctx, pg.ClassSupervise), pool: pool, st: st, rt: rt, clock: clock, token: token,
		specs:       &builtSpecs{specs: specs{stateDir: t.TempDir(), project: olderLauncherProject, prompts: composer, appOwners: noAppOwners}},
		workflowLog: workflowLog, notices: &holderPublisher{}, dispatch: &noticeDispatch{}}
	sup := newSupervisor(ctx, st, olderLauncherProject, "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: st, Specs: r.specs, Clock: clock, Log: quietLogger(),
		ClaimActivity:      st.ClaimActivity,
		Limits:             supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:           supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:     api.DaemonAPIVersion(),
		PluginRelaunchable: true,
		RefreshGate:        supervise.NewRefreshGate(0),
		Worker:             func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
		SessionLost: func(c supervise.Claim, cause supervise.SessionLoss, detail string) {
			r.mu.Lock()
			r.told = append(r.told, cause)
			r.mu.Unlock()
			w.sessionLost(c, cause, detail)
		},
	}
	t.Cleanup(sup.stop)
	r.boot(sup)
	r.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		project: olderLauncherProject, stateDir: t.TempDir(), tokens: outboxTokens{}, notices: r.notices, dispatch: r.dispatch,
		handlers: []intake.Handler{engine}, now: time.Now, trees: st, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return r
}

func (r *olderLauncherRig) boot(sup *supervisor) {
	r.t.Helper()
	stored, err := sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	machine, ok := sup.Machine(r.token)
	if !ok {
		r.t.Fatalf("the boot supervises no claim %s", r.token)
	}
	r.sup, r.machine = sup, machine
}

func (r *olderLauncherRig) restart() {
	r.t.Helper()
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
	r.sup.stop()
	sup := newSupervisor(context.Background(), r.st, olderLauncherProject, "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = r.sup.deps
	r.t.Cleanup(sup.stop)
	r.boot(sup)
	r.runner.supervisor = sup
}

func (r *olderLauncherRig) stopInTheFreshSpawn(ev supervise.Event) {
	r.t.Helper()
	waiting := make(chan struct{})
	var held atomic.Bool
	r.rt.OnSpawn = func(ctx context.Context) error {
		if held.Swap(true) {
			return nil
		}
		close(waiting)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, stop := context.WithCancel(pg.Worker(r.ctx, pg.ClassSupervise))
	defer stop()
	decided := make(chan error, 1)
	go func() { decided <- r.machine.Handle(ctx, ev) }()
	bound := testwait.Context(r.t)
	select {
	case <-waiting:
	case err := <-decided:
		r.t.Fatalf("the decision on %T ended (%v) with no Spawn held; want the fresh agent's Spawn held", ev, err)
	case <-bound.Done():
		r.t.Fatalf("gave up waiting for the decision on %T to hold the fresh agent's Spawn or to end: %v", ev, bound.Err())
	}
	stop()
	testwait.Receive(r.t, "the decision to end after the stop", decided)
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
	r.rt.OnSpawn = nil
}

func (r *olderLauncherRig) claim() supervise.Claim { return r.machine.Claim() }

func (r *olderLauncherRig) handle(ev supervise.Event) error {
	r.t.Helper()
	err := r.machine.Handle(r.ctx, ev)
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
	return err
}

func (r *olderLauncherRig) must(ev supervise.Event) {
	r.t.Helper()
	if err := r.handle(ev); err != nil {
		r.t.Fatalf("handle %T: %v", ev, err)
	}
}

func (r *olderLauncherRig) stored() supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if !found {
		r.t.Fatalf("the store holds no claim %s", r.token)
	}
	return c
}

func (r *olderLauncherRig) starts(from int) []fake.Call {
	var starts []fake.Call
	for _, call := range r.rt.Calls()[from:] {
		if call.Method == "Spawn" || call.Method == "Resume" {
			starts = append(starts, call)
		}
	}
	return starts
}

func olderLauncherStarts(starts []fake.Call) string {
	if len(starts) == 0 {
		return "no start"
	}
	described := make([]string, len(starts))
	for i, call := range starts {
		described[i] = fmt.Sprintf("%s at generation %d (session %q, file %q, ResumeByAgent %t)", call.Method,
			call.Spec.Generation, call.Spec.ResumeSession, call.Spec.ResumeSessionFile, call.Spec.ResumeByAgent)
	}
	return strings.Join(described, ", then ")
}

func resumedByID(call fake.Call) bool {
	return call.Method == "Resume" && call.Spec.ResumeSession == olderLauncherSession && call.Spec.ResumeSessionFile == "" && !call.Spec.ResumeByAgent
}

func resumedByAgent(call fake.Call) bool {
	return call.Method == "Resume" && call.Spec.ResumeSession == olderLauncherSession && call.Spec.ResumeSessionFile == "" && call.Spec.ResumeByAgent
}

func (r *olderLauncherRig) startByAgentLookup() fake.Call {
	r.t.Helper()
	from := len(r.rt.Calls())
	if err := r.spawnAfterBoot(); err != nil {
		r.t.Fatalf("launch the restored claim: %v", err)
	}
	starts := r.starts(from)
	if len(starts) != 2 || !resumedByID(starts[0]) || !resumedByAgent(starts[1]) || starts[0].Spec.Generation != starts[1].Spec.Generation {
		r.t.Fatalf("the launch of a claim recording %s and no file, through a launcher without the lookup, made %s; want a Resume of the session by its id, which the launcher refuses, then one with ResumeByAgent in the same generation, and no Spawn",
			olderLauncherSession, olderLauncherStarts(starts))
	}
	if g, mark := starts[1].Spec.Generation, r.claim().AgentResumeGeneration; mark != g {
		r.t.Fatalf("the claim is marked %d after the start by Oh My Pi's own lookup at generation %d; want the mark at that generation", mark, g)
	}
	return starts[1]
}

func (r *olderLauncherRig) gone() {
	r.t.Helper()
	r.must(r.goneEvent())
}

func (r *olderLauncherRig) goneEvent() supervise.Event {
	r.t.Helper()
	loc := r.claim().Locator
	if loc == nil {
		r.t.Fatal("the claim records no process to end")
	}
	return supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *loc, Kind: runtime.Gone, At: r.clock.Now(), Detail: olderLauncherNotFoundExit}}
}

func (r *olderLauncherRig) deadline() {
	r.t.Helper()
	timeouts := r.sup.deps.Timeouts
	if fired := r.clock.fire(runtime.RegistrationDeadline(timeouts.Boot, timeouts.RegistrationIntervals, r.rt.ProvisionBound())); fired == 0 {
		r.t.Fatal("no registration deadline was armed")
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

func (r *olderLauncherRig) registerAs(session, file string, contract int) error {
	r.t.Helper()
	generation := r.claim().Generation
	r.must(supervise.StreamHello{Claim: r.token, Generation: generation})
	return r.handle(supervise.RequestRegister{Claim: r.token, Generation: generation, Session: session, SessionFile: file, PluginContract: contract})
}

func (r *olderLauncherRig) toldCauses() []supervise.SessionLoss {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]supervise.SessionLoss(nil), r.told...)
}

func (r *olderLauncherRig) rows(kind record.OutboxKind) []record.OutboxRow {
	r.t.Helper()
	query, err := r.pool.Query(r.ctx, "select id, kind, issue, payload, created_at from outbox where kind = $1 order by id", string(kind))
	if err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	defer query.Close()
	var rows []record.OutboxRow
	for query.Next() {
		var row record.OutboxRow
		if err := query.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
			r.t.Fatalf("read a %s row: %v", kind, err)
		}
		rows = append(rows, row)
	}
	if err := query.Err(); err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	return rows
}

func (r *olderLauncherRig) noticeKinds(kind record.OutboxKind) []string {
	r.t.Helper()
	var kinds []string
	for _, row := range r.rows(kind) {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode the %s row %d: %v", kind, row.ID, err)
		}
		kinds = append(kinds, string(notice.Kind))
	}
	return kinds
}

func (r *olderLauncherRig) awaitForgetTold(cause supervise.SessionLoss) {
	r.t.Helper()
	if told := r.toldCauses(); len(told) != 1 || told[0] != cause {
		r.t.Fatalf("the machine told the workflow of forgets for the causes %q; want one, for %q", told, cause)
	}
	failed := func() bool { return strings.Contains(r.workflowLog.String(), `"error":`) }
	testwait.Eventually(r.t, "the workflow's rows of the forget, or its line that it could not write them", func() bool {
		return len(r.rows(record.OutboxKindDispatchMessage)) > 0 || failed()
	})
	if failed() {
		r.t.Fatalf("the workflow could not write what it tells of the forget:\n%s", r.workflowLog.String())
	}
}

func (r *olderLauncherRig) wantToldOnce() {
	r.t.Helper()
	if posted := r.rows(record.OutboxKindDispatchMessage); len(posted) != 1 {
		r.t.Errorf("the outbox holds %d messages for the issue; want one", len(posted))
	}
	if kinds := r.noticeKinds(record.OutboxKindNotice); len(kinds) != 1 || kinds[0] != sessionForgottenKind {
		r.t.Errorf("the outbox holds the %s rows %q; want one %s", record.OutboxKindNotice, kinds, sessionForgottenKind)
	}
	if kinds := r.noticeKinds(record.OutboxKindControllerNotice); len(kinds) != 0 {
		r.t.Errorf("the outbox holds the %s rows %q; want none: the forget is the architect's", record.OutboxKindControllerNotice, kinds)
	}
}

func (r *olderLauncherRig) wantNothingForgotten() {
	r.t.Helper()
	if told := r.toldCauses(); len(told) != 0 {
		r.t.Errorf("the machine told the workflow of forgets for the causes %q; want none", told)
	}
	if posted := r.rows(record.OutboxKindDispatchMessage); len(posted) != 0 {
		r.t.Errorf("the outbox holds %d messages for the issue; want none", len(posted))
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice} {
		for _, told := range r.noticeKinds(kind) {
			if told == "session-lost" || told == sessionForgottenKind {
				r.t.Errorf("the outbox holds a %s %s; want no notice of a lost or a forgotten session", kind, told)
			}
		}
	}
}

func (r *olderLauncherRig) wantForgotAtTheNextTry(from, failures int) {
	r.t.Helper()
	c := r.claim()
	if c.Budgets.LaunchFailures != failures || c.Budgets.Deaths != 0 || c.State == supervise.StateFailed || c.FailureCause != "" {
		r.t.Errorf("the claim is %s (cause %q) with %d launch failures and %d deaths; want it not failed, with %d launch failures and no death: neither the end nor the forget is charged",
			c.State, c.FailureCause, c.Budgets.LaunchFailures, c.Budgets.Deaths, failures)
	}
	starts := r.starts(from)
	if len(starts) != 2 || !resumedByID(starts[0]) || starts[1].Method != "Spawn" {
		r.t.Fatalf("the next try made %s; want one Resume of %s by its id, which the launcher refuses, then one Spawn, and no Resume with ResumeByAgent",
			olderLauncherStarts(starts), olderLauncherSession)
	}
	spawned := starts[1].Spec
	if spawned.ResumeSession != "" || spawned.ResumeSessionFile != "" || spawned.ResumeByAgent {
		r.t.Errorf("the fresh spawn names session %q, file %q and ResumeByAgent %t; want it to resume nothing", spawned.ResumeSession, spawned.ResumeSessionFile, spawned.ResumeByAgent)
	}
	if built := r.specs.last(r.t); built.Generation != spawned.Generation || built.SessionLost != supervise.SessionLossNotResumedByID {
		r.t.Errorf("the last spec was built at generation %d with SessionLost %q; want the fresh spawn's, at %d, with %q",
			built.Generation, built.SessionLost, spawned.Generation, supervise.SessionLossNotResumedByID)
	}
	if c.Abandoned.Session != olderLauncherSession || c.Session != "" || c.SessionFile != "" {
		r.t.Errorf("the claim abandoned %q and records session %q and file %q; want %s abandoned and no session recorded", c.Abandoned.Session, c.Session, c.SessionFile, olderLauncherSession)
	}
	if len(c.TurnOutcomes) != 0 || c.ProviderErrorRun != 0 {
		r.t.Errorf("the claim keeps turn outcomes %+v and a run of %d provider errors; want both started again with the fresh session", c.TurnOutcomes, c.ProviderErrorRun)
	}

	r.awaitForgetTold(supervise.SessionLossNotResumedByID)
	r.wantToldOnce()

	if err := r.registerAs(olderLauncherFresh, olderLauncherFreshFile, api.DaemonAPIVersion()); err != nil {
		r.t.Fatalf("the fresh agent's registration as %s = %v; want it accepted", olderLauncherFresh, err)
	}
	if c := r.claim(); c.Session != olderLauncherFresh || c.SessionFile != olderLauncherFreshFile {
		r.t.Errorf("the claim records session %q and file %q after the fresh registration; want %s and %s", c.Session, c.SessionFile, olderLauncherFresh, olderLauncherFreshFile)
	}
	for _, call := range r.rt.Calls()[from:] {
		if call.Method == "Resume" && call.Spec.ResumeByAgent {
			r.t.Errorf("the runtime was asked for a Resume with ResumeByAgent at generation %d after the start that did not register; want none", call.Spec.Generation)
		}
	}
}

func (r *olderLauncherRig) drain() {
	r.t.Helper()
	for range 8 {
		due, err := r.runner.listDue(r.ctx, "", nil, time.Now().UTC())
		if err != nil {
			r.t.Fatalf("list the due outbox rows: %v", err)
		}
		if len(due) == 0 {
			return
		}
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
	}
}

func (r *olderLauncherRig) publishedOn(topic string) []outboxPublish {
	_, stored := r.notices.snapshot()
	var on []outboxPublish
	for _, published := range stored {
		if published.topic == topic {
			on = append(on, published)
		}
	}
	return on
}

func (r *olderLauncherRig) liveArchitect(session string) claim.Token {
	r.t.Helper()
	architect := mustClaimToken(r.t, olderLauncherIssue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: architect, Project: olderLauncherProject,
		Tree: olderLauncherIssue, Issue: olderLauncherIssue, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateIdle, Session: session}, ""); err != nil {
		r.t.Fatalf("supervise the architect's claim: %v", err)
	}
	r.notices.holds(string(architect), session)
	r.notices.holdBy(func() string { return session })
	return architect
}

func TestAChangedWorkerBackendOrClaudeRoleStartsAFreshSession(t *testing.T) {
	t.Parallel()
	const claudeDir = "/legion/scratch/state/implementer/claude"
	const claudeFile = claudeDir + "/projects/-workspaces/11111111-2222-4333-8444-555555555555.jsonl"
	for _, tc := range []struct {
		name, file    string
		backend       runtime.Backend
		previousRole  claim.Role
		cause         supervise.SessionLoss
		wrongDir      bool
		heldElsewhere bool
	}{
		{name: "Oh My Pi to Claude Code", file: olderLauncherSessionFile, backend: runtime.BackendClaude, cause: supervise.SessionLossBackendChanged},
		{name: "Claude Code to Oh My Pi", file: claudeFile, backend: runtime.BackendOmp, cause: supervise.SessionLossBackendChanged},
		{name: "same Claude Code role in another claim directory", file: "/legion/scratch/state/tester/claude/projects/-workspaces/11111111-2222-4333-8444-555555555555.jsonl", backend: runtime.BackendClaude, wrongDir: true},
		{name: "switch to Claude Code but another claim holds the session", file: olderLauncherSessionFile, backend: runtime.BackendClaude, heldElsewhere: true},
		{name: "Claude Code changes role but keeps its claim directory", file: claudeFile, backend: runtime.BackendClaude, previousRole: claim.RoleTester, cause: supervise.SessionLossClaudeRoleChanged},
		{name: "unchanged Claude Code", file: claudeFile, backend: runtime.BackendClaude},
		{name: "unchanged Oh My Pi", file: olderLauncherSessionFile, backend: runtime.BackendOmp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOlderLauncherRig(t, 0)
			c := r.stored()
			c.SessionFile = tc.file
			c.SessionRun.Profile = runtime.RebuiltRoleProfile
			if id, ok := claudelaunch.Transcript(tc.file); ok {
				c.Session = id
			}
			if err := r.st.PutClaim(r.ctx, c); err != nil {
				t.Fatal(err)
			}
			if tc.heldElsewhere {
				other := mustClaimToken(t, olderLauncherIssue, claim.RoleTester)
				names := supervise.RecordedHolds(c.Session, c.SessionFile)
				holders, err := r.st.HoldSessions(r.ctx, c.Project, other, names)
				if err != nil || len(holders) == 0 || len(holders) != len(names) {
					t.Fatalf("hold %v for %s: holders %v, error %v", names, other, holders, err)
				}
				for _, holder := range holders {
					if holder != other {
						t.Fatalf("the session hold belongs to %s, want %s", holder, other)
					}
				}
			}
			r.specs.backendFor = func(claim.Role) runtime.Backend { return tc.backend }
			var refused error
			r.rt.OnResume = func(context.Context) error {
				if tc.backend == runtime.BackendClaude {
					resumes := r.rt.CallsOf("Resume")
					_, refused = claudelaunch.ResumeSession(claudeDir, resumes[len(resumes)-1].Spec.ResumeSessionFile)
					return refused
				}
				return nil
			}
			if tc.previousRole != "" {
				before := c
				before.Role, before.Session, before.SessionFile = tc.previousRole, "", ""
				if err := r.st.PutClaim(r.ctx, before); err != nil {
					t.Fatal(err)
				}
				r.restart()
				if err := r.spawnAfterBoot(); err != nil {
					t.Fatalf("launch the first role: %v", err)
				}
				if err := r.registerAs(c.Session, tc.file, api.DaemonAPIVersion()); err != nil {
					t.Fatalf("register the first role's session: %v", err)
				}
				r.must(supervise.RequestReady{Claim: r.token, Generation: r.claim().Generation, Session: c.Session})
				r.must(supervise.StreamTurnStart{Claim: r.token})
				r.must(supervise.StreamTurnEnd{Claim: r.token})
				r.must(supervise.RequestSuspend{Claim: r.token, By: supervise.SuspendedByOperator})
				c = r.stored()
				c.Role, c.State, c.SuspendedBy = claim.RoleImplementer, supervise.StateQueued, ""
				if err := r.st.PutClaim(r.ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			r.restart()
			from := len(r.rt.Calls())
			err := r.spawnAfterBoot()
			starts := r.starts(from)
			if tc.wrongDir || tc.heldElsewhere {
				if tc.wrongDir {
					if err == nil || !strings.Contains(err.Error(), "not a Claude Code transcript under") ||
						!strings.Contains(err.Error(), tc.file) || len(starts) == 0 {
						t.Errorf("launch returned %v and made %s, want the directory refusal", err, olderLauncherStarts(starts))
					}
					for _, attempt := range starts {
						if attempt.Method != "Resume" || attempt.Spec.ResumeSessionFile != tc.file {
							t.Errorf("launch made %s, want only resume attempts with the recorded file", olderLauncherStarts(starts))
						}
					}
				}
				if tc.heldElsewhere && (!supervise.IsSessionHeldElsewhere(err) || len(starts) != 0) {
					t.Errorf("launch returned %v and made %s, want the session hold refusal before any runtime call", err, olderLauncherStarts(starts))
				}
				if kept := r.stored(); kept.Session != c.Session || kept.SessionFile != c.SessionFile || kept.Abandoned.Session != "" {
					t.Errorf("refused launch recorded session %q (%s) and abandoned %q, want the session %q kept",
						kept.Session, kept.SessionFile, kept.Abandoned.Session, c.Session)
				}
				r.wantNothingForgotten()
				return
			}
			if err != nil {
				t.Fatalf("launch the restored claim: %v", err)
			}
			if tc.cause == "" {
				if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSessionFile != tc.file || r.claim().Session != c.Session {
					t.Fatalf("launch made %s (refusal: %v); want one resume of %s", olderLauncherStarts(starts), refused, tc.file)
				}
				r.wantNothingForgotten()
				return
			}
			if len(starts) != 1 || starts[0].Method != "Spawn" {
				t.Fatalf("launch made %s (refusal: %v); want one fresh spawn", olderLauncherStarts(starts), refused)
			}
			spec := starts[0].Spec
			if runtime.Of(spec.Backend) != tc.backend || spec.ResumeSessionFile != "" || spec.ResumeSessionID != "" || spec.ResumeSession != "" || spec.ResumeByAgent {
				t.Fatalf("fresh launch named backend %q, session %q, id %q, file %q, ResumeByAgent %t",
					spec.Backend, spec.ResumeSession, spec.ResumeSessionID, spec.ResumeSessionFile, spec.ResumeByAgent)
			}
			if stored := r.stored(); stored.Session != "" || stored.SessionFile != "" || stored.Abandoned.Session != c.Session || stored.Budgets.LaunchFailures != 0 {
				t.Fatalf("stored session %q, file %q, abandoned %q and %d launch failures; want only %q abandoned, at no charge",
					stored.Session, stored.SessionFile, stored.Abandoned.Session, stored.Budgets.LaunchFailures, c.Session)
			}
			r.awaitForgetTold(tc.cause)
			r.wantToldOnce()
			const architectSession = "ses_architect"
			architect := r.liveArchitect(architectSession)
			r.notices.holds(legionController, "ses_controller")
			r.drain()
			got := r.publishedOn(notify.RoleTopicPrefix + string(architect))
			if len(got) != 1 || got[0].holder != architectSession {
				t.Fatalf("the listener stored %+v for the architect, want one notice for %s", got, architectSession)
			}
			if notice, ok := got[0].payload.(record.Notice); !ok || notice.Kind != sessionForgottenKind || !strings.Contains(notice.Reason, c.Session) {
				t.Errorf("architect got %#v, want session-forgotten naming %s", got[0].payload, c.Session)
			}
			if len(r.publishedOn(controllerRoleTopic)) != 0 {
				t.Error("the controller received a notice for the forgotten session")
			}
			id, file := olderLauncherFresh, olderLauncherFreshFile
			if tc.backend == runtime.BackendClaude {
				id = "33333333-2222-4333-8444-555555555555"
				file = claudeDir + "/projects/-workspaces/" + id + ".jsonl"
			}
			if err := r.registerAs(id, file, api.DaemonAPIVersion()); err != nil || r.stored().Session != id {
				t.Fatalf("the fresh session %s did not register: %v", id, err)
			}
		})
	}
}

func (r *olderLauncherRig) spawnAfterBoot() error {
	r.t.Helper()
	if r.claim().State == supervise.StateLaunchUncertain {
		if _, err := r.machine.ReleaseUncertainLaunch(r.ctx); err != nil {
			r.t.Fatal(err)
		}
	}
	return r.handle(supervise.RequestSpawn{Claim: r.token})
}

func TestAnOlderLauncherResumesTheSessionByItsIDWithTheRecreatedSentence(t *testing.T) {
	t.Parallel()
	r := newOlderLauncherRig(t, 0)

	byAgent := r.startByAgentLookup()

	if addressing := byAgent.Spec.Prompt.Addressing; !strings.Contains(addressing, olderLauncherSession) || !strings.Contains(addressing, recreatedWords) {
		t.Errorf("the prompt of the Resume with ResumeByAgent addresses the agent %q; want it to name %s and say the workspace %s",
			addressing, olderLauncherSession, recreatedWords)
	}
	if err := r.registerAs(olderLauncherSession, olderLauncherSessionFile, api.DaemonAPIVersion()); err != nil {
		t.Fatalf("the registration as %s on %s = %v; want it accepted", olderLauncherSession, olderLauncherSessionFile, err)
	}
	if stored := r.stored(); stored.Session != olderLauncherSession || stored.SessionFile != olderLauncherSessionFile || stored.AgentResumeGeneration != 0 {
		t.Errorf("the store holds the claim with session %q and file %q, marked %d; want %s, %s and no mark",
			stored.Session, stored.SessionFile, stored.AgentResumeGeneration, olderLauncherSession, olderLauncherSessionFile)
	}
	c := r.claim()
	if c.Budgets.LaunchFailures != 0 {
		t.Errorf("the claim carries %d launch failures; want none", c.Budgets.LaunchFailures)
	}
	if c.Abandoned.Session != "" || c.Abandoned.Why != "" {
		t.Errorf("the claim abandoned session %q because %q; want nothing abandoned", c.Abandoned.Session, c.Abandoned.Why)
	}
	r.wantNothingForgotten()
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 0 {
		t.Errorf("the runtime was asked for %d Spawns; want none", len(spawns))
	}

	from := len(r.rt.Calls())
	r.gone()

	next := r.starts(from)
	if len(next) == 0 || next[0].Method != "Resume" || next[0].Spec.ResumeSessionFile != olderLauncherSessionFile {
		t.Fatalf("the launch after the registered process died made %s; want a Resume of the recorded file %s", olderLauncherStarts(next), olderLauncherSessionFile)
	}
	if addressing := next[0].Spec.Prompt.Addressing; strings.Contains(addressing, recreatedWords) {
		t.Errorf("the prompt of the resume of the recorded file addresses the agent %q; want nothing of a workspace that %s", addressing, recreatedWords)
	}
}

func TestAnOlderLauncherStartThatDoesNotRegisterForgetsTheSessionAtTheNextTry(t *testing.T) {
	t.Parallel()
	const seeded = 1
	for _, tc := range []struct {
		name string
		end  func(r *olderLauncherRig, g uint64)
	}{
		{"a probe reports the process gone", func(r *olderLauncherRig, _ uint64) { r.gone() }},
		{"the registration deadline passes", func(r *olderLauncherRig, _ uint64) { r.deadline() }},
		{"the agent registers as another session, which is refused, and its process is gone", func(r *olderLauncherRig, _ uint64) {
			if err := r.registerAs(olderLauncherOther, olderLauncherOtherFile, api.DaemonAPIVersion()-1); !errors.Is(err, claim.SameAgentRefusal) {
				r.t.Fatalf("the registration as %s = %v; want the same-agent refusal, 409", olderLauncherOther, err)
			}
			r.gone()
		}},
		{"the machines are built again from the store, then the process is gone", func(r *olderLauncherRig, g uint64) {
			r.restart()
			if mark := r.claim().AgentResumeGeneration; mark != g {
				r.t.Fatalf("the machine built again from the store reads the mark %d; want %d, the generation of the start by Oh My Pi's own lookup", mark, g)
			}
			r.gone()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOlderLauncherRig(t, seeded)
			g := r.startByAgentLookup().Spec.Generation
			from := len(r.rt.Calls())

			tc.end(r, g)

			r.wantForgotAtTheNextTry(from, seeded)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAForgetThroughALauncherWithoutTheLookupSaysSoInEveryText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		live bool
	}{
		{name: "the architect takes the notice", live: true},
		{name: "the architect cannot take the notice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOlderLauncherRig(t, 0)
			r.startByAgentLookup()
			from := len(r.rt.Calls())
			r.gone()
			starts := r.starts(from)
			if len(starts) != 2 || !resumedByID(starts[0]) || starts[1].Method != "Spawn" {
				t.Fatalf("the next try made %s; want one Resume of %s by its id, which the launcher refuses, then one Spawn", olderLauncherStarts(starts), olderLauncherSession)
			}
			r.awaitForgetTold(supervise.SessionLossNotResumedByID)
			r.wantToldOnce()
			posts, notices := r.rows(record.OutboxKindDispatchMessage), r.rows(record.OutboxKindNotice)
			if len(posts) != 1 || len(notices) != 1 || posts[0].Issue != olderLauncherIssue || notices[0].Issue != olderLauncherIssue {
				t.Fatalf("queued issue posts %+v and notices %+v, want one of each on %s", posts, notices, olderLauncherIssue)
			}
			postRow, noticeRow := posts[0].ID, notices[0].ID

			registerProjectControllerAs(t, r.pool.Config().ConnString(), olderLauncherProject, "ses_controller")
			r.notices.holds(legionController, "ses_controller")
			architect := mustClaimToken(t, olderLauncherIssue, claim.RoleArchitect)
			const session = "ses_architect"
			if tc.live {
				r.liveArchitect(session)
			}
			alerts := &pubsubStandin{}
			r.runner.alerts = alertRouteTo(t, &syncBuffer{}, alerts)
			r.drain()

			type text struct{ what, says string }
			texts := []text{
				{"the reason the claim keeps with the session it abandoned", r.claim().Abandoned.Why},
			}
			wantPosts := 2
			publishAttempts, published := r.notices.snapshot()
			if tc.live {
				wantPosts = 1
				topic := notify.RoleTopicPrefix + string(architect)
				key := fmt.Sprintf("legion-outbox:%d:%d", noticeRow, notices[0].CreatedAt.UnixMicro())
				if publishAttempts != 1 || len(published) != 1 || published[0].topic != topic ||
					published[0].key != key || published[0].holder != session {
					t.Fatalf("made %d publish attempts and stored %+v, want only forget notice %s on %s for %s",
						publishAttempts, published, key, topic, session)
				}
				p := published[0]
				if want := sessionForgottenKind + " on " + olderLauncherIssue; p.message != want {
					t.Errorf("the architect's publish summary is %q, want %q", p.message, want)
				}
				payload, ok := p.payload.(record.Notice)
				if !ok || payload.Kind != sessionForgottenKind {
					t.Fatalf("the architect's publish carries %#v, want a %s notice", p.payload, sessionForgottenKind)
				}
				texts = append(texts, text{"the reason of the architect's notice", payload.Reason})
				if held := r.rows(record.OutboxKindNotice); len(held) != 1 || held[0].ID != noticeRow {
					t.Fatalf("stored publishes left notice rows %+v, want row %d held until its take", held, noticeRow)
				}
				take := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: string(architect),
					Session: p.holder, Key: p.key, At: r.runner.now()}
				if _, err := intake.ApplyFact(t.Context(), r.pool, "envoy", "take-"+p.key, take, noticeReports{r: r.runner}); err != nil {
					t.Fatalf("apply the architect's take of row %d: %v", noticeRow, err)
				}
				r.drain()
				if attempts, _ := r.notices.snapshot(); attempts != 1 {
					t.Errorf("made %d publish attempts after the take, want the original publish only", attempts)
				}
			} else if publishAttempts != 0 || len(published) != 0 {
				t.Fatalf("made %d publish attempts and stored %+v, want no role delivery or controller relay", publishAttempts, published)
			}
			if held := r.rows(record.OutboxKindNotice); len(held) != 0 {
				t.Fatalf("notice rows left %+v, want the forget notice settled", held)
			}

			posted := r.dispatch.postsOn(olderLauncherIssue)
			if len(posted) != wantPosts {
				t.Fatalf("the issue got %q, want %d posts", posted, wantPosts)
			}
			var original, fallback string
			for _, body := range posted {
				switch {
				case strings.Contains(body, record.MessageMarker(postRow)):
					original = body
				case strings.Contains(body, record.MessageMarker(noticeRow)):
					fallback = body
				}
			}
			if original == "" || (fallback == "") != tc.live {
				t.Fatalf("the issue got %q, want original message row %d and fallback row %d only if the architect could not take it", posted, postRow, noticeRow)
			}
			texts = append(texts, text{"the original issue message", original})
			requireNoFallbackAlerts(t, alerts)
			if !tc.live {
				decoded, err := record.DecodeOutboxPayload(notices[0])
				stored, ok := decoded.(record.Notice)
				if err != nil || !ok || stored.Kind != sessionForgottenKind || !strings.Contains(stored.Reason, "implementer of "+olderLauncherIssue) {
					t.Fatalf("notice row %d holds %#v (%v), want a %s notice whose reason names the implementer of %s", noticeRow, decoded, err, sessionForgottenKind, olderLauncherIssue)
				}
				lead := "\n\n" + sessionForgottenKind + ": "
				_, words, carried := strings.Cut(fallback, lead)
				if !carried || !strings.Contains(words, stored.Reason) || !strings.HasSuffix(fallback, "\n\n"+record.MessageMarker(noticeRow)) {
					t.Errorf("fallback on %s = %q, want row %d's stored %s reason after its kind, closed by that row's marker",
						olderLauncherIssue, fallback, noticeRow, sessionForgottenKind)
				}
				texts = append(texts, text{"the notice written on the issue", fallback})
			}
			for _, each := range texts {
				for _, fault := range forgetTextFaults(each.says) {
					t.Errorf("%s, %q, %s", each.what, each.says, fault)
				}
			}
		})
	}
}

func TestAForgetADaemonStopCutShortIsToldOnce(t *testing.T) {
	t.Parallel()
	r := newOlderLauncherRig(t, 0)
	r.startByAgentLookup()

	r.stopInTheFreshSpawn(r.goneEvent())

	if stopped := r.stored(); stopped.State != supervise.StateLaunching || stopped.Session != olderLauncherSession || stopped.Locator != nil {
		t.Fatalf("the store holds the claim %s, recording session %q and process %v, after the stop cut the fresh spawn short; want it launching, recording %s and no process",
			stopped.State, stopped.Session, stopped.Locator, olderLauncherSession)
	}
	if told := r.toldCauses(); len(told) != 0 {
		t.Fatalf("the machine told the workflow of forgets for the causes %q before any write recorded the forget; want none", told)
	}

	tell, queued := r.sup.deps.SessionLost, make(chan bool, 1)
	var first sync.Once
	r.sup.deps.SessionLost = func(c supervise.Claim, cause supervise.SessionLoss, detail string) {
		var release func()
		first.Do(func() {
			held := holdFactLock(t, r.pool)
			release = func() {
				waited := factLockWaited(r.pool)
				_ = held.Rollback(context.Background())
				queued <- waited
			}
		})
		tell(c, cause, detail)
		if release != nil {
			go release()
		}
	}
	r.restart()
	if _, err := r.machine.ReleaseUncertainLaunch(r.ctx); err != nil {
		t.Fatalf("release the claim's unfinished launch: %v", err)
	}
	from := len(r.rt.Calls())
	r.must(supervise.RequestSpawn{Claim: r.token})

	starts := r.starts(from)
	if len(starts) != 2 || !resumedByID(starts[0]) || starts[1].Method != "Spawn" {
		t.Fatalf("the next daemon's launch made %s; want a Resume of %s by its id, which the launcher refuses, then one Spawn",
			olderLauncherStarts(starts), olderLauncherSession)
	}
	if told := r.toldCauses(); len(told) != 1 || told[0] != supervise.SessionLossNotResumedByID {
		t.Fatalf("the machines told the workflow of forgets for the causes %q; want one, %q, by the daemon whose write recorded the forget", told, supervise.SessionLossNotResumedByID)
	}
	if !testwait.Receive(t, "the tell's release of the fact lock", queued) {
		t.Fatal("the workflow's apply of the forget never waited on the fact lock the tell held")
	}
	if err := holdFactLock(t, r.pool).Rollback(context.Background()); err != nil {
		t.Fatalf("let the fact lock go: %v", err)
	}
	if c := r.claim(); c.Locator == nil || c.Abandoned.Session != olderLauncherSession || c.Session != "" {
		t.Errorf("the claim records process %v and session %q, and abandoned %q; want the fresh agent's process, no session, and %s abandoned",
			c.Locator, c.Session, c.Abandoned.Session, olderLauncherSession)
	}
	if strings.Contains(r.workflowLog.String(), `"error":`) {
		t.Fatalf("the workflow could not apply a forget:\n%s", r.workflowLog.String())
	}
	r.wantToldOnce()
}
