package daemon

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The tester's own checks of INFRA-8609: a step that a person's stop cancelled before the architect got it comes back
// with that person's retry, once. They use only what the rig of the architect's steps (newNewsRuleRig) gives, so that
// the same file runs on main, where it must fail.

// judgeRig is an architect that holds the task of step 2, which it has not taken, while the start of step 3 waits.
// It has all that the events below need: a board on which a wait that it declared ended, the launch gate of the
// daemon, a pause of the project, and a lift whose answer can be lost.
type judgeRig struct {
	*waitingStepRig
	st      *store.Store
	w       *workflowRuntime
	board   dispatch.WorkflowSnapshot
	service *pause.Service
	unheard atomic.Bool

	raised    []string          // the asks whose steps were raised, oldest first
	taken     []string          // the tasks the agent took, in order
	delivered map[string]string // each delivery seen at the agent, by its ID
	order     []string          // the IDs of delivered, in the order first seen
	events    []string
	faults    []string

	version, ids            int
	dispatchSeq             int64
	rootStopped, readmitted bool
	stepAfterTodo           bool
	takenAtStop, seenAtStop int
	cancelled               int
	liftedAfterCancel       bool
}

var errJudgeUnheard = errors.New("judge: the connection broke after the lift's commit")

func newJudgeRig(t *testing.T) *judgeRig {
	t.Helper()
	r := &judgeRig{waitingStepRig: &waitingStepRig{newsRuleRig: newNewsRuleRig(t, false)}, delivered: map[string]string{},
		version: 4, dispatchSeq: 50}
	r.st = r.sup.deps.Store.(*store.Store)
	r.board = answeredWait(pathRoot)
	client := answeredWaitBoard{Client: r.client, snapshot: r.board}
	r.runner.dispatch = client
	r.w = &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	r.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
		return r.w.waitTaskCurrent(ctx, c, id)
	}
	service, err := pause.New(pause.Options{Store: r.st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	r.service = service
	pauses := &projectPause{service: service, store: r.st, project: "LEGION", now: time.Now, log: quietLogger()}
	r.sup.deps.Paused, r.sup.deps.PauseStands, r.sup.deps.PauseLaunchOwed = service.Paused, pauses.pauseStands, pauses.launchOwed
	lift := r.sup.deps.LiftStop
	r.sup.deps.LiftStop = func(ctx context.Context, token claim.Token, mark int64) error {
		if err := lift(ctx, token, mark); err != nil {
			return err
		}
		if r.unheard.CompareAndSwap(true, false) {
			return errJudgeUnheard
		}
		return nil
	}
	launches := &workflowRuntime{pool: r.pool, records: r.records, dispatch: r.client, dispatchProject: "LEGION", log: quietLogger()}
	r.sup.deps.Store = gateLaunch(r.st, nil, launches.checkArchitectProcessStart)
	r.boots()
	r.hello(r.machine)
	if err := r.raiseStep(r.ctx, heldStepAsk); err != nil {
		t.Fatalf("raise step 2: %v", err)
	}
	r.runs(record.OutboxKindSupervise)
	if held := r.machine.Claim(); held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() || held.GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: the architect holds %+v at given entry %d, want the untaken task of entry 2", held.Pending, held.GivenEntryOf(claim.RoleArchitect))
	}
	if err := r.raiseStep(r.ctx, nextStepAsk); err != nil {
		t.Fatalf("raise step 3: %v", err)
	}
	r.runs(record.OutboxKindSupervise)
	if waits := r.waitingSteps(); waits != 1 || r.machine.Claim().GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: %d starts of step 3 wait, and the architect is given entry %d; want one start, and entry 2", waits,
			r.machine.Claim().GivenEntryOf(claim.RoleArchitect))
	}
	r.raised = []string{heldStepAsk, nextStepAsk}
	r.look()
	return r
}

// raiseStep raises the step that a person's answer to ask brings, as the daemon does (Engine.ResumeAwaitedRoot). It
// returns its error, so that it can run beside other work.
func (r *judgeRig) raiseStep(ctx context.Context, ask string) error {
	claims, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		return err
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Pods: claims}, quietLogger(), workflowtest.Core)
	at := time.Now().UTC()
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, r.root)
		if err != nil {
			return err
		}
		return engine.ResumeAwaitedRoot(ctx, tx, *root, record.Awaiting{Ask: ask, AnsweredBy: record.AnsweredByAsk, AnsweredAt: &at})
	})
}

