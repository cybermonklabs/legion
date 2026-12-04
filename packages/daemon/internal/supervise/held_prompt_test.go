package supervise

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The rows of this file are one boundary: a prompt whose frame the daemon wrote and whose answer
// did not come within its wait (runtime.ErrPromptUnanswered), outside a compaction as inside one.
// An Oh My Pi that parks a client's prompt behind a run the agent started itself answers it only
// once the prompt is admitted, so the send's wait runs out with the prompt still Oh My Pi's to
// run. The daemon keeps such a prompt as the task's held prompt: no newer
// task takes the task's place while it lasts, its own turn settles the task, and the hold ends
// only where Oh My Pi can no longer run it.

// heldNewsJSON is the news of the approved design the held tasks carry (Delivery.News), as a
// start read it from the record.
const heldNewsJSON = `{"task":"Implement the plan. Issue: LEGION-209. Phase: implementing.",` +
	`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`

// heldTask is a phase worker's task of run 7 and entry 1, from outbox row 41.
func heldTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:41", Row: 41, Task: "Implement the plan. Issue: LEGION-209. Phase: implementing.",
		Phase: phase.Implementing, Generation: 7, Entry: 1}
}

// nextEntry is the same worker's task of the next entry of run 7, from outbox row 42.
func nextEntry() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:42", Row: 42, Task: "Implement the plan's next entry. Issue: LEGION-209. Phase: implementing.",
		Phase: phase.Implementing, Generation: 7, Entry: 2}
}

// newsAlone is a task of news of the approved design alone (RequestDeliver.NewsOnly), of no entry,
// from outbox row 40.
func newsAlone() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:40", Row: 40, Task: "The approved design of LEGION-208 changed for LEGION-209.",
		Phase: phase.Implementing, Generation: 7, News: []byte(newsOnlyNews), NewsOnly: true}
}

// withNews is req carrying heldNewsJSON.
func withNews(req RequestDeliver) RequestDeliver {
	req.News = []byte(heldNewsJSON)
	return req
}

// heldLook is the production check's look the look tasks of this file are queued for, and
// nextLook the look that follows it.
var (
	heldLook = CheckLook{Look: 1, OpenedAt: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)}
	nextLook = CheckLook{Look: 2, OpenedAt: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)}
)

const (
	heldLookID = "LOOKID00000000000000000001"
	nextLookID = "LOOKID00000000000000000002"
)

// lookTask is the task of heldLook, and nextLookTask the task of nextLook.
func lookTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:1", Row: 1, Task: "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: heldLook, LookID: heldLookID}
}

func nextLookTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:2", Row: 2, Task: "Production check of LEGION-209 (look 2).",
		Generation: 1, CheckLook: nextLook, LookID: nextLookID}
}

// tellingClaim is c holding a record of its last let-go that still tells (EndedWork), so the first
// prompt of its task carries the record's sentence and the turn that confirms the task tells it.
func tellingClaim(c Claim) Claim {
	c.Generation = 1
	c.EndedWork = EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true}
	return c
}

// standIn is the stand-in connection of these rows: a fake connection whose prompts wait at a gate
// while it is shut, as gatedConn's do, and which records each prompt it is sent and each get_state
// it is asked, in order, the moment it is asked. A held prompt's release asks the agent first and
// sends the task again after (noTurn, askTurnOver), and that order is what these rows read. Each
// prompt goes under a request id of its own, as the stream's do (stream's Conn.Prompt), which a
// send whose wait runs out names (unanswered).
type standIn struct {
	*fake.Conn
	entered chan string
	release chan struct{}

	mu       sync.Mutex
	shut     bool
	calls    []string
	requests []string
}

func newStandIn() *standIn {
	return &standIn{Conn: fake.NewConn(), entered: make(chan string, 8), release: make(chan struct{}, 8), shut: true}
}

// askedState is the call the stand-in records for a get_state.
const askedState = "get_state"

// standInRequests numbers the prompts of every stand-in connection of the test binary, so no two
// share a request id, as the random suffix of the stream's keeps them apart.
var standInRequests atomic.Uint64

func (c *standIn) Prompt(ctx context.Context, deliveryID, message string) error {
	c.mu.Lock()
	c.calls = append(c.calls, "prompt "+deliveryID)
	c.requests = append(c.requests, fmt.Sprintf("%s.r%d", deliveryID, standInRequests.Add(1)))
	shut := c.shut
	c.mu.Unlock()
	if shut {
		c.entered <- deliveryID
		select {
		case <-c.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Conn.Prompt(ctx, deliveryID, message)
}

func (c *standIn) GetState(ctx context.Context) (runtime.ConnState, error) {
	c.mu.Lock()
	c.calls = append(c.calls, askedState)
	c.mu.Unlock()
	return c.Conn.GetState(ctx)
}

// lastRequest is the request id of the last prompt the connection was sent: the one waiting at
// the gate, once entry has read it.
func (c *standIn) lastRequest() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.requests) == 0 {
		return ""
	}
	return c.requests[len(c.requests)-1]
}

// unanswered is the end of the prompt waiting at the gate whose wait ran out after its frame was
// written, as the stream's Prompt ends it: runtime.ErrPromptUnanswered (unansweredPrompt) in a
// runtime.PromptRequestError that names the prompt's request id (lastRequest).
func (c *standIn) unanswered() error {
	return &runtime.PromptRequestError{RequestID: c.lastRequest(), Err: unansweredPrompt}
}

// gate shuts the gate, so every later prompt waits at it, or opens it, so every later prompt goes
// at once and is answered as the fake answers it, with no failure scripted.
func (c *standIn) gate(shut bool) {
	if !shut {
		c.Conn.FailPrompt(nil)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shut = shut
}

// open is gate(false): a send the machine makes from here on is counted rather than held.
func (c *standIn) open() { c.gate(false) }

// asked is every call the connection was asked, in order: "prompt <delivery>" or askedState.
func (c *standIn) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// prompted is the delivery of every prompt the connection was sent, in order, held at the gate
// or not.
func (c *standIn) prompted() []string {
	var ids []string
	for _, call := range c.asked() {
		if id, ok := strings.CutPrefix(call, "prompt "); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// states is how many get_state calls the connection was asked.
func (c *standIn) states() int {
	n := 0
	for _, call := range c.asked() {
		if call == askedState {
			n++
		}
	}
	return n
}

// entry is the delivery of the next prompt to reach the shut gate, within helperWait.
func (c *standIn) entry(t *testing.T, what string) string {
	t.Helper()
	return testwait.ReceiveWithin(t, helperWait(t), what, "the machine sent no prompt to the stand-in connection", c.entered)
}

// answer lets the prompt waiting at the gate go, answered with err: nil is the acknowledgement,
// and unanswered() the wait running out after the frame was written.
func (c *standIn) answer(err error) {
	c.Conn.FailPrompt(err)
	c.release <- struct{}{}
}

// heldEntries is the delivery of each held prompt of the pending task (Machine.outstanding), and
// ackedEntries of each acknowledged one, oldest first, read under the machine's lock.
func (h *harness) heldEntries() []string { return h.entries(true) }

func (h *harness) ackedEntries() []string { return h.entries(false) }

func (h *harness) entries(held bool) []string {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	var ids []string
	for _, o := range h.m.outstanding {
		if o.held == held {
			ids = append(ids, o.id)
		}
	}
	return ids
}

// sendingNow is the delivery of the send in flight (Machine.send), "" for none, read under the
// machine's lock. startSend records the send before its goroutine runs, so the decision that sent
// is read here as soon as it returns.
func (h *harness) sendingNow() string {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.m.send == nil {
		return ""
	}
	return h.m.send.id
}

// turnWait is when the wait for a turn (TimerTurn) is due, and whether it is armed.
func (h *harness) turnWait() (time.Time, bool) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	a, armed := h.m.timers[TimerTurn]
	return a.due, armed
}

// carryingPending is whether every claim write carries the pending delivery until a write of both
// lands (Machine.carryPending), read under the machine's lock.
func (h *harness) carryingPending() bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.carryPending
}

// sweep is the runtime's report that the claim's process is alive (observe).
func (h *harness) sweep() RuntimeObservation {
	h.t.Helper()
	return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}
}

// wantNoFailedSend fails unless the log holds no lost line and the pending delivery records no
// failed send, in the machine and in the store: a held prompt waits, it was not lost.
func (h *harness) wantNoFailedSend(when string) {
	h.t.Helper()
	if lines := h.logs.lines(lostPromptLine); len(lines) != 0 {
		h.t.Fatalf("%s the log holds %d lines %q (%v), want none: the prompt went out and is held, it was not lost",
			when, len(lines), lostPromptLine, lines)
	}
	for where, p := range map[string]*Delivery{"the machine": h.claim().Pending, "the store": h.store.load(h.token).Pending} {
		if p != nil && (p.SendFailures != 0 || !p.LastSendFailureAt.IsZero() || p.LastSendError != "") {
			h.t.Fatalf("%s %s records %d failed sends of %s, the last at %s with %q, want none: a held prompt is no failed send",
				when, where, p.SendFailures, p.ID, p.LastSendFailureAt, p.LastSendError)
		}
	}
}

// wantReleasedNoTurn fails unless the pending delivery, in the machine and in the store, records
// exactly one failed send, made at at with releasedNoTurnError, and the log holds no lost line: the
// release of a held prompt with the agent in no prompt (holdEndNoPrompt) is counted as one failed
// send, and the held send itself as none.
func (h *harness) wantReleasedNoTurn(when string, at time.Time) {
	h.t.Helper()
	if lines := h.logs.lines(lostPromptLine); len(lines) != 0 {
		h.t.Fatalf("%s the log holds %d lines %q (%v), want none: the prompt went out and was held, it was not lost",
			when, len(lines), lostPromptLine, lines)
	}
	for _, read := range []struct {
		where string
		p     *Delivery
	}{{"the machine", h.claim().Pending}, {"the store", h.store.load(h.token).Pending}} {
		if p := read.p; p == nil || p.SendFailures != 1 || !p.LastSendFailureAt.Equal(at) || p.LastSendError != releasedNoTurnError {
			h.t.Fatalf("%s %s holds %+v, want the task recording one failed send, at %s, with %q: the release of its held prompt with no turn",
				when, read.where, p, at, releasedNoTurnError)
		}
	}
}

// wantHandshakeOf is wantHandshake for the harness's own claim, whichever token it is: the
// handshake the machine keeps and the one the store holds are want.
func (h *harness) wantHandshakeOf(when string, want EntryHandshake) {
	h.t.Helper()
	for where, got := range map[string]EntryHandshake{"the machine": h.claim().Handshake, "the store": h.store.load(h.token).Handshake} {
		if !sameHandshake(got, want) {
			h.t.Fatalf("%s %s holds the handshake %+v, want %+v", when, where, got, want)
		}
	}
}

// wantHeldLine fails unless the log holds exactly one held line, at Info, naming delivery, the
// send's error, and whether a compaction held the send.
func (h *harness) wantHeldLine(when, delivery string, compaction bool) {
	h.t.Helper()
	lines := h.records.of(heldPromptLine)
	if len(lines) != 1 {
		h.t.Fatalf("%s the log holds %d lines %q, want one", when, len(lines), heldPromptLine)
	}
	line := lines[0]
	if line.level != slog.LevelInfo {
		h.t.Fatalf("%s the held line is at %s, want Info", when, line.level)
	}
	if v, named := line.attr("delivery"); !named || v.String() != delivery {
		h.t.Fatalf("%s the held line names delivery %v (named %v), want %s", when, v, named, delivery)
	}
	if _, named := line.attr("error"); !named {
		h.t.Fatalf("%s the held line names no error, want the send's", when)
	}
	if v, named := line.attr("compaction"); !named || v.String() != strconv.FormatBool(compaction) {
		h.t.Fatalf("%s the held line names compaction %v (named %v), want %v", when, v, named, compaction)
	}
}

// wantNoHeldLine fails unless the log holds no held line.
func (h *harness) wantNoHeldLine(when string) {
	h.t.Helper()
	if lines := h.records.of(heldPromptLine); len(lines) != 0 {
		h.t.Fatalf("%s the log holds %d lines %q, want none: no prompt was held", when, len(lines), heldPromptLine)
	}
}

