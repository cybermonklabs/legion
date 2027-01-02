package sim

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type forkFault struct {
	role  sessionRole
	kind  event.Kind
	after bool
	pause bool
}

func TestForkSimulation(t *testing.T) {
	db := openDatabase(t, simLease)
	// Start with all three sessions and a live tool in P and K. Sweep both
	// sides of the driver's writes that stop, cut, and continue their lines.
	edges := []forkFault{
		{role: sourceRole, kind: event.KindCancelApplied},
		{role: sourceRole, kind: event.KindTurnEnded},
		{role: sourceRole, kind: event.KindCheckpoint},
		{role: sourceRole, kind: event.KindTurnStarted},
		{role: sourceRole, kind: event.KindModelReply},
		{role: forkRole, kind: event.KindTurnStarted},
		{role: forkRole, kind: event.KindModelReply},
		{role: forkRole, kind: event.KindTurnEnded},
		{role: childRole, kind: event.KindCancelApplied},
		{role: childRole, kind: event.KindTurnEnded},
		{role: childRole, kind: event.KindSessionEnded},
		{role: childRole, kind: event.KindChildEndPublished},
	}
	index, count := schedulePart(t, len(edges)*2+1)
	for i, edge := range edges {
		for _, after := range []bool{false, true} {
			edge.after = after
			side := "before"
			caseIndex := 2 * i
			if after {
				caseIndex++
			}
			if caseIndex%count != index {
				continue
			}
			if after {
				side = "after"
			}
			t.Run(fmt.Sprintf("%s-%s-%s", edge.role, side, edge.kind), func(t *testing.T) {
				seed := uint64(len(edge.kind))*37 + uint64(edge.role[0])
				if edge.after {
					seed++
				}
				runForkSchedule(t, db, seed, edge)
			})
		}
	}
	if (2*len(edges))%count == index {
		t.Run("P-pause-before-checkpoint", func(t *testing.T) {
			runForkSchedule(t, db, 9156, forkFault{role: sourceRole, kind: event.KindCheckpoint, pause: true})
		})
	}
}

func newMultiWorld(t *testing.T, db *database, xl *execLog) *simWorld {
	t.Helper()
	w := &simWorld{t: t, ctx: t.Context(), db: db, tools: newTools(t), obs: newObserved(), current: map[string]*stepRun{}}
	w.agent = []byte("---\nname: sim\nmodel: [fake/m1]\n---\nRun the requested test tools.\n")
	w.m = newMachine(t, xl, w.tools)
	w.front = newFront(t, w.ctx, &gatewayLog{Log: db.log, hold: func(string) bool { return false }}, "sim-executor", w.m.work)
	w.sid = w.front.newSession(w.m.work)
	t.Cleanup(func() {
		for _, d := range w.drivers {
			d.kill()
		}
		for _, d := range w.drivers {
			<-d.done
		}
	})
	return w
}

func (w *simWorld) logEvents(sid uuid.UUID) []event.Event {
	w.t.Helper()
	evs, err := w.db.events(w.ctx, sid)
	if err != nil {
		w.t.Fatal(err)
	}
	return evs
}

func (w *simWorld) sessionHead(sid uuid.UUID) sessionlog.Head {
	w.t.Helper()
	h, err := w.db.log.Head(w.ctx, sid)
	if err != nil {
		w.t.Fatal(err)
	}
	return h
}

func (w *simWorld) waitFor(what string, ready func() bool) {
	w.t.Helper()
	if err := within(w.ctx, what, ready); err != nil {
		w.t.Fatal(err)
	}
}

func (w *simWorld) waitEvent(sid uuid.UUID, what string, match func(event.Event) bool) event.Event {
	w.t.Helper()
	var found event.Event
	w.waitFor(fmt.Sprintf("%s in %s", what, w.role(sid)), func() bool {
		evs := w.logEvents(sid)
		if i := slices.IndexFunc(evs, match); i >= 0 {
			found = evs[i]
			return true
		}
		return false
	})
	return found
}

func bodyOf[T any](t *testing.T, ev event.Event) T {
	t.Helper()
	body, err := event.Decode[T](ev.Body)
	if err != nil {
		t.Fatalf("%s at %d: %v", ev.Kind, ev.Seq, err)
	}
	return body
}

