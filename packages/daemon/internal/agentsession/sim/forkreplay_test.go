package sim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const forkModel = "agentsessionFork"

const forkReplayCall = "t1s1_replay"

var forkWitnesses = []string{
	"forkedMidTurn", "rewoundWhileRunning", "rewoundInsideRunningTurn",
	"rewoundToAbandoned", "inputRefusedDuringRewind", "childClosed",
}

func TestForkReplay(t *testing.T) {
	const traceCount = 90
	const replayParts = 8 // Each part keeps the original Quint sample run and replays a disjoint subset.
	index, count := schedulePart(t, traceCount+len(forkReplaySearches))
	if count != 1 && count != replayParts+len(forkReplaySearches) {
		t.Fatalf("fork replay needs either one part or %d parts; got %d", replayParts+len(forkReplaySearches), count)
	}
	db := openDatabase(t, time.Hour)
	opts := modelreplay.RunOptions{
		Main: "tests/models/agentsession-fork/agentsession-fork.qnt", Module: forkModel,
		Seed: "0x51a7", Traces: traceCount, Samples: traceCount, Steps: 32,
	}
	covered := map[string]int{}
	if count == 1 || index < replayParts {
		var runs []modelreplay.Trace
		if path := os.Getenv("LEGION_TEST_FORK_TRACES"); path != "" {
			stride := 1
			if count != 1 {
				stride = replayParts
			}
			runs = readQuintTracePart(t, path, opts, index, stride, nil)
		} else {
			if count != 1 && os.Getenv("TEST_SRCDIR") != "" {
				t.Fatal("fork replay part has no generated trace corpus")
			}
			runs = modelreplay.Quint(t).Run(t, opts)
		}
		if len(runs) != traceCount {
			t.Fatalf("got %d traces, want %d", len(runs), traceCount)
		}
		for i, run := range runs {
			if count != 1 && i%replayParts != index {
				continue
			}
			if !t.Run(run.Name, func(t *testing.T) { replayForkTrace(t, db, run, covered, index == 0) }) {
				return
			}
		}
	}
	for i, witness := range forkReplaySearches {
		if count != 1 && index != replayParts+i {
			continue
		}
		// Targeted searches have independent seeds and do not repeat the sampled replay.
		if !t.Run(witness.name, func(t *testing.T) {
			search := opts
			search.Traces, search.Samples, search.Invariant = 1, witness.samples, witness.invariant
			search.Seed = witness.seed
			traces := modelreplay.Quint(t).Run(t, search)
			if len(traces) != 1 {
				t.Fatalf("want one witness trace, got %d", len(traces))
			}
			before := covered[witness.name]
			replayForkTrace(t, db, traces[0], covered, count == 1)
			if covered[witness.name] == before {
				t.Fatalf("targeted trace did not reach %s", witness.name)
			}
		}) {
			return
		}
	}
	t.Logf("Quint actions replayed: %v", covered)
	for part, obligations := range forkReplayCoverage {
		if count != 1 && part != index {
			continue
		}
		for _, name := range obligations {
			if covered[name] == 0 {
				t.Errorf("no replayed trace reached %s", name)
			}
		}
	}
}

var forkReplaySearches = []struct {
	name, invariant, seed string
	samples               int
}{
	{"closeChild", "not(childClosedByRewind)", "0x7", 1000},
	{"child-end-copied", `not(P::newestCopies.exists(i => P::sources.get(i) == "child_end"))`, "0x2", 3000},
	{"start-refusal", `not(P::rewindQueue != Set() and P::callStatus == "planned" and P::leaseLive and P::runEpoch == P::leaseEpoch and not(P::cancelled))`, "0x1", 3000},
}

// Each existing obligation belongs to one part that reaches it with the pinned traces.
// The three targeted searches own the obligations the sample does not reach.
var forkReplayCoverage = [...][]string{
	0: {
		"acquire", "administrativeRequest", "appendResult", "driverCrash", "endChild",
		"endTurn", "executorRun", "exit", "gap-refusal", "gwFork", "gwInput", "gwRewind",
		"pause", "projection-control", "refuseInput", "reply", "sendRun", "startChild",
		"startTurn", "witness:inputRefusedDuringRewind", "witness:rewoundToAbandoned", "writeRewind",
	},
	1:  {"applyCancel", "cancelled-exit", "witness:rewoundWhileRunning"},
	3:  {"witness:forkedMidTurn", "witness:rewoundInsideRunningTurn"},
	8:  {"closeChild", "witness:childClosed"},
	9:  {"child-end-copied"},
	10: {"start-refusal"},
}

type forkState struct{ vars modelreplay.Record }