// wantHoldEnds fails unless the hold-end lines are ends, in order, each at Info and naming
// delivery.
func (h *harness) wantHoldEnds(when, delivery string, ends ...holdEnd) {
	h.t.Helper()
	var got, want []string
	for _, line := range h.records.of(holdEndedLine) {
		d, _ := line.attr("delivery")
		e, _ := line.attr("end")
		got = append(got, fmt.Sprintf("%s delivery=%s end=%s", line.level, d, e))
	}
	for _, end := range ends {
		want = append(want, fmt.Sprintf("%s delivery=%s end=%s", slog.LevelInfo, delivery, end))
	}
	if !slices.Equal(got, want) {
		h.t.Fatalf("%s the hold-end lines %q are %q, want %q", when, holdEndedLine, got, want)
	}
}

// deliveryDiff names each field of Delivery in which a and b differ, times by their moment and
// bytes by their content.
func deliveryDiff(a, b Delivery) []string {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	var differ []string
	for i := range va.NumField() {
		fa, fb := va.Field(i), vb.Field(i)
		var same bool
		switch {
		case fa.Type() == reflect.TypeFor[time.Time]():
			same = fa.Interface().(time.Time).Equal(fb.Interface().(time.Time))
		case fa.Kind() == reflect.Slice && fa.Type().Elem().Kind() == reflect.Uint8:
			same = bytes.Equal(fa.Bytes(), fb.Bytes())
		default:
			same = reflect.DeepEqual(fa.Interface(), fb.Interface())
		}
		if !same {
			differ = append(differ, va.Type().Field(i).Name)
		}
	}
	return differ
}

// heldRig is a claim whose pending task's send waits at the stand-in connection: the prompt frame
// written, no answer yet. request is the request id of the prompt held once its wait runs out
// (runsOut).
type heldRig struct {
	h       *harness
	conn    *standIn
	sent    string
	request string
	news    *designNewsAnswer
	fence   *lookFence
}

// sendOut builds a machine over c, queues req while the claim registers, and has the ready send
// it to the stand-in connection, where the send waits at the gate. A req of no task queues nothing,
// so the ready sends what it gives a claim holding nothing (finishReady, queueRelaunch). DesignNews
// answers req's own task and news, so the send renders the task as it was queued, and LookHolds
// holds the look req is queued for. tune sets what else the row's Deps need before the machine is
// built.
func sendOut(t *testing.T, c Claim, req RequestDeliver, tune ...func(*harness)) *heldRig {
	t.Helper()
	h := newBareHarness(t)
	r := &heldRig{h: h, conn: newStandIn(), news: &designNewsAnswer{task: req.Task, news: req.News}, fence: &lookFence{}}
	h.deps.DesignNews = r.news.answer
	h.deps.LookHolds = r.fence.holds
	if req.CheckLook.Look > 0 {
		r.fence.open(req.CheckLook, req.LookID)
	}
	for _, set := range tune {
		set(h)
	}
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateRegistered)
	if req.Task != "" {
		req.Claim = c.Token
		h.must(req)
	}
	h.conns.Register(h.token, r.conn)
	r.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	r.sent = r.conn.entry(t, "the ready's send of the task")
	if p := h.pending(); p.ID != r.sent || (req.Task != "" && r.sent != req.ID) {
		t.Fatalf("the ready sent %s while the claim holds %+v, want the task %s: this test proves nothing", r.sent, p, req.ID)
	}
	return r
}

// handle is the machine's Handle, for an event that comes while a send may wait at the gate: must
// waits for every send's goroutine, which the gate holds.
func (r *heldRig) handle(ev Event) {
	r.h.t.Helper()
	if err := r.h.m.Handle(r.h.ctx, ev); err != nil {
		r.h.t.Fatalf("handle %T: %v", ev, err)
	}
}

// ownTurnDuringSend is a turn of the agent's own that starts while the send has no answer. The
// machine takes it for the task's (turnAnswers), so it confirms the task, credits the news the send
// carries and tells the claim's record.
func (r *heldRig) ownTurnDuringSend() {
	r.h.t.Helper()
	r.handle(StreamTurnStart{Claim: r.h.token})
	if p := r.h.pending(); p.ID != r.sent || p.ConfirmedAt.IsZero() {
		r.h.t.Fatalf("a turn that started while the send had no answer left %+v, want %s confirmed: this test proves nothing", p, r.sent)
	}
}

// runsOut lets the send go with no answer within its wait, ending it as the stream ends a written
// prompt whose wait ran out (standIn.unanswered: runtime.ErrPromptUnanswered, naming the prompt's
// request id, which it keeps as the rig's request): the frame was written and Oh My Pi parked the
// prompt. It waits for the send's end to be decided.
func (r *heldRig) runsOut() {
	r.h.t.Helper()
	r.request = r.conn.lastRequest()
	r.conn.answer(r.conn.unanswered())
	r.h.settle(r.h.m)
}

// wantHeld fails unless the send's end recorded no failed send and keeps the prompt as the task's
// one held prompt, with the held line naming it.
func (r *heldRig) wantHeld(when string) {
	r.h.t.Helper()
	r.h.wantNoFailedSend(when)
	if got := r.h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
		r.h.t.Fatalf("%s the held prompts are %v, want %s held as the task's prompt", when, got, r.sent)
	}
	r.h.wantHeldLine(when, r.sent, false)
}

// heldAtIdle is a phase task whose send ends unanswered while no turn runs: the prompt is held,
// and the wait for its turn is armed.
func heldAtIdle(t *testing.T, c Claim, req RequestDeliver, tune ...func(*harness)) *heldRig {
	t.Helper()
	r := sendOut(t, c, req, tune...)
	r.runsOut()
	r.wantHeld("after the send ran out with no turn running,")
	if !r.h.armed(TimerTurn) {
		t.Fatal("no wait for the held prompt's turn is armed at the send's end, with the agent in no run")
	}
	return r
}

// heldInOwnRun is a task whose send ends unanswered while a turn of the agent's own runs, a turn
// that confirmed the task while the send had no answer.
func heldInOwnRun(t *testing.T, c Claim, req RequestDeliver, tune ...func(*harness)) *heldRig {
	t.Helper()
	r := sendOut(t, c, req, tune...)
	r.ownTurnDuringSend()
	r.runsOut()
	r.wantHeld("after the send ran out in the agent's own turn,")
	if p := r.h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the send ran out the claim holds %+v, want it unconfirmed: the turn that confirmed it can be the agent's own", p)
	}
	return r
}

// sentAgain holds a send again of the task: the decision just made started a send of the task
// under id, which is read at once; the held prompts are read while that send still waits at the
// gate; and the stand-in then acknowledges it.
func (r *heldRig) sentAgain(when, id string) {
	h := r.h
	h.t.Helper()
	if got := h.sendingNow(); got != id {
		h.t.Fatalf("%s the send in flight is %q, want the task sent again under %s", when, got, id)
	}
	if got := r.conn.entry(h.t, "the task sent again"); got != id {
		h.t.Fatalf("%s the stand-in was sent %s, want the task again under %s", when, got, id)
	}
	if held := h.heldEntries(); len(held) != 0 {
		h.t.Fatalf("%s the held prompts are %v while the send again waits for its answer, want none: the hold ended", when, held)
	}
	r.conn.answer(nil)
	h.settle(h.m)
	if got := h.ackedEntries(); !slices.Equal(got, []string{id}) {
		h.t.Fatalf("%s the acknowledged prompts are %v, want the send again, %s", when, got, id)
	}
}

// releasedNoTurn fails unless the decision that released the hold, the agent in no prompt, sent
// nothing and left no prompt held, and the task records that release as its one failed send, made
// at at (wantReleasedNoTurn): the task goes again at the next sweep, hello or turn end, never in
// the decision that released it.
func (r *heldRig) releasedNoTurn(when string, at time.Time) {
	h := r.h
	h.t.Helper()
	if got := h.sendingNow(); got != "" {
		h.t.Fatalf("%s the release sent %s in its own decision, want nothing: the task goes again at the next sweep", when, got)
	}
	if held := h.heldEntries(); len(held) != 0 {
		h.t.Fatalf("%s the held prompts are %v, want none: the hold ended", when, held)
	}
	h.wantReleasedNoTurn(when, at)
}

// sentAtTheNextSweep has the next sweep send the task again under id (sentAgain).
func (r *heldRig) sentAtTheNextSweep(when, id string) {
	r.h.t.Helper()
	r.handle(r.h.sweep())
	r.sentAgain(when, id)
}

// A prompt that reaches Oh My Pi while the agent runs a turn of its own is parked until that run
// ends, and the send's wait runs out first. That turn confirmed the task while the send had no
// answer, since a turn that starts then is taken for the send's (turnAnswers), and it may be the
// agent's own: the send's end takes that confirmation back, with the handshake's and what it told,
// and keeps the prompt as the task's held prompt, charged nothing and recorded as no failed send.
// No newer task takes the task's place while the prompt may still run, on any rule that would
// replace it, and the hold has no limit of its own while the agent's run goes on. The held
// prompt's own turn and its result settle the task, which retires at the end of that turn.
func TestAPromptParkedBehindTheAgentsOwnRunIsHeldUntilItsTurn(t *testing.T) {
	refused := func(t *testing.T, r *heldRig, newer RequestDeliver) {
		t.Helper()
		newer.Claim = r.h.token
		if err := r.h.m.Handle(r.h.ctx, newer); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("the newer task %s while the task's prompt may still run = %v, want %v", newer.ID, err, ErrDeliveryPending)
		}
		if p := r.h.pending(); p.ID != r.sent {
			t.Fatalf("the claim holds %+v after the newer task, want %s pending still", p, r.sent)
		}
	}
	for _, tc := range []struct {
		name  string
		claim Claim
		task  RequestDeliver
		newer RequestDeliver
		// before is what comes while the send has no answer and the agent's own turn runs.
		before func(t *testing.T, r *heldRig, newer RequestDeliver)
		// during is what comes once the prompt is held, while the agent's own turn goes on.
		during func(t *testing.T, r *heldRig, newer RequestDeliver)
		// workflowLook is the row whose workflow ends the task's look while it is held.
		workflowLook bool
	}{
		{
			name: "before the send ends", claim: tellingClaim(queuedClaim()), task: withNews(heldTask()), newer: nextEntry(),
			before: func(t *testing.T, r *heldRig, newer RequestDeliver) {
				refused(t, r, newer)
				if p := r.h.pending(); p.ConfirmedAt.IsZero() {
					t.Fatalf("the claim holds %+v after the refused newer task, want %s confirmed still", p, r.sent)
				}
			},
		},
		{name: "news alone", claim: tellingClaim(queuedClaim()), task: newsAlone(), newer: heldTask(), during: refused},
		{name: "earlier run", claim: tellingClaim(rootClaim()), task: withNews(startTask(rootToken, 3, 1, 1)),
			newer: startTask(rootToken, 15, 2, 2), during: refused},
		{name: "lower entry", claim: tellingClaim(rootClaim()), task: withNews(startTask(rootToken, 3, 2, 1)),
			newer: startTask(rootToken, 15, 2, 2), during: refused},
		{
			name: "ended look", claim: tellingClaim(queuedClaim()), task: withNews(lookTask()), newer: nextLookTask(),
			during: func(t *testing.T, r *heldRig, newer RequestDeliver) {
				r.fence.open(nextLook, nextLookID)
				refused(t, r, newer)
			},
		},
		{
			name: "tentative confirmation", claim: tellingClaim(queuedClaim()), task: withNews(heldTask()), newer: nextEntry(),
			during: func(t *testing.T, r *heldRig, newer RequestDeliver) {
				h := r.h
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				if !h.armed(TimerTurn) {
					t.Fatal("no wait for the held prompt's turn is armed once the agent's own run ended")
				}
				h.must(StreamTurnStart{Claim: h.token})
				if p := h.pending(); p.ConfirmedAt.IsZero() {
					t.Fatalf("a second turn of the agent's own left %+v, want %s confirmed tentatively", p, r.sent)
				}
				h.noTurnWait("while a turn runs,")
				refused(t, r, newer)
			},
		},
		{
			name: "the workflow ends the look", claim: tellingClaim(queuedClaim()), task: withNews(lookTask()), newer: nextLookTask(),
			workflowLook: true,
			during: func(t *testing.T, r *heldRig, _ RequestDeliver) {
				r.fence.end()
				if retired, err := r.h.m.RetireLookTask(r.h.ctx, heldLook, false); retired || !errors.Is(err, ErrTaskSending) {
					t.Fatalf("RetireLookTask while the task's prompt is held = %t, %v; want false, %v", retired, err, ErrTaskSending)
				}
				if p := r.h.pending(); p.ID != r.sent {
					t.Fatalf("the claim holds %+v after RetireLookTask, want %s pending still", p, r.sent)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := sendOut(t, tc.claim, tc.task)
			h := r.h
			beforeTurn, handshake := h.pending(), h.claim().Handshake
			r.ownTurnDuringSend()
			confirmed := h.pending()
			h.wantEndedTold(true, r.sent, "once the agent's own turn confirmed the task")
			if tc.before != nil {
				tc.before(t, r, tc.newer)
			}

			r.runsOut()

			h.wantNoFailedSend("after the send ran out,")
			if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
				t.Fatalf("after the send ran out the held prompts are %v, want %s held as the task's prompt", got, r.sent)
			}
			after := h.pending()
			if diff := deliveryDiff(beforeTurn, after); len(diff) != 0 {
				t.Fatalf("after the send ran out the task differs from the task before the turn in %v: %+v, want %+v", diff, after, beforeTurn)
			}
			for _, field := range deliveryDiff(confirmed, after) {
				if field != "ConfirmedAt" && field != "Carried" {
					t.Fatalf("after the send ran out the task differs from the confirmed task in %s, want only its confirmation and its credit taken back", field)
				}
			}
			if after.ID != r.sent || !after.ConfirmedAt.IsZero() {
				t.Fatalf("after the send ran out the claim holds %+v, want %s unconfirmed under its id", after, r.sent)
			}
			h.wantHandshakeOf("after the send ran out,", handshake)
			h.wantEndedTold(false, "", "after the send ran out")
			h.wantHeldLine("after the send ran out,", r.sent, false)
			h.noTurnWait("after the send ran out, with the agent's own turn running,")

			h.advance(10*testRPC + time.Second)

			h.noTurnWait("ten waits into the agent's own run, which goes on,")
			if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
				t.Fatalf("ten waits into the agent's own run the stand-in was sent %v, want only the held prompt %s", sent, r.sent)
			}
			if asked := r.conn.states(); asked != 0 {
				t.Fatalf("ten waits into the agent's own run the agent was asked get_state %d times, want none", asked)
			}
			if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
				t.Fatalf("ten waits into the agent's own run the held prompts are %v, want %s held still", got, r.sent)
			}
			if tc.during != nil {
				tc.during(t, r, tc.newer)
			}

			h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the agent's own turn
			h.must(StreamTurnStart{Claim: h.token})    // the held prompt's turn
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true})
			h.wantHoldEnds("after the held prompt's result,", r.sent, holdEndResult)
			if p := h.claim().Pending; p == nil || p.ID != r.sent || p.ConfirmedAt.IsZero() {
				t.Fatalf("after the held prompt's result, its turn still running, the claim holds %+v, want %s confirmed until that turn ends", p, r.sent)
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			if p := h.claim().Pending; p != nil {
				t.Fatalf("after the held prompt's turn ended the claim holds %+v, want %s retired as served", p, r.sent)
			}
			if log := h.store.deliveryLog(); !slices.Contains(log, "retire "+r.sent) {
				t.Fatalf("the delivery writes are %v, want %s retired", log, r.sent)
			}
			if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
				t.Fatalf("by the task's retirement the stand-in was sent %v, want the task once, %s", sent, r.sent)
			}
			if tc.workflowLook {
				if retired, err := h.m.RetireLookTask(h.ctx, heldLook, false); retired || err != nil {
					t.Fatalf("RetireLookTask run again after the hold's end = %t, %v; want false, nil: the result served the task", retired, err)
				}
			}

			r.conn.open()
			if tc.newer.CheckLook.Look > 0 {
				r.fence.open(tc.newer.CheckLook, tc.newer.LookID)
			}
			newer := tc.newer
			newer.Claim = h.token
			h.must(newer)
			if p := h.pending(); p.ID != newer.ID {
				t.Fatalf("after the task retired the claim holds %+v, want the newer task %s queued", p, newer.ID)
			}
			if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent, newer.ID}) {
				t.Fatalf("the stand-in was sent %v, want the task once and then the newer task %s", sent, newer.ID)
			}
			h.wantBudgets(Budgets{})
			h.wantNoFailedSend("at the end,")
		})
	}
}

