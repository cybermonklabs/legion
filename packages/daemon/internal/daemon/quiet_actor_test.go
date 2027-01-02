package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/actortoken"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ateClient is a client of the Agent Substrate fake: the runtime's calls, and the reads with which a test sees an
// actor's state.
type ateClient struct {
	substrate.Client
	substrate.Reader
}

// atefakeClient serves an Agent Substrate fake on a loopback port, and answers a client of it.
func atefakeClient(t *testing.T) ateClient {
	t.Helper()
	ate, err := atefake.New(atefake.Config{StateDir: t.TempDir(), Templates: map[string]atefake.Template{
		"legion-issue": {Command: []string{"sleep", "3600"}, ExternalVolume: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ate.Close() })
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	ate.Register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return ateClient{Client: substrate.New(conn), Reader: substrate.NewReader(conn)}
}

// actorVerifier verifies the launcher token of each actor that a test made: the token is the actor's UID.
type actorVerifier struct {
	mu     sync.Mutex
	actors map[string]actortoken.Actor
}

func (v *actorVerifier) add(atespace string, actor substrate.Actor) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.actors == nil {
		v.actors = map[string]actortoken.Actor{}
	}
	v.actors[actor.UID] = actortoken.Actor{Issuer: "test", Atespace: atespace, Name: actor.Name, UID: actor.UID}
}

func (v *actorVerifier) Verify(_ context.Context, raw, _ string) (actortoken.Actor, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	actor, ok := v.actors[raw]
	if !ok {
		return actortoken.Actor{}, errors.New("no actor of the test has this token")
	}
	return actor, nil
}

// resumedClient is the runtime's Agent Substrate client: once Agent Substrate resumes an actor, the launchers in it,
// the same processes, connect again. It counts each DeleteActor.
type resumedClient struct {
	substrate.Client
	q *quietActors
}

func (c resumedClient) ResumeActor(ctx context.Context, ref substrate.Ref) (substrate.Actor, error) {
	actor, err := c.Client.ResumeActor(ctx, ref)
	if err == nil {
		go c.q.connectRecorded(actor)
	}
	return actor, err
}

func (c resumedClient) DeleteActor(ctx context.Context, ref substrate.Ref) error {
	c.q.mu.Lock()
	c.q.deletes++
	c.q.mu.Unlock()
	return c.Client.DeleteActor(ctx, ref)
}

// quietActors is the actor runtime that the daemon builds (prepareActors), over atefake and the daemon's store, with
// the tester as the one slot of each issue actor. The tester's launcher of each actor is played: it connects to the
// runtime as the launcher in the actor does, with the actor's token, runs the agent of generation 3, takes the
// admission orders and answers them from launchers. The actor's PID 1 connects too, and both connect again when the
// actor resumes.
type quietActors struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	st        *store.Store
	client    ateClient
	rt        *actors.Runtime
	p         *plan
	verifier  *actorVerifier
	launchers *quiettest.Launchers
	timers    *quiettest.ManualTimers
	atespace  string
	project   string // the project's claim token
	// logs holds the log of the quiet decision and the actor runtime; a test that fails prints it.
	logs *syncBuffer

	mu      sync.Mutex
	issues  map[string]string // the issue of each actor, by its UID
	deletes int
	starts  int
}

func newQuietActors(t *testing.T) *quietActors {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	atespace, err := actors.Atespace(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	q := &quietActors{t: t, ctx: ctx, pool: pool, st: st, client: atefakeClient(t), p: &plan{project: project, ownJobPods: &ownJobPods{}},
		verifier: &actorVerifier{}, launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}, atespace: atespace, project: project,
		issues: map[string]string{}, logs: &syncBuffer{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the quiet decision and the actor runtime:\n%s", q.logs.String())
		}
	})
	cfg := config.Config{
		Project: testpg.Project, Bind: "127.0.0.1", WorkerStreamPort: 13372, WorkerStopTimeout: 45 * time.Second,
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
	}
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts := prepareActors(cfg, overrides{}, reads, q.log(), q.p).options(resumedClient{Client: q.client, q: q}, st, nil)
	opts.Verifier, opts.IssueRoles = q.verifier, []claim.Role{claim.RoleTester}
	if q.rt, err = actors.New(opts); err != nil {
		t.Fatal(err)
	}
	return q
}

