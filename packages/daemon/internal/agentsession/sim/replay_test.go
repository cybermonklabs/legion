package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// errLeft ends the replay of a trace at a step the model states without one of the harness's own
// checks: the model leaves out the executor's refusal of a Kill whose epoch is older than one it
// has seen (README, "What the model leaves out"), so a run that sends one goes where the harness
// does not.
var errLeft = errors.New("the trace leaves what the model covers")

// replayRun is one model run replayed against the harness. The model's driver steps are played
// from the run through the drivers' own interfaces (the log's Acquire, Load, Write and Renew, and
// the executor's Run, Kill and Reconcile); its client, gateway and executor steps are the real
// gateway over ACP, the real executor with toolwrap, and the fake tools; its crashes and lease
// losses happen to those parts. After each step the log, the lease row, the executor's records and
// held start, the commands not yet handled, the clients' acknowledgements and the tools' starts
// must be the model's, and each write and command the model refuses must be refused.
type replayRun struct {
	t     *testing.T
	ctx   context.Context
	db    *database
	tools *tools
	gw    *gate
	exg   *gate
	front *front
	m     *machine
	sid   uuid.UUID

	// inbox is the commands sent to the executor and not yet handled, as the model's ex.inbox.
	inbox []command
	// run is the Run the executor is in between its fenced tool_started and its tool's start.
	run *heldRun
	// atCommit and atAck are the submits in flight by delivery: before their commit, and after it
	// before their answer.
	atCommit, atAck map[string][]<-chan submitted
	acked           map[string]bool
	starts          []start
	// newest is the newest epoch the executor has taken a command of, as its epoch file keeps it.
	newest int64
	// orphans are the Runs whose executor died after their fenced write with toolwrap spawned:
	// each still holds its toolwrap at the gate, which the model counts as a start. phantom is each
	// such start no tool has made yet (toolwrapStart makes it) or ever will (toolwrapDie).
	orphans map[string]*heldRun
	phantom []start
}

type heldRun struct {
	call  string
	epoch int64
	done  chan error
}

func newReplayRun(t *testing.T, db *database) *replayRun {
	t.Helper()
	r := &replayRun{
		t: t, ctx: testwait.Context(t), db: db, tools: newTools(t), gw: newGate(), exg: newGate(),
		atCommit: map[string][]<-chan submitted{}, atAck: map[string][]<-chan submitted{}, acked: map[string]bool{},
	}
	r.m = newMachine(t, &execLog{log: db.log, gate: r.exg}, r.tools)
	r.front = newFront(t, &gatewayLog{Log: db.log, gate: r.gw}, "sim-executor")
	r.sid = r.front.newSession(r.m.work)
	t.Cleanup(func() {
		r.gw.letAll(errCrash)
		r.exg.letAll(errCrash)
		if r.run != nil {
			<-r.run.done
		}
	})
	return r
}

// replayTrace replays one ITF trace, step by step, and answers the actions it replayed; it stops at
// the first step the harness disagrees on, or at a step the model covers without the harness's own
// check (errLeft), which it logs.
func replayTrace(t *testing.T, db *database, trace modelreplay.Trace) []string {
	t.Helper()
	r := newReplayRun(t, db)
	var prev modelState
	var done []string
	for i, st := range trace.States {
		next, err := readModel(st.Vars)
		if err != nil {
			t.Fatalf("state %d (%s): %v", st.Index, st.Action, err)
		}
		if i == 0 {
			if st.Action != "init" {
				t.Fatalf("state 0 is %s, want init", st.Action)
			}
		} else if err := r.step(st, prev, next); errors.Is(err, errLeft) {
			t.Logf("state %d (%s): %v; replayed %d of %d steps", st.Index, st.Action, err, i-1, len(trace.States)-1)
			return done
		} else if err != nil {
			t.Fatalf("state %d (%s %v): %v\nmodel log before: %v\nmodel log after:  %v", st.Index, st.Action, picksOf(st), err, prev.Log, next.Log)
		}
		if u, ok := r.answeredEarly(); ok {
			t.Fatalf("state %d (%s %v): the client's submit of %s was answered before the model acknowledged it", st.Index, st.Action, picksOf(st), u)
		}
		if err := r.compare(next); err != nil {
			t.Fatalf("state %d (%s %v): the harness's state is not the model's: %v", st.Index, st.Action, picksOf(st), err)
		}
		if err := r.probe(next); err != nil {
			t.Fatalf("state %d (%s %v): the harness takes a step the model refuses: %v", st.Index, st.Action, picksOf(st), err)
		}
		if i > 0 {
			done = append(done, st.Action)
		}
		prev = next
	}
	return done
}

