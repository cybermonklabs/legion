package daemon

// A child issue's own architect claim that starts no turn for `worker_silence_minutes` after the
// daemon owes it a notice, a role message or a task is reported to the architect above it, or to the
// project's controller where no architect above it holds its role, and until it starts a turn the
// daemon sends the child's notices above it as it does for a claim that holds no role. These tests
// drive the real silence sweep (tellSilentPhaseWorkers) and the real notice outbox over a real
// Postgres, with the runtime faked, on the tree noticeTree records: LEGION-1 and the child LEGION-2
// under it and LEGION-3 under that. The rig's clock is held, so each test moves it to the moment it
// wants the sweep to read.

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// childSilentRig is the daemon over one tree: its claims, its silence sweep and its notice outbox.
type childSilentRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	st       *store.Store
	records  record.Store
	clock    *heldClock
	log      *slog.Logger
	conns    *fake.Conns
	sup      *supervisor
	s        *supervision
	listener *holderPublisher
	runner   *outbox
}

// childArchitectClaim is issue's architect claim in tree LEGION-1, in state and suspended by by.
func childArchitectClaim(t *testing.T, issue string, state supervise.ClaimState, by supervise.SuspendSource) supervise.Claim {
	t.Helper()
	return supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1",
		Issue: issue, Role: claim.RoleArchitect, Generation: 1, State: state, SuspendedBy: by}
}

// newChildSilentRig records the tree, registers the controller, and creates each of claims.
func newChildSilentRig(t *testing.T, claims ...supervise.Claim) *childSilentRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, project, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, project, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, "legion", "LEGION-1", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of LEGION-1: %v", err)
	}
	r := &childSilentRig{t: t, ctx: ctx, pool: pool, st: st, records: records, clock: &heldClock{at: podUpdateStart},
		log: quietLogger(), listener: &holderPublisher{}}
	r.listener.holds(legionController, "ses-controller")
	r.supervise()
	for _, c := range claims {
		if _, _, err := r.sup.Create(ctx, c, ""); err != nil {
			t.Fatalf("create %s: %v", c.Token, err)
		}
		if c.State == supervise.StateReady || c.State == supervise.StateIdle {
			r.conns.Register(c.Token, fake.NewConn())
		}
	}
	r.bind()
	return r
}

// supervise builds the supervisor of the daemon over the store: new machines and a new runtime.
func (r *childSilentRig) supervise() {
	r.t.Helper()
	rt := fake.NewRuntime()
	rt.Now = r.clock.Now
	r.conns = fake.NewConns()
	r.sup = newSupervisor(r.ctx, r.st, "legion", "LEGION", r.t.TempDir(), r.log)
	r.sup.deps = supervise.Deps{
		Runtime: rt, Conns: r.conns, Store: r.st, Specs: outboxSpecs{}, Clock: r.clock, Log: r.log,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	r.t.Cleanup(r.sup.stop)
}

// bind builds the silence sweep and the notice outbox over the rig's supervisor.
func (r *childSilentRig) bind() {
	r.t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: r.clock.Now}, r.log)
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: "LEGION", log: r.log, engine: engine,
		handlers: []intake.Handler{engine}}
	r.s = &supervision{
		cfg:  config.Config{Project: "LEGION", WorkerSilence: podUpdateSilence, WorkerBackground: podUpdateBackground},
		log:  r.log,
		plan: plan{clock: r.clock, project: "legion"}, supervisor: r.sup,
		applySweepFacts: w.applySweepFacts, openRuns: w.openRuns, silentChildArchitects: w.silentChildArchitects,
	}
	r.runner = &outbox{log: r.log, pool: r.pool, dispatchProject: "LEGION", records: r.records, notices: r.listener,
		supervisor: r.sup, project: "legion", now: r.clock.Now}
}

// restart is a second daemon over the same Postgres: new machines restored from the claims the
// store holds, and nothing of the first daemon's memory.
func (r *childSilentRig) restart() {
	r.t.Helper()
	r.sup.stop()
	r.supervise()
	stored, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	r.bind()
}

// sweep is one silence sweep over the claims the store holds now, as the orphan sweep's tick makes it.
func (r *childSilentRig) sweep() {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	r.s.tellSilentPhaseWorkers(r.ctx, claims)
}

