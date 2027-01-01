package daemon

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A tester's own checks of the news rule (INFRA-8609). The promise: once an agent can work again and every row has come
// to rest, it was told of the newest approved version, once; a person's stop of it holds through every look at the news;
// and the looks come to rest.

type judgeAgent int

const (
	judgeTypedArchitect judgeAgent = iota
	judgeCommandArchitect
	judgeTypedWorker
)

func (a judgeAgent) String() string {
	switch a {
	case judgeTypedArchitect:
		return "typed architect"
	case judgeCommandArchitect:
		return "architect by command"
	}
	return "typed reviewer"
}

const (
	judgeLastVersion = 9
	judgeRestRounds  = 12
	judgeSeeds       = 40
)

type newsJudge struct {
	*newsRuleRig
	t         *testing.T
	agent     judgeAgent
	role      claim.Role
	audience  record.DesignAudience
	byCommand bool
	latest    int
	approved  int
	entry     int64
	stopped   bool
	stopGen   uint64
	restarts  int
	steps     []string
	walk      []string
	sentSeen  int
	toldBy    map[int]string
	ready     map[string]bool
	violation string
	kind      string
	worker    *supervise.Machine
}

func newJudge(t *testing.T, agent judgeAgent) *newsJudge {
	t.Helper()
	j := &newsJudge{t: t, agent: agent, latest: 4, approved: 4, entry: 1, toldBy: map[int]string{}, ready: map[string]bool{}}
	switch agent {
	case judgeTypedArchitect, judgeCommandArchitect:
		j.newsRuleRig = newNewsRuleRig(t, agent == judgeCommandArchitect)
		j.role, j.audience, j.byCommand = claim.RoleArchitect, record.AudienceArchitect, agent == judgeCommandArchitect
	default:
		r := &newsRuleRig{newsPathRig: newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing}),
			token: mustClaimToken(t, pathRoot, claim.RoleReviewer)}
		st := r.sup.deps.Store.(*store.Store)
		r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(st), st.LiftClaimStop
		r.runner.reportSender = r.send
		r.told(pathRoot, record.AudienceHolder, 4)
		r.told(pathRoot, record.AudienceArchitect, 4)
		r.machine, _, _ = r.reviewerBetweenTurns(pathRoot)
		r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
		j.newsRuleRig = r
		j.role, j.audience = claim.RoleReviewer, record.AudienceHolder
	}
	j.sentSeen = len(j.sent)
	if took := j.toldVersion(); took != 4 {
		t.Fatalf("UNKNOWN: the %s took version %d at the start, want 4", agent, took)
	}
	return j
}

func (j *newsJudge) toldVersion() int {
	j.t.Helper()
	took, _ := j.toldOf(pathRoot, j.audience).Took(record.DesignStepSpec)
	return took
}

func (j *newsJudge) settle() {
	j.t.Helper()
	if machine, found := j.sup.Machine(j.token); found {
		j.machine = machine
		testwait.Returns(j.t, "the machine's decisions in flight to end", machine.Wait)
	}
	if j.worker != nil {
		testwait.Returns(j.t, "the worker's decisions in flight to end", j.worker.Wait)
	}
}

func (j *newsJudge) claimNow() supervise.Claim {
	j.t.Helper()
	j.settle()
	return j.machine.Claim()
}

// waiting counts the looks at the news, the starts of news of the agent, and the messages that wait.
func (j *newsJudge) waiting() (looks, starts, messages int) {
	j.t.Helper()
	return len(j.held(ofKind(record.OutboxKindDesignChanges))), len(j.held(startOf(pathRoot, j.role, true))),
		len(j.held(ofKind(record.OutboxKindAgentMessage)))
}

func (j *newsJudge) looksSeen() int {
	j.t.Helper()
	j.observe()
	n := 0
	for _, row := range j.seen {
		if row.kind == record.OutboxKindDesignChanges {
			n++
		}
	}
	return n
}

func untakenOf(held supervise.Claim) bool {
	p := held.Pending
	return p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero()
}

func (j *newsJudge) violate(kind, format string, args ...any) {
	j.t.Helper()
	if j.violation != "" {
		return
	}
	j.kind, j.violation = kind, fmt.Sprintf(format, args...)
	j.t.Logf("VIOLATION (%s): %s; steps %v", kind, j.violation, j.steps)
}