func picksOf(st modelreplay.State) string {
	var parts []string
	for _, name := range []string{"u", "d", "c", "calls", "cmd"} {
		if v, ok := pick(st.NondetPicks, name); ok {
			parts = append(parts, fmt.Sprintf("%s=%v", name, v))
		}
	}
	return strings.Join(parts, " ")
}

// step carries out one model action on the harness.
func (r *replayRun) step(st modelreplay.State, prev, next modelState) error {
	added := next.Log[min(len(prev.Log), len(next.Log)):]
	driver := func() (string, modelDriver) {
		v, ok := pick(st.NondetPicks, "d")
		if !ok {
			panic(st.Action + " picked no driver")
		}
		d := str(v)
		return d, prev.Drivers[d]
	}
	switch st.Action {
	case "clientSend":
		u := str(mustPick(st, "u"))
		if slices.Contains(prev.Pending, u) {
			return nil
		}
		r.atCommit[u] = append(r.atCommit[u], r.front.submit(r.sid, u, "input "+u))
		return r.waitHeld(r.gw, "commit/"+u, 1)
	case "gwCommit":
		u := str(mustPick(st, "u"))
		before := r.gw.reached("ack/" + u)
		if n := r.gw.let("commit/"+u, nil); n != 1 {
			return fmt.Errorf("%d submits of %s waited to commit, want 1", n, u)
		}
		r.atAck[u] = append(r.atAck[u], r.atCommit[u][0])
		r.atCommit[u] = r.atCommit[u][1:]
		return r.waitReached(r.gw, "ack/"+u, before+1)
	case "gwAck":
		u := str(mustPick(st, "u"))
		r.gw.let("ack/"+u, nil)
		for _, ch := range r.atAck[u] {
			got := <-ch
			if got.err != nil {
				return fmt.Errorf("submit %s: %v", u, got.err)
			}
			r.front.log.mu.Lock()
			seq := r.front.log.committed[u]
			r.front.log.mu.Unlock()
			if got.res.Seq != seq {
				return fmt.Errorf("submit %s answered seq %d, but its input is seq %d", u, got.res.Seq, seq)
			}
		}
		delete(r.atAck, u)
		r.acked[u] = true
		return nil
	case "gwCrash":
		r.gw.letAll(errCrash)
		for _, chs := range []map[string][]<-chan submitted{r.atCommit, r.atAck} {
			for u, list := range chs {
				for _, ch := range list {
					if got := <-ch; got.err == nil {
						return fmt.Errorf("submit %s was answered %+v through a gateway that died", u, got.res)
					}
				}
				delete(chs, u)
			}
		}
		r.front.dial()
		return nil
	case "gwCancel":
		if err := r.front.cancelTurn(r.sid); err != nil {
			return err
		}
		return r.waitLog(len(next.Log))
	case "acquire":
		d, _ := driver()
		epoch, err := r.db.log.Acquire(r.ctx, r.sid, d)
		if err != nil {
			return fmt.Errorf("acquire: %w", err)
		}
		if epoch != next.LeaseEpoch {
			return fmt.Errorf("acquire took epoch %d, the model %d", epoch, next.LeaseEpoch)
		}
		snap, err := r.db.log.Load(r.ctx, r.sid)
		if err != nil {
			return err
		}
		got := unfinishedStarted(snap)
		var want []string
		for _, c := range next.Inbox {
			if c.Kind == "reconcile" && c.Epoch == epoch && c.Driver == d {
				want = c.Calls
				r.inbox = append(r.inbox, c)
			}
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("Load shows the started calls with no result %v, the model %v", got, want)
		}
		return nil
	case "markMayHaveRun", "startTurn", "reply", "applyCancel", "compact":
		_, dr := driver()
		if len(added) == 0 {
			return nil
		}
		logged, err := r.db.events(r.ctx, r.sid)
		if err != nil {
			return err
		}
		evs := make([]event.Event, 0, len(added))
		for _, e := range added {
			ev, err := driverEvent(e, logged)
			if err != nil {
				return err
			}
			evs = append(evs, ev)
		}
		if _, err := r.db.log.Write(r.ctx, r.sid, dr.Epoch, evs...); err != nil {
			return fmt.Errorf("the model writes %v under epoch %d, the log refused: %w", added, dr.Epoch, err)
		}
		return nil
	case "sendRun", "sendKill", "resendReconcile":
		for _, c := range next.Inbox {
			if !slices.ContainsFunc(prev.Inbox, func(p command) bool { return fmt.Sprint(p) == fmt.Sprint(c) }) {
				r.inbox = append(r.inbox, c)
			}
		}
		return nil
	case "pause", "expireOrphan":
		return r.db.expire(r.ctx, r.sid, prev.LeaseEpoch)
	case "driverFenced":
		_, dr := driver()
		if err := r.db.log.Renew(r.ctx, r.sid, dr.Epoch); !errors.Is(err, sessionlog.ErrFenced) {
			return fmt.Errorf("a renewal of the lost epoch %d answered %v, want ErrFenced", dr.Epoch, err)
		}
		return nil
	case "driverCrash":
		return nil
	case "exRun":
		cmd := readCommand(mustPick(st, "cmd"))
		r.take(cmd)
		done := make(chan error, 1)
		go func() {
			done <- r.m.ex.Run(r.ctx, executor.Run{
				Session: r.sid, Call: cmd.Call, Epoch: cmd.Epoch, Name: "sim",
				Args: toolArgsJSON(cmd.Call), Env: map[string]string{"PATH": os.Getenv("PATH")},
			})
		}()
		var runErr error
		ended := false
		if err := within("the executor's Run of "+cmd.Call+" commits its tool_started or ends", func() bool {
			if r.exg.count("started/"+cmd.Call) > 0 {
				return true
			}
			select {
			case runErr = <-done:
				ended = true
				return true
			default:
				return false
			}
		}); err != nil {
			return err
		}
		if !ended {
			r.run = &heldRun{call: cmd.Call, epoch: cmd.Epoch, done: done}
			r.newest = max(r.newest, cmd.Epoch)
			return nil
		}
		if runErr == nil {
			return fmt.Errorf("Run of %s under epoch %d returned before its tool_started held", cmd.Call, cmd.Epoch)
		}
		if !errors.Is(runErr, executor.ErrStale) {
			r.newest = max(r.newest, cmd.Epoch)
		}
		return nil
	case "exStart":
		if r.run == nil {
			return errors.New("the model starts a process, but the executor holds no Run")
		}
		run := r.run
		r.run = nil
		r.exg.let("started/"+run.call, nil)
		if err := <-run.done; err != nil {
			return fmt.Errorf("Run of %s: %w", run.call, err)
		}
		r.starts = append(r.starts, start{Call: run.call, Epoch: run.epoch})
		want := len(r.starts)
		return within("the tool of "+run.call+" writes its journal line", func() bool {
			got, err := r.tools.starts()
			return err == nil && len(got) >= want
		})
	case "exReconcile":
		cmd := readCommand(mustPick(st, "cmd"))
		r.take(cmd)
		rec, err := r.m.ex.Reconcile(r.ctx, executor.Reconcile{Session: r.sid, Epoch: cmd.Epoch, Calls: cmd.Calls})
		if errors.Is(err, executor.ErrStale) && cmd.Epoch < r.newest {
			return nil
		}
		if err != nil {
			return fmt.Errorf("Reconcile under epoch %d: %w", cmd.Epoch, err)
		}
		r.newest = max(r.newest, cmd.Epoch)
		var want []string
		for _, c := range cmd.Calls {
			if prev.Records[c] == "none" {
				want = append(want, c)
			}
		}
		got := slices.Sorted(slices.Values(rec.Missing))
		if !slices.Equal(got, want) {
			return fmt.Errorf("Reconcile of %v answered missing %v (live %v, exited %v), the model %v", cmd.Calls, got, rec.Live, rec.Exited, want)
		}
		return nil
	case "exKill":
		cmd := readCommand(mustPick(st, "cmd"))
		r.take(cmd)
		err := r.m.ex.Kill(r.ctx, executor.Kill{Session: r.sid, Call: cmd.Call, Epoch: cmd.Epoch})
		if cmd.Epoch < r.newest {
			if !errors.Is(err, executor.ErrStale) {
				return fmt.Errorf("Kill under epoch %d after epoch %d answered %v, want ErrStale", cmd.Epoch, r.newest, err)
			}
			if prev.Records[cmd.Call] != next.Records[cmd.Call] {
				return errLeft
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("Kill of %s under epoch %d: %w", cmd.Call, cmd.Epoch, err)
		}
		r.newest = max(r.newest, cmd.Epoch)
		return nil
	case "procExit":
		c := str(mustPick(st, "c"))
		if err := r.tools.finish(c); err != nil {
			return err
		}
		return within("the record of "+c+" says its tool exited", func() bool {
			rec := r.m.record(r.sid, c)
			return rec != nil && rec.State == executor.StateExited
		})
	case "exCollect":
		c := str(mustPick(st, "c"))
		if err := r.waitHeld(r.exg, "result/"+c, 1); err != nil {
			return err
		}
		r.exg.let("result/"+c, nil)
		return r.waitLog(len(next.Log))
	case "exCrash", "machineLost":
		spawned := false
		if v, ok := pick(st.NondetPicks, "spawned"); ok {
			spawned = boolean(v)
		}
		switch {
		case r.run != nil && spawned:
			// The executor dies after it spawned toolwrap, which holds the tool at its gate: the
			// Run stays where it is, and toolwrap outlives it.
			if r.orphans == nil {
				r.orphans = map[string]*heldRun{}
			}
			r.orphans[r.run.call] = r.run
			r.phantom = append(r.phantom, start{Call: r.run.call, Epoch: r.run.epoch})
			r.run = nil
		case r.run != nil:
			r.exg.let("started/"+r.run.call, errCrash)
			if err := <-r.run.done; err == nil {
				return fmt.Errorf("Run of %s ended well though its executor died", r.run.call)
			}
			r.run = nil
		}
		r.inbox = nil
		if st.Action == "exCrash" {
			r.m.restart()
		} else {
			r.m.lose()
			r.orphans = nil
			r.newest = 0
		}
		return nil
	case "toolwrapStart":
		c := str(mustPick(st, "c"))
		o := r.orphans[c]
		if o == nil {
			return fmt.Errorf("the model's toolwrap of %s fills its record, but no orphan toolwrap of it is held", c)
		}
		delete(r.orphans, c)
		r.exg.let("started/"+c, nil)
		if err := <-o.done; err != nil {
			return fmt.Errorf("the orphan toolwrap of %s: %w", c, err)
		}
		i := slices.Index(r.phantom, start{Call: c, Epoch: o.epoch})
		if i < 0 {
			return fmt.Errorf("no counted start of %s under epoch %d", c, o.epoch)
		}
		r.phantom = slices.Delete(r.phantom, i, i+1)
		r.starts = append(r.starts, start{Call: c, Epoch: o.epoch})
		want := len(r.starts)
		return within("the orphan tool of "+c+" writes its journal line", func() bool {
			got, err := r.tools.starts()
			return err == nil && len(got) >= want
		})
	case "toolwrapDie":
		c := str(mustPick(st, "c"))
		delete(r.orphans, c)
		rec := r.m.record(r.sid, c)
		if rec == nil || rec.Supervisor <= 0 {
			return fmt.Errorf("the model's orphan toolwrap of %s dies, but its record names none: %+v", c, rec)
		}
		_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
		if rec.PGID > 0 {
			_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
		}
		return within("the orphan toolwrap of "+c+" to die", func() bool { return !procAlive(rec.Supervisor) })
	}
	return fmt.Errorf("no harness step for the model's action %s", st.Action)
}

func mustPick(st modelreplay.State, name string) modelreplay.Value {
	v, ok := pick(st.NondetPicks, name)
	if !ok {
		panic(fmt.Sprintf("%s picked no %s", st.Action, name))
	}
	return v
}

// take removes cmd from the commands not yet handled.
func (r *replayRun) take(cmd command) {
	i := slices.IndexFunc(r.inbox, func(c command) bool { return fmt.Sprint(c) == fmt.Sprint(cmd) })
	if i >= 0 {
		r.inbox = slices.Delete(r.inbox, i, i+1)
	}
}

// answeredEarly reports a submit in flight that its client already has an answer to: the model
// answers a client only at gwAck, or fails it at gwCrash.
func (r *replayRun) answeredEarly() (string, bool) {
	for _, chs := range []map[string][]<-chan submitted{r.atCommit, r.atAck} {
		for u, list := range chs {
			for _, ch := range list {
				if len(ch) > 0 {
					return u, true
				}
			}
		}
	}
	return "", false
}

// stepBound bounds each wait of a step for a part of the harness to act; a part that has not acted
// by then disagrees with the model.
const stepBound = 20 * time.Second

// within waits up to stepBound until cond holds, and answers an error naming what it waited for.
func within(what string, cond func() bool) error {
	deadline := time.Now().Add(stepBound)
	for !cond() {
		if time.Now().After(deadline) {
			return fmt.Errorf("waited %s for %s", stepBound, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

func (r *replayRun) waitHeld(g *gate, key string, n int) error {
	return within(fmt.Sprintf("%d calls to wait under %s", n, key), func() bool { return g.count(key) >= n })
}

func (r *replayRun) waitReached(g *gate, key string, n int) error {
	return within(fmt.Sprintf("%d calls to reach %s", n, key), func() bool { return g.reached(key) >= n })
}

func (r *replayRun) waitLog(n int) error {
	return within(fmt.Sprintf("the log to hold %d events", n), func() bool {
		evs, err := r.db.events(r.ctx, r.sid)
		return err == nil && len(evs) >= n
	})
}

func toolArgsJSON(token string) json.RawMessage {
	raw, _ := json.Marshal(toolArgs{Token: token})
	return raw
}

// unfinishedStarted is each call a Load shows started with no result.
func unfinishedStarted(snap sessionlog.Snapshot) []string {
	started := map[string]bool{}
	for _, ev := range slices.Concat(snap.Calls, snap.Tail) {
		switch ev.Kind {
		case event.KindToolStarted:
			started[callOf(ev)] = true
		case event.KindToolResult:
			delete(started, callOf(ev))
		}
	}
	return slices.Sorted(func(yield func(string) bool) {
		for c := range started {
			if !yield(c) {
				return
			}
		}
	})
}

// driverEvent is the event a driver writes for the model's entry e onto the log evs: a turn's
// inputs and a reply's step come from evs.
func driverEvent(e entry, evs []event.Event) (event.Event, error) {
	inputs, err := turnInputs(evs, e.Turn)
	if err != nil {
		return event.Event{}, err
	}
	var body any
	kind := event.Kind(e.Kind)
	switch kind {
	case event.KindTurnStarted:
		body = event.TurnStarted{Turn: int(e.Turn), InputSeqs: inputs}
	case event.KindModelReply:
		step := 1
		for _, ev := range evs {
			if ev.Kind == event.KindModelReply {
				if b, err := event.Decode[event.ModelReply](ev.Body); err == nil && int64(b.Turn) == e.Turn {
					step++
				}
			}
		}
		body = event.ModelReply{Turn: int(e.Turn), Step: step, Provider: "sim", API: "sim", Model: "sim", Finish: "stop"}
	case event.KindToolPlanned:
		body = event.ToolPlanned{Turn: int(e.Turn), CallID: e.Call, Name: "sim", Args: toolArgsJSON(e.Call), Placement: event.PlacementExecutor}
	case event.KindTurnEnded:
		body = event.TurnEnded{Turn: int(e.Turn), Code: event.TurnCode(e.Status), Model: "sim", InputSeqs: inputs}
	case event.KindCancelApplied:
		body = event.CancelApplied{Turn: int(e.Turn), Killed: []string{}}
	case event.KindCheckpoint:
		body = event.Checkpoint{Method: event.MethodShake, CoversToSeq: e.Covers}
	case event.KindToolResult:
		body = event.ToolResult{CallID: e.Call, Status: event.ResultStatus(e.Status),
			Result: event.CallToolResult{Content: []event.Content{{Type: "text", Text: "may have run"}}, IsError: true}}
	default:
		return event.Event{}, fmt.Errorf("no driver event for the model's %v", e)
	}
	return event.New(kind, event.AuthorDriver, body)
}

// turnInputs is the inputs turn takes: for a new turn every input no turn has taken, for a running
// one those its turn_started took.
func turnInputs(evs []event.Event, turn int64) ([]int64, error) {
	taken := map[int64]bool{}
	for _, ev := range evs {
		if ev.Kind != event.KindTurnStarted {
			continue
		}
		b, err := event.Decode[event.TurnStarted](ev.Body)
		if err != nil {
			return nil, err
		}
		if int64(b.Turn) == turn {
			return b.InputSeqs, nil
		}
		for _, s := range b.InputSeqs {
			taken[s] = true
		}
	}
	inputs := []int64{}
	for _, ev := range evs {
		if ev.Kind == event.KindInput && !taken[ev.Seq] {
			inputs = append(inputs, ev.Seq)
		}
	}
	return inputs, nil
}

// project is a log event as the model's entry.
func project(ev event.Event) (entry, error) {
	e := entry{Kind: string(ev.Kind), Author: string(ev.Author)}
	if ev.Author != event.AuthorGateway {
		e.Epoch = ev.Epoch
	}
	var b struct {
		DeliveryID  string `json:"delivery_id"`
		Turn        int64  `json:"turn"`
		CallID      string `json:"call_id"`
		Status      string `json:"status"`
		Code        string `json:"code"`
		CoversToSeq int64  `json:"covers_to_seq"`
	}
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return e, err
	}
	switch ev.Kind {
	case event.KindInput:
		e.Delivery = b.DeliveryID
	case event.KindTurnStarted, event.KindModelReply, event.KindCancelApplied:
		e.Turn = b.Turn
	case event.KindToolPlanned:
		e.Turn, e.Call = b.Turn, b.CallID
	case event.KindTurnEnded:
		e.Turn, e.Status = b.Turn, b.Code
	case event.KindToolStarted:
		e.Call = b.CallID
	case event.KindToolResult:
		e.Call, e.Status = b.CallID, b.Status
	case event.KindCheckpoint:
		e.Covers = b.CoversToSeq
	}
	return e, nil
}

// compare holds the harness's state against the model's.
func (r *replayRun) compare(want modelState) error {
	evs, err := r.db.events(r.ctx, r.sid)
	if err != nil {
		return err
	}
	got := make([]entry, 0, len(evs))
	for _, ev := range evs {
		if ev.Seq != int64(len(got)+1) {
			return fmt.Errorf("the log's seq %d follows %d", ev.Seq, len(got))
		}
		e, err := project(ev)
		if err != nil {
			return err
		}
		got = append(got, e)
	}
	// The model's Kill of a call still starting records it cancelled; the executor kills its held
	// tool before the gate opens and reports the call as one that did not run, status error.
	for i, e := range got {
		if e.Kind == "tool_result" && e.Author == "executor" && e.Status == "error" {
			if rec := r.m.record(r.sid, e.Call); rec != nil && rec.Ended == executor.EndedNotStarted {
				got[i].Status = "cancelled"
			}
		}
	}
	if !slices.Equal(got, want.Log) {
		return fmt.Errorf("log\n  harness %v\n  model   %v", got, want.Log)
	}
	epoch, live, err := r.db.lease(r.ctx, r.sid)
	if err != nil {
		return err
	}
	if epoch != want.LeaseEpoch || live != want.LeaseLive {
		return fmt.Errorf("lease: harness epoch %d live %t, model epoch %d live %t", epoch, live, want.LeaseEpoch, want.LeaseLive)
	}
	for _, c := range modelCalls {
		if g := r.recordState(c, want.BusyCall); g != want.Records[c] {
			return fmt.Errorf("record of %s: harness %s, model %s", c, g, want.Records[c])
		}
	}
	busy := ""
	if r.run != nil {
		busy = r.run.call
	}
	if busy != want.BusyCall {
		return fmt.Errorf("the executor holds the Run of %q, the model %q", busy, want.BusyCall)
	}
	inbox := slices.Clone(r.inbox)
	sortCommands(inbox)
	if fmt.Sprint(inbox) != fmt.Sprint(want.Inbox) {
		return fmt.Errorf("commands not yet handled: harness %v, model %v", inbox, want.Inbox)
	}
	var acked []string
	for u := range r.acked {
		acked = append(acked, u)
	}
	slices.Sort(acked)
	if !slices.Equal(acked, want.Acked) {
		return fmt.Errorf("acknowledged: harness %v, model %v", acked, want.Acked)
	}
	tokens, err := r.tools.starts()
	if err != nil {
		return err
	}
	var calls []string
	for _, s := range r.starts {
		calls = append(calls, s.Call)
	}
	counted := slices.Concat(r.starts, r.phantom)
	slices.SortFunc(counted, func(a, b start) int { return compareStrings(fmt.Sprint(a), fmt.Sprint(b)) })
	model := slices.Clone(want.Starts)
	slices.SortFunc(model, func(a, b start) int { return compareStrings(fmt.Sprint(a), fmt.Sprint(b)) })
	if !slices.Equal(tokens, calls) || !slices.Equal(counted, model) {
		return fmt.Errorf("tool starts: journal %v, Runs %v, held by orphan toolwraps %v, model %v", tokens, r.starts, r.phantom, want.Starts)
	}
	return nil
}

// procAlive says whether pid names a process that has not exited: a zombie, whose exit only awaits
// its parent's wait, counts as gone.
func procAlive(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(string(data), ')')
	return i >= 0 && i+2 < len(data) && data[i+2] != 'Z'
}

// recordState is the executor's record of call as the model names it. A starting record is the
// model's none while its Run holds the executor.
func (r *replayRun) recordState(call, busy string) string {
	rec := r.m.record(r.sid, call)
	switch {
	case rec == nil:
		return "none"
	case rec.State == executor.StateStarting && call == busy:
		return "none"
	case rec.State == executor.StateStarting && procAlive(rec.Supervisor):
		return "starting"
	case rec.State == executor.StateStarting:
		return "none"
	case rec.State == executor.StateExited && rec.Ended == executor.EndedNotStarted:
		return "cancelled"
	case rec.State == executor.StateRunning:
		return "running"
	case rec.State == executor.StateExited && rec.Ended == executor.EndedCancelled:
		return "cancelled"
	case rec.State == executor.StateExited && rec.Ended == "" && rec.ExitCode != nil && *rec.ExitCode == 0:
		return "ok"
	}
	return fmt.Sprintf("%s(ended %q, exit %v)", rec.State, rec.Ended, rec.ExitCode)
}

// probe tries each write the model refuses in state s and holds that the log refuses it and keeps
// its events: a write under each epoch that is not the live lease's, every delivery again, a
// second result for each finished call, and a tool_started for a call that started, finished, or
// belongs to a cancelled turn.
func (r *replayRun) probe(s modelState) error {
	before, err := r.db.events(r.ctx, r.sid)
	if err != nil {
		return err
	}
	note := mustEvent(r.t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: event.DocNotes, Text: "probe"})
	for e := int64(0); e <= s.LeaseEpoch+1; e++ {
		if e == s.LeaseEpoch && s.LeaseLive {
			continue
		}
		if _, err := r.db.log.Write(r.ctx, r.sid, e, note); !errors.Is(err, sessionlog.ErrFenced) {
			return fmt.Errorf("a write under epoch %d (lease epoch %d, live %t) answered %v, want ErrFenced", e, s.LeaseEpoch, s.LeaseLive, err)
		}
	}
	for i, e := range s.Log {
		if e.Kind != "input" {
			continue
		}
		in := mustEvent(r.t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: e.Delivery, Source: event.SourceACP, Wake: true, Items: []event.Item{}})
		seq, dup, err := r.db.log.AppendInput(r.ctx, r.sid, in, sessionlog.AppendOpts{})
		if err != nil || !dup || seq != int64(i+1) {
			return fmt.Errorf("delivery %s again answered seq %d dup %t err %v, want seq %d dup", e.Delivery, seq, dup, err, i+1)
		}
	}
	for _, c := range modelCalls {
		resultSeq, started, planned, cancelled := int64(0), false, false, false
		var turn int64
		for i, e := range s.Log {
			switch {
			case e.Kind == "tool_planned" && e.Call == c:
				planned, turn = true, e.Turn
			case e.Kind == "tool_started" && e.Call == c:
				started = true
			case e.Kind == "tool_result" && e.Call == c && resultSeq == 0:
				resultSeq = int64(i + 1)
			}
		}
		for _, e := range s.Log {
			if planned && e.Kind == "cancel_applied" && e.Turn == turn {
				cancelled = true
			}
		}
		if resultSeq > 0 {
			res := mustEvent(r.t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: c, Status: event.StatusOK})
			seqs, err := r.db.log.AppendResult(r.ctx, r.sid, res)
			if err != nil || len(seqs) != 1 || seqs[0] != resultSeq {
				return fmt.Errorf("a second result of %s answered %v %v, want its first, seq %d", c, seqs, err, resultSeq)
			}
		}
		if planned && (started || resultSeq > 0 || cancelled) && s.LeaseLive {
			ts := mustEvent(r.t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: c, ExecutorID: "probe"})
			_, err := r.db.log.Write(r.ctx, r.sid, s.LeaseEpoch, ts)
			if !errors.Is(err, sessionlog.ErrStarted) && !errors.Is(err, sessionlog.ErrResultExists) && !errors.Is(err, sessionlog.ErrCancelled) {
				return fmt.Errorf("a tool_started for %s (started %t, result seq %d, turn cancelled %t) answered %v, want a refusal", c, started, resultSeq, cancelled, err)
			}
		}
	}
	after, err := r.db.events(r.ctx, r.sid)
	if err != nil {
		return err
	}
	if len(after) != len(before) {
		return fmt.Errorf("the probes added %d events", len(after)-len(before))
	}
	return nil
}

