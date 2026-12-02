package supervise

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const testTakeContract = 276
const testEpoch = "2026-09-22T12:00:00Z"

// memTaskValues is the bucket as seen by supervise: one value per claim and one
// revision counter for the whole bucket. It records successful writes and deletes.
type memTaskValues struct {
	mu       sync.Mutex
	epoch    string
	revision uint64
	values   map[claim.Token]TaskValue
	writes   []TaskValue
	deletes  []claim.Token
	failures map[string]error
}

func newMemTaskValues() *memTaskValues {
	return &memTaskValues{epoch: testEpoch, values: map[claim.Token]TaskValue{}, failures: map[string]error{}}
}

func (v *memTaskValues) Write(_ context.Context, token claim.Token, number uint64) (string, uint64, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.failures["Write"]; err != nil {
		return "", 0, err
	}
	v.revision++
	value := TaskValue{Number: number, Epoch: v.epoch, Revision: v.revision}
	v.values[token] = value
	v.writes = append(v.writes, value)
	return value.Epoch, value.Revision, nil
}

func (v *memTaskValues) Delete(_ context.Context, token claim.Token) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.failures["Delete"]; err != nil {
		return err
	}
	v.revision++
	delete(v.values, token)
	v.deletes = append(v.deletes, token)
	return nil
}

func (v *memTaskValues) Read(_ context.Context, token claim.Token) (TaskValue, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.failures["Read"]; err != nil {
		return TaskValue{}, false, err
	}
	value, ok := v.values[token]
	return value, ok, nil
}

func (v *memTaskValues) fail(method string, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.failures[method] = err
}

func (v *memTaskValues) value(token claim.Token) (TaskValue, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	value, ok := v.values[token]
	return value, ok
}

func (v *memTaskValues) written() []TaskValue {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.writes)
}

func (v *memTaskValues) deleted() []claim.Token {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.deletes)
}

// takeHarness keeps the simulated worker's HTTP reports separate from the push
// harness's prompt results. Both drive the same runtime, store and connection fakes.
type takeHarness struct {
	*harness
	worker harnessWorker
}

type harnessWorker struct {
	manual, relayDown bool
	generation        uint64
	seen, asked       map[TaskValue]bool
	taken             []taken
	answers           []TakeAnswer
	sequence          uint64
}

func (w *harnessWorker) at(generation uint64) {
	if w.generation != generation || w.seen == nil {
		w.generation, w.sequence = generation, 0
		w.seen, w.asked = map[TaskValue]bool{}, map[TaskValue]bool{}
	}
}

type taken struct {
	DeliveryID string
	Number     uint64
	Message    string
}

func newBareTakeHarness(t *testing.T) *takeHarness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.TaskValues = newMemTaskValues()
	h.deps.TaskTakeContract, h.deps.PluginContract = testTakeContract, testTakeContract
	return &takeHarness{harness: h}
}

func newTakeHarness(t *testing.T) *takeHarness {
	t.Helper()
	return newTakeHarnessOf(t, queuedClaim())
}

func newTakeHarnessOf(t *testing.T, c Claim, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := newBareTakeHarness(t)
	h.token = c.Token
	for _, change := range set {
		change(&h.deps)
	}
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func (h *harness) taskValues() *memTaskValues { return h.deps.TaskValues.(*memTaskValues) }

func (h *takeHarness) restore(c Claim) {
	h.t.Helper()
	h.token = c.Token
	var err error
	if c.Pending == nil {
		err = h.store.PutClaim(h.ctx, c)
	} else {
		if c.Pending.Number != 0 {
			h.seedValue(&c)
		}
		err = h.store.PutClaimAndDelivery(h.ctx, c, *c.Pending)
	}
	if err != nil {
		h.t.Fatalf("seed the restored claim: %v", err)
	}
	h.start(c)
}

func (h *takeHarness) outage(d time.Duration) {
	h.t.Helper()
	h.settle(h.m)
	h.clock.dropAll()
	h.clock.Advance(d)
	h.restart()
}

func (h *takeHarness) handle(ev Event) error      { return h.post(ev, true) }
func (h *takeHarness) handleQuiet(ev Event) error { return h.post(ev, false) }

func (h *takeHarness) post(ev Event, report bool) error {
	var ran uint64
	if _, ending := ev.(StreamTurnEnd); ending && report {
		if p := h.claim().Pending; p != nil && p.startRecorded() {
			ran = p.Number
		}
	}
	err := h.m.Handle(h.ctx, ev)
	h.settle(h.m)
	if ran == 0 {
		h.workerAsks()
		return err
	}
	var refused *RefusedError
	if rerr := h.reportTurn(ran, nil); rerr != nil && !errors.As(rerr, &refused) {
		return errors.Join(err, rerr)
	}
	return err
}

func (h *takeHarness) must(ev Event) {
	h.t.Helper()
	if err := h.handle(ev); err != nil {
		h.t.Fatalf("handle %T: %v", ev, err)
	}
}

func (h *takeHarness) mustQuiet(ev Event) {
	h.t.Helper()
	if err := h.handleQuiet(ev); err != nil {
		h.t.Fatalf("handle %T without a turn report: %v", ev, err)
	}
}

func (h *takeHarness) advance(d time.Duration) {
	h.t.Helper()
	h.harness.advance(d)
	h.workerAsks()
}

func (h *takeHarness) observe(kind runtime.ObservationKind) {
	h.t.Helper()
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: kind, At: h.clock.Now()}})
}