func isRewind(ev event.Event) bool {
	if ev.Kind != event.KindCheckpoint {
		return false
	}
	cp, err := event.Decode[event.Checkpoint](ev.Body)
	return err == nil && cp.Method == event.MethodRewind
}

func doneReply(model, text string) agentloop.CallResult {
	return agentloop.CallResult{Step: agentloop.Step{Model: model, Finish: "stop", Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: text}}}}
}

func workModel(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
	msgs := slices.Concat(req.History, req.Input)
	for _, msg := range msgs {
		if msg.Role == agentloop.User && slices.ContainsFunc(msg.Blocks, func(b agentloop.Block) bool { return b.Text == "queued" }) {
			// Hold the copied input's turn until the second rewind.
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
	}
	if len(msgs) == 0 {
		return doneReply(req.Model.ID, "done"), nil
	}
	var text string
	last := msgs[len(msgs)-1]
	for _, b := range last.Blocks {
		if b.Kind == agentloop.TextBlock {
			text = b.Text
		}
	}
	call := func(id, name, input string) agentloop.Block {
		return agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: id, Name: name, Input: []byte(input)}
	}
	var blocks []agentloop.Block
	switch {
	case last.Role == agentloop.User && text == "parent-work":
		blocks = []agentloop.Block{call("task", "task", `{"agent":"sim","task":"child-work","tools":["bash"],"detached":true}`)}
	case last.Role == agentloop.User && text == "child-work":
		blocks = []agentloop.Block{call("child", "bash", `{"command":"child-tool"}`)}
	case slices.ContainsFunc(last.Blocks, func(b agentloop.Block) bool {
		return b.Kind == agentloop.ToolResultBlock && strings.HasSuffix(b.ToolCallID, "_task")
	}):
		blocks = []agentloop.Block{call("slow", "bash", `{"command":"source-tool"}`), call("late", "bash", `{"command":"late-tool"}`)}
	}
	if len(blocks) > 0 {
		return agentloop.CallResult{Step: agentloop.Step{Model: req.Model.ID, Finish: "tool-calls", Blocks: blocks}}, nil
	}
	return doneReply(req.Model.ID, "answer-"+text), nil
}

func appendWake(t *testing.T, w *simWorld, sid uuid.UUID, id string, prompt bool) (int64, error) {
	t.Helper()
	in := event.Input{DeliveryID: id, Source: event.SourceACP, Prompt: prompt, Wake: true, Items: []event.Item{event.Text(event.RoleUser, id)}}
	seq, _, err := w.db.log.AppendInput(w.ctx, sid, simOwner, mustEvent(t, event.KindInput, event.AuthorGateway, in), sessionlog.AppendOpts{})
	return seq, err
}

func (w *simWorld) rewindAt(sid uuid.UUID, to int64) int64 {
	w.t.Helper()
	return w.rewindFrom(sid, to, w.sessionHead(sid).HeadSeq, false)
}

func (w *simWorld) rewindFrom(sid uuid.UUID, to, head int64, duplicate bool) int64 {
	w.t.Helper()
	ev := mustEvent(w.t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{ToSeq: to, HeadSeq: head})
	seq, dup, err := w.db.log.AppendInput(w.ctx, sid, simOwner, ev, sessionlog.AppendOpts{})
	if err != nil || dup != duplicate {
		w.t.Fatalf("rewind to %d from %d: seq=%d dup=%t want dup=%t: %v", to, head, seq, dup, duplicate, err)
	}
	return seq
}