func (s forkState) value(name string) modelreplay.Value { return need(s.vars, forkModel+"::P::"+name) }
func (s forkState) n(name string) int64                 { return num(s.value(name)) }
func (s forkState) b(name string) bool                  { return boolean(s.value(name)) }
func (s forkState) text(name string) string             { return str(s.value(name)) }
func (s forkState) at(name string, key int64) modelreplay.Value {
	for _, e := range s.value(name).(modelreplay.Map) {
		if num(e.Key) == key {
			return e.Value
		}
	}
	panic(fmt.Sprintf("Quint state %s has no key %d", name, key))
}
func integers(v modelreplay.Value) []int64 {
	var out []int64
	for _, n := range set(v) {
		out = append(out, num(n))
	}
	slices.Sort(out)
	return out
}
func (s forkState) logKind(name string, seq int64) string {
	return str(record(s.at(name, seq))["kind"])
}
func (s forkState) inputSeqs(slots string) []int64 {
	var out []int64
	for _, i := range integers(s.value(slots)) {
		out = append(out, num(s.at("inputSeq", i)))
	}
	slices.Sort(out)
	return out
}

type forkReplay struct {
	*simWorld
	fork, child uuid.UUID
	// pSeq maps model P seqs to physical seqs. Tool plans and the task result
	// are real records but the model has no slots for them.
	pSeq               []int64
	hidden             map[int64]bool
	line               map[int64][]int64
	exitStatus         event.ResultStatus
	turn               int
	turnStart          int64
	activeStillPending []int64
	closes             []replayClose
}

func replayForkTrace(t *testing.T, db *database, trace modelreplay.Trace, covered map[string]int, probeProjection bool) {
	t.Helper()
	w := newMultiWorld(t, db, &execLog{log: db.log, hold: func(string) bool { return false }})
	r := &forkReplay{simWorld: w, pSeq: []int64{0}, hidden: map[int64]bool{}, line: map[int64][]int64{}}
	boot, err := db.log.Acquire(w.ctx, w.sid, "replay-init")
	if err != nil {
		t.Fatal(err)
	}
	digest, err := db.log.PutAgentDefinition(w.ctx, "sim", r.agent)
	if err != nil {
		t.Fatal(err)
	}
	r.write(w.sid, boot, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method:           event.MethodOpen,
		CoreStateVersion: core.StateVersion,
		CoreState:        core.EncodeState(core.State{}),
		WindowHead:       &event.WindowHead{},
		Definition:       &event.WindowDefinition{Origin: "/sim/sim.md", Digest: digest},
	}))
	if err = db.log.Release(w.ctx, w.sid, boot); err != nil {
		t.Fatal(err)
	}
	var prev forkState
	for i, step := range trace.States {
		action := step.Action
		if i := strings.LastIndex(action, "::"); i >= 0 {
			action = action[i+2:]
		}
		next := forkState{step.Vars}
		if i == 0 {
			if action != "init" {
				t.Fatalf("first action %q, want init", step.Action)
			}
		} else if err := r.step(action, prev, next); err != nil {
			t.Fatalf("state %d %s (%v): %v", step.Index, step.Action, step.NondetPicks, err)
		}
		if probeProjection && action == "gwInput" && covered["projection-control"] == 0 {
			tooBroad := func(kind event.Kind) bool { return administrative(kind) || kind == event.KindInput }
			// The just-appended input must fail a Go projection that drops inputs.
			err := r.compare(next, tooBroad)
			if !errors.Is(err, errReplayLine) {
				t.Fatalf("projection control: hiding an input returned %v, want a line mismatch", err)
			}
			t.Logf("projection control: %v", err)
			covered["projection-control"]++
		}
		if err := r.compare(next, administrative); err != nil {
			t.Fatalf("state %d %s: %v", step.Index, step.Action, err)
		}
		if next.probesStart() {
			start := r.executorStart(forkReplayCall)
			epoch := next.n("runEpoch") + 1
			if _, err := r.db.log.Write(r.ctx, r.sid, epoch, start); !errors.Is(err, sessionlog.ErrCancelled) {
				t.Fatalf("NoStartAfterRewind: state %d %s accepted or wrongly refused %s at epoch %d: %v", step.Index, step.Action, forkReplayCall, epoch, err)
			}
			covered["start-refusal"]++
		}
		if i > 0 {
			if action != "closeChild" || (!prev.b("childClosed") && next.b("childClosed")) {
				covered[action]++
			}
			// Both model actions have the same exitCall transition.
			if (action == "exit" || action == "kill") && prev.b("cancelled") {
				covered["cancelled-exit"]++
			}
			if action == "writeRewind" {
				if next.n("newestCoversTo") < prev.n("pHead") {
					covered["gap-refusal"]++
				}
				if slices.ContainsFunc(integers(next.value("newestCopies")), func(slot int64) bool {
					return str(next.at("sources", slot)) == "child_end"
				}) {
					covered["child-end-copied"]++
				}
			}
		}
		prev = next
	}
	for _, name := range forkWitnesses {
		if prev.b(name) {
			covered["witness:"+name]++
		}
	}
}

