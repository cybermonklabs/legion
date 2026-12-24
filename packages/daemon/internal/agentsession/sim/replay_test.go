package sim

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

	// run is the Run the executor is in between its fenced tool_started and its tool's start.
	run *heldRun
	// atCommit and atAck are the submits in flight by delivery: before their commit, and after it
	// before their answer.
	atCommit, atAck map[string][]<-chan submitted
	acked           map[string]bool
	starts          []start
	// orphans are the Runs whose executor died with their toolwrap holding the tool at its gate:
	// each Run stays blocked where it was, as a dead process's call never returns.
	orphans map[string]*heldRun
	// forgotten is each call the model has forgotten while a Run held the executor: the executor
	// deletes its record under the session's lock, which the Run holds until its tool's release.
	forgotten map[string]bool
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
	r.front = newFront(t, r.ctx, &gatewayLog{Log: db.log, gate: r.gw}, "sim-executor")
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
// the first step the harness disagrees on.
func replayTrace(t *testing.T, db *database, trace modelreplay.Trace) (done []string) {
	t.Helper()
	r := newReplayRun(t, db)
	var prev modelState
	for i, st := range trace.States {
		next, err := readModel(st.Vars)
		if err != nil {
			t.Fatalf("state %d (%s): %v", st.Index, st.Action, err)
		}
		if i == 0 {
			if st.Action != "init" {
				t.Fatalf("state 0 is %s, want init", st.Action)
			}
		} else if err := r.step(st, prev, next); err != nil {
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
			}
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("Load shows the started calls with no result %v, the model %v", got, want)
		}
		return nil
	case "markMayHaveRun", "settleUnreachable", "settleLostRun", "startTurn", "reply", "applyCancel", "compact":
		d, dr := driver()
		if st.Action == "settleUnreachable" {
			// The trace injects a route expiry or an unconfirmed stop at the driver
			// boundary. Replay its real fenced write without touching the executor.
			c := str(mustPick(st, "call"))
			switch cause := str(mustPick(st, "cause")); cause {
			case "registration_expired":
			case "stop_unconfirmed":
				if !slices.ContainsFunc(prev.Inbox, func(cmd command) bool {
					return cmd.Kind == "kill" && cmd.Call == c && cmd.Epoch == dr.Epoch && cmd.Driver == d
				}) {
					return fmt.Errorf("unconfirmed stop of %s without a queued Kill under epoch %d", c, dr.Epoch)
				}
			default:
				return fmt.Errorf("unknown executor failure %q", cause)
			}
			if len(added) != 1 || added[0].Kind != "tool_result" || added[0].Call != c || added[0].Status != "may_have_run" {
				return fmt.Errorf("executor failure for %s added %v, want one may_have_run result", c, added)
			}
		}
		if st.Action == "settleLostRun" {
			c := str(mustPick(st, "c"))
			// A command still in flight has not reached the executor. Obtain the real
			// reconciliation answer before committing the driver result.
			rec, err := r.m.current().Reconcile(r.ctx, executor.Reconcile{Session: r.sid, Epoch: dr.Epoch, Calls: []string{c}})
			if err != nil || !slices.Equal(rec.Missing, []string{c}) {
				return fmt.Errorf("reconcile lost Run %s under epoch %d: missing %v, %v", c, dr.Epoch, rec.Missing, err)
			}
			if len(added) != 1 || added[0].Kind != "tool_result" || added[0].Call != c || added[0].Status != "may_have_run" {
				return fmt.Errorf("lost Run %s added %v, want one may_have_run result", c, added)
			}
		}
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
		return nil
	case "pause", "expireOrphan":
		return r.db.expire(r.ctx, r.sid, prev.LeaseEpoch)
	case "driverFenced":
		_, dr := driver()
		if fenced, err := r.db.log.Renew(r.ctx, sessionlog.Held{Session: r.sid, Epoch: dr.Epoch}); err != nil || len(fenced) != 1 {
			return fmt.Errorf("a renewal of the lost epoch %d answered %v, %v, want it fenced", dr.Epoch, fenced, err)
		}
		return nil
	case "driverCrash":
		return nil
	case "exRun", "exRunCrash":
		cmd := readCommand(mustPick(st, "cmd"))
		done := make(chan error, 1)
		ex := r.m.current()
		go func() {
			done <- ex.Run(r.ctx, executor.Run{
				Session: r.sid, Call: cmd.Call, Epoch: cmd.Epoch, Name: "sim", Dir: r.m.work,
				Args: toolArgsJSON(cmd.Call), Env: map[string]string{"PATH": os.Getenv("PATH")},
			})
		}()
		// The Run either reaches its fenced write, with its starting record and toolwrap at the
		// gate, or is refused before: a stale epoch, or a call it has a record of.
		var runErr error
		ended := false
		if err := within(r.ctx, "the executor's Run of "+cmd.Call+" reaches its fenced write or ends", func() bool {
			if r.exg.count("write/"+cmd.Call) > 0 {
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
		if ended {
			if runErr == nil {
				return fmt.Errorf("Run of %s under epoch %d ended well without its fenced write", cmd.Call, cmd.Epoch)
			}
			if stale := cmd.Epoch < prev.Newest; stale != errors.Is(runErr, executor.ErrStale) {
				return fmt.Errorf("Run under epoch %d, the model's newest %d, answered %v", cmd.Epoch, prev.Newest, runErr)
			}
			return nil
		}
		if st.Action == "exRunCrash" {
			// The executor dies between its toolwrap's spawn and the fenced write: the Run stays
			// where it is, toolwrap holds the tool at its gate, and a new executor serves.
			r.orphan(&heldRun{call: cmd.Call, epoch: cmd.Epoch, done: done})
			return r.restartDropping(st)
		}
		r.exg.let("write/"+cmd.Call, nil)
		if err := within(r.ctx, "the executor's Run of "+cmd.Call+" commits its tool_started or ends", func() bool {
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
			return nil
		}
		if runErr == nil {
			return fmt.Errorf("Run of %s under epoch %d returned before its tool_started held", cmd.Call, cmd.Epoch)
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
		return within(r.ctx, "the tool of "+run.call+" writes its journal line", func() bool {
			got, err := r.tools.starts()
			return err == nil && len(got) >= want
		})
	case "exReconcile":
		cmd := readCommand(mustPick(st, "cmd"))
		rec, err := r.m.current().Reconcile(r.ctx, executor.Reconcile{Session: r.sid, Epoch: cmd.Epoch, Calls: cmd.Calls})
		if cmd.Epoch < prev.Newest {
			if !errors.Is(err, executor.ErrStale) {
				return fmt.Errorf("Reconcile under epoch %d after epoch %d answered %v, want ErrStale", cmd.Epoch, prev.Newest, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("Reconcile under epoch %d: %w", cmd.Epoch, err)
		}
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
		err := r.m.current().Kill(r.ctx, executor.Kill{Session: r.sid, Call: cmd.Call, Epoch: cmd.Epoch})
		if cmd.Epoch < prev.Newest {
			if !errors.Is(err, executor.ErrStale) {
				return fmt.Errorf("Kill under epoch %d after epoch %d answered %v, want ErrStale", cmd.Epoch, prev.Newest, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("Kill of %s under epoch %d: %w", cmd.Call, cmd.Epoch, err)
		}
		return nil
	case "procExit":
		c := str(mustPick(st, "c"))
		if err := r.tools.finish(c); err != nil {
			return err
		}
		return within(r.ctx, "the record of "+c+" says its tool exited", func() bool {
			rec := r.m.record(r.sid, c)
			return rec != nil && rec.State == toolwrap.StateExited
		})
	case "exCollect":
		c := str(mustPick(st, "c"))
		if err := r.waitHeld(r.exg, "result/"+c, 1); err != nil {
			return err
		}
		r.exg.let("result/"+c, nil)
		if err := r.waitLog(len(next.Log)); err != nil {
			return err
		}
		// The executor deletes the record only at the model's exForget.
		return r.waitHeld(r.exg, "forget/"+c, 1)
	case "exForget":
		c := str(mustPick(st, "c"))
		// A result the log already held, as a may_have_run, commits nothing: the executor's
		// append of its own passes both gates.
		if err := within(r.ctx, "the executor to collect "+c+" or wait to forget it", func() bool {
			return r.exg.count("result/"+c) > 0 || r.exg.count("forget/"+c) > 0
		}); err != nil {
			return err
		}
		r.exg.let("result/"+c, nil)
		if err := r.waitHeld(r.exg, "forget/"+c, 1); err != nil {
			return err
		}
		r.exg.let("forget/"+c, nil)
		if r.run != nil {
			if r.forgotten == nil {
				r.forgotten = map[string]bool{}
			}
			r.forgotten[c] = true
			return nil
		}
		return within(r.ctx, "the executor to delete the record of "+c, func() bool { return r.m.record(r.sid, c) == nil })
	case "exCrash", "machineLost":
		released := false
		if v, ok := pick(st.NondetPicks, "released"); ok {
			released = boolean(v)
		}
		switch {
		case r.run != nil && released && st.Action == "exCrash":
			// The executor dies after it wrote the go line: toolwrap releases the tool and
			// makes the record running whatever happens to the executor.
			run := r.run
			r.run = nil
			r.exg.let("started/"+run.call, nil)
			if err := <-run.done; err != nil {
				return fmt.Errorf("Run of %s: %w", run.call, err)
			}
			r.starts = append(r.starts, start{Call: run.call, Epoch: run.epoch})
			want := len(r.starts)
			if err := within(r.ctx, "the tool of "+run.call+" writes its journal line", func() bool {
				got, err := r.tools.starts()
				return err == nil && len(got) >= want
			}); err != nil {
				return err
			}
		case r.run != nil:
			// The executor dies before the go line: toolwrap holds the tool at its gate.
			r.orphan(r.run)
			r.run = nil
		}
		if st.Action == "exCrash" {
			return r.restartDropping(st)
		}
		r.m.lose()
		r.orphans = nil
		return nil
	case "toolwrapGateClosed":
		// The orphan toolwrap reads the end of its input, as when its executor's process died,
		// keeps the gate shut and records the call not_started.
		c := str(mustPick(st, "c"))
		delete(r.orphans, c)
		if err := os.WriteFile(filepath.Join(r.m.eof, c+".eof"), nil, 0o600); err != nil {
			return err
		}
		return within(r.ctx, "the orphan toolwrap of "+c+" to record it not_started", func() bool {
			rec := r.m.record(r.sid, c)
			return rec != nil && rec.State == toolwrap.StateExited && rec.Ended == toolwrap.EndedNotStarted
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
		if err := within(r.ctx, "the orphan toolwrap of "+c+" to die", func() bool { return !procAlive(rec.Supervisor) }); err != nil {
			return err
		}
		// The model's toolwrapDie is the restarted executor following the starting record: its
		// markLost records a call whose toolwrap died before the gate opened not_started.
		return within(r.ctx, "the executor to record "+c+" not_started", func() bool {
			now := r.m.record(r.sid, c)
			return now != nil && now.State == toolwrap.StateExited && now.Ended == toolwrap.EndedNotStarted
		})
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

// restartDropping restarts the executor after a crash. Each call of the step's dropped pick had a
// toolwrap that died while the executor was down, so its toolwrap is killed between the old
// executor's end and the new one's start, whose scan drops that starting record.
func (r *replayRun) restartDropping(st modelreplay.State) error {
	var dropped []string
	if v, ok := pick(st.NondetPicks, "dropped"); ok {
		dropped = strSet(v)
	}
	var fail error
	r.m.restartWith(func() {
		for _, c := range dropped {
			delete(r.orphans, c)
			rec := r.m.record(r.sid, c)
			if rec == nil || rec.Supervisor <= 0 {
				fail = fmt.Errorf("the model drops %s at the restart, but its record names no toolwrap: %+v", c, rec)
				continue
			}
			_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
			if rec.PGID > 0 {
				_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
			}
			if err := within(r.ctx, "the toolwrap of "+c+" to die", func() bool { return !procAlive(rec.Supervisor) }); err != nil {
				fail = err
			}
		}
	})
	return fail
}

// orphan keeps a Run whose executor died: it stays blocked at its gate, and its toolwrap holds the
// tool until it reads the end of its input or dies.
func (r *replayRun) orphan(run *heldRun) {
	if r.orphans == nil {
		r.orphans = map[string]*heldRun{}
	}
	r.orphans[run.call] = run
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

var errStepBound = fmt.Errorf("waited %s", stepBound)

// within waits until cond holds, the step bound passes, or the test context ends.
func within(ctx context.Context, what string, cond func() bool) error {
	ctx, cancel := context.WithTimeoutCause(ctx, stepBound, errStepBound)
	defer cancel()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for !cond() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", what, context.Cause(ctx))
		case <-poll.C:
		}
	}
	return nil
}

func (r *replayRun) waitHeld(g *gate, key string, n int) error {
	return within(r.ctx, fmt.Sprintf("%d calls to wait under %s", n, key), func() bool { return g.count(key) >= n })
}

func (r *replayRun) waitReached(g *gate, key string, n int) error {
	return within(r.ctx, fmt.Sprintf("%d calls to reach %s", n, key), func() bool { return g.reached(key) >= n })
}

func (r *replayRun) waitLog(n int) error {
	return within(r.ctx, fmt.Sprintf("the log to hold %d events", n), func() bool {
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
	// An executor result carries its Run's epoch for the record; the model's carries the epoch of
	// the call's tool_started, 0 for a call that never got one.
	started := map[string]bool{}
	for _, e := range got {
		if e.Kind == "tool_started" {
			started[e.Call] = true
		}
	}
	for i, e := range got {
		if e.Kind == "tool_result" && e.Author == "executor" && !started[e.Call] {
			got[i].Epoch = 0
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
	if got, err := r.m.newest(r.sid); err != nil || got != want.Newest {
		return fmt.Errorf("the executor's epoch file holds %d (%v), the model's newest %d", got, err, want.Newest)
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
	if !slices.Equal(tokens, calls) || !slices.Equal(r.starts, want.Starts) {
		return fmt.Errorf("tool starts: journal %v, Runs %v, model %v", tokens, r.starts, want.Starts)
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

// recordState is the executor's record of call as the model names it: a starting record counts
// while its Run holds the executor or its toolwrap lives, and is none once that toolwrap is gone.
func (r *replayRun) recordState(call, busy string) string {
	rec := r.m.record(r.sid, call)
	switch {
	case rec == nil, rec.State == toolwrap.StateExited && r.forgotten[call]:
		return "none"
	case rec.State == toolwrap.StateStarting && (call == busy || procAlive(rec.Supervisor)):
		return "starting"
	case rec.State == toolwrap.StateStarting:
		return "none"
	case rec.State == toolwrap.StateExited && rec.Ended == toolwrap.EndedNotStarted:
		return "not_started"
	case rec.State == toolwrap.StateRunning:
		return "running"
	case rec.State == toolwrap.StateExited && rec.Ended == toolwrap.EndedCancelled:
		return "cancelled"
	case rec.State == toolwrap.StateExited && rec.Ended == "" && rec.ExitCode != nil && *rec.ExitCode == 0:
		return "ok"
	}
	return fmt.Sprintf("%s(ended %q, exit %v)", rec.State, rec.Ended, rec.ExitCode)
}

// probe tries each write the model refuses in state s and holds that the log refuses it and keeps
// its events: a write under each epoch that is not the live lease's, an acquire of a live lease,
// every delivery again, a second result for each finished call from the executor and from the
// driver, and a tool_started for a call that started, finished, or belongs to a cancelled turn.
// A lone model reply and a doc revision are fenced by different statements, so probe both.
func (r *replayRun) probe(s modelState) error {
	before, err := r.db.events(r.ctx, r.sid)
	if err != nil {
		return err
	}
	note := mustEvent(r.t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: event.DocNotes, Text: "probe"})
	reply := mustEvent(r.t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "probe"})
	for e := int64(0); e <= s.LeaseEpoch+1; e++ {
		if e == s.LeaseEpoch && s.LeaseLive {
			continue
		}
		for _, w := range []event.Event{note, reply} {
			if _, err := r.db.log.Write(r.ctx, r.sid, e, w); !errors.Is(err, sessionlog.ErrFenced) {
				return fmt.Errorf("a %s under epoch %d (lease epoch %d, live %t) answered %v, want ErrFenced", w.Kind, e, s.LeaseEpoch, s.LeaseLive, err)
			}
		}
	}
	if s.LeaseLive {
		epoch, err := r.db.log.Acquire(r.ctx, r.sid, "probe")
		if !errors.Is(err, sessionlog.ErrHeld) {
			return fmt.Errorf("an acquire of the live lease of epoch %d answered epoch %d, %v; want ErrHeld", s.LeaseEpoch, epoch, err)
		}
		if now, _, err := r.db.lease(r.ctx, r.sid); err != nil || now != s.LeaseEpoch {
			return fmt.Errorf("a refused acquire moved the lease epoch from %d to %d (%v)", s.LeaseEpoch, now, err)
		}
	}
	for i, e := range s.Log {
		if e.Kind != "input" {
			continue
		}
		in := mustEvent(r.t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: e.Delivery, Source: event.SourceACP, Wake: true, Items: []event.Item{}})
		seq, dup, err := r.db.log.AppendInput(r.ctx, r.sid, simOwner, in, sessionlog.AppendOpts{})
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
			if s.LeaseLive {
				mark := mustEvent(r.t, event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: c, Status: event.StatusMayHaveRun,
					Result: event.CallToolResult{Content: []event.Content{{Type: "text", Text: "may have run"}}, IsError: true}})
				seqs, err := r.db.log.Write(r.ctx, r.sid, s.LeaseEpoch, mark)
				if err != nil || len(seqs) != 1 || seqs[0] != resultSeq {
					return fmt.Errorf("a driver's may_have_run for %s, which has a result, answered %v %v, want its first, seq %d", c, seqs, err, resultSeq)
				}
			}
		}
		if planned && (started || resultSeq > 0 || cancelled) && s.LeaseLive {
			// These starts have no registration by design: call-state refusals must take precedence.
			ts := mustEvent(r.t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: c, ExecutorID: "probe"})
			_, err := r.db.log.Write(r.ctx, r.sid, s.LeaseEpoch, ts)
			if !started && !cancelled && resultSeq > 0 && !errors.Is(err, sessionlog.ErrResultExists) {
				return fmt.Errorf("late tool_started for %s after its result at seq %d: %v, want ErrResultExists", c, resultSeq, err)
			}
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

var quintWitnessActions = []string{"exRunCrash", "resendReconcile", "toolwrapDie", "toolwrapGateClosed", "settleLostRun"}

// replayQuint checks the full action census, then replays this part's random
// traces and fixed witnesses. Every trace is assigned to exactly one part.
func replayQuint(t *testing.T, db *database, opts modelreplay.RunOptions) {
	t.Logf("Quint replay: seed=%s traces=%d steps=%d", opts.Seed, opts.Traces, opts.Steps)
	traces := quintTraces(t, opts)
	requireActionCensus(t, traces)
	part, stride := schedulePart(t, len(traces))
	covered := map[string]int{}
	steps := 0
	for i := part; i < len(traces); i += stride {
		trace := traces[i]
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
	}
	t.Logf("replayed %d steps; actions: %v", steps, covered)
}

func requireActionCensus(t *testing.T, traces []modelreplay.Trace) {
	t.Helper()
	actions := make(map[string]int, len(modelActions))
	for _, trace := range traces {
		for _, state := range trace.States[1:] {
			actions[state.Action]++
		}
	}
	var missing, unexpected []string
	for _, action := range modelActions {
		if actions[action] == 0 {
			missing = append(missing, action)
		}
	}
	for action := range actions {
		if !slices.Contains(modelActions, action) {
			unexpected = append(unexpected, action)
		}
	}
	slices.Sort(unexpected)
	if len(missing) != 0 || len(unexpected) != 0 {
		t.Fatalf("Quint replay action census: missing=%v unexpected=%v", missing, unexpected)
	}
	t.Logf("Quint replay action census: %d/%d actions %v", len(actions), len(modelActions), actions)
}

// quintTraces reads Bazel's shared sample or generates it for a native Go run.
func quintTraces(t *testing.T, opts modelreplay.RunOptions) []modelreplay.Trace {
	t.Helper()
	path := os.Getenv("LEGION_TEST_SIM_TRACES")
	if path == "" {
		modelreplay.Quint(t) // Check the pinned tools before calling the shared generator.
		root, err := modelreplay.RepoRoot()
		if err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(t.TempDir(), "quint-replay.tar")
		cmd := exec.CommandContext(t.Context(), "bash",
			"packages/daemon/internal/agentsession/sim/quint-replay-sample.sh", "quint", "jq", opts.Main, path)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generate Quint replay sample (set LEGION_TEST_SIM_TRACES to use a pre-generated archive): %v\n%s", err, out)
		}
	}
	return readQuintTraces(t, path, opts)
}

func readQuintTraces(t *testing.T, path string, opts modelreplay.RunOptions) []modelreplay.Trace {
	t.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := tar.NewReader(f)
	want := fmt.Sprintf("%s --main=%s --n-traces=%d --max-samples=%d --max-steps=%d --seed=%s",
		opts.Main, opts.Module, opts.Traces, opts.Samples, opts.Steps, opts.Seed)
	header, err := reader.Next()
	if err != nil {
		t.Fatalf("read Quint archive options.txt, want %q: %v", want, err)
	}
	if header.Name != "options.txt" {
		t.Fatalf("Quint archive starts with %q, want options.txt containing %q", header.Name, want)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read Quint archive options.txt: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != want {
		t.Fatalf("Quint archive options are %q, want %q", got, want)
	}
	count := opts.Traces + len(quintWitnessActions)
	part, stride := schedulePart(t, count)
	sorted := make([]string, 0, count)
	for i := range opts.Traces {
		sorted = append(sorted, fmt.Sprintf("trace_%d.itf.json", i))
	}
	witnesses := make(map[string]string, len(quintWitnessActions))
	for _, action := range quintWitnessActions {
		name := "witness_" + action + ".itf.json"
		sorted = append(sorted, name)
		witnesses[name] = action
	}
	slices.Sort(sorted)
	own := make(map[string]bool, count/stride+1)
	for i := part; i < count; i += stride {
		own[sorted[i]] = true
	}
	traces := make([]modelreplay.Trace, 0, count)
	names := make(map[string]bool, count)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, known := slices.BinarySearch(sorted, header.Name); !known || names[header.Name] {
			t.Fatalf("Quint archive has an unexpected or repeated trace %q", header.Name)
		}
		read := modelreplay.ReadITF
		if !own[header.Name] {
			read = readActions
		}
		trace, err := read(reader)
		if err != nil {
			t.Fatalf("read %s: %v", header.Name, err)
		}
		if action, witness := witnesses[header.Name]; witness {
			last := action
			if action == "settleLostRun" {
				last = "exRun"
				if !slices.ContainsFunc(trace.States, func(s modelreplay.State) bool { return s.Action == action }) {
					t.Fatalf("lost Run witness %q lacks its settlement", header.Name)
				}
			}
			if len(trace.States) < 2 || trace.States[len(trace.States)-1].Action != last {
				t.Fatalf("Quint replay witness %q does not end at action %s", header.Name, last)
			}
		}
		trace.Name = header.Name
		names[trace.Name] = true
		traces = append(traces, trace)
	}
	for _, name := range sorted {
		if !names[name] {
			t.Errorf("Quint archive is missing trace %q", name)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	slices.SortFunc(traces, func(a, b modelreplay.Trace) int { return strings.Compare(a.Name, b.Name) })
	return traces
}

// readActions reads only the action of each state of a trace that another part replays: the
// sample's action check needs no more, and decoding every trace whole costs a part more than
// replaying its own.
func readActions(r io.Reader) (modelreplay.Trace, error) {
	var wire struct {
		States []struct {
			Action string `json:"mbt::actionTaken"`
		} `json:"states"`
	}
	if err := json.NewDecoder(r).Decode(&wire); err != nil {
		return modelreplay.Trace{}, err
	}
	if len(wire.States) == 0 {
		return modelreplay.Trace{}, errors.New("ITF trace has no states")
	}
	trace := modelreplay.Trace{States: make([]modelreplay.State, len(wire.States))}
	for i, s := range wire.States {
		trace.States[i] = modelreplay.State{Index: i, Action: s.Action}
	}
	return trace, nil
}

// modelActions is every action of the model's step.
var modelActions = []string{
	"clientSend", "gwCommit", "gwAck", "gwCancel", "gwCrash",
	"acquire", "markMayHaveRun", "settleUnreachable", "settleLostRun", "startTurn", "reply", "applyCancel", "compact", "sendRun", "sendKill",
	"pause", "driverFenced", "driverCrash", "expireOrphan",
	"exRun", "exStart", "exReconcile", "exKill", "procExit", "exCollect", "exForget", "exCrash", "exRunCrash",
	"machineLost", "resendReconcile", "toolwrapGateClosed", "toolwrapDie",
}