func (r *judgeRig) note(format string, args ...any) {
	r.t.Helper()
	r.t.Logf("OBSERVED: "+format, args...)
}

func (r *judgeRig) settle() {
	r.t.Helper()
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

// look notes the task that the agent holds, if it reached the agent.
func (r *judgeRig) look() {
	if p := r.machine.Claim().Pending; p != nil && !p.DeliveredAt.IsZero() {
		if _, known := r.delivered[p.ID]; !known {
			r.delivered[p.ID] = p.Task
			r.order = append(r.order, p.ID)
		}
	}
}

// request gives the machine a person's request, two hours after the last, and returns its refusal.
func (r *judgeRig) request(ev supervise.Event) error {
	r.t.Helper()
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	err := r.machine.Handle(r.ctx, ev)
	r.settle()
	if err != nil {
		r.note("%T is refused: %v", ev, err)
	}
	r.look()
	return err
}

// takes lets the agent take the task that reached it, if it runs and holds one that it has not taken.
func (r *judgeRig) takes() bool {
	r.t.Helper()
	r.settle()
	held := r.machine.Claim()
	p := held.Pending
	if held.State != supervise.StateReady && held.State != supervise.StateIdle || p == nil || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		return false
	}
	r.look()
	if err := r.machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: held.Token, DeliveryID: p.ID}); err != nil {
		r.note("the turn's start on %s is refused: %v", p.ID, err)
		return false
	}
	confirmed := r.machine.Claim().Pending
	if confirmed == nil || confirmed.ConfirmedAt.IsZero() {
		r.note("the turn's start left the task %s unconfirmed", p.ID)
		return false
	}
	r.t.Logf("OBSERVED: the agent takes %.160q", p.Task)
	r.taken = append(r.taken, p.Task)
	if err := r.machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: r.token}); err != nil {
		r.note("the turn's end is refused: %v", err)
	}
	if err := r.machine.Handle(r.ctx, supervise.StreamPromptResult{Claim: r.token, DeliveryID: confirmed.ID, AgentInvoked: true}); err != nil {
		r.note("the prompt's result is refused: %v", err)
	}
	r.settle()
	return true
}

// work lets each session that is launched answer and say that it is ready, lets the agent take each task that reaches
// it, and runs the rows that wait, until nothing is left to do.
func (r *judgeRig) work() {
	r.t.Helper()
	for range 8 {
		r.settle()
		if held := r.machine.Claim(); held.State == supervise.StateLaunching {
			r.connect(pathRoot, claim.RoleArchitect)
			launch := r.machine.Claim().Generation
			applyFact(r.t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, launch),
				intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: launch}, r.engine, r.admission)
			r.settle()
		}
		r.look()
		r.takes()
		r.runs(record.OutboxKindSupervise, record.OutboxKindDesignChanges, record.OutboxKindAgentMessage)
		r.look()
	}
}

// reboots starts the daemon again over what is stored, and lets a process that still runs say hello.
func (r *judgeRig) reboots() {
	r.t.Helper()
	r.boots()
	held := r.machine.Claim()
	if held.Locator != nil && held.ProcessEndedAt().IsZero() {
		if err := r.machine.Handle(r.ctx, supervise.StreamHello{Claim: held.Token, Generation: held.Generation}); err != nil {
			r.note("the hello after the restart is refused: %v", err)
		}
	}
	r.settle()
	r.look()
}

func (r *judgeRig) dispatchMoves(status string) {
	r.t.Helper()
	r.dispatchSeq++
	fact := intake.DispatchIssue{Key: pathRoot, ResolvedRepo: "acme/widgets", Seq: r.dispatchSeq, Type: "issue.updated",
		Status: status, StatusChanged: true, Title: pathRoot, Rank: "A0", HandedOver: true, PersonActor: "smoke"}
	if status == "todo" {
		fact.StatusMoveSeq = r.dispatchSeq
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("judge-%s-%d", status, r.dispatchSeq), fact, r.engine, r.admission)
	r.runs(record.OutboxKindSupervise)
	r.settle()
}