var judgeToldPair = regexp.MustCompile(`version (\d+), since `)

// versionsNamed reads the versions a text tells: each "version N, since ..." of an approved design.
func versionsNamed(text string) []int {
	var named []int
	for _, m := range judgeToldPair.FindAllStringSubmatch(text, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil {
			named = append(named, v)
		}
	}
	return named
}

func (j *newsJudge) enabled() []string {
	j.t.Helper()
	held := j.claimNow()
	gone := supervise.IsGone(held.State)
	var ops []string
	add := func(name string, n int) {
		for range n {
			ops = append(ops, name)
		}
	}
	if j.latest < judgeLastVersion {
		add("version", 1)
		add("version-approved", 3)
	}
	if j.latest > j.approved {
		add("approve", 3)
	}
	looks, starts, messages := j.waiting()
	if looks > 0 {
		add("looks", 4)
	}
	if starts > 0 {
		add("starts", 4)
		if j.latest < judgeLastVersion {
			add("begun", 2)
		}
	}
	if messages > 0 {
		add("messages", 2)
	}
	if !j.stopped {
		add("stop", 2)
	}
	if !j.stopped && held.State == supervise.StateIdle && (held.Pending == nil || !held.Pending.ConfirmedAt.IsZero()) {
		add("fail", 2)
	}
	if j.stopped || held.State == supervise.StateFailed {
		add("retry", 3)
	}
	if j.stopped {
		add("fresh", 2)
	}
	if !j.byCommand && !j.stopped && !gone && untakenOf(held) {
		add("take", 5)
	}
	if j.agent == judgeTypedArchitect && j.entry < 5 && !gone {
		add("task", 2)
	}
	if j.restarts == 0 {
		add("restart", 1)
	}
	return ops
}

func (j *newsJudge) do(name string) {
	j.t.Helper()
	j.steps = append(j.steps, name)
	switch name {
	case "version":
		j.latest++
		j.dispatchEvent(intake.DispatchArtifactVersion, j.latest)
	case "approve":
		j.approved = j.latest
		j.dispatchEvent(intake.DispatchArtifactApproved, j.latest)
	case "version-approved":
		j.latest++
		j.approved = j.latest
		j.approves(j.latest)
	case "looks":
		j.runs(record.OutboxKindDesignChanges)
	case "starts":
		j.runs(record.OutboxKindSupervise)
	case "messages":
		j.runs(record.OutboxKindAgentMessage)
	case "begun":
		j.begun()
	case "stop":
		j.personStops()
	case "fail":
		j.fails()
	case "retry":
		j.personStarts(supervise.RequestAskedRetry{Claim: j.token, By: supervise.AskedByOperator})
	case "fresh":
		j.personStarts(supervise.RequestFreshSession{Claim: j.token, By: supervise.AskedByOperator})
	case "take":
		j.take()
	case "task":
		j.stepTask()
	case "restart":
		j.restart()
	default:
		j.t.Fatalf("no step %q", name)
	}
	j.afterStep(name)
}

// afterStep checks the stop and the messages, and lets a session the daemon launched answer and say that it is ready.
func (j *newsJudge) afterStep(name string) {
	j.t.Helper()
	held := j.claimNow()
	if j.stopped && (!held.StopHolds() || held.Generation != j.stopGen || held.State != supervise.StateQueued) {
		j.violate("stop", "after %q the %s that a person stopped at launch %d is %s at launch %d, and its stop holds: %t", name, j.agent,
			j.stopGen, held.State, held.Generation, held.StopHolds())
	}
	for _, msg := range j.sent[j.sentSeen:] {
		for _, v := range versionsNamed(msg.Text) {
			if key, told := j.toldBy[v]; told && key != msg.IdempotencyKey {
				j.violate("twice", "after %q the %s heard version %d in a second message (%s, then %s): %.300q", name, j.agent, v, key,
					msg.IdempotencyKey, msg.Text)
			}
			j.toldBy[v] = msg.IdempotencyKey
		}
	}
	j.sentSeen = len(j.sent)
	if !j.stopped && held.State == supervise.StateLaunching {
		j.comeUp()
	}
}

