package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// budgetHoldLimit is the launch failure limit newOutboxSupervisor gives these scenarios, which also bounds the
// deaths with work outstanding.
const budgetHoldLimit = 2

// controllerBudgetHoldLine is the line the supervisor logs where it holds the controller's launch in place of
// ending the controller's claim on a failure budget.
const controllerBudgetHoldLine = "supervise: the controller's failure budget ran out; the controller never ends on a failure budget, so its launch is held and it is launched again at until"

// budgetDeath is how each run of a scenario's claim dies, and the sentence the budget it spends ends a claim with.
type budgetDeath struct {
	name string
	// inTurn runs a turn when the process dies, so each death is a death with work outstanding.
	inTurn bool
	// reason is the failure sentence of the budget the deaths run out.
	reason string
	// budgets are the claim's budgets at the death that runs the budget out.
	budgets supervise.Budgets
}

var budgetDeaths = []budgetDeath{
	{name: "each run dies idle a minute after its ready", reason: "launch failures ran out",
		budgets: supervise.Budgets{LaunchFailures: 2}},
	{name: "each run dies in a turn a minute after its ready", inTurn: true, reason: "deaths with work outstanding ran out",
		budgets: supervise.Budgets{LaunchFailures: 1, Deaths: 2}},
}

// budgetRig runs the supervisor for one claim, which it writes to the test's claim store, with the workflow told of
// its durable states on a real Postgres database as the daemon tells it, and logs the supervisor's lines to logs.
type budgetRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	claims  *outboxClaimStore
	sup     *supervisor
	rt      *fake.Runtime
	clock   *hourClock
	logs    *syncBuffer
	token   claim.Token
	machine *supervise.Machine
}

func newBudgetRig(t *testing.T, c supervise.Claim, issues ...record.Issue) *budgetRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, issue := range issues {
		putOutboxIssue(t, pool, records, issue)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	logs := &syncBuffer{}
	sup.deps.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st := openOutboxStore(t, pool)
	sup.store = st
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(),
		limits: sup.deps.Limits}).claimDurableState)
	machine, _, err := createPinnedForTest(t, sup, ctx, c)
	if err != nil {
		t.Fatalf("create the claim %s: %v", c.Token, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(c.Token, fake.NewConn())
	return &budgetRig{t: t, ctx: ctx, pool: pool, claims: sup.deps.Store.(*outboxClaimStore), sup: sup, rt: rt, clock: sup.deps.Clock.(*hourClock),
		logs: logs, token: c.Token, machine: machine}
}

func (r *budgetRig) must(ev supervise.Event) {
	r.t.Helper()
	if err := r.machine.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T: %v", ev, err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

// diesAfterEachReady launches the claim, and then budgetHoldLimit times brings it to ready and kills its process a
// minute later, in a turn where d says so. It answers the clock's time just before and just after the
// last death was handled.
func (r *budgetRig) diesAfterEachReady(d budgetDeath) (before, after time.Time) {
	r.t.Helper()
	r.must(supervise.RequestSpawn{Claim: r.token})
	for death := 1; death <= budgetHoldLimit; death++ {
		generation := r.machine.Claim().Generation
		r.must(supervise.StreamHello{Claim: r.token, Generation: generation})
		r.must(supervise.RequestRegister{Claim: r.token, Generation: generation, Session: "ses-1", SessionFile: "/tmp/ses-1.jsonl",
			CapabilityHash: []byte("capability")})
		r.must(supervise.RequestReady{Claim: r.token, Generation: generation, Session: "ses-1"})
		if d.inTurn {
			r.must(supervise.StreamTurnStart{Claim: r.token})
		}
		r.clock.pass(time.Minute)
		loc := r.machine.Claim().Locator
		if loc == nil {
			r.t.Fatalf("premise: run %d has no process to die", death)
		}
		before = r.clock.Now()
		_ = r.machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: before}})
		testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
		after = r.clock.Now()
	}
	return before, after
}

// holdLines answers the controller hold lines the supervisor logged, as their reason and until.
func (r *budgetRig) holdLines() [][2]string {
	r.t.Helper()
	var held [][2]string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if line == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			r.t.Fatalf("a log line is no JSON: %q: %v", line, err)
		}
		if fields["msg"] != controllerBudgetHoldLine {
			continue
		}
		reason, _ := fields["reason"].(string)
		until, _ := fields["until"].(string)
		held = append(held, [2]string{reason, until})
	}
	return held
}