func (h *takeHarness) connect() {
	h.t.Helper()
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation(), BacklogWhole: true})
}

func (h *takeHarness) register() {
	h.t.Helper()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
}

func (h *takeHarness) ready() {
	h.t.Helper()
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
}

func (h *takeHarness) relaunched() {
	h.t.Helper()
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.ready()
}

func (h *takeHarness) reach(state ClaimState) {
	h.t.Helper()
	steps := []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle}
	if state == StateSuspended {
		h.reach(StateIdle)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		h.wantState(StateSuspended)
		return
	}
	from, target := slices.Index(steps, h.state()), slices.Index(steps, state)
	if from < 0 || target < from {
		h.t.Fatalf("reach: no walk from %s to %s", h.state(), state)
	}
	for _, step := range steps[from+1 : target+1] {
		switch step {
		case StateLaunching:
			h.launch()
		case StateShimConnected:
			h.connect()
		case StateRegistered:
			h.register()
		case StateReady:
			h.ready()
		case StateWorking:
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			if h.worker.manual {
				h.mustTake()
			}
			if p := h.claim().Pending; p == nil || !p.awaitsStart() {
				h.t.Fatalf("reach working: the task's take was not accepted: %+v", h.worker.answers)
			}
			h.must(StreamTurnStart{Claim: h.token})
		case StateIdle:
			h.must(StreamTurnEnd{Claim: h.token})
		}
		h.wantState(step)
	}
}

func (h *takeHarness) reportTurn(number uint64, providerError *ProviderError) error {
	h.worker.at(h.generation())
	h.worker.sequence++
	return h.handleQuiet(RequestTurnOutcome{Claim: h.token, Generation: h.generation(),
		Sequence: h.worker.sequence, Task: number, ProviderError: providerError})
}

func (h *takeHarness) mustReport(providerError *ProviderError) {
	h.t.Helper()
	number := h.pending().Number
	if err := h.reportTurn(number, providerError); err != nil {
		h.t.Fatalf("report the turn of task %d: %v", number, err)
	}
}

func (h *takeHarness) reportOf(sequence, number uint64) {
	h.t.Helper()
	h.worker.at(h.generation())
	h.worker.sequence = max(h.worker.sequence, sequence)
	h.mustQuiet(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: sequence, Task: number})
}

func (h *takeHarness) hostsRun() {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
}

// workerAsks reports every value seen once and requests it once while idle.
func (h *takeHarness) workerAsks() {
	w := &h.worker
	if w.manual || w.relayDown {
		return
	}
	c := h.claim()
	w.at(c.Generation)
	value, ok := h.taskValues().value(h.token)
	if !ok || !HoldsCapability(c.State) {
		return
	}
	if !w.seen[value] {
		w.seen[value] = true
		_ = h.m.Handle(h.ctx, RequestTaskSeen{Claim: h.token, Generation: c.Generation, Session: c.Session,
			Number: value.Number, Revision: value.revision()})
	}
	if (c.State == StateReady || c.State == StateIdle) && !w.asked[value] {
		w.asked[value] = true
		_, _ = h.takeValue(value)
	}
}