// A held prompt whose turn never starts stops holding its task once the agent says that it is in
// no prompt: at the end of the wait for its turn, which starts when the agent's own run ends or
// when the send ends with the agent in no run, or at a sweep. The release counts one failed send
// (releasedNoTurnError) and sends nothing in its own decision: the task goes again with no charge
// at the next sweep, under its delivery id, so the shim answers the send from the prompt it still
// holds; a new id goes only where new news of the task takes one. A confirmation that rested on
// the held prompt alone is taken back first, so no turn's end retires the task as served. While
// the agent streams or does not answer, the hold goes on and the next turn end or sweep asks
// again.
func TestAHeldPromptWhoseTurnNeverStartsGoesAgainUnderItsID(t *testing.T) {
	// afterOwnRun holds the prompt as an own turn's send does, and runs the agent's own turn to its
	// end and a second turn of its own after it, which confirms the task tentatively. The wait for
	// the held prompt's turn is armed again at that turn's end.
	afterOwnRun := func(t *testing.T) *heldRig {
		t.Helper()
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		h := r.h
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if !h.armed(TimerTurn) {
			t.Fatal("no wait for the held prompt's turn is armed once the agent's own run ended")
		}
		h.must(StreamTurnStart{Claim: h.token})
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("a second turn of the agent's own left %+v, want the task confirmed tentatively", p)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() {
			t.Fatalf("the end of the second turn left %+v, want the task kept, confirmed tentatively: the held prompt's result is still to come", p)
		}
		if !h.armed(TimerTurn) {
			t.Fatal("no wait for the held prompt's turn is armed once the second turn ended")
		}
		return r
	}
	// runsOutAsked moves the clock past the wait for the held prompt's turn, and fails unless the
	// agent was asked get_state once more. It answers when the wait ran out, the moment of a
	// release it makes.
	runsOutAsked := func(t *testing.T, r *heldRig) time.Time {
		t.Helper()
		asked := r.conn.states()
		due, _ := r.h.turnWait()
		r.h.clock.Advance(testRPC + time.Second)
		if got := r.conn.states(); got != asked+1 {
			t.Fatalf("at the end of the wait for the held prompt's turn the agent was asked get_state %d times, want %d", got, asked+1)
		}
		return due
	}
	// takenBack fails unless the task is unconfirmed in the machine and in the store.
	takenBack := func(t *testing.T, r *heldRig, when string) {
		t.Helper()
		if p := r.h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatalf("%s the claim holds %+v, want its confirmation taken back before the send", when, p)
		}
		if stored, ok := r.h.store.delivery(r.h.token); !ok || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("%s the store holds %+v (held %t), want the task unconfirmed", when, stored, ok)
		}
	}
	// stillHeld fails unless the hold goes on: nothing sent, the prompt held, no hold-end line.
	stillHeld := func(t *testing.T, r *heldRig, when string) {
		t.Helper()
		if got := r.h.sendingNow(); got != "" {
			t.Fatalf("%s a send of %s is in flight, want none: the hold goes on", when, got)
		}
		if got := r.h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("%s the held prompts are %v, want %s held still", when, got, r.sent)
		}
		r.h.wantHoldEnds(when, r.sent)
	}

	t.Run("idle at the send's end", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h

		released := runsOutAsked(t, r)

		r.releasedNoTurn("at the end of the wait,", released)
		h.wantHoldEnds("at the end of the wait,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		if got, want := r.conn.asked(), []string{"prompt " + r.sent, askedState, "prompt " + r.sent}; !slices.Equal(got, want) {
			t.Fatalf("the stand-in was asked %v, want %v: the agent is asked before the task goes again", got, want)
		}
		h.wantBudgets(Budgets{})
	})

	t.Run("a hello during the send", func(t *testing.T) {
		r := sendOut(t, queuedClaim(), heldTask())
		h := r.h
		next := newStandIn()
		next.open()
		h.conns.Register(h.token, next)
		r.handle(StreamHello{Claim: h.token, Generation: h.generation()})

		r.runsOut()

		r.wantHeld("after the send ran out with a hello during it,")
		if sent := next.prompted(); len(sent) != 0 {
			t.Fatalf("the connection of the hello was sent %v, want nothing: the prompt is held", sent)
		}
		if got := h.sendingNow(); got != "" {
			t.Fatalf("a send of %s is in flight after the send's end, want none", got)
		}
		next.gate(true)
		r.conn = next
		released := runsOutAsked(t, r)
		r.releasedNoTurn("at the end of the wait,", released)
		h.wantHoldEnds("at the end of the wait,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		h.wantBudgets(Budgets{})
	})

	t.Run("after the agent's run", func(t *testing.T) {
		r := afterOwnRun(t)
		h := r.h

		released := runsOutAsked(t, r)

		takenBack(t, r, "at the release,")
		r.releasedNoTurn("at the release,", released)
		h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		h.wantBudgets(Budgets{})
	})

	t.Run("the agent streams", func(t *testing.T) {
		r := afterOwnRun(t)
		h := r.h
		r.conn.SetStreaming(true)

		runsOutAsked(t, r)

		stillHeld(t, r, "with the agent streaming at the end of the wait,")
		h.wantState(StateWorking)

		r.handle(h.sweep()) // the next sweep, the agent streaming still
		stillHeld(t, r, "at the next sweep, with the agent streaming,")
		if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
			t.Fatalf("at the next sweep, with the agent streaming, the stand-in was sent %v, want only the held prompt %s", sent, r.sent)
		}
		h.wantNoFailedSend("while the agent streams,")

		r.conn.SetStreaming(false)
		released := h.clock.Now()
		r.handle(h.sweep())
		takenBack(t, r, "at the sweep that read the agent in no prompt,")
		r.releasedNoTurn("at the sweep that read the agent in no prompt,", released)
		h.wantHoldEnds("at the sweep,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		h.wantBudgets(Budgets{})
	})

	t.Run("no answer", func(t *testing.T) {
		r := afterOwnRun(t)
		h := r.h
		r.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

		runsOutAsked(t, r)

		stillHeld(t, r, "with get_state unanswered at the end of the wait,")
		if state := h.state(); state == StateWorking {
			t.Fatalf("the claim is %s after an unanswered get_state, want it left as it was", state)
		}

		r.conn.FailGetState(nil)
		asked := r.conn.states()
		released := h.clock.Now()
		r.handle(h.sweep())
		if got := r.conn.states(); got != asked+1 {
			t.Fatalf("the sweep after the unanswered ask asked get_state %d times, want once more than %d", got, asked)
		}
		takenBack(t, r, "at the sweep,")
		r.releasedNoTurn("at the sweep,", released)
		h.wantHoldEnds("at the sweep,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		h.wantBudgets(Budgets{})
	})

	t.Run("the sweep", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		h := r.h
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.must(StreamTurnStart{Claim: h.token}) // a second turn of the agent's own: the claim is working
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("a second turn of the agent's own left %+v, want the task confirmed tentatively", p)
		}

		released := h.clock.Now()
		r.handle(h.sweep())

		if got := r.conn.states(); got != 1 {
			t.Fatalf("the sweep of the working claim asked get_state %d times, want once", got)
		}
		takenBack(t, r, "at the sweep,")
		r.releasedNoTurn("at the sweep,", released)
		h.wantHoldEnds("at the sweep,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the one that released the hold,", r.sent)
		h.wantBudgets(Budgets{})
	})

	t.Run("ended look", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), lookTask())
		h := r.h
		r.fence.end()

		runsOutAsked(t, r)

		if got := h.sendingNow(); got != "" {
			t.Fatalf("a send of %s is in flight after the release, want none: the task's look has ended", got)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the release the claim holds %+v, want the ended look's task retired", p)
		}
		if log := h.store.deliveryLog(); !slices.Contains(log, "retire "+r.sent) {
			t.Fatalf("the delivery writes are %v, want %s retired", log, r.sent)
		}
		r.handle(h.sweep())
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the sweep after the release sent %s, want nothing: the ended look's task was retired", got)
		}
		if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
			t.Fatalf("the stand-in was sent %v, want the task once", sent)
		}
		h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
		h.wantBudgets(Budgets{})
	})

	t.Run("the process dies", func(t *testing.T) {
		for _, launch := range []struct {
			name string
			tune func(*harness)
			want func(t *testing.T, h *harness)
		}{
			{
				name: "the launch parked by the wake pacing",
				tune: func(h *harness) { h.pace = pacedDeps(wakeRate); h.pace(&h.deps) },
				want: func(t *testing.T, h *harness) {
					h.wantWaitingWake(WakeLaunch)
					h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
				},
			},
			{
				name: "the launch budget spent",
				tune: func(h *harness) { h.deps.Limits.LaunchFailures = 1 },
				want: func(t *testing.T, h *harness) {
					h.wantState(StateFailed)
					h.wantBudgets(Budgets{Deaths: 1})
				},
			},
		} {
			for _, tentative := range []bool{false, true} {
				name := launch.name
				if tentative {
					name += ", the task confirmed tentatively"
				}
				t.Run(name, func(t *testing.T) {
					r := heldAtIdle(t, queuedClaim(), heldTask(), launch.tune)
					h := r.h
					if tentative {
						h.must(StreamTurnStart{Claim: h.token})
						h.mustQuiet(StreamTurnEnd{Claim: h.token})
						if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() {
							t.Fatalf("a turn of the agent's own left %+v, want the task confirmed tentatively: this test proves nothing", p)
						}
					}

					h.observe(runtime.Gone)

					if got := h.outstanding(); len(got) != 0 {
						t.Fatalf("right after the death's decision the prompts outstanding are %v, want none", got)
					}
					h.wantHoldEnds("right after the death's decision,", r.sent, holdEndDeath)
					launch.want(t, h)
					if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
						t.Fatalf("the stand-in was sent %v, want the task once", sent)
					}
				})
			}
		}
	})

	t.Run("news changes during the hold", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), withNews(heldTask()))
		h := r.h
		moved := newsCarryingStarts()[0]
		r.news.task, r.news.news = moved.movedTask, []byte(moved.movedNews)
		asked := len(r.news.asked)

		r.handle(h.sweep())
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the sweep inside the wait sent %s, want nothing while the hold lasts", got)
		}
		if got := r.conn.states(); got != 0 {
			t.Fatalf("the sweep inside the wait asked get_state %d times, want none", got)
		}
		if len(r.news.asked) != asked {
			t.Fatalf("DesignNews was asked %d times during the hold, want no render while nothing is sent", len(r.news.asked)-asked)
		}

		released := runsOutAsked(t, r)

		r.releasedNoTurn("at the release,", released)
		h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
		r.handle(h.sweep())
		id := h.sendingNow()
		if id == "" || id == r.sent || id != h.pending().ID {
			t.Fatalf("the sweep after the release sent %q while the claim holds %s, want the task under a new id for its new news", id, h.pending().ID)
		}
		if p := h.pending(); p.Task != moved.movedTask || !bytes.Equal(p.News, []byte(moved.movedNews)) {
			t.Fatalf("the task sent again is %+v, want it carrying the news as it reads now", p)
		}
		r.sentAgain("at the sweep after the release,", id)
		if sent := r.conn.Prompts(); sent[len(sent)-1].Message != moved.movedTask {
			t.Fatalf("the send again carried %q, want %q", sent[len(sent)-1].Message, moved.movedTask)
		}
		h.wantHoldEnds("at the end,", r.sent, holdEndNoPrompt)
		h.wantBudgets(Budgets{})
	})

	t.Run("text changes during the hold", func(t *testing.T) {
		text := heldTask().Task
		r := heldAtIdle(t, queuedClaim(), heldTask(), func(h *harness) {
			h.deps.TaskText = func(context.Context, Claim, Delivery) (string, []byte, error) { return text, nil, nil }
		})
		h := r.h
		text = "Implement the plan as its version 2 reads. Issue: LEGION-209. Phase: implementing."

		r.handle(h.sweep())
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the sweep inside the wait sent %s, want nothing while the hold lasts", got)
		}

		released := runsOutAsked(t, r)

		r.releasedNoTurn("at the release,", released)
		h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		if sent := r.conn.Prompts(); sent[len(sent)-1].Message != text {
			t.Fatalf("the send again carried %q, want the text of the plan in force, %q", sent[len(sent)-1].Message, text)
		}
		if p := h.pending(); p.ID != r.sent || p.Task != text {
			t.Fatalf("the claim holds %+v, want %s with the text of the plan in force", p, r.sent)
		}
		h.wantBudgets(Budgets{})
	})
}