func runForkSchedule(t *testing.T, db *database, seed uint64, fault forkFault) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 0x9156))
	t.Logf("seed=%d fault=%+v", seed, fault)
	xg := newGate()
	lateWriteDone := make(chan struct{})
	xl := &execLog{log: db.log, gate: xg, hold: func(key string) bool {
		return strings.HasPrefix(key, "write/") && strings.HasSuffix(key, "_late")
	}}
	w := newMultiWorld(t, db, xl)
	xl.heldWriteContext = w.ctx
	xl.heldWriteDone = sync.OnceFunc(func() { close(lateWriteDone) })
	var armed, fired atomic.Bool
	w.callModel = workModel
	releaseChildEnd := make(chan struct{})
	w.beforeInput = func(ctx context.Context, sid uuid.UUID, ev event.Event) error {
		if sid != w.sid || ev.Kind != event.KindInput {
			return nil
		}
		in, err := event.Decode[event.Input](ev.Body)
		if err != nil || in.Source != event.SourceChildEnd {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-releaseChildEnd:
			return nil
		}
	}
	w.commitFault = func(d *simDriver, sid uuid.UUID, evs []event.Event, after bool) error {
		if !after && sid == w.sid && armed.Load() && slices.ContainsFunc(evs, isRewind) {
			// Observe the already-dispatched start while the rewind request still waits.
			select {
			case <-lateWriteDone:
			case <-w.ctx.Done():
				return w.ctx.Err()
			}
		}
		if !armed.Load() || w.role(sid) != fault.role || after != fault.after || !slices.ContainsFunc(evs, func(ev event.Event) bool { return ev.Kind == fault.kind }) || !fired.CompareAndSwap(false, true) {
			return nil
		}
		if fault.pause {
			d.paused.Store(true)
			epoch := d.epoch.Load()
			go func() {
				// Resume only after a replacement acquires the source's lease.
				tick := time.NewTicker(simTick)
				defer tick.Stop()
				for {
					select {
					case <-w.ctx.Done():
						d.kill()
						return
					case <-tick.C:
						got, _, err := w.db.lease(w.ctx, sid)
						if err == nil && got > epoch {
							d.resume()
							return
						}
					}
				}
			}()
			return d.enter()
		}
		d.kill()
		return errCrash
	}
	w.startDriver()
	w.startDriver()
	t.Cleanup(func() { xg.letAll(errCrash) })
	if got := <-w.front.submit(w.sid, "anchor", "anchor"); got.err != nil {
		t.Fatal(got.err)
	}
	w.waitEvent(w.sid, "anchor turn end", func(ev event.Event) bool { return ev.Kind == event.KindTurnEnded })
	parentWork := <-w.front.submit(w.sid, "parent-work", "parent-work")
	if parentWork.err != nil {
		t.Fatal(parentWork.err)
	}
	var kid sessionlog.ChildRef
	w.waitFor("a live task child", func() bool {
		kids, err := db.log.OpenChildren(w.ctx, w.sid)
		if err != nil {
			t.Fatal(err)
		}
		if len(kids) != 1 {
			return false
		}
		kid = kids[0]
		return true
	})
	w.join(childRole, kid.ID)
	w.waitFor("source and child tools running", func() bool {
		starts, err := w.tools.starts()
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(starts, "source-tool") && slices.Contains(starts, "child-tool")
	})
	late := w.waitEvent(w.sid, "late tool plan", func(ev event.Event) bool {
		return ev.Kind == event.KindToolPlanned && strings.HasSuffix(callOf(ev), "_late")
	})
	key := "write/" + callOf(late)
	w.waitFor("executor at the late tool's fenced write", func() bool { return xg.count(key) == 1 })
	forkPoint := int64(1 + rng.IntN(int(late.Seq)))
	if fault.role == sourceRole && fault.kind == event.KindCheckpoint && fault.after {
		// This saved boundary has no later user input at the moment of
		// forking, but does have later tool calls.
		forkPoint = parentWork.res.Seq
	}
	if fault.role == sourceRole && fault.kind == event.KindCancelApplied && fault.after {
		// The task result exists at the head, but not at its model reply.
		reply := w.waitEvent(w.sid, "reply that requested the task", func(ev event.Event) bool {
			if ev.Kind != event.KindModelReply {
				return false
			}
			return slices.ContainsFunc(bodyOf[event.ModelReply](t, ev).Items, func(it event.Item) bool {
				return it.Type == event.ItemFunctionCall && it.Name == "task"
			})
		})
		forkPoint = reply.Seq
	}
	fork := w.front.forkAt(w.sid, forkPoint, w.m.work)
	w.join(forkRole, fork)
	armed.Store(true)
	if got := <-w.front.submit(w.sid, "queued", "queued"); got.err != nil {
		t.Fatal(got.err)
	}
	if _, err := appendWake(t, w, w.sid, "queued-prompt", true); err != nil {
		t.Fatal(err)
	}
	firstTo := int64(1 + rng.IntN(int(kid.ParentSeq-1)))
	request := w.rewindAt(w.sid, firstTo)
	if _, err := appendWake(t, w, w.sid, "must-wait", false); !errors.Is(err, sessionlog.ErrRewinding) {
		t.Errorf("InputsSurviveRewind: new wake while request %d waits returned %v", request, err)
	}
	if xg.let(key, nil) != 1 {
		t.Fatal("late tool did not reach the rewind guard")
	}
	first := w.waitEvent(w.sid, "first rewind", isRewind)
	firstCP := bodyOf[event.Checkpoint](t, first)
	assertRewindTrace(t, w, w.sid, map[int64]int64{request: firstTo})
	if firstCP.Rewind == nil || !slices.Equal(firstCP.Rewind.ClosedChildren, []uuid.UUID{kid.ID}) {
		t.Fatalf("RewindStopsChildren: rewind %d did not record the detached child %s", first.Seq, kid.ID)
	}
	if got := <-w.front.submit(fork, "fork-work", "fork-work"); got.err != nil {
		t.Fatal(got.err)
	}
	nextWrite := w.waitEvent(w.sid, "source driver's first write after the cut", func(ev event.Event) bool {
		return ev.Seq > first.Seq && ev.Author == event.AuthorDriver && ev.Kind != event.KindInput
	})
	closes := 0
	for _, ev := range w.logEvents(kid.ID) {
		if ev.Kind == event.KindCloseRequested {
			closes++
			close := bodyOf[event.CloseRequested](t, ev)
			if want := sessionlog.RewindCloseDeliveryID(w.sid, request); close.DeliveryID != want {
				t.Errorf("RewindStopsChildren: close delivery %q, want %q", close.DeliveryID, want)
			}
		}
	}
	if closes != 1 {
		t.Fatalf("RewindStopsChildren: K holds %d close_requested once P wrote %s at %d, want 1", closes, nextWrite.Kind, nextWrite.Seq)
	}
	close(releaseChildEnd)
	w.waitFor("detached child to end after recovery", func() bool {
		return w.sessionHead(kid.ID).State == sessionlog.StateEnded
	})
	w.waitEvent(kid.ID, "child end publication", func(ev event.Event) bool { return ev.Kind == event.KindChildEndPublished })
	w.waitEvent(fork, "fork continuation", func(ev event.Event) bool { return ev.Kind == event.KindTurnEnded })
	if seq := w.rewindFrom(w.sid, firstTo, request-1, true); seq != request {
		t.Fatalf("OneRewindPerRequest: retry returned %d, want %d", seq, request)
	}
	childEnd := w.waitEvent(w.sid, "child-end input waiting during the copied input's turn", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && bodyOf[event.Input](t, ev).Source == event.SourceChildEnd
	})
	if h := w.sessionHead(w.sid); h.OpenTurn == 0 || !slices.Contains(h.PendingInputs, childEnd.Seq) {
		t.Fatalf("InputsSurviveRewind: child end %d is not pending in the open turn: pending=%v turn=%d", childEnd.Seq, h.PendingInputs, h.OpenTurn)
	}
	assertRewindTrace(t, w, w.sid, map[int64]int64{request: firstTo})
	// Pick from the old turn's committed suffix. None of it lies on the first cut.
	archived := kid.ParentSeq + int64(rng.IntN(int(late.Seq-kid.ParentSeq+1)))
	secondReq := w.rewindAt(w.sid, archived)
	second := w.waitEvent(w.sid, "rewind to an abandoned event", func(ev event.Event) bool {
		return isRewind(ev) && bodyOf[event.Checkpoint](t, ev).Rewind.RequestSeq == secondReq
	})
	if b := bodyOf[event.Checkpoint](t, second); !slices.Contains(b.Rewind.ClearedInputs, childEnd.Seq) {
		t.Fatalf("InputsSurviveRewind: second cut %d did not clear child end %d", second.Seq, childEnd.Seq)
	}
	w.waitFor("source to finish the copied child end", func() bool {
		h := w.sessionHead(w.sid)
		return h.OpenTurn == 0 && len(h.PendingInputs) == 0
	})
	assertRewindTrace(t, w, w.sid, map[int64]int64{request: firstTo, secondReq: archived})
	assertForkPrefix(t, w, fork, forkPoint, request)
	if !fired.Load() {
		t.Fatalf("seed %d did not reach %+v", seed, fault)
	}
}

