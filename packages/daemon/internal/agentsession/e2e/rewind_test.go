package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func forkExtension[T any](r *rig, c *client, method string, p any) T {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(c.ctx, forkTestBound)
	defer cancel()
	res, err := callForkExtension[T](ctx, c, method, p)
	if err != nil {
		r.t.Fatalf("%s: %v", method, err)
	}
	return res
}

func callForkExtension[T any](ctx context.Context, c *client, method string, p any) (res T, err error) {
	raw, err := c.conn.CallExtension(ctx, method, p)
	if err == nil {
		err = json.Unmarshal(raw, &res)
	}
	return res, err
}

func (r *rig) forkState(c *client, sid uuid.UUID) legionacp.StateResult {
	r.t.Helper()
	return forkExtension[legionacp.StateResult](r, c, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
}

func rewindParams(sid uuid.UUID, to, head int64) legionacp.RewindParams {
	return legionacp.RewindParams{SessionID: sid.String(), CursorID: fmt.Sprintf("after:%d", to),
		Meta: map[string]any{legionacp.KeyHeadSeq: head}}
}

func (r *rig) forkTurnEnd(sid uuid.UUID, turn int) event.Event {
	r.t.Helper()
	return r.waitForkEvent(sid, event.KindTurnEnded, func(ev event.Event) bool {
		return decode[event.TurnEnded](r.t, ev).Turn == turn
	})
}

func (r *rig) rewindCheckpoint(sid uuid.UUID, request int64) event.Event {
	r.t.Helper()
	return r.waitForkEvent(sid, event.KindCheckpoint, func(ev event.Event) bool {
		cp := decode[event.Checkpoint](r.t, ev)
		return cp.Method == event.MethodRewind && cp.Rewind != nil && cp.Rewind.RequestSeq == request
	})
}

func requireRewindCount(r *rig, sid uuid.UUID, want int) {
	r.t.Helper()
	evs := r.events(sid)
	n := len(ofKind(evs, event.KindRewindRequested))
	var cps int
	for _, ev := range ofKind(evs, event.KindCheckpoint) {
		if decode[event.Checkpoint](r.t, ev).Method == event.MethodRewind {
			cps++
		}
	}
	if n != want || cps != want {
		r.t.Fatalf("session %s has %d rewind requests and %d checkpoints, want %d of each", sid, n, cps, want)
	}
}

func (r *rig) rewindRunning(c *client, sid uuid.UUID, to int64, start event.Event, kill bool) (*client, event.Event) {
	t := r.t
	t.Helper()
	seen := r.forkState(c, sid)
	p := rewindParams(sid, to, seen.HeadSeq)
	if !kill {
		if got := forkExtension[legionacp.RewindResult](r, c, legionacp.MethodRewind, p); !got.Rewound {
			t.Fatalf("rewind refused: %+v", got)
		}
	} else {
		ctx, cancel := context.WithCancel(c.ctx)
		defer cancel()
		pending := make(chan error, 1)
		go func() {
			_, err := callForkExtension[legionacp.RewindResult](ctx, c, legionacp.MethodRewind, p)
			pending <- err
		}()
		r.waitForkEvent(sid, event.KindCancelApplied, func(ev event.Event) bool { return ev.Seq > seen.HeadSeq+1 })
		r.crashDuringRewind(sid, seen.OpenTurn)
		cancel()
		<-pending
		r.start(r.driverRole())
		c = r.dial()
		if got := forkExtension[legionacp.RewindResult](r, c, legionacp.MethodRewind, p); !got.Rewound {
			t.Fatalf("rewind retry refused: %+v", got)
		}
	}
	request := seen.HeadSeq + 1
	cp := r.rewindCheckpoint(sid, request)
	end := r.forkTurnEnd(sid, seen.OpenTurn)
	body := decode[event.Checkpoint](t, cp)
	if end.Seq >= cp.Seq || body.Rewind.ToSeq != to || body.CoversToSeq < end.Seq || decode[event.TurnEnded](t, end).Code != event.CodeCancelled {
		t.Fatalf("rewind checkpoint %d covers through %d, target %d; want target %d and the cancelled turn end %d before it", cp.Seq, body.CoversToSeq, body.Rewind.ToSeq, to, end.Seq)
	}
	for _, ev := range ofKind(r.events(sid), event.KindToolStarted) {
		if ev.Seq > request && ev.Seq < cp.Seq {
			t.Fatalf("tool_started %d committed between rewind request %d and checkpoint %d", ev.Seq, request, cp.Seq)
		}
	}
	wantEpoch := seen.LeaseEpoch
	if kill {
		wantEpoch++
	}
	// A child-end wake can already hold a new lease by the time the gateway answers.
	if got := r.forkState(c, sid); got.SessionID != sid.String() || cp.Epoch != wantEpoch {
		t.Fatalf("rewound state = %+v, checkpoint epoch %d; want same session and epoch %d", got, cp.Epoch, wantEpoch)
	}
	pgid := decode[event.ToolStarted](t, start).PGID
	if pgid <= 0 {
		t.Fatalf("tool_started %d did not name a process group", start.Seq)
	}
	testwait.WithinPolling(t, forkTestBound, testwait.Poll, "the cancelled process group to go", func() bool {
		return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
	})
	return c, cp
}

func (r *rig) crashDuringRewind(sid uuid.UUID, turn int) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	conn, err := pgxConnect(ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.Begin(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var head int64
	if err := tx.QueryRow(ctx, `select head_seq from sessions where id = $1 for update`, sid).Scan(&head); err != nil {
		r.t.Fatal(err)
	}
	for _, ev := range ofKind(r.events(sid), event.KindTurnEnded) {
		if decode[event.TurnEnded](r.t, ev).Turn == turn {
			r.t.Fatalf("missed crash point: turn %d ended at %d before the lock at head %d", turn, ev.Seq, head)
		}
	}
	r.killForkProcess(r.driverRole())
	if err := tx.Commit(ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) waitRewindTool(sid uuid.UUID, after int64, marker string) event.Event {
	r.t.Helper()
	started := r.waitForkEvent(sid, event.KindToolStarted, func(start event.Event) bool {
		body := decode[event.ToolStarted](r.t, start)
		return start.Seq > after && body.PGID > 0
	})
	testwait.Eventually(r.t, "the TERM-ignoring tool to set its trap and write its marker", func() bool {
		return len(readLines(r.t, filepath.Join(r.workDir, marker))) > 0
	})
	return started
}

func (r *rig) requireMarker(marker string) {
	r.t.Helper()
	if got := readLines(r.t, filepath.Join(r.workDir, marker)); !slices.Equal(got, []string{"start"}) {
		r.t.Errorf("tool marker %s has lines %q, want exactly one start", marker, got)
	}
}

func (r *rig) requireModelLine(prompt string, want, absent []string) modelRequest {
	r.t.Helper()
	var req modelRequest
	testwait.WithinPolling(r.t, forkTestBound, testwait.Poll, "the completed first request for "+prompt, func() bool {
		for _, seen := range r.model.requests(r.t) {
			if strings.Contains(seen.Prompt, prompt) && seen.Step == 0 {
				req = seen
				return true
			}
		}
		return false
	})
	body := string(req.Request)
	left := body
	for _, word := range want {
		_, rest, ok := strings.Cut(left, word)
		if !ok {
			r.t.Fatalf("request for %q lacks %q at its expected place: %s", prompt, word, body)
		}
		left = rest
	}
	for _, word := range absent {
		if strings.Contains(body, word) {
			r.t.Fatalf("request for %q includes abandoned text %q: %s", prompt, word, body)
		}
	}
	return req
}

func (r *rig) requireHistory(c *client, sid uuid.UUID, abandoned bool, events ...event.Event) {
	r.t.Helper()
	h := forkExtension[legionacp.HistoryResult](r, c, legionacp.MethodHistory, legionacp.HistoryParams{
		SessionID: sid.String(), From: 1, To: r.forkState(c, sid).HeadSeq,
	})
	bySeq := map[int64]legionacp.HistoryEvent{}
	for _, ev := range h.Events {
		bySeq[ev.Seq] = ev
	}
	rangeRead := r.events(sid)
	for _, ev := range events {
		x, ok := bySeq[ev.Seq]
		if !ok || x.Abandoned != abandoned || x.Kind != string(ev.Kind) {
			r.t.Errorf("history at %d = %+v; want %s abandoned=%v", ev.Seq, x, ev.Kind, abandoned)
		}
		if !slices.ContainsFunc(rangeRead, func(got event.Event) bool {
			return got.Seq == ev.Seq && got.Kind == ev.Kind && string(got.Body) == string(ev.Body)
		}) {
			r.t.Errorf("Range lost or changed event %d (%s)", ev.Seq, ev.Kind)
		}
	}
}

// The child-end wake is itself a retained turn until the second cut abandons it.
func (r *rig) cutParentTurn(c *client, sid uuid.UUID, kill bool) (*client, event.Event, []event.Event, []string) {
	t := r.t
	t.Helper()
	if end := c.prompt(sid, "g10-first", "keep").wait(t, forkTestBound); end.Code != string(event.CodeDone) {
		t.Fatalf("first prompt: %+v", end)
	}
	first := r.forkTurnEnd(sid, 1)
	ack := c.submit(t, sid, "g10-rewind-delete", "delete")
	start := r.waitRewindTool(sid, first.Seq, "rewind-delete.marks")
	child := r.child(sid)
	r.trackSession(child)
	r.waitForkEvent(child, event.KindTurnStarted, nil)
	var open event.Event
	var abandoned, side []event.Event
	for _, ev := range r.events(sid) {
		if ev.Seq == ack.Seq {
			open = ev
		}
		if ev.Seq > first.Seq {
			abandoned = append(abandoned, ev)
		}
	}
	if open.Seq == 0 {
		t.Fatalf("acknowledged input %d is absent", ack.Seq)
	}
	c, cp := r.rewindRunning(c, sid, first.Seq, start, kill)
	// Keep the pre-rewind copies so the range check catches deletion as well as
	// checking classification of the cancellation facts that committed afterward.
	lastBefore := abandoned[len(abandoned)-1].Seq
	for _, ev := range r.events(sid) {
		if lastBefore < ev.Seq && ev.Seq < cp.Seq && ev.Kind != event.KindRewindRequested {
			abandoned = append(abandoned, ev)
		}
	}
	childEnd := r.waitForkEvent(child, event.KindSessionEnded, nil)
	if decode[event.SessionEnded](t, childEnd).Code != event.CodeClosed || len(ofKind(r.events(child), event.KindCloseRequested)) != 1 {
		t.Fatalf("child %s did not close exactly once: %s", child, childEnd.Body)
	}
	delivery := event.ChildEndDeliveryID(child)
	wake := r.waitForkEvent(sid, event.KindInput, func(ev event.Event) bool { return decode[event.Input](t, ev).DeliveryID == delivery })
	in := decode[event.Input](t, wake)
	if wake.Seq <= cp.Seq || !in.Wake || in.Source != event.SourceChildEnd || in.ChildEnd == nil || in.ChildEnd.Child != child {
		t.Fatalf("child end was not a wake on the new line: %+v", wake)
	}
	wakeEnd := r.waitForkEvent(sid, event.KindTurnEnded, func(ev event.Event) bool {
		return slices.Contains(decode[event.TurnEnded](t, ev).InputSeqs, wake.Seq)
	})
	if decode[event.TurnEnded](t, wakeEnd).Code != event.CodeDone {
		t.Fatalf("child end's turn did not finish: %s", wakeEnd.Body)
	}
	for _, ev := range r.events(sid) {
		if ev.Seq >= wake.Seq && ev.Seq <= wakeEnd.Seq {
			side = append(side, ev)
		}
	}
	childNotice := fmt.Sprintf("The subagent %s", child)
	turnTwoTools := r.withCallIDs(abandoned, "rewind-delete.marks", "g10-rewind-child")
	r.requireModelLine(child.String(), []string{"g10-first", childNotice}, append(turnTwoTools, "g10-rewind-delete"))
	r.requireHistory(c, sid, true, abandoned...)
	requireDeliveries(r, sid, "keep", "delete", delivery)
	requireUniqueStarts(r, sid)
	requireUniqueStarts(r, child)
	r.requireMarker("rewind-delete.marks")
	return c, open, side, turnTwoTools
}

func (r *rig) withCallIDs(events []event.Event, exclude ...string) []string {
	r.t.Helper()
	for _, ev := range events {
		if ev.Kind == event.KindToolPlanned {
			exclude = append(exclude, decode[event.ToolPlanned](r.t, ev).CallID)
		}
	}
	return exclude
}

func TestRewindAndContinueRunPlain(t *testing.T) {
	runForkCase(t, together, false, checkRewindAndContinue)
}

func TestRewindAndContinueRunKill(t *testing.T) {
	runForkCase(t, together, true, checkRewindAndContinue)
}

func TestRewindAndContinueSplitPlain(t *testing.T) {
	runForkCase(t, apart, false, checkRewindAndContinue)
}

func TestRewindAndContinueSplitKill(t *testing.T) {
	runForkCase(t, apart, true, checkRewindAndContinue)
}

func TestRewindRetryAfterCommitRun(t *testing.T) {
	testRetryCommittedRewind(t, together)
}

func TestRewindRetryAfterCommitSplit(t *testing.T) {
	testRetryCommittedRewind(t, apart)
}

func checkRewindAndContinue(r *rig, kill bool) {
	t := r.t
	c := r.dial()
	sid := r.session(c)
	c, _, side, turnTwoTools := r.cutParentTurn(c, sid, kill)
	wake := decode[event.Input](t, side[0])
	promptDone(t, c, sid, "g10-continue", "continue")
	childNotice := "The subagent " + wake.ChildEnd.Child.String()
	r.requireModelLine("g10-continue", []string{"g10-first", childNotice, "The mock model read: " + childNotice, "g10-continue"},
		append(turnTwoTools, "g10-rewind-delete"))
	reader := r.dial()
	reader.load(t, sid, r.workDir)
	reader.mu.Lock()
	data, err := json.Marshal(reader.updates)
	reader.mu.Unlock()
	if err != nil || !strings.Contains(string(data), "g10-first") || !strings.Contains(string(data), "g10-continue") || strings.Contains(string(data), "g10-rewind-delete") {
		t.Fatalf("session/load replayed the wrong line (%v): %s", err, data)
	}
	requireDeliveries(r, sid, "keep", "delete", "continue")
	requireRewindCount(r, sid, 1)
}

func TestRewindToAbandonedBranchRunPlain(t *testing.T) {
	runForkCase(t, together, false, checkRewindToAbandonedBranch)
}

func TestRewindToAbandonedBranchRunKill(t *testing.T) {
	runForkCase(t, together, true, checkRewindToAbandonedBranch)
}

func TestRewindToAbandonedBranchSplitPlain(t *testing.T) {
	runForkCase(t, apart, false, checkRewindToAbandonedBranch)
}

func TestRewindToAbandonedBranchSplitKill(t *testing.T) {
	runForkCase(t, apart, true, checkRewindToAbandonedBranch)
}

func checkRewindToAbandonedBranch(r *rig, kill bool) {
	t := r.t
	c := r.dial()
	sid := r.session(c)
	c, oldInput, side, turnTwoTools := r.cutParentTurn(c, sid, false)
	ack := c.submit(t, sid, "g10-rewind-abandon", "abandon")
	start := r.waitRewindTool(sid, side[len(side)-1].Seq, "rewind-abandon.marks")
	c, cp := r.rewindRunning(c, sid, oldInput.Seq, start, kill)
	for _, ev := range r.events(sid) {
		if ev.Seq >= ack.Seq && ev.Seq < cp.Seq && ev.Kind != event.KindRewindRequested {
			side = append(side, ev)
		}
	}
	c.prompt(sid, "g10-restored", "restored").wait(t, forkTestBound)
	child := decode[event.Input](t, side[0]).ChildEnd.Child
	excluded := r.withCallIDs(side, "g10-rewind-abandon", "rewind-abandon.marks", child.String())
	r.requireModelLine("g10-restored", []string{"g10-first", "g10-rewind-delete", "g10-restored"}, append(excluded, turnTwoTools...))
	r.requireHistory(c, sid, true, side...)
	r.requireHistory(c, sid, false, oldInput)
	requireDeliveries(r, sid, "keep", "delete", "abandon", "restored")
	requireUniqueStarts(r, sid)
	r.requireMarker("rewind-abandon.marks")
	requireRewindCount(r, sid, 2)
}

func TestPromptWaitsForRewindRunPlain(t *testing.T) {
	runForkCase(t, together, false, checkPromptWaitsForRewind)
}

func TestPromptWaitsForRewindRunKill(t *testing.T) {
	runForkCase(t, together, true, checkPromptWaitsForRewind)
}

func TestPromptWaitsForRewindSplitPlain(t *testing.T) {
	runForkCase(t, apart, false, checkPromptWaitsForRewind)
}

func TestPromptWaitsForRewindSplitKill(t *testing.T) {
	runForkCase(t, apart, true, checkPromptWaitsForRewind)
}

func checkPromptWaitsForRewind(r *rig, kill bool) {
	t := r.t
	c := r.dial()
	sid := r.session(c)
	promptDone(t, c, sid, "g10-first", "keep")
	waiter := newRawRewindClient(r)
	first := r.forkTurnEnd(sid, 1)
	c.submit(t, sid, "g10-rewind-abandon", "abandon")
	r.waitRewindTool(sid, first.Seq, "rewind-abandon.marks")
	seen := r.forkState(c, sid)
	p := rewindParams(sid, first.Seq, seen.HeadSeq)
	ctx, cancel := context.WithTimeout(r.ctx, forkTestBound)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		res, err := callForkExtension[legionacp.RewindResult](ctx, c, legionacp.MethodRewind, p)
		if err == nil && !res.Rewound {
			err = fmt.Errorf("rewind refused: %+v", res)
		}
		result <- err
	}()
	request := r.waitForkEvent(sid, event.KindRewindRequested, nil)
	const text, delivery, promptID = "g10-enqueued", "enqueued", 3
	waiter.send(promptID, "session/prompt", map[string]any{
		"sessionId": sid.String(), "prompt": []acp.ContentBlock{acp.TextBlock(text)},
		"_meta": map[string]string{legionacp.KeyDeliveryID: delivery},
	})
	for _, ev := range ofKind(r.events(sid), event.KindTurnEnded) {
		if ev.Seq > request.Seq {
			t.Fatal("the stopped turn had already ended at the post-send check: the test did not show the prompt waiting for the rewind")
		}
	}
	if kill {
		r.waitForkEvent(sid, event.KindCancelApplied, func(ev event.Event) bool { return ev.Seq > request.Seq })
		r.crashDuringRewind(sid, seen.OpenTurn)
		if r.mode == together {
			if err := testwait.Receive(t, "old rewind connection to close", result); err == nil {
				t.Fatal("rewind answered before the crash")
			}
			if err := testwait.Receive(t, "old prompt connection to close", waiter.readAnswer(promptID)); !errors.Is(err, io.EOF) {
				t.Fatalf("old prompt connection did not close without a response: %v", err)
			}
		}
		r.start(r.driverRole())
	}
	var end legionacp.TurnEnded
	if kill && r.mode == together {
		c = r.dial()
		if res := forkExtension[legionacp.RewindResult](r, c, legionacp.MethodRewind, p); !res.Rewound {
			t.Fatalf("rewind retry refused: %+v", res)
		}
		end = promptDone(t, r.dial(), sid, text, delivery)
	} else {
		if err := testwait.Receive(t, "rewind response", result); err != nil {
			t.Fatal(err)
		}
		var reply acp.PromptResponse
		if err := json.Unmarshal(waiter.requireReply(promptID), &reply); err != nil {
			t.Fatal(err)
		}
		if err := reply.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil {
			t.Fatalf("queued prompt response has no turn end: %v", err)
		}
	}
	cp := r.rewindCheckpoint(sid, request.Seq)
	if end.InputSeq <= cp.Seq || end.Code != string(event.CodeDone) {
		t.Fatalf("prompt response %+v; want a completed turn with input after checkpoint %d", end, cp.Seq)
	}
	abandoned, err := r.log.Range(r.ctx, sid, first.Seq+1, cp.Seq-1)
	if err != nil {
		t.Fatal(err)
	}
	excluded := r.withCallIDs(abandoned, "g10-rewind-abandon", "rewind-abandon.marks")
	r.requireModelLine(text, []string{"g10-first", text}, excluded)
	requireDeliveries(r, sid, "keep", "abandon", delivery)
	requireRewindCount(r, sid, 1)
	requireUniqueStarts(r, sid)
	r.requireMarker("rewind-abandon.marks")
}

func testRetryCommittedRewind(t *testing.T, m mode) {
	t.Helper()
	r := newForkRig(t, m)
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	c.prompt(sid, "g10-first", "keep").wait(t, forkTestBound)
	first := r.forkTurnEnd(sid, 1)
	c.prompt(sid, "g10-second", "delete").wait(t, forkTestBound)
	wire := newRawRewindClient(r)
	head := r.forkState(c, sid).HeadSeq
	ns, key := sessionlog.RewindAnswerKey(sid, head+1)
	lock, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(context.WithoutCancel(r.ctx))
	if _, err := lock.Exec(r.ctx, `select pg_advisory_lock($1::integer,$2::integer)`, ns, key); err != nil {
		t.Fatal(err)
	}
	p := rewindParams(sid, first.Seq, head)
	wire.send(3, legionacp.MethodRewind, p)
	r.rewindCheckpoint(sid, head+1)
	answer := wire.readAnswer(3)
	select {
	case err := <-answer:
		t.Fatalf("first rewind response path finished before the gateway was killed: %v", err)
	case <-time.After(2 * time.Second):
	}
	if m == apart {
		r.killForkProcess("gateway")
	}
	r.killForkProcess(r.driverRole())
	if err := testwait.Receive(t, "first rewind connection to close", answer); !errors.Is(err, io.EOF) {
		t.Fatalf("old connection did not close without an answer: %v", err)
	}
	if err := lock.Close(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.start(r.driverRole())
	if m == apart {
		r.start("gateway")
	}
	c = r.dial()
	if got := forkExtension[legionacp.RewindResult](r, c, legionacp.MethodRewind, p); !got.Rewound {
		t.Fatalf("retry refused: %+v", got)
	}
	requireRewindCount(r, sid, 1)
	c.prompt(sid, "g10-retry-continue", "retry-after").wait(t, forkTestBound)
	r.requireModelLine("g10-retry-continue", []string{"g10-first", "g10-retry-continue"},
		[]string{"g10-second", "The second answer belongs to the parent."})
	requireDeliveries(r, sid, "keep", "delete", "retry-after")
	requireUniqueStarts(r, sid)
}

type rawRewindClient struct {
	t   *testing.T
	enc *json.Encoder
	dec *json.Decoder
}

type rawRewindFrame struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func newRawRewindClient(r *rig) *rawRewindClient {
	r.t.Helper()
	nc, err := net.DialTimeout("tcp", r.gatewayAddr, forkTestBound)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = nc.Close() })
	if err := nc.SetDeadline(time.Now().Add(forkTestBound)); err != nil {
		r.t.Fatal(err)
	}
	w := &rawRewindClient{r.t, json.NewEncoder(nc), json.NewDecoder(nc)}
	w.send(1, "initialize", map[string]any{"protocolVersion": acp.ProtocolVersionNumber, "clientCapabilities": map[string]any{
		"_meta": map[string]any{legionacp.KeyExtensions: map[string]int{"version": legionacp.Version}, legionacp.AirMetaKey: legionacp.RewindCapability()},
	}})
	w.requireReply(1)
	w.send(2, "authenticate", map[string]any{"methodId": legionacp.AuthMethodToken, "_meta": map[string]string{legionacp.KeyToken: r.callerTokens["owner"]}})
	w.requireReply(2)
	return w
}

func (w *rawRewindClient) send(id int, method string, params any) {
	w.t.Helper()
	if err := w.enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rawRewindClient) requireReply(id int) json.RawMessage {
	w.t.Helper()
	for {
		var frame rawRewindFrame
		if err := w.dec.Decode(&frame); err != nil {
			w.t.Fatalf("raw request %d: %v", id, err)
		}
		if frame.ID == 0 {
			continue
		}
		if frame.ID != id || len(frame.Error) != 0 || len(frame.Result) == 0 {
			w.t.Fatalf("raw request %d: response %+v", id, frame)
		}
		return frame.Result
	}
}

func (w *rawRewindClient) readAnswer(id int) <-chan error {
	ret := make(chan error, 1)
	go func() {
		for {
			var frame rawRewindFrame
			if err := w.dec.Decode(&frame); err != nil {
				ret <- err
				return
			}
			if frame.ID == id {
				ret <- fmt.Errorf("response for request %d escaped the held answer gate: result=%s error=%s", id, frame.Result, frame.Error)
				return
			}
		}
	}()
	return ret
}