// busyRefusal is the agent's busy refusal of the held prompt (code session_busy), as it reaches the
// claim on the connection of sequence conn, replayed from the shim's backlog or not.
func (r *heldRig) busyRefusal(conn uint64, replayed bool) StreamLateRefusal {
	return StreamLateRefusal{Claim: r.h.token, DeliveryID: r.sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy,
		Replayed: replayed, ConnSequence: conn}
}

// A refusal Oh My Pi gives a held prompt reaches the claim once, as the late refusal of that
// prompt's delivery, and ends the hold as the same late refusal of an acknowledged prompt ends that
// prompt (lateRefused, agentRefusalOutcome): a refusal while the agent is in a turn, or with
// code session_busy, costs nothing and the task goes again when that turn ends; any other is
// charged. The shim's replay of the refusal to a later connection ends the hold too, unless a send
// of the task went through that connection or a later one: then the refusal answers an earlier
// send, and the hold goes on. A refusal the machine reads before the send's own timeout answers
// the send, so the timeout makes no hold of a prompt Oh My Pi refused, and the refusal is handled
// once.
func TestARefusalOfAHeldPromptEndsTheHold(t *testing.T) {
	// endsBusy fails unless the busy refusal ended the hold, charged nothing and left the claim
	// working, and has the task go again, to conn, when the agent's turn ends.
	endsBusy := func(t *testing.T, r *heldRig, conn *standIn) {
		t.Helper()
		h := r.h
		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the refusal the prompts outstanding are %v, want none", got)
		}
		h.wantHoldEnds("after the refusal,", r.sent, holdEndRefusal)
		h.wantBudgets(Budgets{})
		h.wantState(StateWorking)
		if got := h.sendingNow(); got != "" {
			t.Fatalf("a send of %s went into the agent's turn, want the task to wait for that turn's end", got)
		}
		conn.open()
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if sent := conn.prompted(); len(sent) == 0 || sent[len(sent)-1] != h.pending().ID {
			t.Fatalf("at the end of the agent's turn %v was sent, want the task again under its pending id %s", sent, h.pending().ID)
		}
		h.wantBudgets(Budgets{})
	}
	// stillHeld fails unless the refusal was fenced and the hold goes on.
	stillHeld := func(t *testing.T, r *heldRig) {
		t.Helper()
		h := r.h
		if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("after the replayed refusal the held prompts are %v, want %s held still", got, r.sent)
		}
		if p := h.pending(); p.ID != r.sent {
			t.Fatalf("after the replayed refusal the claim holds %+v, want %s pending still", p, r.sent)
		}
		h.wantHoldEnds("after the replayed refusal,", r.sent)
		h.wantBudgets(Budgets{})
	}
	busyLine := "supervise: the agent refused an acknowledged prompt; it is in a turn of its own"

	t.Run("busy", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		r.handle(r.busyRefusal(r.conn.Sequence(), false))
		endsBusy(t, r, r.conn)
	})

	t.Run("refused", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		h := r.h
		h.mustQuiet(StreamTurnEnd{Claim: h.token})

		r.handle(StreamLateRefusal{Claim: h.token, DeliveryID: r.sent, Error: "the model provider refused the request",
			Outcome: runtime.OutcomePromptRefused, ConnSequence: r.conn.Sequence()})

		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the refusal the prompts outstanding are %v, want none", got)
		}
		h.wantHoldEnds("after the refusal,", r.sent, holdEndRefusal)
		h.wantBudgets(Budgets{PromptFailures: 1})
		if got := h.sendingNow(); got != "" {
			t.Fatalf("a send of %s followed the refusal at once, want the retry left to the next sweep", got)
		}
	})

	t.Run("replayed, later connection", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		h := r.h
		later := newStandIn()
		h.conns.Register(h.token, later)
		r.handle(StreamHello{Claim: h.token, Generation: h.generation()})
		if got := h.sendingNow(); got != "" || len(later.prompted()) != 0 {
			t.Fatalf("the later connection's hello sent %q (%v), want nothing of the task through it: this test proves nothing", got, later.prompted())
		}

		r.handle(r.busyRefusal(later.Sequence(), true))

		endsBusy(t, r, later)
	})

	t.Run("replayed, older connection", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		if older := r.h.conn.Sequence(); older == 0 || older >= r.conn.Sequence() {
			t.Fatalf("the connection sequences are %d and %d, want the first older than the one the send went through: this test proves nothing", older, r.conn.Sequence())
		}
		r.handle(r.busyRefusal(r.h.conn.Sequence(), true))
		stillHeld(t, r)
	})

	t.Run("replayed, equal connection", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		r.handle(r.busyRefusal(r.conn.Sequence(), true))
		stillHeld(t, r)
	})

	t.Run("refused before the timeout", func(t *testing.T) {
		r := sendOut(t, queuedClaim(), heldTask())
		h := r.h
		r.ownTurnDuringSend()
		r.handle(r.busyRefusal(r.conn.Sequence(), false))

		r.runsOut()

		h.wantNoHeldLine("after the send's timeout came behind its refusal,")
		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the send's timeout the prompts outstanding are %v, want none: the refusal answered the send", got)
		}
		h.wantNoFailedSend("after the send's timeout came behind its refusal,")
		h.wantHoldEnds("after the send's timeout,", r.sent)
		h.wantBudgets(Budgets{})
		if lines := h.logs.lines(busyLine); len(lines) != 1 {
			t.Fatalf("the busy refusal was handled %d times (%v), want once", len(lines), lines)
		}
	})

	t.Run("replayed before the timeout", func(t *testing.T) {
		t.Run("on a newer connection", func(t *testing.T) {
			r := sendOut(t, queuedClaim(), heldTask())
			h := r.h
			r.ownTurnDuringSend()
			newer := newStandIn()
			h.conns.Register(h.token, newer)
			r.handle(StreamHello{Claim: h.token, Generation: h.generation()})
			r.handle(r.busyRefusal(newer.Sequence(), true))

			r.runsOut()

			h.wantNoHeldLine("after the send's timeout came behind the replayed refusal,")
			if got := h.outstanding(); len(got) != 0 {
				t.Fatalf("after the send's timeout the prompts outstanding are %v, want none: the refusal answered the send", got)
			}
			h.wantNoFailedSend("after the send's timeout came behind the replayed refusal,")
			if p := h.pending(); p.ID == r.sent || !p.ConfirmedAt.IsZero() {
				t.Fatalf("after the replayed refusal the claim holds %+v, want the task taken back from %s, unconfirmed", p, r.sent)
			}
			if lines := h.logs.lines(busyLine); len(lines) != 1 {
				t.Fatalf("the replayed busy refusal was handled %d times (%v), want once", len(lines), lines)
			}
			h.wantHoldEnds("after the send's timeout,", r.sent)
			h.wantBudgets(Budgets{})
			h.wantState(StateWorking)
		})
		for _, older := range []struct {
			name string
			seq  func(r *heldRig) uint64
		}{
			{"on the send's own connection", func(r *heldRig) uint64 { return r.conn.Sequence() }},
			{"on an older connection", func(r *heldRig) uint64 { return r.h.conn.Sequence() }},
		} {
			t.Run(older.name, func(t *testing.T) {
				r := sendOut(t, queuedClaim(), heldTask())
				h := r.h
				r.ownTurnDuringSend()
				r.handle(r.busyRefusal(older.seq(r), true))
				if p := h.pending(); p.ID != r.sent || p.ConfirmedAt.IsZero() || h.sendingNow() != r.sent {
					t.Fatalf("after a refusal replayed on a connection the send went through or an older one, the claim holds %+v with %q in flight, want it as it was: such a refusal is fenced",
						p, h.sendingNow())
				}
				if lines := h.logs.lines(busyLine); len(lines) != 0 {
					t.Fatalf("the fenced refusal was handled (%v), want it dropped", lines)
				}

				r.runsOut()

				r.wantHeld("after the send's timeout came behind the fenced refusal,")
			})
		}
	})
}