func (j *newsJudge) personStops() {
	j.t.Helper()
	if err := j.machine.Handle(j.ctx, supervise.RequestStop{Claim: j.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		j.t.Fatalf("a person's stop of the %s: %v", j.agent, err)
	}
	held := j.claimNow()
	if !held.StopHolds() || held.State != supervise.StateQueued {
		j.violate("unknown", "UNKNOWN: a person's stop left the %s %s, and its stop holds: %t; want it queued under the stop", j.agent,
			held.State, held.StopHolds())
	}
	j.stopped, j.stopGen = true, held.Generation
}

func (j *newsJudge) fails() {
	j.t.Helper()
	held := j.claimNow()
	if err := j.machine.Handle(j.ctx, supervise.RequestTurnOutcome{Claim: j.token, Generation: held.Generation,
		Sequence: uint64(100 + len(j.steps)), Refused: true, Message: refusal400, HTTPStatus: 400, Unprompted: true}); err != nil {
		j.t.Logf("OBSERVED: the refusal of the %s: %v", j.agent, err)
	}
	if now := j.claimNow(); now.State != supervise.StateFailed {
		j.t.Logf("OBSERVED: a refusal that cannot clear left the %s %s", j.agent, now.State)
	}
}

// personStarts is a person's retry or fresh session: it lifts a person's stop, and brings a failed agent back.
func (j *newsJudge) personStarts(request supervise.Event) {
	j.t.Helper()
	j.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	if err := j.machine.Handle(j.ctx, request); err != nil {
		j.t.Fatalf("a person's %T of the %s: %v", request, j.agent, err)
	}
	j.stopped = false
	j.comeUp()
}

// comeUp lets the agent's session answer and say that it is ready.
func (j *newsJudge) comeUp() {
	j.t.Helper()
	j.settle()
	machine, _ := j.connect(pathRoot, j.role)
	j.machine = machine
	if j.role == claim.RoleArchitect {
		launch := machine.Claim().Generation
		key := fmt.Sprintf("supervise:%s:%d:ready", j.token, launch)
		if !j.ready[key] {
			j.ready[key] = true
			applyFact(j.t, j.pool, "supervise", key, intake.ClaimReady{Issue: pathRoot, Role: j.role, Launch: launch}, j.engine, j.admission)
		}
	}
	j.settle()
}

// take lets the agent's turn take the typed task it holds. It must not tell a version the agent was told already.
func (j *newsJudge) take() {
	j.t.Helper()
	held := j.claimNow()
	p := held.Pending
	if p == nil {
		return
	}
	before := j.toldVersion()
	for _, v := range versionsNamed(p.Task) {
		if v <= before {
			j.violate("twice", "the %s takes a task that tells version %d, and it was told version %d already: %.400q", j.agent, v, before, p.Task)
			return
		}
	}
	j.t.Logf("OBSERVED: the %s takes %.160q", j.agent, p.Task)
	j.startTurn(j.machine)
	endTurn(j.ctx, j.t, j.machine, j.token)
	j.settle()
}

// stepTask writes a new task of the architect's step and runs its start. It is a person's start: it lifts a stop.
func (j *newsJudge) stepTask() {
	j.t.Helper()
	j.entry++
	task := fmt.Sprintf("Carry the tree on, part %d.", j.entry)
	j.architectRow(j.entry, task)
	j.queueArchitectStart(record.SuperviseRequest{Task: task, Entry: j.entry})
	j.stopped = false
	j.runs(record.OutboxKindSupervise)
}

// begun runs a start of news of the agent, and before its end is written, a person approves a newer version and the
// looks run.
func (j *newsJudge) begun() {
	j.t.Helper()
	starts := j.held(startOf(pathRoot, j.role, true))
	if len(starts) == 0 {
		return
	}
	start := starts[0].id
	reached := false
	j.runner.failFinish = func(row record.OutboxRow) error {
		if row.ID != start || reached {
			return nil
		}
		reached = true
		j.latest++
		j.approved = j.latest
		j.approves(j.latest)
		for _, look := range j.held(ofKind(record.OutboxKindDesignChanges)) {
			runLeased(j.t, j.runner, look.id)
		}
		return nil
	}
	j.later(time.Hour)
	runLeased(j.t, j.runner, start)
	j.runner.failFinish = nil
	if !reached {
		j.t.Logf("OBSERVED: the start of news %d did not reach its end", start)
	}
}

// restart stops the daemon and boots it again: the claims come back from the store, and the boot looks at the owed news.
func (j *newsJudge) restart() {
	j.t.Helper()
	j.restarts++
	j.restartDaemon()
	machine, _ := j.reconnect(pathRoot, j.role, false)
	j.machine = machine
	if held := machine.Claim(); !supervise.IsGone(held.State) && !held.StopHolds() && held.State != supervise.StateQueued {
		j.hello(machine)
	}
	j.sweepNews()
}

// rest runs every row that waits, with no step from outside, and lets a typed agent that can work take its tasks.
func (j *newsJudge) rest(stage string) {
	j.t.Helper()
	for range judgeRestRounds {
		j.later(time.Hour)
		j.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
		j.afterStep(stage)
		if j.violation != "" {
			return
		}
		held := j.claimNow()
		works := !j.stopped && !supervise.IsGone(held.State)
		if works && !j.byCommand && untakenOf(held) {
			j.take()
			j.afterStep(stage)
			continue
		}
		looks, starts, messages := j.waiting()
		if looks+starts == 0 && (messages == 0 || !works) {
			return
		}
	}
	looks, starts, messages := j.waiting()
	j.violate("rest", "%s: after %d rounds with no step from outside %d looks, %d starts of news and %d messages still wait", stage,
		judgeRestRounds, looks, starts, messages)
}

// playNewsJudge plays a random walk of seed, or the steps given, then lets every row rest, starts the agent again where
// a person stopped it or it failed, and checks what it was told.
func playNewsJudge(t *testing.T, agent judgeAgent, seed uint64, fixed []string) *newsJudge {
	t.Helper()
	j := newJudge(t, agent)
	if fixed == nil {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		for range 10 + rng.IntN(14) {
			ops := j.enabled()
			name := ops[rng.IntN(len(ops))]
			j.walk = append(j.walk, name)
			j.do(name)
			if j.violation != "" {
				return j
			}
		}
	} else {
		for _, name := range fixed {
			if !slices.Contains(j.enabled(), name) {
				continue
			}
			j.walk = append(j.walk, name)
			j.do(name)
			if j.violation != "" {
				return j
			}
		}
	}
	if j.latest > j.approved {
		j.do("approve")
	}
	j.rest("rest")
	if j.violation != "" {
		return j
	}
	if held := j.claimNow(); j.stopped || held.State == supervise.StateFailed {
		j.do("retry")
		j.rest("rest after a person's start")
		if j.violation != "" {
			return j
		}
	}
	if took := j.toldVersion(); took != j.approved {
		looks, starts, messages := j.waiting()
		held := j.claimNow()
		j.violate("told", "the %s can work (%s, holds %+v) and everything rests, and it was told version %d, not the newest approved version %d; %d looks, %d starts, %d messages wait",
			j.agent, held.State, held.Pending, took, j.approved, looks, starts, messages)
		return j
	}
	if looks, bound := j.looksSeen(), 4*len(j.steps)+8; looks > bound {
		j.violate("bound", "%d looks at the news ran for %d steps, more than the bound %d", looks, len(j.steps), bound)
	}
	return j
}

// shrinkNewsJudge drops one step at a time from a walk that breaks the promise, and keeps each drop that breaks it the
// same way.
func shrinkNewsJudge(t *testing.T, agent judgeAgent, seed uint64, walk []string, kind string) []string {
	best := slices.Clone(walk)
	tries := 0
	for i := 0; i < len(best) && tries < 30; {
		candidate := slices.Delete(slices.Clone(best), i, i+1)
		tries++
		again := ""
		t.Run(fmt.Sprintf("shrink-%d", tries), func(t *testing.T) {
			again = playNewsJudge(t, agent, seed, candidate).kind
		})
		if again == kind {
			best = candidate
			continue
		}
		i++
	}
	return best
}

// TestNewsJudgeRandomOrders: random walks of versions, approvals, a gate that closes and opens, refusals that fail the
// agent, a person's retries, fresh sessions and stops, typed tasks that wait, are taken or are withdrawn, starts of
// news that run or whose end is not written yet, and a restart of the daemon. Then every row runs until none is left.
func TestNewsJudgeRandomOrders(t *testing.T) {
	t.Parallel()
	for _, agent := range []judgeAgent{judgeTypedArchitect, judgeCommandArchitect, judgeTypedWorker} {
		t.Run(agent.String(), func(t *testing.T) {
			t.Parallel()
			var shrunk atomic.Int32
			for seed := range judgeSeeds {
				t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
					t.Parallel()
					j := playNewsJudge(t, agent, uint64(seed), nil)
					if j.violation == "" {
						t.Logf("OBSERVED: %d steps %v, %d looks, told version %d of %d", len(j.steps), j.steps, j.looksSeen(), j.toldVersion(), j.approved)
						return
					}
					walk, kind, violation, steps := j.walk, j.kind, j.violation, j.steps
					shortest := walk
					if shrunk.Add(1) <= 2 {
						shortest = shrinkNewsJudge(t, agent, uint64(seed), walk, kind)
					}
					t.Fatalf("seed %d broke the promise (%s): %s; steps %v; shortest walk found %v", seed, kind, violation, steps, shortest)
				})
			}
		})
	}
}