func (r *judgeRig) repairPass(ctx context.Context) error {
	r.ids++
	result, err := intake.ApplyFact(ctx, r.pool, "owed-pass", fmt.Sprintf("judge-owed-pass-%d", r.ids), intake.OwedPass{Since: time.Now()}, r.engine, r.admission)
	if err == nil && result.Refusal != nil {
		err = fmt.Errorf("the owed pass is refused: %+v", result.Refusal)
	}
	return err
}

// The events of the random orders, with their weights.
var judgeWeights = []struct {
	event  string
	weight int
}{
	{"step", 3}, {"takes", 3}, {"stop", 5}, {"retry", 5}, {"fresh", 1}, {"outbox", 5}, {"work", 2}, {"wait-word", 1},
	{"news", 1}, {"pause", 1}, {"death", 1}, {"restart", 1}, {"end", 1}, {"repair", 1}, {"unheard", 1}, {"lift-dies", 1},
	{"root-stop", 1}, {"root-todo", 2},
}

func judgeSequence(rng *rand.Rand) []string {
	total := 0
	for _, w := range judgeWeights {
		total += w.weight
	}
	events := make([]string, 0, 16)
	for range 5 + rng.IntN(10) {
		pick := rng.IntN(total)
		for _, w := range judgeWeights {
			if pick < w.weight {
				events = append(events, w.event)
				break
			}
			pick -= w.weight
		}
	}
	return events
}

// liftsStop names the events that may lift a person's stop: a retry, a fresh session, a lift stored before the daemon
// died, and the move of the root to Todo, whose start is written after the stop.
var judgeLiftsStop = map[string]bool{"retry": true, "fresh": true, "lift-dies": true, "root-todo": true}

func (r *judgeRig) play(events []string) {
	r.t.Helper()
	for _, ev := range events {
		before := r.machine.Claim()
		waiting, takenBefore := r.waitingSteps(), len(r.taken)
		name := r.apply(ev)
		r.events = append(r.events, name)
		r.look()
		after := r.machine.Claim()
		if before.StopHolds() && waiting > 0 && after.StopHolds() && r.waitingSteps() < waiting {
			r.cancelled++
		}
		if before.StopHolds() && !after.StopHolds() && r.cancelled > 0 {
			r.liftedAfterCancel = true
		}
		if before.StopHolds() && after.StopHolds() && len(r.taken) > takenBefore {
			r.faults = append(r.faults, fmt.Sprintf("while a person's stop held, %s let the agent take %.120q", name, r.taken[len(r.taken)-1]))
		}
		if before.StopHolds() && !after.StopHolds() && !judgeLiftsStop[ev] && !r.readmitted {
			r.faults = append(r.faults, fmt.Sprintf("%s lifted a person's stop", name))
		}
		if after.StopHolds() && after.State != supervise.StateQueued && !supervise.IsGone(after.State) {
			r.faults = append(r.faults, fmt.Sprintf("after %s a person's stop holds and the architect is %s", name, after.State))
		}
	}
}