func (h *takeHarness) takeValue(value TaskValue) (TakeAnswer, error) {
	c := h.claim()
	answer, err := h.m.Take(h.ctx, RequestTake{Claim: h.token, Generation: c.Generation, Session: c.Session,
		Number: value.Number, Revision: value.revision()})
	h.settle(h.m)
	if answer.Outcome != "" {
		h.worker.answers = append(h.worker.answers, answer)
	}
	if answer.Outcome == TakeOutcomeAccepted {
		h.worker.taken = append(h.worker.taken, taken{DeliveryID: pendingID(c.Pending), Number: value.Number, Message: answer.Text})
	}
	return answer, err
}

func (h *takeHarness) manualTakes() { h.worker.manual = true }

func (h *takeHarness) seen() TaskValue {
	h.t.Helper()
	c := h.claim()
	value, ok := h.taskValues().value(h.token)
	if !ok {
		h.t.Fatal("the bucket holds no value for the claim")
	}
	if err := h.m.Handle(h.ctx, RequestTaskSeen{Claim: h.token, Generation: c.Generation, Session: c.Session,
		Number: value.Number, Revision: value.revision()}); err != nil {
		h.t.Fatalf("report the value seen: %v", err)
	}
	return value
}

func (h *takeHarness) take() TakeAnswer {
	h.t.Helper()
	value := h.seen()
	answer, err := h.takeValue(value)
	if answer.Outcome == "" {
		h.t.Fatalf("take task %d: %v", value.Number, err)
	}
	return answer
}

func (h *takeHarness) mustTake() string {
	h.t.Helper()
	answer := h.take()
	if answer.Outcome != TakeOutcomeAccepted {
		h.t.Fatalf("take = %+v, want accepted", answer)
	}
	return answer.Text
}

func (h *takeHarness) takeOf(task string) uint64 {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: task})
	if !h.pending().taken() {
		h.mustTake()
	}
	return h.pending().Number
}

func (h *takeHarness) wantRefused(hold string) {
	h.t.Helper()
	if answer := h.take(); answer.Outcome != TakeOutcomeRefused || answer.Hold != hold {
		h.t.Fatalf("take = %+v, want refused by %q", answer, hold)
	}
}

func (h *takeHarness) seedValue(c *Claim) {
	h.t.Helper()
	epoch, revision, err := h.taskValues().Write(h.ctx, c.Token, c.Pending.Number)
	if err != nil {
		h.t.Fatalf("seed the restored value: %v", err)
	}
	c.TaskWrittenRevision = TaskRevision{Epoch: epoch, Revision: revision}
}

func (h *takeHarness) answer(streaming bool) {
	h.t.Helper()
	h.must(StreamTurnAnswered{Claim: h.token, Streaming: streaming})
}

func (h *takeHarness) answerAsk(streaming bool) {
	h.t.Helper()
	h.must(StreamTurnAnswered{Claim: h.token, Streaming: streaming, Ask: h.conn.LastAsk()})
}

func (h *takeHarness) helloOf(whole, streaming bool) {
	h.t.Helper()
	h.conn.SetStreaming(streaming)
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation(), BacklogWhole: whole})
}

func (l *logRecords) ofAny(messages ...string) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []loggedRecord
	for _, r := range l.kept {
		if slices.Contains(messages, r.message) {
			matched = append(matched, r)
		}
	}
	return matched
}

func (h *takeHarness) charges() []string {
	var whys []string
	for _, r := range h.records.ofAny(promptFailureLine, promptRetiredLine) {
		if why, ok := r.attr("why"); ok {
			whys = append(whys, why.String())
		}
	}
	return whys
}

func (h *takeHarness) prompts() []taken { return slices.Clone(h.worker.taken) }

func (h *takeHarness) wantPrompts(n int) []taken {
	h.t.Helper()
	prompts := h.prompts()
	if len(prompts) != n {
		h.t.Fatalf("takes accepted = %d (%+v), want %d", len(prompts), prompts, n)
	}
	return prompts
}

type gatedAdopt struct {
	*fake.Runtime
	entered, release chan struct{}
}

func newGatedAdopt(rt *fake.Runtime) *gatedAdopt {
	return &gatedAdopt{Runtime: rt, entered: make(chan struct{}, 8), release: make(chan struct{}, 8)}
}

func (g *gatedAdopt) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) error {
	g.entered <- struct{}{}
	select {
	case <-g.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.Runtime.AdoptWorkingCopy(ctx, loc, id, branch)
}