func (j *newsJudge) gateClosesAndOpens() {
	j.t.Helper()
	j.dispatchEvent(intake.DispatchArtifactChangesRequested, j.latest)
	j.dispatchEvent(intake.DispatchArtifactApproved, j.latest)
}

// aWorkerTakesItsTask hands the root's implementation over: the tester starts and its turn takes its typed task.
func (j *newsJudge) aWorkerTakesItsTask() claim.Token {
	j.t.Helper()
	token := mustClaimToken(j.t, pathRoot, claim.RoleTester)
	j.complete(pathRoot)
	j.later(time.Hour)
	j.run(startOf(pathRoot, claim.RoleTester, false))
	tester, _ := j.connect(pathRoot, claim.RoleTester)
	j.worker = tester
	j.delivered(tester)
	j.startTurn(tester)
	endTurn(j.ctx, j.t, tester, token)
	testwait.Returns(j.t, "the tester's decisions in flight to end", tester.Wait)
	return token
}

func (j *newsJudge) workerHandles(ev supervise.Event) {
	j.t.Helper()
	if err := j.worker.Handle(j.ctx, ev); err != nil {
		j.t.Fatalf("the tester handles %T: %v", ev, err)
	}
	testwait.Returns(j.t, "the tester's decisions in flight to end", j.worker.Wait)
}