// A send that wrote no prompt frame, and a send whose connection ended before an answer, are lost
// to the transport: the task records the failed send, is charged nothing, and goes again under its
// id at the next hello.
func TestASendThatWroteNoPromptOrLostItsConnectionIsSentAgainAsToday(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		// A protocol negotiation that times out ends the send before the prompt's frame is
		// written (stream's Conn.Prompt).
		{"no frame written", fmt.Errorf("worker-stream: %s %s: %w", testToken, "negotiate_protocol", runtime.ErrNoAnswer)},
		// The connection closes under the prompt before its answer (stream's Conn.request).
		{"connection closed", fmt.Errorf("worker-stream: %s %s: %w before it was answered", testToken, "prompt", stream.ErrClosed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if errors.Is(tc.err, runtime.ErrPromptUnanswered) || sendOutcome(tc.err) != runtime.OutcomeTransportLost {
				t.Fatalf("the send's error %v is unanswered %v with outcome %s, want a lost transport and no written prompt: this test proves nothing",
					tc.err, errors.Is(tc.err, runtime.ErrPromptUnanswered), sendOutcome(tc.err))
			}
			r := sendOut(t, queuedClaim(), heldTask())
			h := r.h
			sentAt := h.clock.Now()

			r.conn.answer(tc.err)
			h.settle(h.m)

			if lines := h.logs.lines(lostPromptLine); len(lines) != 1 {
				t.Fatalf("the log holds %d lines %q (%v), want one", len(lines), lostPromptLine, lines)
			}
			h.wantNoHeldLine("after the send was lost,")
			if got := h.outstanding(); len(got) != 0 {
				t.Fatalf("after the send was lost the prompts outstanding are %v, want none", got)
			}
			for where, p := range map[string]*Delivery{"the machine": h.claim().Pending, "the store": h.store.load(h.token).Pending} {
				if p == nil || p.ID != r.sent || p.SendFailures != 1 || !p.LastSendFailureAt.Equal(sentAt) || !strings.Contains(p.LastSendError, tc.err.Error()) {
					t.Fatalf("after the send was lost %s holds %+v, want %s recording one failed send, at %s, with %q", where, p, r.sent, sentAt, tc.err)
				}
			}
			h.wantBudgets(Budgets{})

			h.connect()

			if sent := h.conn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != r.sent {
				t.Fatalf("the next hello's connection was sent %+v, want the task again under %s", sent, r.sent)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// Each way a hold ends is logged once, with the held prompt's delivery and that end, and the hold
// was logged once when it began: a result, a refusal, the agent in no prompt, a death, a let-go,
// the end of the claim, the task's retirement by the workflow and the claim's rebuild after a
// refused write. The agent in no prompt also counts one failed send and sends nothing in its own
// decision.
func TestEachEndOfAHoldIsLoggedOnceWithItsEnd(t *testing.T) {
	for _, tc := range []struct {
		end holdEnd
		// ends holds the prompt and ends the hold as end does.
		ends func(t *testing.T) *heldRig
	}{
		{holdEndResult, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			r.h.must(StreamTurnStart{Claim: r.h.token})
			r.h.must(StreamPromptResult{Claim: r.h.token, DeliveryID: r.sent, AgentInvoked: true})
			return r
		}},
		{holdEndRefusal, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			r.handle(r.busyRefusal(r.conn.Sequence(), false))
			return r
		}},
		{holdEndNoPrompt, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			due, _ := r.h.turnWait()
			r.h.clock.Advance(testRPC + time.Second)
			r.releasedNoTurn("at the release,", due)
			return r
		}},
		{holdEndDeath, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			r.h.observe(runtime.Gone)
			return r
		}},
		{holdEndLetGo, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator, Reason: "an operator's hold"})
			r.h.wantState(StateSuspended)
			return r
		}},
		{holdEndClaimEnd, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			r.h.must(RequestTreeClose{Claim: r.h.token})
			r.h.wantState(StateRetired)
			return r
		}},
		{holdEndWorkflow, func(t *testing.T) *heldRig {
			r := heldAtIdle(t, queuedClaim(), heldTask())
			task := heldTask()
			if retired, err := r.h.m.RetireStoppedTask(r.h.ctx, task.Phase, task.Generation, task.Entry); !retired || err != nil {
				t.Fatalf("RetireStoppedTask of the held task = %t, %v; want true, nil", retired, err)
			}
			return r
		}},
		{holdEndRebuild, func(t *testing.T) *heldRig {
			// The agent's own turn confirms the task while the send has no answer, so the send's
			// end has a take-back to write, and the store refuses that write.
			r := sendOut(t, queuedClaim(), heldTask())
			r.ownTurnDuringSend()
			r.h.store.fail("PutDelivery", checkRefusal())
			r.runsOut()
			r.h.store.fail("PutDelivery", nil)
			return r
		}},
	} {
		t.Run(string(tc.end), func(t *testing.T) {
			r := tc.ends(t)
			r.h.wantHeldLine("by the hold's end,", r.sent, false)
			r.h.wantHoldEnds("by the hold's end,", r.sent, tc.end)
		})
	}
}

// waitArmedFor fails unless the wait for the held prompt's turn is armed for one wait from now.
func (h *harness) waitArmedFor(when string) {
	h.t.Helper()
	due, armed := h.turnWait()
	if want := h.clock.Now().Add(testRPC); !armed || !due.Equal(want) {
		h.t.Fatalf("%s the wait for a turn is armed %v, due %s, want it armed for %s", when, armed, due, want)
	}
}

// noTurnWait fails if a wait for a turn is armed.
func (h *harness) noTurnWait(when string) {
	h.t.Helper()
	if due, armed := h.turnWait(); armed {
		h.t.Fatalf("%s a wait for a turn is armed, due %s, want none", when, due)
	}
}

// compact takes the claim for a compaction of its session, held at the stand-in connection until
// release is called, and answers release and the channel Machine.Compact's answer comes on.
func (r *heldRig) compact(t *testing.T) (release func(), compacted chan error) {
	t.Helper()
	release = r.conn.HoldCompact()
	compacted = make(chan error, 1)
	go func() { compacted <- r.h.m.Compact(r.h.ctx, testCompactInstructions) }()
	testwait.WithinPolling(t, 5*time.Second, time.Millisecond, "the claim taken for its compaction, held at the connection", func() bool {
		return r.h.m.View().Claim.Compacting && r.conn.CompactsHeld() > 0
	})
	return release, compacted
}

// endCompaction lets the held compaction end and waits for Machine.Compact's answer, which comes
// once the machine has decided the compaction's end (CompactEnded). It waits for no send's
// goroutine, so a send still at the gate stays there.
func (r *heldRig) endCompaction(t *testing.T, release func(), compacted chan error) {
	t.Helper()
	release()
	testwait.ReceiveWithin(t, helperWait(t), "the compaction's end", "Machine.Compact did not return", compacted)
}

// The wait for a held prompt's turn (TimerTurn) runs only while the agent is in no run of its own:
// it is armed when the send ends with the agent in no run and again at the end of each turn of the
// agent's own, and a turn's start disarms it. A turn end the daemon never saw begin arms it again
// rather than send; a sweep inside it asks nothing and so never shortens it; a timer of an earlier
// wait decides nothing; watchAgain arms it by the same rule; and while a compaction runs nothing
// ends the hold, the wait being armed when the compaction ends only where no turn still runs. At
// the wait's end the agent in no prompt releases the hold, which counts one failed send and sends
// nothing in its own decision: the task goes again at the next sweep.
func TestTheHeldWaitRunsOnlyOutsideTheAgentsRun(t *testing.T) {
	t.Run("two own turns in a row", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		h := r.h
		h.noTurnWait("in the agent's first turn,")
		h.advance(10 * testRPC)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.waitArmedFor("at the first turn's end,")
		h.advance(testRPC / 2)
		h.must(StreamTurnStart{Claim: h.token})
		h.noTurnWait("in the agent's second turn,")
		h.advance(10 * testRPC)
		if got := r.conn.states(); got != 0 {
			t.Fatalf("through two turns of the agent's own the agent was asked get_state %d times, want none", got)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.waitArmedFor("at the second turn's end,")
		due, _ := h.turnWait()

		h.clock.Advance(testRPC + time.Second)

		if got := r.conn.states(); got != 1 {
			t.Fatalf("at the end of the wait the agent was asked get_state %d times, want once", got)
		}
		r.releasedNoTurn("at the end of the wait,", due)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
	})

	t.Run("a blind turn end", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h
		h.advance(testRPC / 2)

		r.handle(StreamTurnEnd{Claim: h.token}) // the end of a turn the daemon never saw begin

		if got := h.sendingNow(); got != "" {
			t.Fatalf("the blind turn end sent %s, want nothing while the prompt is held", got)
		}
		h.waitArmedFor("after the blind turn end,")
		due, _ := h.turnWait()
		h.advance(testRPC/2 + time.Second)
		if got := r.conn.states(); got != 0 {
			t.Fatalf("one wait after the send's end the agent was asked get_state %d times, want none: the blind turn end armed the wait again", got)
		}
		h.clock.Advance(testRPC / 2)
		if got := r.conn.states(); got != 1 {
			t.Fatalf("one wait after the blind turn end the agent was asked get_state %d times, want once", got)
		}
		r.releasedNoTurn("at the end of the wait,", due)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
	})

	t.Run("a sweep inside the wait", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h
		due, _ := h.turnWait()
		h.advance(testRPC / 2)

		r.handle(h.sweep())

		if got := r.conn.states(); got != 0 {
			t.Fatalf("the sweep inside the wait asked get_state %d times, want none: it never shortens the wait", got)
		}
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the sweep inside the wait sent %s, want nothing", got)
		}
		if now, armed := h.turnWait(); !armed || !now.Equal(due) {
			t.Fatalf("after the sweep the wait is armed %v, due %s, want it as it was, due %s", armed, now, due)
		}
		h.clock.Advance(testRPC/2 + time.Second)
		if got := r.conn.states(); got != 1 {
			t.Fatalf("at the end of the wait the agent was asked get_state %d times, want once", got)
		}
		r.releasedNoTurn("at the end of the wait,", due)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
	})

	t.Run("a stale timer after a release", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h
		h.m.mu.Lock()
		first := h.m.timers[TimerTurn]
		h.m.mu.Unlock()
		stale := Timer{Claim: h.token, Kind: TimerTurn, Generation: h.generation(), Seq: first.seq, DeliveryID: first.deliveryID}
		h.must(StreamTurnStart{Claim: h.token}) // a turn of the agent's own disarms the wait
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.waitArmedFor("at the turn's end,")
		due, _ := h.turnWait()
		h.clock.Advance(testRPC + time.Second)
		r.releasedNoTurn("at the end of the wait,", due)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		asked, sent := r.conn.states(), r.conn.prompted()

		h.must(stale)

		if got := r.conn.states(); got != asked {
			t.Fatalf("the timer of the first wait asked get_state %d more times, want none: it is stale", got-asked)
		}
		if got := r.conn.prompted(); !slices.Equal(got, sent) {
			t.Fatalf("the timer of the first wait sent %v, want nothing more than %v", got, sent)
		}
		if got := h.ackedEntries(); !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("after the stale timer the acknowledged prompts are %v, want the send again, %s", got, r.sent)
		}
		h.wantBudgets(Budgets{})
	})

	t.Run("watchAgain over a held prompt in a working claim", func(t *testing.T) {
		r := heldInOwnRun(t, queuedClaim(), heldTask())
		h := r.h
		h.m.mu.Lock()
		h.m.watchAgain()
		h.m.mu.Unlock()
		h.noTurnWait("after watchAgain in the agent's own turn,")

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.m.mu.Lock()
		h.m.disarm(TimerTurn)
		h.m.watchAgain()
		h.m.mu.Unlock()
		h.waitArmedFor("after watchAgain with the agent in no run,")
	})

	t.Run("a compaction that ends with a turn still running", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h
		release, compacted := r.compact(t)
		h.advance(testRPC + time.Second)
		r.handle(h.sweep())
		if got := r.conn.states(); got != 0 {
			t.Fatalf("under the compaction the agent was asked get_state %d times, want none: nothing ends the hold while it runs", got)
		}
		r.handle(StreamTurnStart{Claim: h.token}) // a turn starts under the compaction

		r.endCompaction(t, release, compacted)

		h.wantState(StateWorking)
		h.noTurnWait("at the end of a compaction with a turn still running,")
		if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("at the compaction's end the held prompts are %v, want %s held still", got, r.sent)
		}
		h.wantHoldEnds("at the compaction's end,", r.sent)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.waitArmedFor("at the end of the turn that ran under the compaction,")
		due, _ := h.turnWait()
		h.clock.Advance(testRPC + time.Second)
		if got := r.conn.states(); got != 1 {
			t.Fatalf("at the end of the wait the agent was asked get_state %d times, want once", got)
		}
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatalf("at the release the claim holds %+v, want its tentative confirmation taken back", p)
		}
		r.releasedNoTurn("at the end of the wait,", due)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
	})

	t.Run("a compaction that ends with a tentatively confirmed turn already over", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h
		release, compacted := r.compact(t)
		h.advance(testRPC + time.Second)
		r.handle(h.sweep())
		r.handle(StreamTurnStart{Claim: h.token})
		r.handle(StreamTurnEnd{Claim: h.token})
		if got := r.conn.states(); got != 0 {
			t.Fatalf("under the compaction the agent was asked get_state %d times, want none: nothing ends the hold while it runs", got)
		}
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("after the turn under the compaction the claim holds %+v, want the task confirmed tentatively: this test proves nothing", p)
		}

		r.endCompaction(t, release, compacted)

		if state := h.state(); state == StateWorking {
			t.Fatalf("the claim is %s after the compaction's end, want it given back", state)
		}
		h.waitArmedFor("at the end of a compaction whose turn is over,")
		due, _ := h.turnWait()
		h.clock.Advance(testRPC + time.Second)
		if got := r.conn.states(); got != 1 {
			t.Fatalf("at the end of the wait the agent was asked get_state %d times, want once", got)
		}
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatalf("at the release the claim holds %+v, want its tentative confirmation taken back", p)
		}
		r.releasedNoTurn("at the end of the wait,", due)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
	})
}