// log writes to the rig's logs.
func (q *quietActors) log() *slog.Logger {
	return slog.New(slog.NewTextHandler(q.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// tester is the claim of the tester of the issue.
func (q *quietActors) tester(issue string) claim.Token {
	q.t.Helper()
	token, err := claim.AgentToken(q.project, issue, claim.Agent(claim.RoleTester))
	if err != nil {
		q.t.Fatal(err)
	}
	return token
}

// actor puts the issue in the store with a live owner record of its running actor in atefake, and connects the
// actor's launchers. It returns the actor and the tester's agent as its launcher's connection shows it.
func (q *quietActors) actor(issue string) (substrate.Actor, quiet.Agent) {
	q.t.Helper()
	putOutboxIssue(q.t, q.pool, record.NewStore(), record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testpg.Project, Tree: issue, Title: issue, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	owners := actorOwners{st: q.st, project: testpg.Project}
	name := strings.ToLower(issue) + "-aaaaaaaa"
	reserved, _, err := owners.Reserve(q.ctx, actors.Owner{Atespace: q.atespace, Name: name, RequestID: uuid.NewString(), Kind: actors.OwnerIssue, Key: issue, Template: "legion-issue"})
	if err != nil {
		q.t.Fatal(err)
	}
	created, err := q.client.CreateActor(q.ctx, q.atespace, name, "legion-issue", reserved.RequestID)
	if err != nil {
		q.t.Fatal(err)
	}
	bound, err := owners.Bind(q.ctx, q.atespace, name, created.UID)
	if err != nil {
		q.t.Fatal(err)
	}
	actor, err := q.client.ResumeActor(q.ctx, created.Ref)
	if err != nil || actor.State != substrate.StateRunning {
		q.t.Fatalf("the actor of %s is %+v (%v), want running", issue, actor, err)
	}
	// The runtime's spawn records what the resume answered (recordAnswer); each role's hello is admitted only in the
	// activation that the record holds.
	if _, err := owners.RecordActor(q.ctx, created.UID, bound.Revision,
		actors.Answer{Activation: actor.ActivationUID, Volumes: actor.Volumes, WorkerPool: actor.WorkerPool}); err != nil {
		q.t.Fatal(err)
	}
	q.verifier.add(q.atespace, actor)
	q.mu.Lock()
	q.issues[actor.UID] = issue
	q.mu.Unlock()
	q.connect(actor)
	return actor, q.agent(issue, actor.UID)
}

// noWaits gives the daemon's one own-job read the issue with no wait of its agents. The daemon holds an issue from the
// quiet suspend until that read has read it (ownJobPods.holdsLocked), so an issue that the read never saw stays awake.
func (q *quietActors) noWaits(issue string) {
	q.t.Helper()
	q.p.ownJobPods.read(waitsOn(ownJobLaunch(issue)), nil)
}

// agent waits until the tester's launcher of the actor uid runs its agent, and returns the agent as its connection
// shows it.
func (q *quietActors) agent(issue, uid string) quiet.Agent {
	q.t.Helper()
	token := q.tester(issue)
	run := testwait.Until(q.t, "the tester's launcher of "+issue+" running its agent", func() (launcherconn.PodRun, bool) {
		run, ok := q.rt.Launchers().PodRuns(uid)[token]
		_, connected := q.rt.Launchers().State(token, uid)
		return run, ok && connected && run.Generation == 3
	})
	return quiet.Agent{Token: token, PodUID: uid, Generation: run.Generation, Connection: run.Connection}
}

// connect connects the actor's PID 1 and the tester's launcher to the runtime, as the launchers in the actor do, in
// the activation that the actor's resume answered. PID 1 names the issue that adopted the actor (the launcher pool's
// provisionedIssue), so the runtime admits the tester's hello on its link at once.
func (q *quietActors) connect(actor substrate.Actor) {
	q.mu.Lock()
	issue := q.issues[actor.UID]
	q.mu.Unlock()
	q.serve(shimwire.LauncherHello{Token: actor.UID, Sandbox: actor.Name, PodUID: actor.UID, LauncherID: "pid1-" + actor.UID, Actor: true,
		ActivationUID: actor.ActivationUID, AdoptedIssue: issue}, "")
	q.serve(shimwire.LauncherHello{Token: actor.UID, Sandbox: actor.Name, PodUID: actor.UID, Role: string(claim.RoleTester),
		LauncherID: "role-tester-" + actor.UID, ActivationUID: actor.ActivationUID, Orders: []string{shimwire.LauncherOrderAdmission, shimwire.LauncherOrderRelease},
		AgentPrograms: []string{"/opt/omp/bin/omp"}}, q.tester(issue))
}

// connectRecorded connects the launchers of a resumed actor once its owner record holds the activation that the
// resume answered. The runtime records it after ResumeActor returns, and a launcher whose hello is refused before
// then says it again after a pause, so the launchers connect in that activation.
func (q *quietActors) connectRecorded(actor substrate.Actor) {
	owners := actorOwners{st: q.st, project: testpg.Project}
	recorded := testwait.Holds(30*time.Second, 20*time.Millisecond, func() bool {
		owner, ok, err := owners.ByUID(q.ctx, actor.UID)
		return err == nil && ok && owner.Activation == actor.ActivationUID
	})
	if !recorded {
		q.t.Errorf("the owner record of actor %s did not take the activation %s that its resume answered", actor.Name, actor.ActivationUID)
		return
	}
	q.connect(actor)
}

// serve connects one launcher of the hello to the runtime. A launcher of token runs the agent of generation 3 and
// answers each admission order from q.launchers; each launcher reads every frame the runtime sends.
func (q *quietActors) serve(hello shimwire.LauncherHello, token claim.Token) {
	if err := hello.Validate(); err != nil {
		q.t.Errorf("the hello of %s is malformed: %v", hello.LauncherID, err)
		return
	}
	handler, _, refusal := q.rt.LauncherResolver()(hello)
	if refusal != "" {
		q.t.Errorf("the hello of %s was refused: %s", hello.LauncherID, refusal)
		return
	}
	server, client := net.Pipe()
	q.t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	go func() {
		writer, reader := shimwire.NewWriter(client), shimwire.NewReader(client)
		if token != "" {
			_ = writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 3, PID: 42,
				Agent: &shimwire.LauncherAgent{Session: "session-" + hello.PodUID, Conversation: "conversation-" + hello.PodUID}}})
		}
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			switch frame := frame.(type) {
			case shimwire.LauncherStart:
				q.mu.Lock()
				q.starts++
				q.mu.Unlock()
			case shimwire.LauncherAdmission:
				if token == "" {
					continue
				}
				answer := shimwire.LauncherAdmissionAnswer{ID: frame.ID}
				status, err := q.launchers.AgentAdmission(q.ctx, token, hello.PodUID, frame.Generation, frame.Op)
				var orderErr *shimwire.LauncherOrderError
				switch {
				case errors.As(err, &orderErr):
					answer.Error = orderErr
				case err != nil:
					answer.Error = &shimwire.LauncherOrderError{Code: shimwire.OrderNotKnown, Message: err.Error()}
				default:
					answer.Status = &status
				}
				_ = writer.WriteFrame(answer)
			}
		}
	}()
}