// TestNewsJudgeAPersonsStopHoldsThroughEveryLook: a person stops the architect. Looks at the news come from every
// cause: an approval, a look nobody asked for, the boot's look after a restart, a gate that closes and opens, a worker of
// the tree that takes its typed task, a person's lift of the worker's stop, a failed worker that comes back, and a newer
// approval. The architect stays stopped through all of them, and hears of the newest version when a person starts it
// again: by a retry, a fresh session, or a new task of its step.
func TestNewsJudgeAPersonsStopHoldsThroughEveryLook(t *testing.T) {
	t.Parallel()
	for _, agent := range []judgeAgent{judgeTypedArchitect, judgeCommandArchitect} {
		for _, start := range []string{"retry", "fresh", "task"} {
			if start == "task" && agent != judgeTypedArchitect {
				continue
			}
			t.Run(fmt.Sprintf("%s, started again by %s", agent, start), func(t *testing.T) {
				t.Parallel()
				j := newJudge(t, agent)
				j.do("stop")
				if j.violation != "" {
					t.Fatal(j.violation)
				}
				var tester claim.Token
				causes := []struct {
					name  string
					typed bool
					cause func()
				}{
					{name: "an approval", cause: func() { j.do("version-approved") }},
					{name: "a look nobody in the tree asked for", cause: func() {
						j.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(j.ctx, j.records, tx, pathRoot, time.Now().UTC()) })
					}},
					{name: "the boot's look after a restart", cause: func() { j.do("restart") }},
					{name: "the gate closes and opens", cause: j.gateClosesAndOpens},
					{name: "a worker of the tree takes its typed task", typed: true, cause: func() { tester = j.aWorkerTakesItsTask() }},
					{name: "a person's lift of the worker's stop", typed: true, cause: func() {
						j.workerHandles(supervise.RequestStop{Claim: tester, By: supervise.AskedByOperator, Asked: true})
						j.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
						j.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
						j.workerHandles(supervise.RequestAskedRetry{Claim: tester, By: supervise.AskedByOperator})
						j.worker, _ = j.connect(pathRoot, claim.RoleTester)
					}},
					{name: "a failed worker comes back", typed: true, cause: func() {
						j.workerHandles(supervise.RequestTurnOutcome{Claim: tester, Generation: j.worker.Claim().Generation, Sequence: 300,
							Refused: true, Message: refusal400, HTTPStatus: 400, Unprompted: true})
						if state := j.worker.Claim().State; state != supervise.StateFailed {
							t.Logf("OBSERVED: a refusal that cannot clear left the tester %s", state)
							return
						}
						j.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
						j.workerHandles(supervise.RequestAskedRetry{Claim: tester, By: supervise.AskedByOperator})
						j.worker, _ = j.connect(pathRoot, claim.RoleTester)
					}},
					{name: "a newer approval", cause: func() { j.do("version-approved") }},
				}
				for _, c := range causes {
					if c.typed && agent != judgeTypedArchitect {
						continue
					}
					before := j.looksSeen()
					c.cause()
					for range 2 {
						j.later(time.Hour)
						j.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
					}
					j.afterStep(c.name)
					if j.violation != "" {
						t.Fatalf("after %s: %s", c.name, j.violation)
					}
					if took := j.toldVersion(); took != 4 {
						t.Fatalf("after %s the %s that a person stopped was told version %d, want version 4 until a person starts it", c.name, agent, took)
					}
					t.Logf("OBSERVED: after %s, %d more looks ran; the %s stays stopped at launch %d", c.name, j.looksSeen()-before, agent, j.stopGen)
				}
				if j.looksSeen() == 0 {
					t.Fatal("UNKNOWN: no look at the news ran while the architect was stopped")
				}
				j.do(start)
				j.rest("after a person's start")
				if j.violation != "" {
					t.Fatal(j.violation)
				}
				if took := j.toldVersion(); took != j.approved {
					t.Fatalf("a person started the %s again by %s, and it was told version %d, not the newest approved version %d", agent, start, took, j.approved)
				}
			})
		}
	}
}