// The project's controller never ends on a failure budget, through the daemon's supervisor with the workflow on a
// Postgres database. A controller whose process dies within an hour of each ready, idle or in a turn of its task,
// spends its launch failures or its deaths with work outstanding, and where either runs out its claim stays: its
// launch is held for the hour, the supervisor logs the hold with the budget that ran out and the time of the next
// launch, and at that time the controller is launched again. Before, the claim ended with the budget's sentence,
// and under controller: daemon the keeper retried it on fresh budgets after one to thirty minutes.
func TestTheControllerIsHeldWhereAFailureBudgetWouldEndItAndLaunchedAgainAfterTheHour(t *testing.T) {
	t.Parallel()
	for _, tc := range budgetDeaths {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := claim.ControllerToken("legion")
			r := newBudgetRig(t, supervise.Claim{Token: token, Project: "legion", Role: claim.RoleController, State: supervise.StateQueued})
			before, after := r.diesAfterEachReady(tc)

			got := r.machine.Claim()
			launches := len(launchesOf(r.rt, token))
			if got.State != supervise.StateLaunching || got.Locator != nil || got.Failure != "" || got.FailureCause != "" {
				t.Fatalf("after %d deaths and %d launches the controller is %s over %+v with failure %q (cause %q) and budgets %+v, want it "+
					"launching with no process and no failure: its %s, and the controller never ends on a failure budget",
					budgetHoldLimit, launches, got.State, got.Locator, got.Failure, got.FailureCause, got.Budgets, tc.reason)
			}
			if launches != budgetHoldLimit {
				t.Fatalf("the controller was launched %d times, want %d: once, and again after the death the budget did not end", launches, budgetHoldLimit)
			}
			if got.Budgets != tc.budgets {
				t.Fatalf("the held controller's budgets are %+v, want %+v", got.Budgets, tc.budgets)
			}
			stored, found, err := r.claims.ReadClaim(r.ctx, token)
			if err != nil || !found || stored.State != supervise.StateLaunching || stored.Failure != "" {
				t.Fatalf("the store holds the controller %s with failure %q (found %t, read error %v), want it launching with no failure",
					stored.State, stored.Failure, found, err)
			}
			held := r.machine.View().WakeWaiting
			if held == nil || held.Kind != supervise.WakeLaunchHeld {
				t.Fatalf("the controller's view names the wake %+v, want its launch held", held)
			}
			until := held.At
			if until.Before(before.Add(launchFailureHour)) || until.After(after.Add(launchFailureHour)) {
				t.Fatalf("the controller's launch is held until %s, want an hour after its last death, between %s and %s",
					until, before.Add(launchFailureHour), after.Add(launchFailureHour))
			}
			lines := r.holdLines()
			if len(lines) != 1 || lines[0][0] != tc.reason {
				t.Fatalf("the hold lines name %q, want one naming the reason %q", lines, tc.reason)
			}
			if logged, err := time.Parse(time.RFC3339Nano, lines[0][1]); err != nil || !logged.Equal(until) {
				t.Fatalf("the hold line names until %q (%v), want %s, the time of the next launch", lines[0][1], err, until)
			}

			// The hour clock fires only the timers due within a second of until, so the launch after it shows the hold's
			// timer was armed for the time the view and the line name.
			r.clock.passTheHold(until)
			testwait.Eventually(t, "the controller to launch again after the hour", func() bool {
				return len(launchesOf(r.rt, token)) == budgetHoldLimit+1
			})
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			if got := r.machine.Claim(); got.State == supervise.StateFailed || got.Failure != "" {
				t.Fatalf("after the hour the controller is %s with failure %q, want it launched again with no failure", got.State, got.Failure)
			}
		})
	}
}