// historyTree materializes every historical line from observed appends and the
// client-selected rewind targets. A checkpoint's coverage and index are not inputs.
func historyTree(t *testing.T, evs []event.Event, targets map[int64]int64) map[int64][]int64 {
	t.Helper()
	var line []int64
	tree := make(map[int64][]int64, len(evs))
	for _, ev := range evs {
		switch {
		case isRewind(ev):
			rw := bodyOf[event.Checkpoint](t, ev).Rewind
			if rw == nil {
				t.Fatalf("rewind %d has no reference", ev.Seq)
			}
			to, ok := targets[rw.RequestSeq]
			if !ok || rw.ToSeq != to {
				t.Fatalf("LineMatchesTree: checkpoint %d target=%d, client targets %v", ev.Seq, rw.ToSeq, targets)
			}
			line = tree[to]
		case ev.Kind != event.KindCheckpoint:
			line = append(slices.Clone(line), ev.Seq)
		}
		tree[ev.Seq] = line
	}
	return tree
}

func lineSeqs(t *testing.T, w *simWorld, sid uuid.UUID, at int64) []int64 {
	t.Helper()
	line, err := w.db.log.Line(w.ctx, sid, at)
	if err != nil {
		t.Fatal(err)
	}
	var flat []int64
	for _, r := range line {
		for i := r.From; i <= r.To; i++ {
			flat = append(flat, i)
		}
	}
	return flat
}