func (s forkState) probesStart() bool {
	return len(set(s.value("rewindQueue"))) != 0 && s.text("callStatus") == "planned" &&
		s.b("leaseLive") && s.n("runEpoch") == s.n("leaseEpoch") && !s.b("cancelled")
}

func (r *forkReplay) write(sid uuid.UUID, epoch int64, ev event.Event) int64 {
	r.t.Helper()
	seq, err := r.db.log.Write(r.ctx, sid, epoch, ev)
	if err != nil {
		r.t.Fatalf("write %s in %s under epoch %d: %v", ev.Kind, r.role(sid), epoch, err)
	}
	return seq[0]
}
func (r *forkReplay) append(sid uuid.UUID, actor event.Actor, ev event.Event) error {
	_, _, err := r.db.log.AppendInput(r.ctx, sid, actor, ev, sessionlog.AppendOpts{})
	return err
}
func (r *forkReplay) physical(seqs []int64) []int64 {
	out := make([]int64, 0, len(seqs))
	for _, n := range seqs {
		out = append(out, r.pSeq[n])
	}
	return out
}

// Both the model's admitted start and its rewind-refusal probe use the active
// registration, so a missing registration cannot mask the rewind guard.
func (r *forkReplay) executorStart(call string) event.Event {
	r.t.Helper()
	const id = "sim-executor"
	registrations, err := r.db.log.ExecutorIncarnations(r.ctx, []string{id})
	if inc := registrations[id]; err == nil && inc != uuid.Nil {
		return mustEvent(r.t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
			CallID: call, ExecutorID: id, WorkspaceDir: r.m.work, ExecutorIncarnation: inc.String(),
		})
	}
	r.t.Fatalf("fork replay executor %s has no live registration: %v", id, err)
	return event.Event{}
}