// besideAcked is a task whose acknowledged prompt's wait for its turn ran out, so that prompt stays
// outstanding under its own id and the task is charged for it (noTurn). The task's next send waits
// at the stand-in, and the acknowledged prompt's turn starts late meanwhile: it is the session's
// next, so it confirms the task, crediting the news that prompt carried. Where rotationFails, the
// store fails the write of the wait's take-back, so the task keeps the acknowledged prompt's id
// and the next send goes under that id.
func besideAcked(t *testing.T, rotationFails bool) (r *heldRig, acked string) {
	t.Helper()
	h := newBareHarness(t)
	news := &designNewsAnswer{task: heldTask().Task, news: []byte(heldNewsJSON)}
	h.deps.DesignNews = news.answer
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(withNews(heldTask()))
	acked = h.wantPrompts(1)[0].DeliveryID
	if rotationFails {
		h.store.fail("PutDelivery", brokenConnection())
	}
	h.advance(testRPC)
	h.store.fail("PutDelivery", nil)
	if p := h.pending(); (p.ID == acked) != rotationFails {
		t.Fatalf("after the acknowledged prompt's wait ran out the claim holds %+v, want it under %s %v: this test proves nothing", p, acked, rotationFails)
	}
	if got := h.ackedEntries(); !slices.Equal(got, []string{acked}) {
		t.Fatalf("the acknowledged prompts are %v, want %s outstanding past its wait: this test proves nothing", got, acked)
	}
	r = &heldRig{h: h, conn: newStandIn(), news: news, fence: &lookFence{}}
	h.conns.Register(h.token, r.conn)
	r.handle(h.sweep()) // the sweep sends the task again
	r.sent = r.conn.entry(t, "the task's next send")
	if p := h.pending(); r.sent != p.ID {
		t.Fatalf("the sweep sent %s while the claim holds %+v: this test proves nothing", r.sent, p)
	}
	r.handle(StreamTurnStart{Claim: h.token}) // the acknowledged prompt's turn, late
	if p := h.pending(); p.ConfirmedAt.IsZero() || !bytes.Equal(p.Carried, []byte(heldNewsJSON)) {
		t.Fatalf("the acknowledged prompt's turn left %+v, want the task confirmed with that prompt's news: this test proves nothing", p)
	}
	return r, acked
}

// A held prompt can stand beside an acknowledged prompt of the same task: the acknowledged one's
// wait ran out and a later send of the task got no answer. The release of the held prompt, by the
// wait's end or by the sweep, ends that hold alone and counts one failed send: the acknowledged
// prompt stays outstanding, its turn's confirmation and its credit stand, and the task waits for
// that prompt's result, which ends both entries. So does a held prompt under the acknowledged
// prompt's own id, where the store failed the id's rotation. A result that ran no turn, or one that
// ended in a provider error, ends the hold and serves nothing.
func TestAHeldPromptBesideAnAcknowledgedOne(t *testing.T) {
	// held runs the later send out and holds it beside the acknowledged prompt.
	held := func(t *testing.T, r *heldRig, acked string) {
		t.Helper()
		r.runsOut()
		r.wantHeld("after the later send ran out,")
		if got := r.h.ackedEntries(); !slices.Equal(got, []string{acked}) {
			t.Fatalf("after the later send ran out the acknowledged prompts are %v, want %s still", got, acked)
		}
		if p := r.h.pending(); p.ConfirmedAt.IsZero() || !bytes.Equal(p.Carried, []byte(heldNewsJSON)) {
			t.Fatalf("after the later send ran out the claim holds %+v, want the acknowledged prompt's confirmation and credit kept", p)
		}
		next := nextEntry()
		if err := r.h.m.Handle(r.h.ctx, next); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("a newer task while the prompt is held = %v, want %v", err, ErrDeliveryPending)
		}
	}
	// released fails unless the release, at at, ended the hold alone, counted one failed send and
	// kept the acknowledged prompt, its confirmation and its credit, with the task pending for that
	// prompt's result.
	released := func(t *testing.T, r *heldRig, acked string, at time.Time) {
		t.Helper()
		h := r.h
		if got := r.conn.states(); got != 1 {
			t.Fatalf("at the release the agent was asked get_state %d times, want once", got)
		}
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the release sent %s, want nothing: the task is confirmed by the acknowledged prompt's turn", got)
		}
		if got := h.heldEntries(); len(got) != 0 {
			t.Fatalf("after the release the held prompts are %v, want none", got)
		}
		if got := h.ackedEntries(); !slices.Equal(got, []string{acked}) {
			t.Fatalf("after the release the acknowledged prompts are %v, want %s kept", got, acked)
		}
		if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() || !bytes.Equal(p.Carried, []byte(heldNewsJSON)) {
			t.Fatalf("after the release the claim holds %+v, want the task pending, confirmed with the acknowledged prompt's credit", p)
		}
		h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
		h.wantReleasedNoTurn("at the release,", at)
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: acked, AgentInvoked: true})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the acknowledged prompt's result the claim holds %+v, want the task retired as served", p)
		}
		h.wantHoldEnds("after the acknowledged prompt's result,", r.sent, holdEndNoPrompt)
	}
	// byTheWait ends the turn and runs the wait for the held prompt's turn out, and answers when
	// it ran out.
	byTheWait := func(t *testing.T, r *heldRig) time.Time {
		t.Helper()
		r.h.mustQuiet(StreamTurnEnd{Claim: r.h.token})
		r.h.waitArmedFor("at the turn's end,")
		due, _ := r.h.turnWait()
		r.h.clock.Advance(testRPC + time.Second)
		return due
	}
	// bySweep has the sweep ask the working claim's agent, which is in no prompt, and answers when.
	bySweep := func(t *testing.T, r *heldRig) time.Time {
		t.Helper()
		at := r.h.clock.Now()
		r.handle(r.h.sweep())
		if state := r.h.state(); state == StateWorking {
			t.Fatalf("after the sweep the claim is %s, want the turn ended", state)
		}
		return at
	}
	// bothEnd has the acknowledged prompt's result end both entries.
	bothEnd := func(t *testing.T, r *heldRig, acked string) {
		t.Helper()
		h := r.h
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: acked, AgentInvoked: true})
		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the acknowledged prompt's result the prompts outstanding are %v, want none", got)
		}
		h.wantHoldEnds("after the acknowledged prompt's result,", r.sent, holdEndResult)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want the task retired as served", p)
		}
	}

	for _, rotation := range []struct {
		name  string
		fails bool
	}{
		{"the task under a new id", false},
		{"the store failed the id's rotation", true},
	} {
		t.Run(rotation.name, func(t *testing.T) {
			t.Run("released by the wait's end", func(t *testing.T) {
				r, acked := besideAcked(t, rotation.fails)
				held(t, r, acked)
				released(t, r, acked, byTheWait(t, r))
				// The acknowledged prompt's late turn cleared the wait's charge, and the hold and
				// its release charge nothing.
				r.h.wantBudgets(Budgets{})
			})
			t.Run("released by the sweep", func(t *testing.T) {
				r, acked := besideAcked(t, rotation.fails)
				held(t, r, acked)
				released(t, r, acked, bySweep(t, r))
			})
			t.Run("the acknowledged prompt's result ends both", func(t *testing.T) {
				r, acked := besideAcked(t, rotation.fails)
				held(t, r, acked)
				bothEnd(t, r, acked)
			})
		})
	}

	t.Run("the later send's timeout after that result makes no hold", func(t *testing.T) {
		r, acked := besideAcked(t, false)
		h := r.h
		r.handle(StreamPromptResult{Claim: h.token, DeliveryID: acked, AgentInvoked: true})

		r.runsOut()

		h.wantNoHeldLine("after the later send's timeout came behind the result,")
		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the later send's timeout the prompts outstanding are %v, want none", got)
		}
		h.wantNoFailedSend("after the later send's timeout came behind the result,")
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want the task retired as served", p)
		}
	})

	t.Run("a held prompt's result that ran no turn", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h

		r.handle(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, Outcome: runtime.OutcomeNoTurnRun,
			Error: "the prompt ran no turn"})

		h.wantHoldEnds("after the result that ran no turn,", r.sent, holdEndResult)
		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the result the prompts outstanding are %v, want none", got)
		}
		if c := h.claim(); c.Pending == nil || c.ServingGeneration == heldTask().Generation {
			t.Fatalf("after the result that ran no turn the claim holds %+v and serves run %d, want the task kept, not served", c.Pending, c.ServingGeneration)
		}
	})

	t.Run("a held prompt's result that ended in a provider error", func(t *testing.T) {
		r := heldAtIdle(t, queuedClaim(), heldTask())
		h := r.h
		h.must(StreamTurnStart{Claim: h.token})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})

		r.handle(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})

		h.wantHoldEnds("after the result that ended in a provider error,", r.sent, holdEndResult)
		if got := h.outstanding(); len(got) != 0 {
			t.Fatalf("after the result the prompts outstanding are %v, want none", got)
		}
		if c := h.claim(); c.Pending == nil || c.ServingGeneration == heldTask().Generation {
			t.Fatalf("after the provider error the claim holds %+v and serves run %d, want the task kept, not served", c.Pending, c.ServingGeneration)
		}
	})
}