func assertForkPrefix(t *testing.T, w *simWorld, fork uuid.UUID, point, firstRequest int64) {
	t.Helper()
	p := w.logEvents(w.sid)
	p = p[:slices.IndexFunc(p, func(ev event.Event) bool { return ev.Seq == firstRequest })]
	want := historyTree(t, p, nil)[point]
	f := w.logEvents(fork)
	if len(f) == 0 || f[0].Seq != point+1 || f[0].Kind != event.KindCheckpoint {
		t.Fatalf("ForkReadsFixedPrefix: no fork checkpoint at %d", point+1)
	}
	cp := bodyOf[event.Checkpoint](t, f[0])
	if cp.Method != event.MethodFork || cp.Fork == nil || cp.Fork.Session != w.sid || cp.Fork.Seq != point || cp.CoversToSeq != point {
		t.Fatalf("ForkReadsFixedPrefix: fork checkpoint references %+v at coverage %d; want P:%d", cp.Fork, cp.CoversToSeq, point)
	}
	assertForkWindow(t, p, cp, want)
	continued := slices.Clone(want)
	for _, ev := range f[1:] {
		if ev.Kind != event.KindCheckpoint {
			continued = append(continued, ev.Seq)
		}
	}
	if head := f[len(f)-1].Seq; !slices.Equal(lineSeqs(t, w, fork, head), continued) {
		t.Errorf("ForkReadsFixedPrefix: F at head %d does not extend prefix %v with its own events", head, want)
	}
}

func assertForkWindow(t *testing.T, source []event.Event, cp event.Checkpoint, want []int64) {
	t.Helper()
	var got, inputText []string
	var wantCalls, gotCalls []event.Item
	results := map[string][]event.Item{}
	sourceResults := map[string]event.ToolResult{}
	for _, seq := range want {
		ev := source[seq-1]
		switch ev.Kind {
		case event.KindInput:
			for _, it := range bodyOf[event.Input](t, ev).Items {
				for _, part := range it.Content {
					inputText = append(inputText, part.Text)
				}
			}
		case event.KindModelReply:
			for _, it := range bodyOf[event.ModelReply](t, ev).Items {
				if it.Type == event.ItemFunctionCall {
					wantCalls = append(wantCalls, it)
				}
			}
		case event.KindToolResult:
			result := bodyOf[event.ToolResult](t, ev)
			sourceResults[result.CallID] = result
		}
	}
	for _, it := range slices.Concat(cp.WindowItems, cp.AfterItems) {
		switch it.Type {
		case event.ItemFunctionCall:
			gotCalls = append(gotCalls, it)
		case event.ItemFunctionCallOutput:
			results[it.CallID] = append(results[it.CallID], it)
		}
		if it.Role == event.RoleUser && it.Type == event.ItemMessage {
			for _, part := range it.Content {
				got = append(got, part.Text)
			}
		}
	}
	if !slices.Equal(got, inputText) {
		t.Errorf("ForkReadsFixedPrefix: copied user inputs %q, want %q", got, inputText)
	}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Errorf("ForkReadsFixedPrefix: copied tool calls %+v, want %+v", gotCalls, wantCalls)
	}
	for _, call := range wantCalls {
		outputs := results[call.CallID]
		if len(outputs) != 1 {
			t.Errorf("ForkReadsFixedPrefix: copied call %q has %d results, want 1", call.CallID, len(outputs))
			continue
		}
		result, finished := sourceResults[call.CallID]
		if !finished {
			result.Status = event.StatusMayHaveRun
			result.Result = event.TextResult(fmt.Sprintf(reqctx.OpenCallText, cp.Fork.Seq, cp.Fork.Session), true)
		}
		wantOutput := modelcall.ResultItem(call.CallID, result.Status, result.Result)
		if got := outputs[0]; got.Status != wantOutput.Status || !slices.Equal(got.Output, wantOutput.Output) {
			t.Errorf("ForkReadsFixedPrefix: copied result for %q is %s %+v, want %s %+v", call.CallID, got.Status, got.Output, wantOutput.Status, wantOutput.Output)
		}
		delete(results, call.CallID)
	}
	if len(results) != 0 {
		t.Errorf("ForkReadsFixedPrefix: copied results for calls outside the prefix: %v", results)
	}
}