// owes queues notice on issue, written at the clock's moment: a notice the daemon owes the
// architect that owns the issue.
func (r *childSilentRig) owes(issue string, notice record.Notice) {
	r.t.Helper()
	row, err := record.NewOutboxRow(issue, notice, r.clock.Now())
	if err != nil {
		r.t.Fatalf("build the notice row: %v", err)
	}
	row.CreatedAt = r.clock.Now()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		r.t.Fatalf("queue the notice on %s: %v", issue, err)
	}
}

// owesPhaseFinished is the ordinary notice a child's planner writes for the child's own architect.
func (r *childSilentRig) owesPhaseFinished(issue string) {
	r.t.Helper()
	r.owes(issue, record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning, Summary: "The plan is ready."})
}

// owesATask gives the claim of issue's architect a task queued at the clock's moment, as the store
// holds it.
func (r *childSilentRig) owesATask(issue string) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleArchitect)
	if err := r.st.PutDelivery(r.ctx, token, supervise.Delivery{ID: "task-" + issue, Task: "Coordinate the child.",
		Generation: 1, QueuedAt: r.clock.Now()}); err != nil {
		r.t.Fatalf("give %s a task: %v", token, err)
	}
}

// owesAMessage marks the claim of issue's architect for a role message Envoy waits to hand it, as the
// listener's report of one does (store.MarkClaimMessage).
func (r *childSilentRig) owesAMessage(issue string) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleArchitect)
	if _, err := store.MarkClaimMessage(r.ctx, r.pool, token, r.clock.Now()); err != nil {
		r.t.Fatalf("mark %s for a message: %v", token, err)
	}
}

// owesAnOpenWake takes a role message wake of issue's released architect claim at the clock's
// moment, as the workflow's wake of a released claim takes one (store.Store.TakePodWake): an open
// pod resume that no turn has stamped, and no message mark on the claim.
func (r *childSilentRig) owesAnOpenWake(issue string) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleArchitect)
	if taken, err := r.st.TakePodWake(r.ctx, "legion", issue, token, claim.RoleArchitect, pods.WakeRoleMessage, r.clock.Now(), 0); err != nil || !taken {
		r.t.Fatalf("take a role message wake of %s = %t, %v; want it taken", token, taken, err)
	}
}