// decider starts the daemon's quiet decision of the runtime (quietConfig and startQuiet), with manual timers and the
// daemon's write of a wake into the owner record, and waits for its boot read.
func (q *quietActors) decider() (*quiet.Decider, *workflowRuntime) {
	q.t.Helper()
	cfg, ok := quietConfig(q.rt, q.p.ownJobPods, q.log())
	if !ok {
		q.t.Fatal("the daemon runs no quiet decision for the actor runtime")
	}
	cfg.Timers = q.timers
	life, end := context.WithCancel(q.ctx)
	q.t.Cleanup(end)
	runs := &taskwayRuns{}
	d := startQuiet(life, cfg, q.p.ownJobPods, runs, actorOwners{st: q.st, project: testpg.Project}.OweResume)
	waitReady(q.t, d)
	return d, &workflowRuntime{agentRuns: runs}
}

// wake delivers a message to the issue's tester as the daemon takes it: the listener wake's transaction writes the
// wake into the owner record, and the quiet decision applies it once the transaction commits.
func (q *quietActors) wake(w *workflowRuntime, issue string) error {
	return store.Transact(q.ctx, q.pool, func(ctx context.Context, tx pgx.Tx) error { return w.issueWake(ctx, tx, issue) })
}

// state reads the actor's state from atefake, and fails when atefake holds another actor under its name.
func (q *quietActors) state(actor substrate.Actor) substrate.Actor {
	q.t.Helper()
	got, err := q.client.GetActor(q.ctx, actor.Ref)
	if err != nil {
		q.t.Fatalf("the state of the actor %s in atefake: %v", actor.Name, err)
	}
	if got.UID != actor.UID {
		q.t.Fatalf("the actor %s has uid %s, want the same actor %s", actor.Name, got.UID, actor.UID)
	}
	return got
}