func assertRewindTrace(t *testing.T, w *simWorld, sid uuid.UUID, targets map[int64]int64) {
	t.Helper()
	// Read head first and pin the rest of the observation to that committed seq.
	head := w.sessionHead(sid)
	evs := w.logEvents(sid)
	evs = slices.DeleteFunc(evs, func(ev event.Event) bool { return ev.Seq > head.HeadSeq })
	tree := historyTree(t, evs, targets)
	lines := make(map[int64][]int64, len(evs))
	waiting := map[int64]bool{}
	var open int
	pending := map[int64]int{}
	completed := map[int64]int{}
	accounted := map[int64]int{}
	inputs := map[int64]event.Input{}
	turnInput := map[int][]int64{}
	turnTail := map[int][]int64{}
	calls := map[string]int{}
	type turnCut struct {
		seq, to int64
		turn    int
	}
	var cuts []turnCut
	for _, ev := range evs {
		actual := lineSeqs(t, w, sid, ev.Seq)
		lines[ev.Seq] = actual
		if want := tree[ev.Seq]; !slices.Equal(actual, want) {
			t.Errorf("LineMatchesTree: at event %d, log %v, tree %v", ev.Seq, actual, want)
		}
		switch ev.Kind {
		case event.KindInput:
			in := bodyOf[event.Input](t, ev)
			if in.Wake {
				inputs[ev.Seq] = in
				waiting[ev.Seq] = true
			}
		case event.KindTurnStarted:
			b := bodyOf[event.TurnStarted](t, ev)
			open = b.Turn
			turnInput[open] = b.InputSeqs
			for _, seq := range b.InputSeqs {
				if !waiting[seq] {
					t.Errorf("InputsSurviveRewind: turn %d started with non-pending input %d at event %d", b.Turn, seq, ev.Seq)
				}
				delete(waiting, seq)
			}
			turnTail[open] = append(turnTail[open], ev.Seq)
		case event.KindModelReply:
			b := bodyOf[event.ModelReply](t, ev)
			turnTail[b.Turn] = append(turnTail[b.Turn], ev.Seq)
		case event.KindCancelApplied:
			b := bodyOf[event.CancelApplied](t, ev)
			turnTail[b.Turn] = append(turnTail[b.Turn], ev.Seq)
		case event.KindToolPlanned:
			b := bodyOf[event.ToolPlanned](t, ev)
			calls[b.CallID] = b.Turn
			turnTail[b.Turn] = append(turnTail[b.Turn], ev.Seq)
		case event.KindToolStarted, event.KindToolResult:
			turn := calls[callOf(ev)]
			turnTail[turn] = append(turnTail[turn], ev.Seq)
			if ev.Kind == event.KindToolStarted && len(pending) > 0 {
				t.Errorf("NoStartAfterRewind: %s started at %d while requests %v waited", callOf(ev), ev.Seq, pending)
			}
		case event.KindTurnEnded:
			b := bodyOf[event.TurnEnded](t, ev)
			turnTail[b.Turn] = append(turnTail[b.Turn], ev.Seq)
			open = 0
			for _, seq := range b.InputSeqs {
				if !waiting[seq] && !slices.Contains(turnInput[b.Turn], seq) {
					t.Errorf("InputsSurviveRewind: turn %d ended with input %d it did not start with or join", b.Turn, seq)
				}
				delete(waiting, seq)
				accounted[seq]++
			}
			delete(turnInput, b.Turn)
		case event.KindRewindRequested:
			pending[ev.Seq] = open
		case event.KindCheckpoint:
			if !isRewind(ev) {
				continue
			}
			b := bodyOf[event.Checkpoint](t, ev)
			rw := b.Rewind
			cuts = append(cuts, turnCut{seq: ev.Seq, to: rw.ToSeq, turn: pending[rw.RequestSeq]})
			completed[rw.RequestSeq]++
			if completed[rw.RequestSeq] != 1 {
				t.Errorf("OneRewindPerRequest: request %d got checkpoint %d and an earlier one", rw.RequestSeq, ev.Seq)
			}
			if open != 0 {
				t.Errorf("AbandonedTurnOffLine: checkpoint %d committed while turn %d was open", ev.Seq, open)
			}
			delete(pending, rw.RequestSeq)
			wantCleared := slices.Sorted(maps.Keys(waiting))
			gotCleared := slices.Clone(rw.ClearedInputs)
			slices.Sort(gotCleared)
			if !slices.Equal(gotCleared, wantCleared) {
				t.Errorf("InputsSurviveRewind: cut %d clears %v, want all pending inputs %v", ev.Seq, gotCleared, wantCleared)
			}
			clear(waiting)
			var wantCopies []event.Input
			for _, seq := range rw.ClearedInputs {
				accounted[seq]++
				if in, ok := inputs[seq]; !ok || seq >= rw.RequestSeq {
					t.Errorf("InputsSurviveRewind: cut %d cleared invalid input %d", ev.Seq, seq)
				} else if !in.Prompt {
					wantCopies = append(wantCopies, in)
				}
			}
			if len(rw.Reappended) != len(wantCopies) {
				t.Errorf("InputsSurviveRewind: cut %d lists %v replacements, want %d", ev.Seq, rw.Reappended, len(wantCopies))
			}
			for i, seq := range rw.Reappended {
				if seq != ev.Seq+1+int64(i) || seq > head.HeadSeq || evs[seq-1].Kind != event.KindInput {
					t.Errorf("InputsSurviveRewind: cut %d replacement %d is not an adjacent input", ev.Seq, seq)
					continue
				}
				in := bodyOf[event.Input](t, evs[seq-1])
				if i >= len(wantCopies) {
					continue
				}
				old := wantCopies[i]
				original := old.OriginalDeliveryID
				if original == "" {
					original = old.DeliveryID
				}
				if in.OriginalDeliveryID != original || !in.Wake || in.Prompt || in.Source != old.Source ||
					in.DeliveryID != fmt.Sprintf("rewound:%d:%s", rw.RequestSeq, old.DeliveryID) ||
					!reflect.DeepEqual(in.Items, old.Items) || !reflect.DeepEqual(in.ChildEnd, old.ChildEnd) {
					t.Errorf("InputsSurviveRewind: replacement %d is %+v, want original %s with source %s", seq, in, original, old.Source)
				}
			}
		}
	}
	for i, cut := range cuts {
		if cut.turn == 0 {
			continue
		}
		lastHead := head.HeadSeq
		// A later explicit rewind can select an archived event; verify the
		// current cut through the last head before that new cut takes effect.
		if i+1 < len(cuts) {
			lastHead = cuts[i+1].seq - 1
		}
		for _, seq := range turnTail[cut.turn] {
			if seq > cut.seq {
				t.Errorf("AbandonedTurnOffLine: stopped turn %d wrote event %d after cut %d", cut.turn, seq, cut.seq)
				continue
			}
			for at := cut.seq; seq > cut.to && at <= lastHead; at++ {
				if slices.Contains(lines[at], seq) {
					t.Errorf("AbandonedTurnOffLine: stopped turn %d event %d is on line at head %d after cut %d", cut.turn, seq, at, cut.seq)
					break
				}
			}
		}
	}
	for seq := range targets {
		if completed[seq] != 1 {
			t.Errorf("OneRewindPerRequest: request %d got %d checkpoints", seq, completed[seq])
		}
	}
	for _, seq := range head.PendingInputs {
		accounted[seq]++
	}
	for _, seq := range turnInput[open] {
		accounted[seq]++
	}
	for seq := range inputs {
		if accounted[seq] != 1 {
			t.Errorf("InputsSurviveRewind: wake %d has %d states, want exactly one", seq, accounted[seq])
		}
	}
}