func judgeDeadlock(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock detected"))
}

func judgeDeadlocks(t *testing.T, r *newsPathRig) int64 {
	t.Helper()
	var n int64
	if err := r.pool.QueryRow(r.ctx, `select coalesce(deadlocks, 0) from pg_stat_database where datname = current_database()`).Scan(&n); err != nil {
		t.Fatalf("read the deadlocks of the database: %v", err)
	}
	return n
}

// judgeHeldLook queues a look at the news, and opens a write that finds it waiting and holds it (DesignNewsWaiting).
func judgeHeldLook(t *testing.T) (*newsRuleRig, []pathRow, pgx.Tx) {
	t.Helper()
	r := newNewsRuleRig(t, false)
	r.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(r.ctx, r.records, tx, pathRoot, time.Now().UTC()) })
	looks := r.held(ofKind(record.OutboxKindDesignChanges))
	if len(looks) != 1 {
		t.Fatalf("UNKNOWN: %d looks wait, want one", len(looks))
	}
	writer, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	waiting, err := r.records.DesignNewsWaiting(r.ctx, writer, pathRoot, time.Now().UTC())
	if err != nil || !waiting {
		t.Fatalf("UNKNOWN: the write reads whether a look waits: %t, %v; want the look that waits", waiting, err)
	}
	return r, looks, writer
}

// TestNewsJudgeALookAWriteFoundWaitingBeginsOnlyAfterThatWrite: a write that finds a look waiting leaves its news to that
// look. The look must not begin before the write ends, or it reads the claims without the write.
func TestNewsJudgeALookAWriteFoundWaitingBeginsOnlyAfterThatWrite(t *testing.T) {
	t.Parallel()
	r, looks, writer := judgeHeldLook(t)
	var claimed atomic.Bool
	began := make(chan error, 1)
	go func() {
		began <- store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, ok, err := r.records.ClaimRow(ctx, tx, looks[0].id, time.Now().Add(time.Hour).UTC(), time.Minute)
			claimed.Store(ok)
			return err
		})
	}()
	select {
	case err := <-began:
		t.Fatalf("the look began (claimed %t, %v) while the write that found it waiting had not ended: it reads the claims before that write can be seen",
			claimed.Load(), err)
	case <-time.After(3 * time.Second):
	}
	if err := writer.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-began:
		if err != nil || !claimed.Load() {
			t.Fatalf("after the write ended the look did not begin: claimed %t, %v", claimed.Load(), err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the look did not begin a minute after the write ended")
	}
}