// Control: a phase worker whose runs die the same ways at the same limit still ends, with the budget's sentence,
// its launch is not held, and its architect is told of the failure by a worker-died notice.
func TestAWorkerAtTheControllersLimitStillEndsAndItsArchitectIsTold(t *testing.T) {
	t.Parallel()
	for _, tc := range budgetDeaths {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}
			token := mustClaimToken(t, issue.Key, claim.RolePlanner)
			r := newBudgetRig(t, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner,
				State: supervise.StateQueued}, issue)
			r.diesAfterEachReady(tc)

			got := r.machine.Claim()
			if got.State != supervise.StateFailed || !strings.HasPrefix(got.Failure, tc.reason) {
				t.Fatalf("after %d deaths the planner is %s with failure %q and budgets %+v, want it failed as its %s",
					budgetHoldLimit, got.State, got.Failure, got.Budgets, tc.reason)
			}
			if launches := len(launchesOf(r.rt, token)); launches != budgetHoldLimit {
				t.Fatalf("the planner was launched %d times, want %d", launches, budgetHoldLimit)
			}
			if lines := r.holdLines(); len(lines) != 0 {
				t.Fatalf("the planner's failure logged the controller's hold %q", lines)
			}
			var told []toldNotice
			testwait.Eventually(t, "the failure's notice to be written", func() bool {
				told = plainCauseNotices(t, r.pool)
				return len(told) >= 1
			})
			if len(told) != 1 || told[0].outbox != string(record.OutboxKindNotice) || told[0].kind != "worker-died" ||
				told[0].failure == nil || !strings.HasPrefix(told[0].failure.Detail, tc.reason) {
				t.Fatalf("the failure wrote %+v, want one worker-died notice to the architect whose failure detail starts %q", told, tc.reason)
			}
		})
	}
}

// budgetHoldSeen passes the daemon's lines on, and sends the until of each controller hold line to held and counts
// the keeper's lines that say the controller stopped.
type budgetHoldSeen struct {
	slog.Handler
	held    chan<- time.Time
	stopped *atomic.Int32
}

func (h budgetHoldSeen) Handle(ctx context.Context, r slog.Record) error {
	switch r.Message {
	case controllerBudgetHoldLine:
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "until" && a.Value.Kind() == slog.KindTime {
				select {
				case h.held <- a.Value.Time():
				default:
				}
			}
			return true
		})
	case keeperStoppedLine:
		h.stopped.Add(1)
	}
	return h.Handler.Handle(ctx, r)
}

func (h budgetHoldSeen) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h budgetHoldSeen) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

// Under controller: daemon, a controller whose launches are refused until its launch failures run out is held, not
// failed, so the keeper, which retries only a failed controller, leaves it alone, whatever its ticks; at the end of
// the hour the hold launches it again.
func TestTheKeeperLeavesAControllerHeldPastItsBudgetToTheHold(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	refused := errors.New("the cluster refused the Sandbox")
	for range cfg.LaunchFailureLimit {
		rt.ScriptSpawn(fake.SpawnResult{Err: refused})
	}
	o := fakeRuntime(rt, &built{})
	clock := &hourClock{}
	ticks := make(chan time.Time)
	o.orphanSweep, o.controllerRetry, o.clock, o.keeperTicks = 50*time.Millisecond, 200*time.Millisecond, clock, ticks
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	held := make(chan time.Time, 1)
	stopped := &atomic.Int32{}
	d := startDaemonLogging(t, cfg, o, slog.New(budgetHoldSeen{Handler: quietLogger().Handler(), held: held, stopped: stopped}))
	until := testwait.Receive(t, "the controller's launch to be held past its launch failures", (<-chan time.Time)(held))

	for range 3 {
		sendKeeperTick(t, ticks)
	}
	if spawns := controllerSpawns(rt, token); spawns != cfg.LaunchFailureLimit {
		t.Fatalf("while its launch is held the controller was spawned %d times, want the %d refused", spawns, cfg.LaunchFailureLimit)
	}
	if n := stopped.Load(); n != 0 {
		t.Fatalf("the keeper logged %d times that the controller stopped, want none: the controller is held, not failed", n)
	}
	if c := d.claim(token); c.State != "starting" || c.Failure != nil {
		t.Fatalf("the held controller's claim reads %s with failure %+v, want it starting, the word of a launching claim, with no failure",
			c.State, c.Failure)
	}

	clock.passTheHold(until)
	testwait.Eventually(t, "the hold to launch the controller again after the hour", func() bool {
		return controllerSpawns(rt, token) == cfg.LaunchFailureLimit+1
	})
	sendKeeperTick(t, ticks)
	if n := stopped.Load(); n != 0 {
		t.Fatalf("the keeper logged %d times that the controller stopped, want none", n)
	}
}