// record is the store's owner record of the actor uid.
func (q *quietActors) record(uid string) store.ActorOwner {
	q.t.Helper()
	found, err := q.st.ActorOwners(q.ctx, testpg.Project)
	if err != nil {
		q.t.Fatal(err)
	}
	for _, owner := range found {
		if owner.UID == uid {
			return owner
		}
	}
	q.t.Fatalf("the store holds no owner record of %s", uid)
	return store.ActorOwner{}
}

// v-own-job-wait, the actor half: the actor runtime that the daemon builds (prepareActors), over atefake and the
// daemon's store, with the daemon's one own-job read, under the daemon's quiet decision (quietConfig and
// startQuiet), with each actor's tester launcher connected. An issue whose one agent has an open declared wait for
// its own job, and no other hold, keeps its actor running through the quiet period and after it; once the daemon's
// read finds the wait ended, the actor suspends after the quiet period, the same actor. Its state is read from
// atefake.
//
// Controls (run first): the same actor with the wait ended, with a wait on CI (own_job false), and with a wait whose
// own_job is not known suspends after the quiet period, so the test sees a suspend; a read that ignores own_job
// keeps running the actor of the wait on CI; a read that counts no wait suspends the actor of the wait for the
// agent's own job; each fails its case.
func TestAnActorWhoseAgentWaitsForItsOwnJobDoesNotSuspend(t *testing.T) {
	t.Parallel()
	q := newQuietActors(t)
	d, _ := q.decider()
	yes, no := true, false
	type issueCase struct {
		name     string
		wait     func(report.TaskWait) report.TaskWait
		suspends bool
		issue    string
		actor    substrate.Actor
	}
	cases := []*issueCase{
		{name: "a wait for the agent's own job", wait: func(w report.TaskWait) report.TaskWait { return w }},
		{name: "a wait on CI (own_job false)", wait: func(w report.TaskWait) report.TaskWait { w.OwnJob = &no; return w }, suspends: true},
		{name: "a wait whose own_job is not known", wait: func(w report.TaskWait) report.TaskWait { w.OwnJob = nil; return w }, suspends: true},
		{name: "a wait that ended", wait: func(w report.TaskWait) report.TaskWait { w.Current = false; return w }, suspends: true},
	}
	for i, tc := range cases {
		tc.issue = fmt.Sprintf("%s-%d", testpg.Project, i+1)
		var agent quiet.Agent
		tc.actor, agent = q.actor(tc.issue)
		launch := ownJobLaunch(tc.issue)
		q.p.ownJobPods.read(waitsOn(launch, tc.wait(openWaitOf(launch, &yes))), []store.SavedTaskLaunch{launch})
		d.Told(quiet.Report{Agent: agent, Admits: true})
	}
	d.Wait()

	q.timers.Advance(2 * quiet.Period)
	d.Wait()
	for _, tc := range cases {
		want := substrate.StateRunning
		if tc.suspends {
			want = substrate.StateSuspended
		}
		if got := q.state(tc.actor).State; got != want {
			t.Errorf("through the quiet period and after it with %s, the actor is %s, want %s", tc.name, got, want)
		}
	}
	if t.Failed() {
		return
	}

	held := cases[0]
	launch := ownJobLaunch(held.issue)
	ended := openWaitOf(launch, &yes)
	ended.Current = false
	q.p.ownJobPods.read(waitsOn(launch, ended), []store.SavedTaskLaunch{launch})
	q.timers.Advance(quiet.Period - time.Second)
	d.Wait()
	if got := q.state(held.actor).State; got != substrate.StateRunning {
		t.Fatalf("a second before the quiet period after the wait ended, the actor is %s, want running", got)
	}
	q.timers.Advance(time.Second)
	d.Wait()
	if got := q.state(held.actor).State; got != substrate.StateSuspended {
		t.Fatalf("the quiet period after the wait ended, the actor is %s, want suspended", got)
	}
}