// apply runs one event and returns its name as it ran, with the reason it did nothing if it did nothing.
func (r *judgeRig) apply(ev string) string {
	r.t.Helper()
	held := r.machine.Claim()
	switch ev {
	case "step":
		if r.rootStopped || len(r.raised) >= 8 {
			return ev + " (none: the root is stopped or at its last step)"
		}
		ask := fmt.Sprintf("ask-part-%d", len(r.raised)+2)
		if err := r.raiseStep(r.ctx, ask); err != nil {
			r.note("the step of %s is not raised: %v", ask, err)
			return ev + " (refused)"
		}
		r.raised = append(r.raised, ask)
		if r.readmitted {
			r.stepAfterTodo = true
		}
		return fmt.Sprintf("step %s", ask)
	case "takes":
		if !r.takes() {
			return ev + " (nothing to take)"
		}
		return ev
	case "stop":
		r.request(supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true})
	case "retry":
		r.request(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
	case "fresh":
		r.request(supervise.RequestFreshSession{Claim: r.token, By: supervise.AskedByOperator})
	case "outbox":
		r.runs(record.OutboxKindSupervise, record.OutboxKindDesignChanges, record.OutboxKindAgentMessage)
	case "work":
		r.work()
	case "wait-word":
		if err := r.w.reconcilePersonWaits(r.ctx, r.board); err != nil {
			r.note("the read of the waits failed: %v", err)
		}
	case "news":
		if r.rootStopped {
			return ev + " (none: the root is stopped)"
		}
		r.version++
		r.approves(r.version)
		return fmt.Sprintf("news %d", r.version)
	case "pause":
		paused, err := r.service.Pause(r.ctx, pauseOperator, "the model provider is down")
		if err != nil {
			r.note("the pause is refused: %v", err)
			return ev + " (refused)"
		}
		r.request(supervise.RequestEnd{Claim: r.token, Pause: paused.ID, Reason: "the project is paused"})
		r.runs(record.OutboxKindSupervise)
		ended, _, err := r.service.Resume(r.ctx, pauseOperator)
		if err != nil {
			r.t.Fatalf("resume the project: %v", err)
		}
		r.request(supervise.ResumePause{Claim: r.token, Pause: ended.ID})
	case "death":
		if held.Locator == nil || !held.ProcessEndedAt().IsZero() {
			return ev + " (none: no process)"
		}
		r.request(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}})
	case "restart":
		r.reboots()
	case "end":
		r.request(supervise.RequestEnd{Claim: r.token, Reason: "its pod is replaced"})
	case "repair":
		if err := r.repairPass(r.ctx); err != nil {
			r.note("the repair pass failed: %v", err)
		}
		settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	case "unheard":
		r.unheard.Store(true)
	case "lift-dies":
		if !held.StopHolds() {
			return ev + " (none: no stop holds)"
		}
		if err := r.sup.deps.LiftStop(r.ctx, r.token, held.StoppedStartRow); err != nil {
			r.note("the lift that the daemon stored before it died returned %v", err)
		}
		r.reboots()
	case "root-stop":
		if r.rootStopped {
			return ev + " (none: it is stopped)"
		}
		r.dispatchMoves("backlog")
		if issue := readIssue(r.t, r.pool, pathRoot); issue.StoppedBy == "" {
			r.note("UNKNOWN: the move to the backlog left the root unstopped, at %s", issue.Status)
		}
		r.rootStopped, r.takenAtStop, r.seenAtStop = true, len(r.taken), len(r.order)
	case "root-todo":
		if !r.rootStopped {
			return ev + " (none: the root is not stopped)"
		}
		r.dispatchMoves("todo")
		issue := readIssue(r.t, r.pool, pathRoot)
		r.note("after the move to Todo the root is %s at phase %s, generation %d, stopped by %q", issue.Status, issue.Phase, issue.Generation, issue.StoppedBy)
		r.readTasks(pathRoot)
		r.rootStopped, r.readmitted = false, true
	default:
		r.t.Fatalf("no event %q", ev)
	}
	return ev
}