// RetireLookTask for the task of a look that ended answers ErrTaskSending while a held prompt of
// that task is outstanding, confirmed tentatively or not, and applies no report's effect, as it
// does while a send of the task is in flight. The outbox runs the row again, and by then the hold's
// end has decided the task: its result served it, or the agent in no prompt released it and the
// release retired it, unsent and not served, with no failed send to count since no task is
// left pending. The row run again answers no error, and a reported row then applies its effects,
// in either order of the report's row and the close's.
// RetireLookTask of a task of another look answers no error, keeps the held task and applies the
// report's effects; of a confirmed task with no hold, it answers no error, clears the prompt
// counts and keeps the task until its turn ends.
func TestRetireLookTaskWhileAPromptOfItIsHeld(t *testing.T) {
	counted := func() Claim {
		c := queuedClaim()
		c.Budgets = Budgets{PromptFailures: 2, PromptRetires: 1}
		return c
	}
	for _, confirmed := range []bool{false, true} {
		for _, end := range []string{"its result", "the agent in no prompt"} {
			for _, order := range []struct {
				name  string
				calls []bool
			}{
				{"the report's row first", []bool{true, false}},
				{"the close's row first", []bool{false, true}},
			} {
				name := "unconfirmed"
				if confirmed {
					name = "tentatively confirmed"
				}
				t.Run(name+", ended by "+end+", "+order.name, func(t *testing.T) {
					r := heldAtIdle(t, counted(), lookTask())
					h := r.h
					if confirmed {
						h.must(StreamTurnStart{Claim: h.token})
						h.mustQuiet(StreamTurnEnd{Claim: h.token})
						if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() {
							t.Fatalf("a turn while the prompt is held left %+v, want the task confirmed tentatively: this test proves nothing", p)
						}
					}
					before := h.claim()
					r.fence.end()

					for _, reported := range order.calls {
						retired, err := h.m.RetireLookTask(h.ctx, heldLook, reported)
						if retired || !errors.Is(err, ErrTaskSending) {
							t.Fatalf("RetireLookTask(reported=%t) while the prompt is held = %t, %v; want false, %v", reported, retired, err, ErrTaskSending)
						}
						c := h.claim()
						if c.Pending == nil || c.Pending.ID != r.sent {
							t.Fatalf("after RetireLookTask(reported=%t) the claim holds %+v, want %s pending still", reported, c.Pending, r.sent)
						}
						if c.ServingCheckLook != before.ServingCheckLook || c.Budgets != before.Budgets {
							t.Fatalf("after RetireLookTask(reported=%t) the claim serves look %+v with budgets %+v, want %+v and %+v: no report's effect while the prompt is held",
								reported, c.ServingCheckLook, c.Budgets, before.ServingCheckLook, before.Budgets)
						}
					}

					switch end {
					case "its result":
						if !confirmed {
							h.must(StreamTurnStart{Claim: h.token}) // the held prompt's turn
						}
						h.must(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true})
						if !confirmed {
							h.mustQuiet(StreamTurnEnd{Claim: h.token})
						}
					default:
						h.clock.Advance(testRPC + time.Second)
						if got := h.sendingNow(); got != "" {
							t.Fatalf("the release sent %s, want nothing: the task's look has ended", got)
						}
						if c := h.claim(); c.ServingCheckLook != before.ServingCheckLook {
							t.Fatalf("after the release the claim serves look %+v, want %+v: the task was retired unsent, not served", c.ServingCheckLook, before.ServingCheckLook)
						}
					}
					if p := h.claim().Pending; p != nil {
						t.Fatalf("after the hold's end the claim holds %+v, want the ended look's task decided", p)
					}

					for _, reported := range order.calls {
						if retired, err := h.m.RetireLookTask(h.ctx, heldLook, reported); retired || err != nil {
							t.Fatalf("RetireLookTask(reported=%t) run again after the hold's end = %t, %v; want false, nil", reported, retired, err)
						}
					}
					c := h.claim()
					if c.ServingCheckLook != heldLook || c.Budgets.PromptFailures != 0 || c.Budgets.PromptRetires != 0 {
						t.Fatalf("after the rows ran again the claim serves look %+v with budgets %+v, want %+v and the prompt counts cleared",
							c.ServingCheckLook, c.Budgets, heldLook)
					}
				})
			}
		}
	}

	t.Run("a task of another look", func(t *testing.T) {
		r := heldAtIdle(t, counted(), lookTask())
		h := r.h
		if retired, err := h.m.RetireLookTask(h.ctx, nextLook, true); retired || err != nil {
			t.Fatalf("RetireLookTask of another look = %t, %v; want false, nil", retired, err)
		}
		c := h.claim()
		if c.Pending == nil || c.Pending.ID != r.sent || c.ServingCheckLook != nextLook || c.Budgets.PromptFailures != 0 || c.Budgets.PromptRetires != 0 {
			t.Fatalf("after RetireLookTask of another look the claim holds %+v, serves look %+v with budgets %+v, want %s kept, look %+v served and the prompt counts cleared",
				c.Pending, c.ServingCheckLook, c.Budgets, r.sent, nextLook)
		}
		if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("after RetireLookTask of another look the held prompts are %v, want %s held still", got, r.sent)
		}
	})

	t.Run("a confirmed task with no hold", func(t *testing.T) {
		h, fence := newLookHarness(t, counted())
		fence.open(heldLook, heldLookID)
		h.reach(StateReady)
		h.must(lookTask())
		h.must(StreamTurnStart{Claim: h.token})
		if p := h.pending(); p.ConfirmedAt.IsZero() || len(h.heldEntries()) != 0 {
			t.Fatalf("the look's task is %+v with held prompts %v, want it confirmed by its acknowledged prompt's turn: this test proves nothing", p, h.heldEntries())
		}
		fence.end()
		if retired, err := h.m.RetireLookTask(h.ctx, heldLook, true); retired || err != nil {
			t.Fatalf("RetireLookTask of a confirmed task = %t, %v; want false, nil", retired, err)
		}
		if c := h.claim(); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.Budgets.PromptFailures != 0 {
			t.Fatalf("after RetireLookTask the claim holds %+v with budgets %+v, want the confirmed task kept until its turn ends and the counts cleared", c.Pending, c.Budgets)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want the task retired", p)
		}
	})
}

// writeWatch is the store double that keeps each delivery a write that failed was asked to write,
// as it was asked, so a row reads what a refused write would have stored.
type writeWatch struct {
	*memStore
	mu     sync.Mutex
	failed []Delivery
}

// on is the harness option that puts the watch in front of the harness's store.
func (w *writeWatch) on(h *harness) {
	w.memStore = h.store
	h.deps.Store = w
}

func (w *writeWatch) keep(d Delivery, err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failed = append(w.failed, d)
}

func (w *writeWatch) failedWrites() []Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.failed)
}

func (w *writeWatch) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	err := w.memStore.PutDelivery(ctx, token, d)
	w.keep(d, err)
	return err
}

func (w *writeWatch) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	err := w.memStore.PutClaimAndDelivery(ctx, c, d)
	w.keep(d, err)
	return err
}

// recordAt is the place in the log of the first record whose message is message, -1 for none.
func (h *harness) recordAt(message string) int {
	h.records.mu.Lock()
	defer h.records.mu.Unlock()
	return slices.IndexFunc(h.records.kept, func(r loggedRecord) bool { return r.message == message })
}

// The take-back a hold makes is written as a refused send's take-back is, at the send's end and at
// the release. A write that fails for a cause the rule owes is carried: memory has taken back,
// every claim write carries the delivery until a write of both lands, so the store never holds an
// idle claim beside a confirmation memory took back, and the decision goes on; at the release it
// sends nothing, the release being one failed send whose task goes again at the next sweep. A
// write the store refuses ends the decision with the claim's rebuild, and nothing is sent in it.
// At the send's end the hold already exists, so the rebuild ends it; at the release it has ended
// already, and the write that was refused carried no credit of the prompt it ended.
func TestAHeldPromptsTakeBackSurvivesAFailedWrite(t *testing.T) {
	// toldTwice holds the prompt in the agent's own run, and runs a second turn of the agent's own
	// that confirms the task tentatively, crediting the held prompt's news and telling the claim's
	// record again; the wait for the held prompt's turn is armed at that turn's end.
	toldTwice := func(t *testing.T, tune ...func(*harness)) *heldRig {
		t.Helper()
		r := heldInOwnRun(t, tellingClaim(queuedClaim()), withNews(heldTask()), tune...)
		h := r.h
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.must(StreamTurnStart{Claim: h.token})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() || !bytes.Equal(p.Carried, []byte(heldNewsJSON)) {
			t.Fatalf("a second turn of the agent's own left %+v, want the task confirmed tentatively with the held prompt's news: this test proves nothing", p)
		}
		h.waitArmedFor("at the second turn's end,")
		return r
	}

	t.Run("at the send's end, owed", func(t *testing.T) {
		r := sendOut(t, tellingClaim(queuedClaim()), withNews(heldTask()))
		h := r.h
		r.ownTurnDuringSend()
		h.store.fail("PutDelivery", brokenConnection())

		r.runsOut()

		r.wantHeld("after the send ran out with the take-back's write failing,")
		if p := h.pending(); !p.ConfirmedAt.IsZero() || len(p.Carried) != 0 {
			t.Fatalf("after the failed write the claim holds %+v, want the confirmation and its credit taken back in memory", p)
		}
		if !h.carryingPending() {
			t.Fatal("after the failed write the claim's writes do not carry the delivery, want them to until a write of both lands")
		}
		noIdleBesideConfirmed := func(when string) {
			t.Helper()
			if s := h.store.load(h.token); s.State == StateIdle && s.Pending != nil && !s.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("%s the store holds the claim idle beside %s confirmed, want never: a restart would retire the task as served", when, s.Pending.ID)
			}
		}
		noIdleBesideConfirmed("after the send's end,")
		// The turn's end writes the claim idle; the write carries the delivery, whose write still
		// fails, so the decision answers that failure, owed, and memory holds the claim idle.
		_ = h.handleQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		noIdleBesideConfirmed("after the agent's own turn ended with the delivery's write failing,")

		h.store.fail("PutDelivery", nil)
		// The claim's next decision, one that touches neither the task nor the hold, writes what
		// memory took back (settle).
		h.must(StreamToolStep{Claim: h.token, Tool: "bash", CallID: "call-1"})

		if s := h.store.load(h.token); s.Pending == nil || !s.Pending.ConfirmedAt.IsZero() || s.State != StateIdle {
			t.Fatalf("once the store took writes again it holds %s with %+v, want the claim idle beside the task unconfirmed", s.State, s.Pending)
		}
		h.wantEndedTold(false, "", "once the store took writes again")
		if h.carryingPending() {
			t.Fatal("after a write of both landed the claim's writes still carry the delivery")
		}
	})

	t.Run("at the send's end, refused", func(t *testing.T) {
		r := sendOut(t, tellingClaim(queuedClaim()), withNews(heldTask()))
		h := r.h
		r.ownTurnDuringSend()
		h.store.fail("PutDelivery", checkRefusal())

		r.runsOut()

		h.store.fail("PutDelivery", nil)
		h.wantHeldLine("after the refused write,", r.sent, false)
		h.wantHoldEnds("after the refused write,", r.sent, holdEndRebuild)
		if held, ended := h.recordAt(heldPromptLine), h.recordAt(holdEndedLine); held > ended {
			t.Fatalf("the held line is record %d and the hold-end line record %d, want the held line first", held, ended)
		}
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the decision the refused write ended sent %s, want nothing", got)
		}
		if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
			t.Fatalf("the stand-in was sent %v, want the task once", sent)
		}
	})

	t.Run("at the release, owed", func(t *testing.T) {
		r := toldTwice(t)
		h := r.h
		due, _ := h.turnWait()
		h.store.fail("PutDelivery", brokenConnection())

		h.clock.Advance(testRPC + time.Second)

		h.wantHoldEnds("at the release with the take-back's write failing,", r.sent, holdEndNoPrompt)
		if p := h.pending(); !p.ConfirmedAt.IsZero() || len(p.Carried) != 0 {
			t.Fatalf("after the release's failed write the claim holds %+v, want the confirmation and its credit taken back in memory", p)
		}
		if e := h.claim().EndedWork; e.Told {
			t.Fatalf("after the release the claim's record is %+v, want what the confirmation told taken back", e)
		}
		if !h.carryingPending() {
			t.Fatal("after the release's failed write the claim's writes do not carry the delivery, want them to until a write of both lands")
		}
		if got := h.sendingNow(); got != "" {
			t.Fatalf("after the release's owed write the send in flight is %q, want none: the decision goes on, and the task goes again at the next sweep", got)
		}
		if p := h.pending(); p.SendFailures != 1 || !p.LastSendFailureAt.Equal(due) || p.LastSendError != releasedNoTurnError {
			t.Fatalf("after the release's owed write the claim holds %+v, want the release recorded in memory as one failed send, at %s, with %q",
				p, due, releasedNoTurnError)
		}

		h.store.fail("PutDelivery", nil)
		r.sentAtTheNextSweep("at the sweep after the release,", r.sent)
		if stored, ok := h.store.delivery(h.token); !ok || !stored.ConfirmedAt.IsZero() || stored.SendFailures != 1 || stored.LastSendError != releasedNoTurnError {
			t.Fatalf("once the store took writes again it holds %+v (held %t), want the task unconfirmed, recording the release as one failed send", stored, ok)
		}
	})

	t.Run("at the release, refused", func(t *testing.T) {
		watch := &writeWatch{}
		r := toldTwice(t, watch.on)
		h := r.h
		h.store.fail("PutDelivery", checkRefusal())
		refusedBefore := len(watch.failedWrites())

		h.clock.Advance(testRPC + time.Second)

		h.store.fail("PutDelivery", nil)
		h.wantHoldEnds("at the release with the take-back's write refused,", r.sent, holdEndNoPrompt)
		refused := watch.failedWrites()[refusedBefore:]
		if len(refused) == 0 {
			t.Fatal("the release wrote nothing the store refused: this test proves nothing")
		}
		if d := refused[0]; d.ID != r.sent || !d.ConfirmedAt.IsZero() || len(d.Carried) != 0 {
			t.Fatalf("the release's refused write was of %+v, want %s unconfirmed with no credit: the removed prompt's news is not copied", d, r.sent)
		}
		if got := h.sendingNow(); got != "" {
			t.Fatalf("the decision the refused write ended sent %s, want nothing", got)
		}
		if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent}) {
			t.Fatalf("the stand-in was sent %v, want the task once", sent)
		}
	})
}