// reports is every unpublished report of a silent child architect the outbox holds, oldest first:
// those written for an architect and those written for the controller.
func (r *childSilentRig) reports() (architect, controller []record.Notice) {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select kind, payload from outbox where payload->>'kind' = $1 order by id`,
		string(record.ChildArchitectSilentNotice))
	if err != nil {
		r.t.Fatalf("read the reports: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var payload []byte
		if err := rows.Scan(&kind, &payload); err != nil {
			r.t.Fatalf("read a report: %v", err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			r.t.Fatalf("decode a report: %v", err)
		}
		switch record.OutboxKind(kind) {
		case record.OutboxKindNotice:
			architect = append(architect, notice)
		case record.OutboxKindControllerNotice:
			controller = append(controller, notice)
		default:
			r.t.Fatalf("a report in an outbox row of kind %s", kind)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the reports: %v", err)
	}
	return architect, controller
}

// requireReports fails t unless the outbox holds exactly the reports named.
func (r *childSilentRig) requireReports(when string, architect, controller int) {
	r.t.Helper()
	if gotArchitect, gotController := r.reports(); len(gotArchitect) != architect || len(gotController) != controller {
		r.t.Fatalf("%s: %d reports for an architect and %d for the controller, want %d and %d",
			when, len(gotArchitect), len(gotController), architect, controller)
	}
}

// drain runs the outbox's due rows, as its lanes do.
func (r *childSilentRig) drain() {
	r.t.Helper()
	for range 6 {
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
	}
}

// topicsOf is the role topic of each publish of a notice of kind on issue, in order.
func (r *childSilentRig) topicsOf(kind record.NoticeKind, issue string) []string {
	r.t.Helper()
	_, delivered := r.listener.snapshot()
	var topics []string
	for _, published := range delivered {
		if published.message == noticeSummary(kind, issue) {
			topics = append(topics, published.topic)
		}
	}
	return topics
}

// requireTold fails t unless the publishes of kind on issue are those of before, then one more, to
// topic.
func (r *childSilentRig) requireTold(kind record.NoticeKind, issue string, before int, topic string) {
	r.t.Helper()
	got := r.topicsOf(kind, issue)
	if len(got) != before+1 || got[before] != topic {
		r.t.Fatalf("the %s notices of %s went to %v, want %d of them and the last to %s", kind, issue, got, before+1, topic)
	}
}

// turn is issue's architect taking one turn: it starts, and ends, at the clock's moment.
func (r *childSilentRig) turn(issue string) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleArchitect)
	machine, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("%s is not supervised", token)
	}
	for _, ev := range []supervise.Event{supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token}} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("%s handled %T: %v", token, ev, err)
		}
	}
}

// requireMark fails t unless the store holds a silence report on issue's architect claim exactly
// when stands says it should (claims.silent_reported_at).
func (r *childSilentRig) requireMark(issue string, stands bool) {
	r.t.Helper()
	var held bool
	if err := r.pool.QueryRow(r.ctx, `select silent_reported_at is not null from claims where token = $1`,
		string(mustClaimToken(r.t, issue, claim.RoleArchitect))).Scan(&held); err != nil {
		r.t.Fatalf("read the silence report on %s's architect: %v", issue, err)
	}
	if held != stands {
		r.t.Fatalf("the store holds a silence report on %s's architect = %t, want %t", issue, held, stands)
	}
}

// requireReason fails t unless the report says each of words.
func requireReason(t *testing.T, report record.Notice, words ...string) {
	t.Helper()
	if report.Kind != record.ChildArchitectSilentNotice || report.Role != claim.RoleArchitect {
		t.Fatalf("the report is %+v, want a child-architect-silent notice of an architect", report)
	}
	for _, word := range words {
		if !strings.Contains(report.Reason, word) {
			t.Fatalf("the report says %q, want it to say %q", report.Reason, word)
		}
	}
}

// A child issue's own architect claim that is released, queued,
// launching, relaunching, or failing its launches with fewer than six provider errors in a row, and
// that starts no turn for worker_silence_minutes after the daemon owes it a notice, a role message or
// a task, is reported once for the run of its silence to the architect above it, and to the controller
// where no architect above it holds its role. Until the claim starts a turn the child's next notice
// goes to the architect above it, a daemon restart included; once it starts a turn the next notice
// goes to the claim again. A claim that is working, one an operator or a controller suspended, a
// claim of an issue that left the workflow, a tree root's architect and a claim that starts a turn
// inside the bound get no report. supervise.HoldsRole is the rule it was: the claim still holds its
// role. A role message is owed as the claim's message mark, or as the open pod resume that a role
// message's wake of a released claim records (store.OpenMessageWakeTx) where no mark stands, and
// either is reported past the bound.
func TestAChildArchitectThatStartsNoTurnPastTheBoundIsReported(t *testing.T) {
	t.Parallel()
	root, child := "LEGION-1", "LEGION-2"
	running := childArchitectClaim(t, root, supervise.StateReady, "")

	t.Run("each state the requirement names is reported once, and its notices go above it", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			claim supervise.Claim
			says  string
		}{
			{name: "released", claim: childArchitectClaim(t, child, supervise.StateSuspended, supervise.SuspendedByReleased), says: "released"},
			{name: "queued", claim: childArchitectClaim(t, child, supervise.StateQueued, ""), says: "queued"},
			{name: "launching", claim: childArchitectClaim(t, child, supervise.StateLaunching, ""), says: "launching"},
			{name: "relaunching", claim: func() supervise.Claim {
				c := childArchitectClaim(t, child, supervise.StateLaunching, "")
				c.Generation = 2
				return c
			}(), says: "relaunching"},
			{name: "failing its launches with fewer than six provider errors", claim: func() supervise.Claim {
				c := childArchitectClaim(t, child, supervise.StateLaunching, "")
				c.ProviderErrorRun = 3
				return c
			}(), says: "3 provider errors in a row"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newChildSilentRig(t, running, tc.claim)
				rig.owesPhaseFinished(child)

				rig.clock.advance(podUpdateSilence - time.Minute)
				rig.sweep()
				rig.requireReports("inside the bound", 0, 0)

				rig.clock.advance(2 * time.Minute)
				rig.sweep()
				rig.requireReports("past the bound", 1, 0)
				architect, _ := rig.reports()
				requireReason(t, architect[0], child, tc.says, "a notice", "worker_silence_minutes")

				// A second sweep over the same run of silence reports nothing more.
				rig.clock.advance(time.Minute)
				rig.sweep()
				rig.requireReports("a second sweep", 1, 0)

				// The report reaches the architect above the child, and so does the child's own
				// notice that was owed to the silent claim, though that claim still holds its role.
				rig.drain()
				above := architectTopic(t, root)
				rig.requireTold(record.ChildArchitectSilentNotice, child, 0, above)
				rig.requireTold("phase-finished", child, 0, above)
				if !supervise.HoldsRole(tc.claim.State, tc.claim.SuspendedBy) {
					t.Fatalf("supervise.HoldsRole(%s, %q) = false, want the rule unchanged: the claim holds its role", tc.claim.State, tc.claim.SuspendedBy)
				}
			})
		}
	})

	t.Run("a role message or a task the daemon owes is reported as such", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			owe  func(*childSilentRig)
			says string
		}{
			{name: "a role message", owe: func(r *childSilentRig) { r.owesAMessage(child) }, says: "a role message"},
			{name: "an open message wake", owe: func(r *childSilentRig) { r.owesAnOpenWake(child) }, says: "a role message"},
			{name: "a task", owe: func(r *childSilentRig) { r.owesATask(child) }, says: "a task"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newChildSilentRig(t, running, childArchitectClaim(t, child, supervise.StateSuspended, supervise.SuspendedByReleased))
				tc.owe(rig)
				rig.clock.advance(podUpdateSilence - time.Minute)
				rig.sweep()
				rig.requireReports("inside the bound", 0, 0)
				rig.clock.advance(2 * time.Minute)
				rig.sweep()
				rig.requireReports("past the bound", 1, 0)
				architect, _ := rig.reports()
				requireReason(t, architect[0], child, "released", tc.says)
				rig.drain()
				rig.requireTold(record.ChildArchitectSilentNotice, child, 0, architectTopic(t, root))
			})
		}
	})

	t.Run("the report goes to the architect directly above the child", func(t *testing.T) {
		rig := newChildSilentRig(t, running, childArchitectClaim(t, child, supervise.StateReady, ""),
			childArchitectClaim(t, "LEGION-3", supervise.StateQueued, ""))
		rig.owesPhaseFinished("LEGION-3")
		rig.clock.advance(podUpdateSilence + time.Minute)
		rig.sweep()
		rig.requireReports("past the bound", 1, 0)
		rig.drain()
		rig.requireTold(record.ChildArchitectSilentNotice, "LEGION-3", 0, architectTopic(t, child))
	})

	t.Run("the report goes to the controller where no architect above the child holds its role", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			root supervise.Claim
		}{
			{name: "the root's architect failed", root: childArchitectClaim(t, root, supervise.StateFailed, "")},
			{name: "the root's architect was suspended by an operator", root: childArchitectClaim(t, root, supervise.StateSuspended, supervise.SuspendedByOperator)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newChildSilentRig(t, tc.root, childArchitectClaim(t, child, supervise.StateQueued, ""))
				rig.owesPhaseFinished(child)
				rig.clock.advance(podUpdateSilence + time.Minute)
				rig.sweep()
				rig.requireReports("past the bound", 0, 1)
				_, controller := rig.reports()
				requireReason(t, controller[0], child, "queued")
				rig.drain()
				rig.requireTold(record.ChildArchitectSilentNotice, child, 0, controllerRoleTopic)
			})
		}
	})

	t.Run("the child's notices go above it until it starts a turn and to it after", func(t *testing.T) {
		rig := newChildSilentRig(t, running, childArchitectClaim(t, child, supervise.StateReady, ""))
		rig.owesATask(child)
		rig.clock.advance(podUpdateSilence + time.Minute)
		rig.sweep()
		rig.requireReports("past the bound", 1, 0)
		rig.drain()
		rig.requireMark(child, true)
		above, own := architectTopic(t, root), architectTopic(t, child)
		rig.requireTold(record.ChildArchitectSilentNotice, child, 0, above)

		checks := record.Notice{Kind: "checks-red", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "CI is red at head: pytest"}
		rig.owes(child, checks)
		rig.drain()
		rig.requireTold("checks-red", child, 0, above)

		rig.clock.advance(time.Minute)
		rig.turn(child)
		rig.requireMark(child, false)
		rig.owes(child, checks)
		rig.drain()
		rig.requireTold("checks-red", child, 1, own)

		// The turn ended the run: a sweep afterwards reports nothing, the task having been taken.
		rig.clock.advance(podUpdateSilence + time.Minute)
		rig.sweep()
		rig.requireReports("after the claim's turn", 0, 0)
	})

	t.Run("the report stands across a restart of the daemon", func(t *testing.T) {
		rig := newChildSilentRig(t, running, childArchitectClaim(t, child, supervise.StateReady, ""))
		rig.owesATask(child)
		rig.clock.advance(podUpdateSilence + time.Minute)
		rig.sweep()
		rig.requireReports("past the bound", 1, 0)
		rig.drain()

		rig.restart()
		rig.owes(child, record.Notice{Kind: "checks-red", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "CI is red at head: pytest"})
		rig.drain()
		rig.requireTold("checks-red", child, 0, architectTopic(t, root))
		// The restarted daemon's sweep reports the same run no second time.
		rig.sweep()
		rig.requireReports("after the restart", 0, 0)
		if got := rig.topicsOf(record.ChildArchitectSilentNotice, child); len(got) != 1 {
			t.Fatalf("the report was published %d times, want once", len(got))
		}
	})

	t.Run("no report is made where none is owed", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			claim supervise.Claim
			owe   func(*childSilentRig)
		}{
			{name: "a working claim", claim: childArchitectClaim(t, child, supervise.StateWorking, ""), owe: (*childSilentRig).owePhaseFinishedToChild},
			{name: "a claim an operator suspended", claim: childArchitectClaim(t, child, supervise.StateSuspended, supervise.SuspendedByOperator),
				owe: (*childSilentRig).owePhaseFinishedToChild},
			{name: "a claim the controller suspended", claim: childArchitectClaim(t, child, supervise.StateSuspended, supervise.SuspendedByController),
				owe: (*childSilentRig).owePhaseFinishedToChild},
			{name: "the daemon's own suspension of an issue that left the workflow", claim: childArchitectClaim(t, child, supervise.StateSuspended, supervise.SuspendedByDaemon),
				owe: (*childSilentRig).leaveTheWorkflow},
			{name: "an issue that left the workflow", claim: childArchitectClaim(t, child, supervise.StateReady, ""), owe: (*childSilentRig).leaveTheWorkflow},
			{name: "the architect of the tree's root", claim: childArchitectClaim(t, child, supervise.StateReady, ""), owe: func(r *childSilentRig) {
				r.owesAMessage(root)
				r.owesPhaseFinished(root)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newChildSilentRig(t, childArchitectClaim(t, root, supervise.StateSuspended, supervise.SuspendedByReleased), tc.claim)
				tc.owe(rig)
				rig.clock.advance(podUpdateSilence + 5*time.Minute)
				rig.sweep()
				rig.requireReports("past the bound", 0, 0)
			})
		}
	})

	t.Run("a claim that starts a turn inside the bound gets no report", func(t *testing.T) {
		rig := newChildSilentRig(t, running, childArchitectClaim(t, child, supervise.StateReady, ""))
		rig.owesPhaseFinished(child)
		rig.clock.advance(10 * time.Minute)
		rig.turn(child)
		rig.clock.advance(podUpdateSilence)
		rig.sweep()
		rig.requireReports("a turn after the notice was owed", 0, 0)

		// Work owed after that turn is a debt of its own, and the bound counts from it.
		rig.owesATask(child)
		rig.clock.advance(podUpdateSilence - time.Minute)
		rig.sweep()
		rig.requireReports("inside the bound of the later task", 0, 0)
		rig.clock.advance(2 * time.Minute)
		rig.sweep()
		rig.requireReports("past the bound of the later task", 1, 0)
	})
}

// owePhaseFinishedToChild is owesPhaseFinished for the tests' child issue, as a method expression.
func (r *childSilentRig) owePhaseFinishedToChild() { r.owesPhaseFinished("LEGION-2") }

// leaveTheWorkflow moves the child issue out of the workflow, as a person's move to the backlog
// does, and leaves the daemon owing it a notice.
func (r *childSilentRig) leaveTheWorkflow() {
	r.t.Helper()
	root := "LEGION-1"
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &root, Title: "Child", Phase: phase.Planning,
		Generation: 1, Status: "backlog"})
	r.owesPhaseFinished("LEGION-2")
}