// TestNewsJudgeASecondWriteDoesNotWaitForTheLookTheFirstHolds: a second write beside the first does not wait for the look
// that the first holds, since a claim's write asks with its claim locked: it queues a look of its own.
func TestNewsJudgeASecondWriteDoesNotWaitForTheLookTheFirstHolds(t *testing.T) {
	t.Parallel()
	r, _, _ := judgeHeldLook(t)
	second := make(chan error, 1)
	go func() {
		second <- store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.QueueDesignNews(ctx, r.records, tx, pathRoot, time.Now().UTC())
		})
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("the second write's look: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a second write waited for the look that the first write holds: with its claim locked, that is a deadlock")
	}
	if got := len(r.held(ofKind(record.OutboxKindDesignChanges))); got != 2 {
		t.Fatalf("beside the look the first write holds, the second write left %d looks, want a look of its own beside it", got)
	}
}

// TestNewsJudgeAClaimBackBesideAWorkflowStopDoesNotDeadlock: a transaction of the workflow holds the look that waits,
// and then stops the architect's claim, as the stop of an issue that leaves the workflow does. Beside it a person's
// retry brings the failed architect back: its write locks the claim and asks for the look. Neither may wait on the other.
func TestNewsJudgeAClaimBackBesideAWorkflowStopDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	r := newNewsRuleRig(t, false)
	r.anErrorThatCannotClearFailsIt()
	r.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(r.ctx, r.records, tx, pathRoot, time.Now().UTC()) })
	if looks := r.held(ofKind(record.OutboxKindDesignChanges)); len(looks) != 1 {
		t.Fatalf("UNKNOWN: %d looks wait, want one", len(looks))
	}
	deadlocks := judgeDeadlocks(t, r.newsPathRig)
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	workflow, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workflow.Rollback(context.Background()) }()
	if err := record.QueueDesignNews(r.ctx, r.records, workflow, pathRoot, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	back := make(chan error, 1)
	go func() {
		back <- r.machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
	}()
	time.Sleep(1500 * time.Millisecond)
	stopErr := store.QueueClaimStop(r.ctx, workflow, r.token, func() (int64, error) {
		row, err := record.NewOutboxRow(pathRoot, record.SuperviseRequest{Op: "end_session", Tree: pathRoot, Role: claim.RoleArchitect,
			Generation: 1, Reason: "the judge's stop of the workflow"}, time.Now().UTC())
		if err != nil {
			return 0, err
		}
		return r.records.EnqueueID(r.ctx, workflow, row)
	})
	var commitErr error
	if stopErr == nil {
		commitErr = workflow.Commit(r.ctx)
	}
	var backErr error
	select {
	case backErr = <-back:
	case <-time.After(2 * time.Minute):
		t.Fatal("the retry's write did not end in two minutes")
	}
	t.Logf("OBSERVED: the workflow's stop %v, its commit %v, the retry %v", stopErr, commitErr, backErr)
	for _, err := range []error{stopErr, commitErr, backErr} {
		if judgeDeadlock(err) {
			t.Fatalf("the claim's write and the workflow's stop deadlocked: %v", err)
		}
	}
	for range 10 {
		if n := judgeDeadlocks(t, r.newsPathRig); n > deadlocks {
			t.Fatalf("PostgreSQL counted %d deadlocks in this database, %d before the two writes", n, deadlocks)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if looks := r.held(ofKind(record.OutboxKindDesignChanges)); len(looks) == 0 {
		t.Fatal("no look waits after the claim came back and the workflow's write ended")
	}
}

// TestNewsJudgeTwoAtOnceAClaimBackAnApprovalAndALookThatBegins: a person's retry brings the failed architect back, a
// person approves version 5, and a look that waited begins, all at once in real transactions. Then everything rests with
// no other write, and the architect was told of version 5.
func TestNewsJudgeTwoAtOnceAClaimBackAnApprovalAndALookThatBegins(t *testing.T) {
	t.Parallel()
	for round := range 8 {
		t.Run(fmt.Sprintf("round-%d", round), func(t *testing.T) {
			t.Parallel()
			j := newJudge(t, judgeTypedArchitect)
			j.do("fail")
			if state := j.claimNow().State; state != supervise.StateFailed {
				t.Fatalf("UNKNOWN: the architect is %s, want failed", state)
			}
			j.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(j.ctx, j.records, tx, pathRoot, time.Now().UTC()) })
			looks := j.held(ofKind(record.OutboxKindDesignChanges))
			deadlocks := judgeDeadlocks(t, j.newsPathRig)
			j.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
			j.later(time.Hour)
			machine := j.machine
			gate := make(chan struct{})
			errs := make(chan error, 8)
			var wg sync.WaitGroup
			wait := func(k int) { time.Sleep(time.Duration((round*5+k*3)%7) * time.Millisecond) }
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-gate
				wait(1)
				errs <- machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: j.token, By: supervise.AskedByOperator})
			}()
			go func() {
				defer wg.Done()
				<-gate
				wait(2)
				j.dispatchEvent(intake.DispatchArtifactVersion, 5)
				j.dispatchEvent(intake.DispatchArtifactApproved, 5)
			}()
			go func() {
				defer wg.Done()
				<-gate
				wait(3)
				for _, look := range looks {
					row, _, held := rowUnder(t, j.pool, look.id)
					if !held {
						continue
					}
					errs <- j.runner.runRow(context.Background(), row)
				}
			}()
			close(gate)
			wg.Wait()
			close(errs)
			for err := range errs {
				if judgeDeadlock(err) {
					t.Fatalf("a deadlock: %v", err)
				}
				if err != nil {
					t.Logf("OBSERVED: %v", err)
				}
			}
			j.latest, j.approved = 5, 5
			j.stopped = false
			j.comeUp()
			j.rest("rest after the writes at once")
			if j.violation != "" {
				t.Fatal(j.violation)
			}
			if n := judgeDeadlocks(t, j.newsPathRig); n > deadlocks {
				t.Fatalf("PostgreSQL counted %d deadlocks in this database, %d before", n, deadlocks)
			}
			if took := j.toldVersion(); took != 5 {
				t.Fatalf("the architect came back beside an approval and a look that began, and it was told version %d, not version 5; %d looks ran",
					took, j.looksSeen())
			}
		})
	}
}