// A send the compaction held keeps the confirmation a turn took while the send had no answer, the
// handshake's confirmation and what that confirmation told, when its wait runs
// out after the compaction's end: Oh My Pi parks a prompt behind its handoff, so the turn is the
// prompt's. The prompt is held as every unanswered prompt is, and its held line says the
// compaction held it.
func TestACompactionHeldSendKeepsTheConfirmationATurnTookBeforeItTimedOut(t *testing.T) {
	r := sendOut(t, tellingClaim(queuedClaim()), withNews(heldTask()))
	h := r.h
	release, compacted := r.compact(t)
	r.handle(StreamTurnStart{Claim: h.token}) // taken for the task's, its send in flight
	confirmed, handshake := h.pending(), h.claim().Handshake
	if confirmed.ConfirmedAt.IsZero() || !bytes.Equal(confirmed.Carried, []byte(heldNewsJSON)) || handshake.ConfirmedAt.IsZero() {
		t.Fatalf("the turn under the compaction left %+v with handshake %+v, want the task confirmed with its send's news: this test proves nothing", confirmed, handshake)
	}
	r.endCompaction(t, release, compacted)

	r.runsOut()

	if p := h.pending(); p.ID != r.sent || !p.ConfirmedAt.Equal(confirmed.ConfirmedAt) || !bytes.Equal(p.Carried, []byte(heldNewsJSON)) {
		t.Fatalf("after the compaction's held send ran out the claim holds %+v, want %+v's confirmation and credit kept", p, confirmed)
	}
	h.wantHandshake("after the compaction's held send ran out,", handshake)
	h.wantEndedTold(true, r.sent, "after the compaction's held send ran out")
	if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
		t.Fatalf("after the compaction's held send ran out the held prompts are %v, want %s", got, r.sent)
	}
	h.wantNoFailedSend("after the compaction's held send ran out,")
	h.wantHeldLine("after the compaction's held send ran out,", r.sent, true)
}

// No newer task takes the place of the pending task while Oh My Pi may still hold its prompt: while
// the task's send has no answer, and while its prompt is held. That holds on every path of queue —
// an ended look, news alone behind work, a provider error's owed task, a relaunch's record, each
// rule of supersedes, a confirmed task and an unconfirmed one — at a start whose own task meets the
// held task (StartedBy) and for the operator's task that would run a parked launch
// (runParkedLaunchNow). The same request again and a request already given are accepted and queue
// nothing. Every other is refused behind the pending task, which stays as it was, with
// its row and the store, and nothing of it is sent.
func TestANewerTaskWaitsBehindAHeldPromptOnEveryPathOfQueue(t *testing.T) {
	deliver := func(req RequestDeliver) func(*testing.T, *heldRig) error {
		return func(t *testing.T, r *heldRig) error {
			req.Claim = r.h.token
			return r.h.m.Handle(r.h.ctx, req)
		}
	}
	phaseTask := func(t *testing.T) *heldRig { return sendOut(t, queuedClaim(), heldTask()) }
	root := func(task RequestDeliver) func(*testing.T) *heldRig {
		return func(t *testing.T) *heldRig { return sendOut(t, rootClaim(), task) }
	}
	relaunchRecord := func(tune ...func(*harness)) func(*testing.T) *heldRig {
		return func(t *testing.T) *heldRig {
			r := sendOut(t, tellingClaim(queuedClaim()), RequestDeliver{}, tune...)
			if !relaunchTask(r.sent) {
				t.Fatalf("the ready sent %s, want the daemon's own delivery of the relaunch's record: this test proves nothing", r.sent)
			}
			return r
		}
	}
	providerOwed := func(t *testing.T) *heldRig {
		h := newHarness(t)
		h.reach(StateWorking)
		h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529})
		r := &heldRig{h: h, conn: newStandIn(), news: &designNewsAnswer{}, fence: &lookFence{}}
		h.conns.Register(h.token, r.conn)
		h.clock.Advance(30*time.Second + time.Second) // the ladder's first wait
		r.sent = r.conn.entry(t, "the ladder's send of the owed task")
		if p := h.pending(); p.ID != r.sent {
			t.Fatalf("the ladder sent %s while the claim holds %+v: this test proves nothing", r.sent, p)
		}
		return r
	}
	newsAloneNext := newsAlone()
	newsAloneNext.ID, newsAloneNext.Row = "outbox:44", 44
	given := heldTask()
	given.ID, given.Row, given.Task = "outbox:43", 43, "The work of entry 1, given again."

	for _, path := range []struct {
		name string
		// out is the pending task's send, waiting at the gate.
		out func(t *testing.T) *heldRig
		// whileOut comes while the send has no answer, and whileHeld once the prompt is held.
		whileOut, whileHeld func(r *heldRig)
		// newer is what meets the pending task, and its answer.
		newer    func(t *testing.T, r *heldRig) error
		accepted bool
	}{
		{name: "the same request again", out: phaseTask, newer: deliver(heldTask()), accepted: true},
		{name: "a request already given", out: phaseTask, newer: deliver(given), accepted: true},
		{name: "an ended look", out: func(t *testing.T) *heldRig { return sendOut(t, queuedClaim(), lookTask()) },
			newer: func(t *testing.T, r *heldRig) error {
				r.fence.open(nextLook, nextLookID)
				return deliver(nextLookTask())(t, r)
			}},
		{name: "news alone behind work", out: phaseTask, newer: deliver(newsAloneNext)},
		{name: "a provider error's owed task", out: providerOwed, newer: deliver(heldTask())},
		{name: "a relaunch's record", out: relaunchRecord(), newer: deliver(heldTask())},
		{name: "supersedes, news alone", out: func(t *testing.T) *heldRig { return sendOut(t, queuedClaim(), newsAlone()) },
			newer: deliver(heldTask())},
		{name: "supersedes, a root architect's earlier run", out: root(startTask(rootToken, 3, 1, 1)),
			newer: deliver(startTask(rootToken, 15, 2, 2))},
		{name: "supersedes, a root architect's lower entry", out: root(startTask(rootToken, 3, 2, 1)),
			newer: deliver(startTask(rootToken, 15, 2, 2))},
		{name: "a confirmed task", out: phaseTask, newer: deliver(nextEntry()),
			whileOut: func(r *heldRig) { r.ownTurnDuringSend() },
			whileHeld: func(r *heldRig) {
				r.handle(StreamTurnEnd{Claim: r.h.token})
				r.handle(StreamTurnStart{Claim: r.h.token}) // a second turn of the agent's own
			}},
		{name: "an unconfirmed task", out: phaseTask, newer: deliver(nextEntry())},
		{name: "the start whose own task meets the held task", out: root(startTask(rootToken, 3, 1, 1)),
			newer: func(t *testing.T, r *heldRig) error {
				task := startTask(rootToken, 15, 2, 2)
				if err := r.h.m.StartedBy(r.h.ctx, task.Row, &task); err != nil {
					t.Fatalf("StartedBy of the start whose own task meets the held task = %v, want nil", err)
				}
				return r.h.m.Handle(r.h.ctx, task)
			}},
		{name: "the operator's task over a parked launch",
			out: relaunchRecord(func(h *harness) { h.pace = pacedDeps(wakeRate); h.pace(&h.deps) }),
			newer: func(t *testing.T, r *heldRig) error {
				h := r.h
				starts := h.starts(h.token)
				r.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.StaleAddress, At: h.clock.Now()}})
				h.wantWaitingWake(WakeLaunch)
				err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "look at the production check"})
				if got := h.starts(h.token); got != starts {
					t.Fatalf("the operator's task ran the parked launch (%d starts, want %d): the held task is no task a newer one replaces", got, starts)
				}
				if h.m.View().WakeWaiting == nil {
					t.Fatal("the parked launch is gone after the operator's task, want it left where it waits")
				}
				return err
			}},
	} {
		for _, held := range []bool{false, true} {
			mode := "while the send has no answer"
			if held {
				mode = "while the prompt is held"
			}
			t.Run(path.name+"/"+mode, func(t *testing.T) {
				r := path.out(t)
				h := r.h
				if path.whileOut != nil {
					path.whileOut(r)
				}
				if held {
					r.runsOut()
					if path.whileHeld != nil {
						path.whileHeld(r)
					}
				}
				before, c := h.pending(), h.claim()
				stored, _ := h.store.delivery(h.token)
				writes, sending, prompted := h.store.deliveryLog(), h.sendingNow(), r.conn.prompted()

				err := path.newer(t, r)

				switch {
				case path.accepted && err != nil:
					t.Fatalf("the request = %v, want nil: queue accepts it and queues nothing", err)
				case !path.accepted && !errors.Is(err, ErrDeliveryPending):
					t.Fatalf("the newer task = %v, want %v: the pending task's prompt may still run", err, ErrDeliveryPending)
				}
				if after := h.pending(); after.ID != before.ID || after.Task != before.Task || !after.ConfirmedAt.Equal(before.ConfirmedAt) {
					t.Fatalf("the claim holds %+v after the newer task, want %+v as it was", after, before)
				}
				if now, _ := h.store.delivery(h.token); len(deliveryDiff(stored, now)) != 0 {
					t.Fatalf("the store holds %+v after the newer task, want %+v as it was", now, stored)
				}
				if got := h.store.deliveryLog(); !slices.Equal(got, writes) {
					t.Fatalf("the delivery writes are %v after the newer task, want %v as they were", got, writes)
				}
				if now := h.claim(); !slices.Equal(now.DeliveredRows, c.DeliveredRows) || now.GivenEntry != c.GivenEntry {
					t.Fatalf("the claim records rows %v and entry %d after the newer task, want %v and %d as they were",
						now.DeliveredRows, now.GivenEntry, c.DeliveredRows, c.GivenEntry)
				}
				if got := h.sendingNow(); got != sending {
					t.Fatalf("the send in flight is %q after the newer task, want %q as it was: nothing of the pending task is sent", got, sending)
				}
				if got := r.conn.prompted(); !slices.Equal(got, prompted) {
					t.Fatalf("the stand-in was sent %v after the newer task, want %v as before", got, prompted)
				}
			})
		}
	}
}

// A held prompt's own turn usually ends before its result comes. That end, with the result still
// to come, arms the wait for the held prompt's turn (turnEnded), and the result then retires the
// task as served. The wait goes with that result, since the turn it waited for has run: left armed
// under the retired id, its timer would be fenced as stale and never cleared, and every later task
// would wait behind it (sendPending). So a newer task queued after the result is sent at once, and
// no wait for a turn is left armed.
func TestAHeldPromptsResultAfterItsTurnsEndLeavesNoWaitThatHoldsTheNextTask(t *testing.T) {
	r := heldInOwnRun(t, queuedClaim(), heldTask())
	h := r.h
	h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the agent's own turn
	h.must(StreamTurnStart{Claim: h.token})    // the held prompt's turn
	if p := h.pending(); p.ID != r.sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("the held prompt's turn left %+v, want %s confirmed tentatively: this test proves nothing", p, r.sent)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the held prompt's turn ends before its result
	if !h.armed(TimerTurn) {
		t.Fatal("no wait for the held prompt's turn is armed at its turn's end with its result still to come: this test proves nothing")
	}
	if p := h.claim().Pending; p == nil || p.ID != r.sent {
		t.Fatalf("at the end of the held prompt's turn, before its result, the claim holds %+v, want %s pending still", p, r.sent)
	}

	h.must(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true})

	h.wantHoldEnds("after the held prompt's result,", r.sent, holdEndResult)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the held prompt's result the claim holds %+v, want %s retired as served", p, r.sent)
	}
	if log := h.store.deliveryLog(); !slices.Contains(log, "retire "+r.sent) {
		t.Fatalf("the delivery writes are %v, want %s retired", log, r.sent)
	}
	if due, armed := h.turnWait(); armed {
		// Not fatal: the newer task below shows what the wait left armed does.
		t.Errorf("after the held prompt's result retired the task a wait for a turn is armed, due %s, want none: the turn it waited for has run", due)
	}

	r.conn.open()
	newer := nextEntry()
	newer.Claim = h.token
	h.must(newer)
	if p := h.pending(); p.ID != newer.ID {
		t.Fatalf("after the task retired the claim holds %+v, want the newer task %s queued", p, newer.ID)
	}
	if sent := r.conn.prompted(); !slices.Equal(sent, []string{r.sent, newer.ID}) {
		t.Fatalf("the stand-in was sent %v, want the held task once and then the newer task %s at once", sent, newer.ID)
	}
}