// replayQuint generates runs of the model and replays each. It fails unless the runs together
// replay every action of the model, so a replay that stops early everywhere cannot pass.
func replayQuint(t *testing.T, db *database, opts modelreplay.RunOptions) {
	t.Logf("Quint replay: seed=%s traces=%d steps=%d", opts.Seed, opts.Traces, opts.Steps)
	traces := modelreplay.Quint(t).Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
	}
	covered := map[string]int{}
	steps, left := 0, 0
	for _, trace := range traces {
		var done []string
		if !t.Run(trace.Name, func(t *testing.T) {
			start := time.Now()
			done = replayTrace(t, db, trace)
			t.Logf("replayed %d of %d steps in %s", len(done), len(trace.States)-1, time.Since(start).Round(time.Millisecond))
		}) {
			return
		}
		for _, a := range done {
			covered[a]++
		}
		steps += len(done)
		if len(done) < len(trace.States)-1 {
			left++
		}
	}
	t.Logf("replayed %d steps; %d traces left the model's coverage; actions: %v", steps, left, covered)
	for _, a := range modelActions {
		if covered[a] == 0 {
			t.Errorf("no replayed run took %s: raise the traces or steps", a)
		}
	}
}

// modelActions is every action of the model's step.
var modelActions = []string{
	"clientSend", "gwCommit", "gwAck", "gwCancel", "gwCrash",
	"acquire", "markMayHaveRun", "startTurn", "reply", "applyCancel", "compact", "sendRun", "sendKill",
	"pause", "driverFenced", "driverCrash", "expireOrphan",
	"exRun", "exStart", "exReconcile", "exKill", "procExit", "exCollect", "exCrash", "machineLost",
	"resendReconcile", "toolwrapStart", "toolwrapDie",
}