// TestNewsJudgeAPersonsStopBesideALookAndAStartOfNews: a person stops the typed architect while the look of an approval
// and the start of news it queues run. However they interleave, the architect stays stopped, and hears of the version
// when a person starts it again.
func TestNewsJudgeAPersonsStopBesideALookAndAStartOfNews(t *testing.T) {
	t.Parallel()
	for round := range 8 {
		t.Run(fmt.Sprintf("round-%d", round), func(t *testing.T) {
			t.Parallel()
			j := newJudge(t, judgeTypedArchitect)
			j.latest, j.approved = 5, 5
			j.approves(5)
			machine := j.machine
			done := make(chan struct{})
			go func() {
				defer close(done)
				j.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			}()
			time.Sleep(time.Duration(round*40) * time.Millisecond)
			if err := machine.Handle(context.Background(), supervise.RequestStop{Claim: j.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
				t.Fatalf("a person's stop: %v", err)
			}
			<-done
			held := j.claimNow()
			if !held.StopHolds() {
				t.Fatalf("UNKNOWN: a person's stop left the architect %s, and its stop does not hold", held.State)
			}
			j.stopped, j.stopGen = true, held.Generation
			t.Logf("OBSERVED: stopped at launch %d in state %s, holding %+v", held.Generation, held.State, held.Pending)
			for range 3 {
				j.later(time.Hour)
				j.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
				j.afterStep("the rows after the stop")
				if j.violation != "" {
					t.Fatal(j.violation)
				}
			}
			j.do("retry")
			j.rest("after a person's retry")
			if j.violation != "" {
				t.Fatal(j.violation)
			}
			if took := j.toldVersion(); took != 5 {
				t.Fatalf("a person started the architect again, and it was told version %d, not version 5", took)
			}
		})
	}
}