func (r *forkReplay) step(action string, prev, next forkState) error {
	epoch := prev.n("leaseEpoch") + 1 // Epoch 1 wrote the fixture's open checkpoint.
	turn := r.turn
	de := func(kind event.Kind, b any) event.Event { return mustEvent(r.t, kind, event.AuthorDriver, b) }
	ge := func(kind event.Kind, b any) event.Event { return mustEvent(r.t, kind, event.AuthorGateway, b) }
	write := func(kind event.Kind, b any) int64 { return r.write(r.sid, epoch, de(kind, b)) }
	const call = forkReplayCall
	switch action {
	case "acquire":
		got, err := r.db.log.Acquire(r.ctx, r.sid, next.text("holder"))
		if err != nil || got != next.n("leaseEpoch")+1 {
			return fmt.Errorf("acquire epoch %d, want %d: %v", got, next.n("leaseEpoch")+1, err)
		}
	case "driverCrash", "pause":
		return r.db.expire(r.ctx, r.sid, epoch)
	case "gwInput":
		slot := next.n("inputCount")
		source := str(next.at("sources", slot))
		id := fmt.Sprintf("input-%d", slot)
		in := event.Input{DeliveryID: id, Source: event.SourceACP, Wake: true, Prompt: source == "prompt", Items: []event.Item{event.Text(event.RoleUser, id)}}
		actor := simOwner
		author := event.AuthorGateway
		switch source {
		case "envoy", "dispatch":
			in.Source = event.Source(source)
		case "child_end":
			actor, author = event.SessionActor(r.child), event.AuthorDriver
			in.Source, in.ChildEnd = event.SourceChildEnd, &event.ChildEndRef{Child: r.child, ParentSeq: r.pSeq[next.n("childParentSeq")]}
			in.DeliveryID = "child-end:" + r.child.String()
		}
		return r.append(r.sid, actor, mustEvent(r.t, event.KindInput, author, in))
	case "refuseInput":
		if _, err := appendWake(r.t, r.simWorld, r.sid, "must-refuse", false); !errors.Is(err, sessionlog.ErrRewinding) {
			return fmt.Errorf("pending rewind admitted wake input: %v", err)
		}
	case "gwRewind":
		to := r.pSeq[num(next.at("targets", next.n("requests")))]
		r.rewindAt(r.sid, to)
	case "gwFork":
		r.fork = r.front.forkAt(r.sid, r.pSeq[next.n("forkSeq")], r.m.work)
		r.join(forkRole, r.fork)
	case "startTurn":
		return r.drive(prev, event.KindTurnStarted, 0)
	case "reply":
		// Quint's one reply per turn does not join a late input by calling the
		// model again. End-of-turn calls realize that boundary in the Go core.
		id, name, args, placement := call, "bash", `{"command":"model-tool"}`, event.PlacementExecutor
		if next.text("callStatus") != "planned" || prev.text("callStatus") == "planned" {
			id, name, args, placement = fmt.Sprintf("finish-%d", turn), "replay-finish", `{}`, event.PlacementDriver
		}
		b := event.ModelReply{Turn: turn, Step: 1, RequestSeq: r.turnStart, Finish: "tool-calls", Model: "m1", API: "openai-responses", Provider: "fake",
			Items: []event.Item{{Type: event.ItemFunctionCall, CallID: id, Name: name, Arguments: args}}}
		write(event.KindModelReply, b)
		r.hidden[write(event.KindToolPlanned, event.ToolPlanned{CallID: id, Turn: turn, Name: name, Args: []byte(args), Placement: placement, EndsTurn: true})] = true
		if placement == event.PlacementDriver {
			r.hidden[write(event.KindToolStarted, event.ToolStarted{CallID: id, ExecutorID: "driver"})] = true
			r.hidden[write(event.KindToolResult, event.ToolResult{CallID: id, Status: event.StatusOK, Result: event.TextResult("finished", false)})] = true
		}
	case "sendRun":
		// The model separates the queued command from the executor's fenced write.
	case "executorRun":
		r.write(r.sid, prev.n("runEpoch")+1, r.executorStart(call))
	case "kill", "exit":
		r.exitStatus = event.StatusOK
		if action == "kill" {
			r.exitStatus = event.StatusCancelled
		}
	case "appendResult":
		_, err := r.db.log.AppendResult(r.ctx, r.sid, mustEvent(r.t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: call, Status: r.exitStatus, Result: event.TextResult("tool reply", false)}))
		return err
	case "applyCancel":
		var killed []string
		if prev.text("callStatus") == "running" {
			killed = []string{call}
		}
		write(event.KindCancelApplied, event.CancelApplied{Turn: turn, Code: event.CodeCancelled, Killed: killed})
	case "endTurn":
		code := event.CodeDone
		if prev.b("stopping") {
			code = event.CodeCancelled
		}
		write(event.KindTurnEnded, event.TurnEnded{Turn: turn, Code: code, InputSeqs: r.physical(prev.inputSeqs("activeSlots"))})
	case "startChild":
		const key = "task-replay"
		r.hidden[write(event.KindToolPlanned, event.ToolPlanned{Turn: turn, CallID: key, Name: "task", Placement: event.PlacementDriver, Args: []byte(`{}`)})] = true
		at := write(event.KindToolStarted, event.ToolStarted{CallID: key, ExecutorID: "driver"})
		var err error
		r.child, err = r.db.log.Create(r.ctx, event.SessionActor(r.sid), sessionlog.SessionSpec{
			Parent: &r.sid, ParentSeq: at, ParentEpoch: epoch, Agent: "sim", Key: key, Detached: true,
		})
		if err != nil {
			return err
		}
		r.join(childRole, r.child)
		task := de(event.KindInput, event.Input{
			Source: event.SourceParent, DeliveryID: "task:" + r.child.String(), Wake: true,
			Items: []event.Item{event.Text(event.RoleUser, "child")},
		})
		if _, _, err := r.db.log.AppendInput(r.ctx, r.child, event.SessionActor(r.sid), task, sessionlog.AppendOpts{ParentEpoch: epoch}); err != nil {
			return err
		}
		r.hidden[write(event.KindToolResult, event.ToolResult{CallID: key, Status: event.StatusOK, Result: event.TextResult("started child", false)})] = true
	case "endChild":
		kidEpoch, err := r.db.log.Acquire(r.ctx, r.child, "replay-child")
		if err != nil {
			return err
		}
		code := event.CodeDone
		if prev.b("childClosed") {
			code = event.CodeClosed
		}
		r.write(r.child, kidEpoch, de(event.KindSessionEnded, event.SessionEnded{Code: code}))
		return r.db.log.Release(r.ctx, r.child, kidEpoch)
	case "administrativeRequest":
		return r.append(r.sid, simOwner, ge(event.KindWorkspaceSet, event.WorkspaceSet{Reason: event.WorkspacePause, DeliveryID: fmt.Sprint("ws-", next.n("pHead"))}))
	case "writeRewind":
		var unseen int64
		if covers, pHead := next.n("newestCoversTo"), prev.n("pHead"); covers < pHead {
			unseen = r.pSeq[pHead]
		}
		if err := r.drive(prev, event.KindCheckpoint, unseen); err != nil {
			return err
		}
		if unseen != 0 {
			head := r.sessionHead(r.sid).HeadSeq
			err := r.append(r.sid, simOwner, ge(event.KindRewindRequested, event.RewindRequested{ToSeq: unseen, HeadSeq: head}))
			if !errors.Is(err, sessionlog.ErrRewindPoint) {
				return fmt.Errorf("rewind gap at %d admitted as a target: %v", unseen, err)
			}
		}
	case "closeChild":
		if !prev.b("childClosed") && next.b("childClosed") {
			return r.closeChild(prev)
		}
	default:
		return fmt.Errorf("unknown model action %q", action)
	}
	return nil
}