// rest lets everything that waits run: it lifts a stop or a failure with a person's retry, twice at most, and lets the
// agent work.
func (r *judgeRig) rest() {
	r.t.Helper()
	r.work()
	for range 2 {
		if held := r.machine.Claim(); held.StopHolds() || supervise.IsGone(held.State) {
			r.request(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
			r.work()
		}
	}
}

func (r *judgeRig) timesTaken(ask string) int {
	n := 0
	for _, task := range r.taken {
		if strings.Contains(task, ask) {
			n++
		}
	}
	return n
}

func (r *judgeRig) timesDelivered(ask string) int {
	n := 0
	for _, id := range r.order {
		if strings.Contains(r.delivered[id], ask) {
			n++
		}
	}
	return n
}

// verdict is what is wrong at rest.
func (r *judgeRig) verdict() []string {
	r.t.Helper()
	bad := append([]string(nil), r.faults...)
	if n := r.waitingSteps(); n != 0 {
		bad = append(bad, fmt.Sprintf("%d starts of the architect still wait at rest", n))
	}
	held := r.machine.Claim()
	r.note("at rest the architect is %s, given entry %d, holds %+v; the stop holds: %t; it took %d tasks and saw %d deliveries",
		held.State, held.GivenEntryOf(claim.RoleArchitect), held.Pending, held.StopHolds(), len(r.taken), len(r.order))
	if r.rootStopped {
		if held.Locator != nil || held.State != supervise.StateQueued {
			bad = append(bad, fmt.Sprintf("the architect of a root that Dispatch stopped is %s with session %v, want no agent", held.State, held.Locator))
		}
		for _, task := range r.taken[r.takenAtStop:] {
			if strings.Contains(task, "ask-part-") {
				bad = append(bad, fmt.Sprintf("after Dispatch stopped the root the agent took the step %.120q", task))
			}
		}
		for _, id := range r.order[r.seenAtStop:] {
			if strings.Contains(r.delivered[id], "ask-part-") {
				bad = append(bad, fmt.Sprintf("after Dispatch stopped the root the step %.120q reached the agent", r.delivered[id]))
			}
		}
		return bad
	}
	for _, ask := range r.raised {
		if n := r.timesTaken(ask); n > 1 {
			bad = append(bad, fmt.Sprintf("the agent took the step of %s %d times", ask, n))
		}
		if n := r.timesDelivered(ask); n > 1 {
			bad = append(bad, fmt.Sprintf("the step of %s reached the agent in %d deliveries", ask, n))
		}
	}
	now := r.raised[len(r.raised)-1]
	at := -1
	for i, task := range r.taken {
		if strings.Contains(task, now) {
			at = i
			break
		}
	}
	switch {
	case at < 0 && r.readmitted && !r.stepAfterTodo:
		r.note("LIMIT: after the root came back to Todo the agent did not take the step of now, %s", now)
	case at < 0:
		bad = append(bad, fmt.Sprintf("the agent never took the step of now, %s", now))
	default:
		for _, task := range r.taken[at+1:] {
			for _, older := range r.raised[:len(r.raised)-1] {
				if strings.Contains(task, older) {
					bad = append(bad, fmt.Sprintf("after the step of now, %s, the agent took the older step of %s", now, older))
				}
			}
		}
	}
	return bad
}

func (r *judgeRig) judge(what string) {
	r.t.Helper()
	if bad := r.verdict(); len(bad) > 0 {
		r.t.Errorf("after %s:\n  %s", what, strings.Join(bad, "\n  "))
	}
}

const judgeSeeds = 96

// TestJudgeLostStepRandomOrders plays random orders of the events that can meet the start of an architect's next step
// while it waits, and then lets everything rest. At rest the agent took the step of now once, no step twice and no
// older step after the step of now; a root that Dispatch stopped has no agent and was given no step after the stop.
func TestJudgeLostStepRandomOrders(t *testing.T) {
	t.Parallel()
	var reached, lifted atomic.Int64
	t.Cleanup(func() {
		t.Logf("OBSERVED: %d of %d orders had a person's stop end a waiting start, and %d of them lifted the stop after it",
			reached.Load(), judgeSeeds, lifted.Load())
		if reached.Load() == 0 || lifted.Load() == 0 {
			t.Errorf("UNKNOWN: no order had a person's stop end a waiting start and a lift after it, so these orders show nothing of the lost step")
		}
	})
	for seed := range judgeSeeds {
		t.Run(fmt.Sprintf("seed %03d", seed), func(t *testing.T) {
			t.Parallel()
			events := judgeSequence(rand.New(rand.NewPCG(uint64(seed), 8609)))
			r := newJudgeRig(t)
			r.play(events)
			r.rest()
			if r.cancelled > 0 {
				reached.Add(1)
				if r.liftedAfterCancel {
					lifted.Add(1)
				}
			}
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// TestJudgeLostStepNamedOrders plays orders that the random ones found or that name a case of the brief.
func TestJudgeLostStepNamedOrders(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]string{
		"a stop that ends the start, and a retry":                   {"stop", "outbox", "retry"},
		"a stop that ends the start, and a fresh session":           {"stop", "outbox", "fresh"},
		"a stop, and a retry before the start ran under it":         {"stop", "retry"},
		"a stop that ends the start, a new step, and a retry":       {"stop", "outbox", "step", "retry"},
		"a stop that ends the start, a restart, and a retry":        {"stop", "outbox", "restart", "retry"},
		"a stop that ends the start, and a retry that is not heard": {"stop", "outbox", "unheard", "retry", "retry"},
		"a stop that ends the start, and a lift before a death":     {"stop", "outbox", "lift-dies"},
		"the step is taken, then a stop and a retry":                {"takes", "outbox", "work", "stop", "outbox", "retry"},
		"two stops and retries":                                     {"stop", "outbox", "retry", "stop", "outbox", "retry"},
		"a stop, the repair pass, and a retry":                      {"stop", "outbox", "repair", "retry", "repair"},
		"a stop, the word of an ended wait, and a retry":            {"stop", "outbox", "wait-word", "outbox", "retry"},
		"a stop, news, and a retry":                                 {"stop", "outbox", "news", "outbox", "retry"},
		"a stop, a retry, and Dispatch stops the root":              {"stop", "outbox", "retry", "root-stop", "retry"},
		"Dispatch stops the root, a person's stop, and a retry":     {"root-stop", "stop", "outbox", "retry"},
		"Dispatch stops the root, and it comes back to Todo":        {"stop", "outbox", "root-stop", "retry", "root-todo"},
		"a pause and a death, then a stop and a retry":              {"pause", "death", "stop", "outbox", "retry"},
		"a step is taken, a stop ends the next start, and a retry":  {"work", "step", "outbox", "stop", "outbox", "retry"},
		"a stop, a step, a second stop, and a retry":                {"stop", "outbox", "retry", "step", "stop", "outbox", "retry"},
		"a retry, then a stop before the queued start ran, a retry": {"stop", "outbox", "retry", "stop", "outbox", "retry"},
		"a stop, a retry that is not heard, a restart, and a retry": {"stop", "outbox", "unheard", "retry", "restart", "retry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newJudgeRig(t)
			r.play(events)
			r.rest()
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// together runs calls at once and returns their errors. A call that does not end within two minutes is a deadlock
// outside the database: the test ends with the stacks of all goroutines.
func (r *judgeRig) together(what string, calls ...func(context.Context) error) []error {
	r.t.Helper()
	errs := make([]error, len(calls))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, call := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = call(r.ctx)
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	close(start)
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
		buf := make([]byte, 4<<20)
		n := goruntime.Stack(buf, true)
		r.t.Fatalf("%s did not end within two minutes. Goroutines:\n%s", what, buf[:n])
	}
	return errs
}

func judgeDeadlocks(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), `select coalesce(deadlocks, 0) from pg_stat_database where datname = current_database()`).Scan(&n); err != nil {
		t.Fatalf("read the deadlocks of the database: %v", err)
	}
	return n
}

// judgeNoDeadlock waits for the server's statistics of the case's own database, and fails if they count a deadlock. A
// backend reports its statistics when it goes idle, at most ten seconds late.
func judgeNoDeadlock(t *testing.T, pool *store.Pool, errs []error) {
	t.Helper()
	for _, err := range errs {
		if err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock")) {
			t.Errorf("a call met a deadlock: %v", err)
		}
	}
	time.Sleep(12 * time.Second)
	if n := judgeDeadlocks(t, pool); n != 0 {
		t.Errorf("the database of this case counted %d deadlocks (SQLSTATE 40P01)", n)
	}
}

func TestJudgeLostStepTwoAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("control: the deadlock count sees a deadlock", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		ctx := context.Background()
		before := judgeDeadlocks(t, pool)
		for _, sql := range []string{`create table judge_locks (id int primary key)`, `insert into judge_locks values (1), (2)`} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		a, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		b, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for tx, id := range map[pgx.Tx]int{a: 1, b: 2} {
			if _, err := tx.Exec(ctx, `update judge_locks set id = id where id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}
		errs := make(chan error, 2)
		cross := func(tx pgx.Tx, id int) {
			_, err := tx.Exec(ctx, `update judge_locks set id = id where id = $1`, id)
			if err != nil {
				_ = tx.Rollback(ctx)
			}
			errs <- err
		}
		go cross(a, 2)
		time.Sleep(300 * time.Millisecond)
		go cross(b, 1)
		first, second := <-errs, <-errs
		_ = a.Rollback(ctx)
		_ = b.Rollback(ctx)
		after := before
		for deadline := time.Now().Add(25 * time.Second); after == before && time.Now().Before(deadline); {
			time.Sleep(500 * time.Millisecond)
			after = judgeDeadlocks(t, pool)
		}
		t.Logf("OBSERVED: the crossed updates returned %v and %v; the database counts %d deadlocks, %d before", first, second, after, before)
		if !strings.Contains(fmt.Sprint(first, second), "40P01") || after <= before {
			t.Fatal("UNKNOWN: the planted deadlock was not seen, so the deadlock count of the cases below cannot be trusted")
		}
	})

	retry := func(r *judgeRig) func(context.Context) error {
		return func(ctx context.Context) error {
			return r.machine.Handle(ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
		}
	}
	for name, c := range map[string]struct {
		ended  bool // the stop ends the waiting start before the two calls
		beside func(r *judgeRig, start pathRow) func(context.Context) error
		after  func(r *judgeRig)
	}{
		"a retry beside the end of the cancelled start": {ended: false,
			beside: func(r *judgeRig, start pathRow) func(context.Context) error {
				return func(ctx context.Context) error {
					return r.runner.runRow(ctx, record.OutboxRow{ID: start.id, Kind: start.kind, Issue: start.issue})
				}
			}},
		"a retry beside a new step": {ended: true,
			beside: func(r *judgeRig, _ pathRow) func(context.Context) error {
				return func(ctx context.Context) error { return r.raiseStep(ctx, laterStepAsk) }
			},
			after: func(r *judgeRig) { r.raised = append(r.raised, laterStepAsk) }},
		"a retry beside the daemon's repair pass": {ended: true,
			beside: func(r *judgeRig, _ pathRow) func(context.Context) error { return r.repairPass }},
		"a retry beside a stop of the root by Dispatch": {ended: true,
			beside: func(r *judgeRig, _ pathRow) func(context.Context) error {
				r.dispatchSeq++
				fact := intake.DispatchIssue{Key: pathRoot, ResolvedRepo: "acme/widgets", Seq: r.dispatchSeq, Type: "issue.updated",
					Status: "backlog", StatusChanged: true, Title: pathRoot, Rank: "A0", HandedOver: true, PersonActor: "smoke"}
				return func(ctx context.Context) error {
					result, err := intake.ApplyFact(ctx, r.pool, "dispatch", "judge-backlog-beside", fact, r.engine, r.admission)
					if err == nil && result.Refusal != nil {
						err = fmt.Errorf("the move to the backlog is refused: %+v", result.Refusal)
					}
					return err
				}
			},
			after: func(r *judgeRig) {
				r.runs(record.OutboxKindSupervise)
				r.rootStopped, r.takenAtStop, r.seenAtStop = true, len(r.taken), len(r.order)
				r.request(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
			}},
	} {
		for i := range 10 {
			t.Run(fmt.Sprintf("%s %02d", name, i), func(t *testing.T) {
				t.Parallel()
				r := newJudgeRig(t)
				r.aPersonStops()
				starts := r.held(startOf(pathRoot, claim.RoleArchitect, false))
				if len(starts) != 1 {
					t.Fatalf("UNKNOWN: %d starts of step 3 wait under the stop, want one", len(starts))
				}
				if c.ended {
					r.theStopEndsTheStart()
				}
				r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
				r.later(10 * time.Minute)
				holdWorkerLaunches(t, r.ctx, r.pool, nil)
				errs := r.together(name, retry(r), c.beside(r, starts[0]))
				r.note("the retry returned %v, and the call beside it %v", errs[0], errs[1])
				settleOwedPasses(t, r.pool, r.engine, r.admission)
				r.settle()
				if c.after != nil {
					c.after(r)
				}
				r.rest()
				r.judge(name)
				judgeNoDeadlock(t, r.pool, errs)
			})
		}
	}

	// The deterministic order of the first case: the retry comes after the machine ended the start under the stop,
	// and before the outbox finishes its row.
	t.Run("a retry between the end of the cancelled start and the finish of its row", func(t *testing.T) {
		t.Parallel()
		r := newJudgeRig(t)
		r.aPersonStops()
		starts := r.held(startOf(pathRoot, claim.RoleArchitect, false))
		if len(starts) != 1 {
			t.Fatalf("UNKNOWN: %d starts of step 3 wait under the stop, want one", len(starts))
		}
		start, reached := starts[0].id, false
		var retried error
		r.runner.failFinish = func(row record.OutboxRow) error {
			if row.ID != start || reached {
				return nil
			}
			reached = true
			r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
			retried = r.machine.Handle(r.ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
			return nil
		}
		r.runs(record.OutboxKindSupervise)
		r.runner.failFinish = nil
		if !reached {
			t.Fatal("UNKNOWN: the start of step 3 never reached the finish of its row")
		}
		r.note("the retry at the finish of the cancelled start returned %v; the stop holds: %t; %d starts of the architect wait",
			retried, r.machine.Claim().StopHolds(), r.waitingSteps())
		r.rest()
		r.judge("a retry between the end of the cancelled start and the finish of its row")
	})
}
