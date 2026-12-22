package sim

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	for _, edge := range []forkFault{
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
	} {
		for _, after := range []bool{false, true} {
			edge.after = after
			side := "before"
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
	t.Run("P-pause-before-checkpoint", func(t *testing.T) {
		runForkSchedule(t, db, 9156, forkFault{role: sourceRole, kind: event.KindCheckpoint, pause: true})
	})
}

func newMultiWorld(t *testing.T, db *database, xl *execLog) *simWorld {
	t.Helper()
	w := &simWorld{t: t, ctx: testwait.Context(t), db: db, tools: newTools(t), obs: newObserved(), current: map[string]*stepRun{}}
	w.agent = []byte("---\nname: sim\nmodel: [fake/m1]\n---\nRun the requested test tools.\n")
	w.m = newMachine(t, xl, w.tools)
	w.front = newFront(t, &gatewayLog{Log: db.log, hold: func(string) bool { return false }}, "sim-executor")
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
	if err := within(what, ready); err != nil {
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

func workModel(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
	msgs := slices.Concat(req.History, req.Input)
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
	w := newMultiWorld(t, db, &execLog{log: db.log, gate: xg, hold: func(key string) bool {
		return strings.HasPrefix(key, "write/") && strings.HasSuffix(key, "_late")
	}})
	var armed, fired atomic.Bool
	w.callModel = workModel
	w.commitFault = func(d *simDriver, sid uuid.UUID, evs []event.Event, after bool) error {
		if !armed.Load() || w.role(sid) != fault.role || after != fault.after || !slices.ContainsFunc(evs, func(ev event.Event) bool { return ev.Kind == fault.kind }) || !fired.CompareAndSwap(false, true) {
			return nil
		}
		if fault.pause {
			w.pause(d)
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
	if got := <-w.front.submit(w.sid, "parent-work", "parent-work"); got.err != nil {
		t.Fatal(got.err)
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
	if firstCP.Rewind == nil || !slices.Contains(firstCP.Rewind.ClosedChildren, kid.ID) {
		t.Fatalf("RewindStopsChildren: rewind %d did not record the detached child %s", first.Seq, kid.ID)
	}
	if got := <-w.front.submit(fork, "fork-work", "fork-work"); got.err != nil {
		t.Fatal(got.err)
	}
	w.waitFor("RewindStopsChildren: detached child to end after recovery", func() bool {
		return w.sessionHead(kid.ID).State == sessionlog.StateEnded
	})
	w.waitEvent(kid.ID, "child end publication", func(ev event.Event) bool { return ev.Kind == event.KindChildEndPublished })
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
		t.Errorf("RewindStopsChildren: child's close requests = %d, want 1", closes)
	}
	w.waitEvent(fork, "fork continuation", func(ev event.Event) bool { return ev.Kind == event.KindTurnEnded })
	if seq := w.rewindFrom(w.sid, firstTo, request-1, true); seq != request {
		t.Fatalf("OneRewindPerRequest: retry returned %d, want %d", seq, request)
	}
	w.waitFor("source idle after the delivered child end", func() bool {
		h := w.sessionHead(w.sid)
		return h.OpenTurn == 0 && len(h.PendingInputs) == 0
	})
	assertRewindTrace(t, w, w.sid, map[int64]int64{request: firstTo})
	// Pick from the old turn's committed suffix. None of it lies on the first cut.
	archived := kid.ParentSeq + int64(rng.IntN(int(late.Seq-kid.ParentSeq+1)))
	secondReq := w.rewindAt(w.sid, archived)
	w.waitEvent(w.sid, "rewind to an abandoned event", func(ev event.Event) bool {
		return isRewind(ev) && bodyOf[event.Checkpoint](t, ev).Rewind.RequestSeq == secondReq
	})
	assertRewindTrace(t, w, w.sid, map[int64]int64{request: firstTo, secondReq: archived})
	assertForkPrefix(t, w, fork, forkPoint, request)
	if !fired.Load() {
		t.Fatalf("seed %d did not reach %+v", seed, fault)
	}
}

// historyTree materializes every historical line from observed appends and the
// client-selected rewind targets. A checkpoint's coverage and index are not inputs.
func historyTree(t *testing.T, evs []event.Event, targets map[int64]int64, prefix []int64) map[int64][]int64 {
	t.Helper()
	line := prefix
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
	want := historyTree(t, p, nil, nil)[point]
	f := w.logEvents(fork)
	if len(f) == 0 || f[0].Seq != point+1 || f[0].Kind != event.KindCheckpoint {
		t.Fatalf("ForkReadsFixedPrefix: no fork checkpoint at %d", point+1)
	}
	cp := bodyOf[event.Checkpoint](t, f[0])
	if cp.Method != event.MethodFork || cp.Fork == nil || cp.Fork.Session != w.sid || cp.Fork.Seq != point || cp.CoversToSeq != point {
		t.Fatalf("ForkReadsFixedPrefix: fork checkpoint references %+v at coverage %d; want P:%d", cp.Fork, cp.CoversToSeq, point)
	}
	if got := lineSeqs(t, w, fork, f[0].Seq); !slices.Equal(got, want) {
		t.Errorf("ForkReadsFixedPrefix: F:%d line %v, want %v", f[0].Seq, got, want)
	}
	var got, inputText []string
	for _, ev := range p {
		if ev.Kind == event.KindInput && slices.Contains(want, ev.Seq) {
			for _, it := range bodyOf[event.Input](t, ev).Items {
				for _, part := range it.Content {
					inputText = append(inputText, part.Text)
				}
			}
		}
	}
	for _, it := range slices.Concat(cp.WindowItems, cp.AfterItems) {
		if it.Role == event.RoleUser && it.Type == event.ItemMessage {
			for _, part := range it.Content {
				got = append(got, part.Text)
			}
		}
	}
	if !slices.Equal(got, inputText) {
		t.Errorf("ForkReadsFixedPrefix: copied user inputs %q, want %q", got, inputText)
	}
}

func assertRewindTrace(t *testing.T, w *simWorld, sid uuid.UUID, targets map[int64]int64) {
	t.Helper()
	// Read head first and pin the rest of the observation to that committed seq.
	head := w.sessionHead(sid)
	evs := w.logEvents(sid)
	evs = slices.DeleteFunc(evs, func(ev event.Event) bool { return ev.Seq > head.HeadSeq })
	tree := historyTree(t, evs, targets, nil)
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
		switch ev.Kind {
		case event.KindInput:
			in := bodyOf[event.Input](t, ev)
			if in.Wake {
				inputs[ev.Seq] = in
			}
		case event.KindTurnStarted:
			b := bodyOf[event.TurnStarted](t, ev)
			open = b.Turn
			turnInput[open] = b.InputSeqs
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
			delete(turnInput, b.Turn)
			for _, seq := range b.InputSeqs {
				accounted[seq]++
			}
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
			actual := lineSeqs(t, w, sid, ev.Seq)
			for _, seq := range turnTail[pending[rw.RequestSeq]] {
				if seq > rw.ToSeq && slices.Contains(actual, seq) {
					t.Errorf("AbandonedTurnOffLine: stopped turn event %d is on line at cut %d", seq, ev.Seq)
				}
			}
			if want := tree[ev.Seq]; !slices.Equal(actual, want) {
				t.Errorf("LineMatchesTree: at cut %d, log %v, tree %v", ev.Seq, actual, want)
			}
			delete(pending, rw.RequestSeq)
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
				if in.OriginalDeliveryID != original || !in.Wake || in.Prompt || in.Source != old.Source || in.DeliveryID != fmt.Sprintf("rewound:%d:%s", rw.RequestSeq, old.DeliveryID) {
					t.Errorf("InputsSurviveRewind: replacement %d is %+v, want original %s with source %s", seq, in, original, old.Source)
				}
			}
		}
	}
	headLine := lineSeqs(t, w, sid, head.HeadSeq)
	if actual, want := headLine, tree[head.HeadSeq]; !slices.Equal(actual, want) {
		t.Errorf("LineMatchesTree: at head %d, log %v, tree %v", head.HeadSeq, actual, want)
	}
	for i, cut := range cuts {
		if cut.turn == 0 {
			continue
		}
		lastHead, line := head.HeadSeq, headLine
		// A later explicit rewind can select an archived event; verify the
		// current cut through the last head before that new cut takes effect.
		if i+1 < len(cuts) {
			lastHead = cuts[i+1].seq - 1
			line = lineSeqs(t, w, sid, lastHead)
		}
		for _, seq := range turnTail[cut.turn] {
			switch {
			case seq > cut.seq:
				t.Errorf("AbandonedTurnOffLine: stopped turn %d wrote event %d after cut %d", cut.turn, seq, cut.seq)
			case seq > cut.to && slices.Contains(line, seq):
				t.Errorf("AbandonedTurnOffLine: stopped turn %d event %d is on line at head %d after cut %d", cut.turn, seq, lastHead, cut.seq)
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