type replayClose struct {
	event event.Event
	actor event.Actor
	opts  sessionlog.AppendOpts
}

func (r *forkReplay) closeChild(prev forkState) error {
	cp, err := r.db.log.NewestRewind(r.ctx, r.sid)
	if err != nil {
		return err
	}
	if cp != nil && slices.Contains(cp.ClosedChildren, r.child) {
		return r.drive(prev, event.KindCloseRequested, 0)
	}
	// The model can delay an older close past a newer cut. Resume only reads
	// the latest checkpoint, so deliver the request captured from the first.
	if len(r.closes) == 0 {
		return errors.New("RewindStopsChildren: model close has no captured request")
	}
	close := r.closes[0]
	r.closes = r.closes[1:]
	_, dup, err := r.db.log.AppendInput(r.ctx, r.child, close.actor, close.event, close.opts)
	if err == nil && dup {
		return errors.New("RewindStopsChildren: captured first close was already present")
	}
	return err
}

// One real driver step borrows the already acquired model lease. Stop its other
// effects at the interface so Quint, not goroutine timing, picks the next action.
type forkReplayLog struct {
	sessionlog.Log
	parent, child uuid.UUID
	epoch, unseen int64
	want          event.Kind
	result        chan error
	failure       error
	delivery      string
	awaitClose    bool
	deferred      []replayClose
}

var errReplayBoundary = errors.New("sim: next effect belongs to a later model step")

func (l *forkReplayLog) AcquireLease(context.Context, uuid.UUID, string, bool) (sessionlog.Taken, error) {
	return sessionlog.Taken{Epoch: l.epoch}, nil
}
func (l *forkReplayLog) Release(context.Context, uuid.UUID, int64) error { return nil }
func (l *forkReplayLog) Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error) {
	snap, err := l.Log.Load(ctx, sid)
	if l.unseen != 0 {
		snap.Tail = slices.DeleteFunc(snap.Tail, func(ev event.Event) bool { return ev.Seq == l.unseen })
	}
	return snap, err
}
func (l *forkReplayLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if sid != l.parent || len(evs) != 1 || evs[0].Kind != l.want ||
		(l.want == event.KindCheckpoint && !isRewind(evs[0])) {
		return nil, errReplayBoundary
	}
	l.want = ""
	seq, err := l.Log.Write(ctx, sid, epoch, evs...)
	if err == nil && isRewind(evs[0]) {
		l.delivery = ""
		cp, decodeErr := event.Decode[event.Checkpoint](evs[0].Body)
		if decodeErr != nil {
			err = decodeErr
		} else if len(cp.Rewind.ClosedChildren) != 0 {
			l.delivery = sessionlog.RewindCloseDeliveryID(l.parent, cp.Rewind.RequestSeq)
			l.awaitClose = true
			return seq, nil
		}
	}
	l.result <- err
	return seq, err
}
func (l *forkReplayLog) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, ev event.Event, opts sessionlog.AppendOpts) (int64, bool, error) {
	if ev.Kind != event.KindCloseRequested {
		return 0, false, errReplayBoundary
	}
	close, err := event.Decode[event.CloseRequested](ev.Body)
	if err == nil && (sid != l.child || close.DeliveryID != l.delivery || l.delivery == "") {
		err = fmt.Errorf("RewindStopsChildren: close %q for %s has no matching committed checkpoint", close.DeliveryID, sid)
	}
	if err != nil {
		if l.failure == nil {
			l.failure = err
		}
		select {
		case l.result <- err:
		default:
		}
		return 0, false, err
	}
	if l.want != event.KindCloseRequested {
		// Leave the close queued until Quint takes its outbox step.
		l.deferred = append(l.deferred, replayClose{ev, actor, opts})
		if l.awaitClose {
			l.awaitClose = false
			l.result <- nil
		}
		return 0, true, nil
	}
	l.want = ""
	seq, dup, err := l.Log.AppendInput(ctx, sid, actor, ev, opts)
	if err == nil && dup {
		err = errors.New("RewindStopsChildren: recovered first close was already present")
	}
	l.result <- err
	return seq, dup, err
}