// v-no-restart-release, run 1, as the daemon runs it: an issue whose tester has no turn for the quiet period has its
// turn admission closed and its roles and registration released, and its actor is suspended, never deleted, with
// no relaunch; the store's record holds it suspended with the open that the tester owes. A message to the tester
// then resumes the same actor: the listener wake's transaction writes the wake into the record, the decision
// applies it once the transaction commits, and the open lets the agent register and hold its roles again.
//
// Controls (run first): a build whose quiet pass deletes the actor records a delete and leaves nothing to resume; a
// wake that is never applied after its commit leaves the actor suspended; each fails.
func TestAQuietActorSuspendsAndAMessageResumesTheSameActor(t *testing.T) {
	t.Parallel()
	q := newQuietActors(t)
	d, w := q.decider()
	issue := testpg.Project + "-1"
	actor, agent := q.actor(issue)
	q.noWaits(issue)
	d.Told(quiet.Report{Agent: agent, Admits: true})
	q.timers.Advance(quiet.Period)
	d.Wait()
	if got := q.state(actor).State; got != substrate.StateSuspended {
		t.Fatalf("after the quiet period the actor is %s, want suspended", got)
	}
	token := string(agent.Token)
	if owner := q.record(actor.UID); owner.IntendedState != store.ActorSuspended || owner.TransitionID != "" || !slices.Equal(owner.Opens, []string{token}) {
		t.Errorf("the owner record is %+v, want the actor suspended with no transition and the open that %s owes", owner.ActorOwnerState, token)
	}
	want := []string{token + " close", token + " release", token + " status"}
	if got := orderNames(q.launchers.Orders()); !slices.Equal(got, want) {
		t.Errorf("the tester's launcher got %q, want %q", got, want)
	}

	if err := q.wake(w, issue); err != nil {
		t.Fatalf("the wake's transaction: %v", err)
	}
	d.Wait()
	if got := q.state(actor).State; got != substrate.StateRunning {
		t.Fatalf("after the message the actor is %s, want the same actor running", got)
	}
	if got := orderNames(q.launchers.Orders()); got[len(got)-1] != token+" open" {
		t.Errorf("the tester's launcher got %q, want an open after the resume", got)
	}
	if status := q.launchers.Status(agent.Token); status.Closed || status.Released {
		t.Errorf("the tester's gate is %+v after the resume, want open", status)
	}
	if owner := q.record(actor.UID); owner.IntendedState != store.ActorRunning || owner.TransitionID != "" || len(owner.Opens) != 0 || owner.ResumeOwed {
		t.Errorf("the owner record is %+v after the resume, want the actor running with nothing owed", owner.ActorOwnerState)
	}
	q.mu.Lock()
	deletes, starts := q.deletes, q.starts
	q.mu.Unlock()
	if deletes != 0 || starts != 0 {
		t.Errorf("the runtime sent %d DeleteActor and %d starts, want none: no delete and no relaunch", deletes, starts)
	}
}

// v-no-restart-release, run 2, as the daemon runs it: a message to the tester that comes during the release, before
// SuspendActor, calls the suspend off: the wake's transaction writes the record, so the runtime's read of the record
// after the release, and its record of the call at the revision the close read, each call the suspend off, and the
// decision takes the wake too. The actor keeps running, and the tester's gate opens again, so the agent takes the
// message. The actor runtime's tests take each of these signs alone (TestAWakeDuringTheReleaseKeepsTheActorRunning,
// TestAWakeRecordedBeforeTheSuspendsRecordCallsItOff).
//
// Control (run first): a build whose wake neither writes the record nor reaches the decision (issueWake returns at
// once) suspends the actor, and the case fails.
func TestAMessageDuringTheReleaseCallsTheSuspendOff(t *testing.T) {
	t.Parallel()
	q := newQuietActors(t)
	d, w := q.decider()
	issue := testpg.Project + "-1"
	actor, agent := q.actor(issue)
	q.noWaits(issue)
	woke := make(chan error, 1)
	q.launchers.OnOrder(func(order quiettest.Order) {
		if order.Op == shimwire.AdmissionOpRelease {
			woke <- q.wake(w, issue)
		}
	})
	d.Told(quiet.Report{Agent: agent, Admits: true})
	q.timers.Advance(quiet.Period)
	d.Wait()
	if err := testwait.Receive[error](t, "the wake during the release", woke); err != nil {
		t.Fatalf("the wake's transaction during the release: %v", err)
	}
	if got := q.state(actor).State; got != substrate.StateRunning {
		t.Fatalf("after a message during the release the actor is %s, want running", got)
	}
	if owner := q.record(actor.UID); owner.IntendedState != store.ActorRunning || owner.TransitionID != "" || len(owner.Opens) != 0 || owner.ResumeOwed {
		t.Errorf("the owner record is %+v, want the actor running with nothing owed", owner.ActorOwnerState)
	}
	if status := q.launchers.Status(agent.Token); status.Closed || status.Released {
		t.Errorf("the tester's gate is %+v, want open, so that the agent takes the message", status)
	}
}

func orderNames(orders []quiettest.Order) []string {
	out := make([]string, len(orders))
	for i, order := range orders {
		out[i] = order.String()
	}
	return out
}