func (r *forkReplay) drive(prev forkState, want event.Kind, unseen int64) (result error) {
	l := &forkReplayLog{Log: r.db.log, parent: r.sid, child: r.child, epoch: prev.n("leaseEpoch") + 1, unseen: unseen, want: want, result: make(chan error, 1)}
	cp, err := r.db.log.NewestRewind(r.ctx, r.sid)
	if err != nil {
		return err
	}
	if cp != nil && slices.Contains(cp.ClosedChildren, r.child) {
		l.delivery = sessionlog.RewindCloseDeliveryID(r.sid, cp.RewindRequest)
	}
	var before core.State
	var lastStep core.Event
	d, err := driver.New(driver.Config{Log: l, Owner: prev.text("holder"), Logger: testLogger(r.t),
		Executor: func(context.Context, string) (executor.Commander, error) { return r.m.current(), nil },
		Agents: func(string) (agentdef.Definition, error) {
			def, err := agentdef.Parse(r.agent)
			def.Path = "/sim/sim.md"
			return def, err
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent"}}},
		Model: func(ctx context.Context, _ agentloop.CallRequest) (agentloop.CallResult, error) {
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		},
		Stepped: func(_ uuid.UUID, s core.State, e core.Event) {
			before, lastStep = s, e
		},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, stepBound)
	d.Kick(ctx, r.sid)
	defer func() {
		cancel()
		d.Wait()
		result = errors.Join(result, l.failure)
		for _, item := range l.deferred {
			if !slices.ContainsFunc(r.closes, func(old replayClose) bool { return slices.Equal(old.event.Body, item.event.Body) }) {
				r.closes = append(r.closes, item)
			}
		}
	}()
	select {
	case err := <-l.result:
		return err
	case <-ctx.Done():
		d.Wait()
		if want == event.KindCloseRequested || l.awaitClose {
			return fmt.Errorf("RewindStopsChildren: driver did not send the committed close for %s: %w", r.child, ctx.Err())
		}
		return fmt.Errorf("driver did not write %s: %w; last core step %T at turn %d, phase %v, waiting %v", want, ctx.Err(), lastStep, before.Turn, before.Phase, before.Waiting)
	}
}

func loggedKind(t *testing.T, ev event.Event) string {
	if ev.Kind == event.KindCheckpoint {
		return string(bodyOf[event.Checkpoint](t, ev).Method)
	}
	return string(ev.Kind)
}

func (r *forkReplay) compare(next forkState, skip func(event.Kind) bool) error {
	full := r.logEvents(r.sid)
	p := make([]event.Event, 0, len(full))
	for _, ev := range full {
		if !r.hidden[ev.Seq] {
			p = append(p, ev)
		}
	}
	if int64(len(p)) != next.n("pHead") {
		return fmt.Errorf("P has %d projected events, model %d", len(p), next.n("pHead"))
	}
	listed := make(map[int64]int64)
	for i, ev := range p {
		n := int64(i + 1)
		if got, want := loggedKind(r.t, ev), next.logKind("pLog", n); got != want {
			return fmt.Errorf("P:%d (physical %d) kind %s, model %s", n, ev.Seq, got, want)
		}
		switch ev.Kind {
		case event.KindTurnEnded:
			for _, seq := range bodyOf[event.TurnEnded](r.t, ev).InputSeqs {
				listed[seq]++
			}
		case event.KindCheckpoint:
			if rw := bodyOf[event.Checkpoint](r.t, ev).Rewind; rw != nil {
				for _, seq := range rw.ClearedInputs {
					listed[seq]++
				}
			}
		}
		if n < int64(len(r.pSeq)) {
			if r.pSeq[n] != ev.Seq {
				return fmt.Errorf("P:%d moved from %d to %d", n, r.pSeq[n], ev.Seq)
			}
			continue
		}
		r.pSeq = append(r.pSeq, ev.Seq)
		line := r.line[n-1]
		switch loggedKind(r.t, ev) {
		case "open":
		case "turn_started":
			b := bodyOf[event.TurnStarted](r.t, ev)
			active := r.physical(next.inputSeqs("activeSlots"))
			if len(b.InputSeqs) == 0 || len(b.InputSeqs) > len(active) ||
				!slices.Equal(b.InputSeqs, active[:len(b.InputSeqs)]) || b.Turn <= r.turn {
				return fmt.Errorf("P:%d turn %d took %v, want a nonempty prefix of %v and turn number > %d", n, b.Turn, b.InputSeqs, active, r.turn)
			}
			// Quint groups all waiting inputs at start. The Go core can leave
			// some in the database until the first model call joins them.
			r.activeStillPending = active[len(b.InputSeqs):]
			// A live turn's number can skip one withdrawn before its start committed.
			r.turn, r.turnStart = b.Turn, ev.Seq
			line = append(slices.Clone(line), n)
		case "rewind":
			b := bodyOf[event.Checkpoint](r.t, ev)
			to, covers, req := next.n("newestTo"), next.n("newestCoversTo"), next.n("lastRequest")
			if b.Rewind == nil || b.Rewind.ToSeq != r.pSeq[to] || b.CoversToSeq != r.pSeq[covers] || b.Rewind.RequestSeq != r.pSeq[req] {
				return fmt.Errorf("P:%d checkpoint (coverage %d, rewind %+v), want physical coverage %d, target %d, request %d", n, b.CoversToSeq, b.Rewind, r.pSeq[covers], r.pSeq[to], r.pSeq[req])
			}
			wantCleared := r.physical(next.inputSeqs("newestCleared"))
			if !slices.Equal(b.Rewind.ClearedInputs, wantCleared) {
				return fmt.Errorf("P:%d cleared %v, model %v", n, b.Rewind.ClearedInputs, wantCleared)
			}
			var wantChildren []uuid.UUID
			if k := next.n("childParentSeq"); k > 0 && !next.b("childEnded") && !slices.Contains(r.line[to], k) {
				wantChildren = []uuid.UUID{r.child}
			}
			if !slices.Equal(b.Rewind.ClosedChildren, wantChildren) {
				return fmt.Errorf("RewindStopsChildren: P:%d records children %v, model %v", n, b.Rewind.ClosedChildren, wantChildren)
			}
			var copies []int64
			for _, slot := range next.inputSeqs("newestCopies") {
				copies = append(copies, p[slot-1].Seq)
			}
			if !slices.Equal(b.Rewind.Reappended, copies) {
				return fmt.Errorf("P:%d replacement inputs %v, model %v", n, b.Rewind.Reappended, copies)
			}
			line = r.line[to]
		default:
			if !administrative(ev.Kind) {
				line = append(slices.Clone(line), n)
			}
		}
		r.line[n] = line
	}
	// Each delivery's listing and earliest identity survive across the two cuts.
	for i := int64(1); i <= next.n("inputCount"); i++ {
		seq, orig := num(next.at("inputSeq", i)), num(next.at("originalSeq", i))
		in := bodyOf[event.Input](r.t, p[seq-1])
		source := str(next.at("sources", i))
		wantSource := event.Source(source)
		if source == "submit" || source == "prompt" {
			wantSource = event.SourceACP
		}
		if !in.Wake || in.Prompt != (source == "prompt") || in.Source != wantSource {
			return fmt.Errorf("P:%d input source %+v, model %s", seq, in, source)
		}
		if orig != seq && in.OriginalDeliveryID != bodyOf[event.Input](r.t, p[orig-1]).DeliveryID {
			return fmt.Errorf("P:%d lost original delivery P:%d", seq, orig)
		}
		if wantSource == event.SourceChildEnd {
			if ref := in.ChildEnd; ref == nil || ref.Child != r.child || ref.ParentSeq != r.pSeq[next.n("childParentSeq")] {
				return fmt.Errorf("P:%d child-end delivery lost its child or parent sequence: %+v", seq, ref)
			}
		}
		if got, want := listed[p[seq-1].Seq], num(next.at("listed", i)); got != want {
			return fmt.Errorf("P:%d input appears in %d turn ends or cuts, model %d", seq, got, want)
		}
	}
	h := r.sessionHead(r.sid)
	wantTurn := 0
	wantPending := r.physical(next.inputSeqs("pendingSlots"))
	if next.n("running") != 0 {
		wantTurn = r.turn
		wantPending = append(wantPending, r.activeStillPending...)
		slices.Sort(wantPending)
	}
	if !slices.Equal(h.PendingInputs, wantPending) || h.OpenTurn != wantTurn {
		return fmt.Errorf("P pending=%v turn=%d, model pending=%v physical turn=%d", h.PendingInputs, h.OpenTurn, wantPending, wantTurn)
	}
	var rewindSeqs []int64
	for _, slot := range integers(next.value("rewindQueue")) {
		rewindSeqs = append(rewindSeqs, r.pSeq[num(next.at("requestSeq", slot))])
	}
	if !slices.Equal(h.PendingRewinds, rewindSeqs) {
		return fmt.Errorf("P pending rewinds %v, model %v", h.PendingRewinds, rewindSeqs)
	}
	epoch, live, err := r.db.lease(r.ctx, r.sid)
	if err != nil || epoch != next.n("leaseEpoch")+1 || live != next.b("leaseLive") {
		return fmt.Errorf("P lease epoch=%d live=%t, model epoch=%d live=%t: %v", epoch, live, next.n("leaseEpoch")+1, next.b("leaseLive"), err)
	}
	if err := r.compareSourceLine(p, next.n("pHead"), skip); err != nil {
		return err
	}
	physical := replayPhysicalTree(r.t, full)
	at := full[len(full)-1].Seq
	if got := lineSeqs(r.t, r.simWorld, r.sid, at); !slices.Equal(got, physical[at]) {
		return fmt.Errorf("LineMatchesTree: P physical line at %d is %v, want %v", at, got, physical[at])
	}
	if pt := next.n("forkSeq"); pt > 0 {
		f := r.logEvents(r.fork)
		if len(f) != 1 || f[0].Seq != r.pSeq[pt]+1 || loggedKind(r.t, f[0]) != next.logKind("fLog", pt+1) {
			return fmt.Errorf("F at P:%d has unexpected log %v", pt, f)
		}
		b := bodyOf[event.Checkpoint](r.t, f[0])
		if b.Fork == nil || b.Fork.Seq != r.pSeq[pt] || b.Fork.Session != r.sid {
			return fmt.Errorf("F copied %+v, want P at %d", b.Fork, r.pSeq[pt])
		}
		want := slices.DeleteFunc(integers(next.value("forkPrefix")), func(n int64) bool {
			return administrative(event.Kind(next.logKind("pLog", n)))
		})
		if got := r.projectLine(r.fork, f[0].Seq, p, administrative); !slices.Equal(got, want) {
			return fmt.Errorf("F projected prefix %v, model %v", got, want)
		}
		wantPhysical := physical[r.pSeq[pt]]
		if got := lineSeqs(r.t, r.simWorld, r.fork, f[0].Seq); !slices.Equal(got, wantPhysical) {
			return fmt.Errorf("LineMatchesTree: F physical prefix %v, want %v", got, wantPhysical)
		}
		assertForkWindow(r.t, full, b, wantPhysical)
	}
	if parent := next.n("childParentSeq"); parent > 0 {
		k := r.logEvents(r.child)
		if int64(len(k)) != next.n("childHead") {
			return fmt.Errorf("K has %d events, model %d", len(k), next.n("childHead"))
		}
		for _, ev := range k {
			if got, want := loggedKind(r.t, ev), next.logKind("kLog", ev.Seq); got != want {
				return fmt.Errorf("K:%d kind %s, model %s", ev.Seq, got, want)
			}
		}
		kh := r.sessionHead(r.child)
		if kh.Spec.Parent == nil || *kh.Spec.Parent != r.sid || kh.Spec.ParentSeq != r.pSeq[parent] || (kh.State == sessionlog.StateEnded) != next.b("childEnded") {
			return fmt.Errorf("K parent %+v:%d or state %s differs from model P:%d, ended=%t", kh.Spec.Parent, kh.Spec.ParentSeq, kh.State, parent, next.b("childEnded"))
		}
	}
	return nil
}

// The physical ghost preserves the concrete events the model does not number,
// including tool decisions and administrative records in an uncovered gap.
func replayPhysicalTree(t *testing.T, evs []event.Event) map[int64][]int64 {
	t.Helper()
	lines := make(map[int64][]int64, len(evs))
	var line []int64
	for _, ev := range evs {
		if isRewind(ev) {
			b := bodyOf[event.Checkpoint](t, ev)
			line = slices.Clone(lines[b.Rewind.ToSeq])
			for n := b.CoversToSeq + 1; n < ev.Seq; n++ {
				if evs[n-1].Kind != event.KindCheckpoint {
					line = append(line, n)
				}
			}
		} else if ev.Kind != event.KindCheckpoint {
			line = append(slices.Clone(line), ev.Seq)
		}
		lines[ev.Seq] = line
	}
	return lines
}

// The physical line retains a workspace request even in a rewind gap. Quint
// leaves administrative data out of the conversation; the raw log comparison
// still checks every workspace request.
func administrative(kind event.Kind) bool { return kind == event.KindWorkspaceSet }

var errReplayLine = errors.New("conversation line disagrees with Quint")

func (r *forkReplay) compareSourceLine(p []event.Event, modelHead int64, skip func(event.Kind) bool) error {
	got, want := r.projectLine(r.sid, r.pSeq[modelHead], p, skip), r.line[modelHead]
	if !slices.Equal(got, want) {
		return fmt.Errorf("%w: P projected line %v, model %v", errReplayLine, got, want)
	}
	return nil
}

func (r *forkReplay) projectLine(sid uuid.UUID, seq int64, p []event.Event, skip func(event.Kind) bool) []int64 {
	var out []int64
	for _, n := range lineSeqs(r.t, r.simWorld, sid, seq) {
		if i, ok := slices.BinarySearch(r.pSeq, n); ok {
			if !skip(p[i-1].Kind) {
				out = append(out, int64(i))
			}
		} else if !r.hidden[n] {
			r.t.Fatalf("line at %s:%d refers to unknown physical seq %d", r.role(sid), seq, n)
		}
	}
	return out
}
