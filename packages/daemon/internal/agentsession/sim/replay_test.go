//go:build linux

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
	execcmd "github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

	run             *heldRun
	atCommit, atAck map[string][]<-chan submitted
	acked           map[string]bool
	starts          []start
	orphans         map[string]*heldRun
	forgotten       map[string]bool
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
	r.m = newMachine(t, &execLog{log: db.exec, gate: r.exg}, r.tools)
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
			r.endedByTime(st, err)
			t.Fatalf("state %d (%s %v): %v\nmodel log before: %v\nmodel log after:  %v", st.Index, st.Action, picksOf(st), err, prev.Log, next.Log)
		}
		r.endedByTime(st, nil)
		if u, answer, ok := r.answeredEarly(); ok {
			r.endedByTime(st, answer.err)
			t.Fatalf("state %d (%s %v): the client's submit of %s was answered before the model acknowledged it: result %+v, error %v",
				st.Index, st.Action, picksOf(st), u, answer.res, answer.err)
		}
		if err := r.compare(next); err != nil {
			r.endedByTime(st, err)
			t.Fatalf("state %d (%s %v): the harness's state is not the model's: %v", st.Index, st.Action, picksOf(st), err)
		}
		if err := r.probe(next); err != nil {
			r.endedByTime(st, err)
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

func checkEarlyRunError(action string, prev, next modelState, cmd command, got error) error {
	if got == nil {
		return fmt.Errorf("Run of %s under epoch %d ended well without its fenced write", cmd.Call, cmd.Epoch)
	}
	if action == "exRunCrash" || next.BusyCall == cmd.Call {
		return fmt.Errorf("Run of %s under epoch %d ended with %v before its fenced write", cmd.Call, cmd.Epoch, got)
	}
	stale := cmd.Epoch < prev.Newest
	if stale != errors.Is(got, execcmd.ErrStale) {
		return fmt.Errorf("Run under epoch %d, the model's newest %d, answered %v", cmd.Epoch, prev.Newest, got)
	}
	if stale {
		return nil
	}
	want := expectedEarlyRunRefusal(action, prev, cmd)
	classes := refusalClasses(got)
	if want == nil || len(classes) != 1 || classes[0] != want {
		return fmt.Errorf("Run of %s under epoch %d ended before its fenced write with %v, of refusal classes %v, model refusal %v",
			cmd.Call, cmd.Epoch, got, classes, want)
	}
	return nil
}

// The classes the log decides between before a Run's fenced write, in the order it decides them:
// the lease, then a pending stop, then the call's own record (`agentsession_reserve_tool_attempt`
// raises P1007, then P1006, then P1004, P1003). One refusal is one class.
var earlyRunRefusalClasses = []error{
	sessionlog.ErrFenced, sessionlog.ErrStopping, sessionlog.ErrResultExists,
	sessionlog.ErrStarted, sessionlog.ErrCancelled, sessionlog.ErrAttemptOpen,
}

// refusalClasses is every class the answer carries. An answer that carries two says which check
// refused no better than one that carries none: `refuseStart` joins its cause with the error of
// the record it then writes, and a join of ErrResultExists and ErrFenced matches `errors.Is` for
// either of them, so a Run refused for an existing result under an expired lease would read as
// the lease refusal the model expects. The caller requires exactly the one class the model names,
// by identity, since one class can wrap another: ErrStopping wraps ErrCancelled, so a stopping
// refusal is one class, ErrStopping, and never the cancellation it wraps.
func refusalClasses(got error) []error {
	var matched []error
	for _, class := range earlyRunRefusalClasses {
		if errors.Is(got, class) {
			matched = append(matched, class)
		}
	}
	found := []error{}
	for _, class := range matched {
		if !slices.ContainsFunc(matched, func(outer error) bool { return outer != class && errors.Is(outer, class) }) {
			found = append(found, class)
		}
	}
	return found
}

func expectedEarlyRunRefusal(action string, prev modelState, cmd command) error {
	if prev.Records[cmd.Call] != "none" {
		return nil
	}
	var plannedTurn int64
	var started, finished bool
	for _, e := range prev.Log {
		if e.Call != cmd.Call {
			continue
		}
		switch e.Kind {
		case "tool_planned":
			plannedTurn = e.Turn
		case "tool_started":
			started = true
		case "tool_result":
			finished = true
		}
	}
	if plannedTurn == 0 {
		return nil
	}
	cancelled := slices.ContainsFunc(prev.Log, func(e entry) bool {
		return e.Kind == "cancel_applied" && e.Turn == plannedTurn
	})
	if action != "exRun" && action != "exRunOpensOnly" {
		return nil
	}
	if !prev.LeaseLive || prev.LeaseEpoch != cmd.Epoch {
		return sessionlog.ErrFenced
	}
	if prev.StopPending {
		return sessionlog.ErrStopping
	}
	switch {
	case finished:
		return sessionlog.ErrResultExists
	case started:
		return sessionlog.ErrStarted
	case cancelled:
		return sessionlog.ErrCancelled
	case action == "exRunOpensOnly" && slices.ContainsFunc(prev.ReservedLaunch, func(t process) bool {
		return t.Call == cmd.Call && !slices.Contains(prev.ClosedLaunch, t)
	}):
		return sessionlog.ErrAttemptOpen
	default:
		return nil
	}
}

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
			rec, err := r.m.current().Reconcile(r.ctx, execcmd.Reconcile{Session: r.sid, Epoch: dr.Epoch, Calls: []string{c}})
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
			ev, err := driverEvent(e, slices.Concat(logged, evs))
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
	case "exRun", "exRunCrash", "exRunOpensOnly":
		cmd := readCommand(mustPick(st, "cmd"))
		done := make(chan error, 1)
		ex := r.m.current()
		go func() {
			done <- ex.Run(r.ctx, execcmd.Run{
				Session: r.sid, Call: cmd.Call, Epoch: cmd.Epoch, Name: "sim", Dir: r.m.work,
				Args: toolArgsJSON(cmd.Call), Env: map[string]string{"PATH": os.Getenv("PATH")},
			})
		}()
		var runErr error
		ended := false
		// A reservation refusal can run the result path before Run returns. Let it go if no
		// earlier collection is held, then compare the durable rows to the model.
		resultHeldBefore := r.exg.count("result/"+cmd.Call) + r.exg.count("forget/"+cmd.Call)
		if err := within(r.ctx, "the executor's Run of "+cmd.Call+" reaches its fenced write or ends", func() bool {
			if r.exg.count("write/"+cmd.Call) > 0 {
				return true
			}
			if resultHeldBefore == 0 {
				r.exg.let("result/"+cmd.Call, nil)
				r.exg.let("forget/"+cmd.Call, nil)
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
			return checkEarlyRunError(st.Action, prev, next, cmd, runErr)
		}
		if st.Action == "exRunCrash" {
			if err := r.orphan(&heldRun{call: cmd.Call, epoch: cmd.Epoch, done: done}); err != nil {
				return err
			}
			return r.restartDropping(st)
		}
		// The executor admitted the Run up to its fenced write. A Run the model refused must
		// never get this far: every refusal the model holds is answered before the write.
		if next.BusyCall != cmd.Call {
			return fmt.Errorf("the model refuses Run of %s under epoch %d for %v, but the executor reached its fenced write", cmd.Call, cmd.Epoch, modelRefusals(prev, cmd))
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
		// The model admitted the Run and commits its tool_started in this step, so the executor's
		// Run must hold its tool after that write. Ending here, with or without an error, is a
		// start the model has and the executor does not.
		if runErr == nil {
			return fmt.Errorf("Run of %s under epoch %d returned before its tool_started held", cmd.Call, cmd.Epoch)
		}
		return fmt.Errorf("the model admits Run of %s under epoch %d, but the executor ended it after its fenced write with %v", cmd.Call, cmd.Epoch, runErr)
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
		rec, err := r.m.current().Reconcile(r.ctx, execcmd.Reconcile{Session: r.sid, Epoch: cmd.Epoch, Calls: cmd.Calls})
		if cmd.Epoch < prev.Newest {
			if !errors.Is(err, execcmd.ErrStale) {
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
		err := r.m.current().Kill(r.ctx, execcmd.Kill{Session: r.sid, Call: cmd.Call, Epoch: cmd.Epoch})
		if cmd.Epoch < prev.Newest {
			if !errors.Is(err, execcmd.ErrStale) {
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
		return r.waitHeld(r.exg, "forget/"+c, 1)
	case "exForget":
		c := str(mustPick(st, "c"))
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
			if err := r.orphan(r.run); err != nil {
				return err
			}
			r.run = nil
		}
		if st.Action == "exCrash" {
			return r.restartDropping(st)
		}
		r.m.lose()
		for c := range r.orphans {
			r.forgetOrphan(c)
		}
		return nil
	case "toolwrapGateClosed":
		c := str(mustPick(st, "c"))
		r.forgetOrphan(c)
		if err := os.WriteFile(filepath.Join(r.m.eof, c+".eof"), nil, 0o600); err != nil {
			return err
		}
		return within(r.ctx, "the orphan toolwrap of "+c+" to record it not_started", func() bool {
			rec := r.m.record(r.sid, c)
			return rec != nil && rec.State == toolwrap.StateExited && rec.Ended == toolwrap.EndedNotStarted
		})
	case "toolwrapDie":
		c := str(mustPick(st, "c"))
		r.forgetOrphan(c)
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

func (r *replayRun) restartDropping(st modelreplay.State) error {
	var dropped []string
	if v, ok := pick(st.NondetPicks, "dropped"); ok {
		dropped = strSet(v)
	}
	var fail error
	r.m.restartWith(func() {
		for _, c := range dropped {
			r.forgetOrphan(c)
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
				continue
			}
			// The model's drop loses the call's record with its toolwrap, so the restarted
			// executor holds no proof that the gate stayed shut, and the call's end is the
			// driver's to reconcile. The kept attempt stays: it names the attempt, not its end.
			if err := os.Remove(filepath.Join(r.m.dir, r.sid.String(), c+".json")); err != nil {
				fail = fmt.Errorf("drop the record of %s: %w", c, err)
			}
		}
	})
	return fail
}

// orphan keeps run as a toolwrap held at its gate across the crash that follows. The crash closes
// the executor's end of the gate, and the model's toolwrap reads that end only at its
// toolwrapGateClosed, so the simulated toolwrap is marked to wait for that step's ".eof".
func (r *replayRun) orphan(run *heldRun) error {
	if r.orphans == nil {
		r.orphans = map[string]*heldRun{}
	}
	r.orphans[run.call] = run
	if err := os.WriteFile(filepath.Join(r.m.eof, run.call+".held"), nil, 0o600); err != nil {
		return fmt.Errorf("mark the toolwrap of %s held across the crash: %w", run.call, err)
	}
	return nil
}

// forgetOrphan ends the replay's hold on c's toolwrap, once the model has ended that toolwrap, so
// a later toolwrap of the call reads its gate as a live one does.
func (r *replayRun) forgetOrphan(c string) {
	delete(r.orphans, c)
	_ = os.Remove(filepath.Join(r.m.eof, c+".held"))
}

func (r *replayRun) endedByTime(st modelreplay.State, atHand error) {
	r.t.Helper()
	if r.ctx.Err() == nil {
		return
	}
	r.t.Fatalf("state %d (%s %v): the replay ran out of time at testwait's deadline (%v); the error at hand: %v",
		st.Index, st.Action, picksOf(st), context.Cause(r.ctx), atHand)
}

func (r *replayRun) answeredEarly() (string, submitted, bool) {
	for _, chs := range []map[string][]<-chan submitted{r.atCommit, r.atAck} {
		for u, list := range chs {
			for _, ch := range list {
				if len(ch) > 0 {
					return u, <-ch, true
				}
			}
		}
	}
	return "", submitted{}, false
}

const stepBound = 20 * time.Second

var errStepBound = fmt.Errorf("waited %s", stepBound)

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

// waitLog waits until the log holds every row the model expects, including the reaper reservation.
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
		if len(evs) == 0 || evs[len(evs)-1].Seq <= 0 {
			return event.Event{}, errors.New("model reply requires a committed log head")
		}
		body = event.ModelReply{Turn: int(e.Turn), Step: step, RequestSeq: evs[len(evs)-1].Seq, Provider: "sim", API: "sim", Model: "sim", Finish: "stop"}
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

func turnInputs(evs []event.Event, turn int64) ([]int64, error) {
	waiting, current := []int64{}, []int64{}
	started := false
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindInput:
			waiting = append(waiting, ev.Seq)
		case event.KindTurnStarted:
			b, err := event.Decode[event.TurnStarted](ev.Body)
			if err != nil {
				return nil, err
			}
			waiting = slices.DeleteFunc(waiting, func(seq int64) bool { return slices.Contains(b.InputSeqs, seq) })
			if int64(b.Turn) == turn {
				started = true
				current = slices.Clone(b.InputSeqs)
			}
		case event.KindModelReply:
			b, err := event.Decode[event.ModelReply](ev.Body)
			if err != nil {
				return nil, err
			}
			n := 0
			for n < len(waiting) && waiting[n] <= b.RequestSeq {
				n++
			}
			if int64(b.Turn) == turn {
				current = append(current, waiting[:n]...)
			}
			waiting = waiting[n:]
		}
	}
	if started {
		return current, nil
	}
	return waiting, nil
}

func TestReplayRejectsWrongEarlyRunRefusal(t *testing.T) {
	cmd := command{Call: "c1", Epoch: 2}
	cancelled := modelState{
		LeaseLive: true, LeaseEpoch: 2, Records: map[string]string{"c1": "none"},
		Log: []entry{{Kind: "tool_planned", Call: "c1", Turn: 1}, {Kind: "cancel_applied", Turn: 1}},
	}
	finished := cancelled
	finished.Log = slices.Concat(cancelled.Log, []entry{{Kind: "tool_result", Call: "c1"}})
	expired := cancelled
	expired.LeaseLive = false
	stopping := cancelled
	stopping.StopPending = true
	open := cancelled
	open.Log = cancelled.Log[:1]
	open.ReservedLaunch = []process{{Call: "c1", Inc: 1, Generation: 1, Instance: 1}}
	planned := open
	planned.ReservedLaunch = nil
	plannedExpired := planned
	plannedExpired.LeaseLive = false
	plannedFinished := planned
	plannedFinished.Log = slices.Concat(planned.Log, []entry{{Kind: "tool_result", Call: "c1"}})
	plannedStopping := planned
	plannedStopping.StopPending = true
	for _, tc := range []struct {
		name, action string
		before       modelState
		busyCall     string
		got          error
		reject       bool
	}{
		{"cancelled Run", "exRun", cancelled, "", fmt.Errorf("reserve: %w", sessionlog.ErrCancelled), false},
		{"reaper opened before cancelled call", "exRunOpensOnly", cancelled, "", sessionlog.ErrCancelled, false},
		{"wrong class after cancellation", "exRun", cancelled, "", sessionlog.ErrFenced, true},
		{"wrong class after opening", "exRunOpensOnly", cancelled, "", sessionlog.ErrStarted, true},
		{"stopping wraps cancellation", "exRun", cancelled, "", sessionlog.ErrStopping, true},
		{"expired lease precedes cancellation", "exRun", expired, "", sessionlog.ErrFenced, false},
		{"cancellation cannot replace lease refusal", "exRun", expired, "", sessionlog.ErrCancelled, true},
		// A joined answer names two checks. The lease refusal the model expects is in it, so a
		// check that asks only `errors.Is(got, want)` takes the wrong primary refusal for the
		// right one; the row below it is the same lease refusal alone, which stays accepted.
		{"a result refusal joined to the lease refusal", "exRun", expired, "", errors.Join(sessionlog.ErrResultExists, sessionlog.ErrFenced), true},
		{"a stopping refusal joined to the lease refusal", "exRun", expired, "", errors.Join(sessionlog.ErrStopping, sessionlog.ErrFenced), true},
		{"the lease refusal alone, wrapped", "exRun", expired, "", fmt.Errorf("reserve: %w", sessionlog.ErrFenced), false},
		{"stopping precedes cancellation", "exRun", stopping, "", sessionlog.ErrStopping, false},
		{"existing result precedes cancellation", "exRunOpensOnly", finished, "", sessionlog.ErrResultExists, false},
		{"cancellation cannot replace result refusal", "exRunOpensOnly", finished, "", sessionlog.ErrCancelled, true},
		{"earlier open attempt after opening", "exRunOpensOnly", open, "", sessionlog.ErrAttemptOpen, false},
		{"uncancelled exRun before the barrier", "exRun", open, "", sessionlog.ErrAttemptOpen, true},
		{"uncancelled Run under an expired lease", "exRun", plannedExpired, "", fmt.Errorf("reserve: %w", sessionlog.ErrFenced), false},
		{"uncancelled Run with a result", "exRun", plannedFinished, "", sessionlog.ErrResultExists, false},
		{"uncancelled Run under a stop", "exRun", plannedStopping, "", sessionlog.ErrStopping, false},
		{"lease refusal cannot replace an uncancelled result refusal", "exRun", plannedFinished, "", sessionlog.ErrFenced, true},
		{"result refusal joined to an uncancelled lease refusal", "exRun", plannedExpired, "", errors.Join(sessionlog.ErrResultExists, sessionlog.ErrFenced), true},
		{"uncancelled Run the log has no reason to refuse", "exRun", planned, "", sessionlog.ErrFenced, true},
		{"admitted Run expected to reach the barrier", "exRun", cancelled, "c1", sessionlog.ErrCancelled, true},
		{"admitted crash expected to reach the barrier", "exRunCrash", cancelled, "", sessionlog.ErrCancelled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkEarlyRunError(tc.action, tc.before, modelState{BusyCall: tc.busyCall}, cmd, tc.got)
			if (err != nil) != tc.reject {
				t.Fatalf("early Run error %v: got %v, want rejection %t", tc.got, err, tc.reject)
			}
		})
	}
}

func TestReplayReplyConsumesOnlyInputsThroughItsRequest(t *testing.T) {
	input := func(id string) event.Event {
		return mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: id, Source: event.SourceACP, Wake: true, Items: []event.Item{}})
	}
	history := []event.Event{
		input("u2"),
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{1}}),
		input("u1"),
		mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodShake, CoversToSeq: 3}),
	}
	for i := range history {
		history[i].Seq = int64(i + 1)
	}
	reply, err := driverEvent(entry{Kind: "model_reply", Turn: 1}, history)
	if err != nil {
		t.Fatal(err)
	}
	body, err := event.Decode[event.ModelReply](reply.Body)
	if err != nil {
		t.Fatal(err)
	}
	if body.RequestSeq != 4 {
		t.Fatalf("request at %d, want checkpoint at 4", body.RequestSeq)
	}
	end, err := driverEvent(entry{Kind: "turn_ended", Turn: 1, Status: "done"}, slices.Concat(history, []event.Event{reply}))
	if err != nil {
		t.Fatal(err)
	}
	ended, err := event.Decode[event.TurnEnded](end.Body)
	if err != nil || !slices.Equal(ended.InputSeqs, []int64{1, 3}) {
		t.Fatalf("turn 1 ends with inputs %v, %v; want 1 and 3", ended.InputSeqs, err)
	}
	if _, err := driverEvent(entry{Kind: "model_reply", Turn: 1}, slices.Concat(history, []event.Event{end})); err == nil {
		t.Fatal("a reply after an unsequenced row of its own write took a request head")
	}
	atCut, err := driverEvent(entry{Kind: "model_reply", Turn: 1}, history[:3])
	if err != nil {
		t.Fatal(err)
	}
	joined, err := turnInputs(append(slices.Clone(history[:3]), atCut), 1)
	if err != nil || !slices.Equal(joined, []int64{1, 3}) {
		t.Fatalf("turn takes %v, %v; want inputs 1 and 3", joined, err)
	}
	for _, kind := range []string{"reaper", "call"} {
		ev := mustEvent(t, event.KindLaunchReserved, event.AuthorExecutor, event.LaunchReserved{LaunchKind: kind, Generation: 1})
		ev.Seq = int64(len(history) + 1)
		history = append(history, ev)
	}
	after, err := driverEvent(entry{Kind: "model_reply", Turn: 1}, history)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := event.Decode[event.ModelReply](after.Body)
	if err != nil || decoded.RequestSeq != 6 {
		t.Fatalf("reply after both launch reservations reads through %d, %v", decoded.RequestSeq, err)
	}
	history = history[:4]
	late := input("late")
	late.Seq, reply.Seq = 5, 6
	next, err := turnInputs(append(history, late, reply), 2)
	if err != nil || !slices.Equal(next, []int64{5}) {
		t.Fatalf("next turn takes %v, %v; want only input 5", next, err)
	}
}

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

func (r *replayRun) compare(want modelState) error {
	evs, err := r.db.events(r.ctx, r.sid)
	if err != nil {
		return err
	}
	// The projection maps the harness's rows to the model's:
	//   - turn_started takes the deliveries of its input_seqs;
	//   - model_reply takes every committed input up to its request_seq that no earlier
	//     turn_started or model_reply took;
	//   - a launch row's inc is its executor incarnation's place in creation order, its instance
	//     the cgroup's place in order of first appearance within that incarnation, and its epoch
	//     the Run's.
	got := make([]entry, 0, len(evs))
	delivery := map[int64]string{} // an input row's seq -> its delivery
	taken := map[int64]bool{}      // input rows a turn_started or model_reply already took
	var turnSeqs []int64
	instances := map[int64][]uint64{}
	takeUpTo := func(e *entry, upTo int64) {
		var seqs []int64
		for s := range delivery {
			if s <= upTo && !taken[s] {
				seqs = append(seqs, s)
			}
		}
		e.Taken = []string{}
		for _, s := range seqs {
			taken[s] = true
			turnSeqs = append(turnSeqs, s)
			e.Taken = append(e.Taken, delivery[s])
		}
		slices.Sort(e.Taken)
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			return fmt.Errorf("the log's seq %d follows %d", ev.Seq, i)
		}
		e, err := project(ev)
		if err != nil {
			return err
		}
		switch ev.Kind {
		case event.KindInput:
			delivery[ev.Seq] = e.Delivery
		case event.KindTurnStarted:
			b, err := event.Decode[event.TurnStarted](ev.Body)
			if err != nil {
				return err
			}
			e.Taken = []string{}
			turnSeqs = slices.Clone(b.InputSeqs)
			for _, s := range b.InputSeqs {
				d, ok := delivery[s]
				if !ok {
					return fmt.Errorf("turn_started at seq %d takes seq %d, which is no earlier input row", ev.Seq, s)
				}
				taken[s] = true
				e.Taken = append(e.Taken, d)
			}
			slices.Sort(e.Taken)
		case event.KindModelReply:
			b, err := event.Decode[event.ModelReply](ev.Body)
			if err != nil {
				return err
			}
			if b.RequestSeq != ev.Seq-1 {
				return fmt.Errorf("atomic replay reply at %d reads through %d", ev.Seq, b.RequestSeq)
			}
			takeUpTo(&e, b.RequestSeq)
		case event.KindTurnEnded:
			b, err := event.Decode[event.TurnEnded](ev.Body)
			if err != nil {
				return err
			}
			if b.Code == event.CodeDone && !slices.Equal(b.InputSeqs, turnSeqs) {
				return fmt.Errorf("turn %d ended with inputs %v, want %v", b.Turn, b.InputSeqs, turnSeqs)
			}
		case event.KindLaunchReserved:
			b, err := event.Decode[event.LaunchReserved](ev.Body)
			if err != nil {
				return err
			}
			e.Call, e.Generation = b.CallID, b.Generation
			e.Inc = r.m.incarnationIndex(b.Incarnation.Incarnation)
			if e.Inc == 0 {
				return fmt.Errorf("launch_reserved at seq %d names incarnation %s, which the machine never registered", ev.Seq, b.Incarnation.Incarnation)
			}
			if !slices.Contains(instances[e.Inc], b.CgroupID) {
				instances[e.Inc] = append(instances[e.Inc], b.CgroupID)
			}
			e.Instance = int64(slices.Index(instances[e.Inc], b.CgroupID) + 1)
		}
		got = append(got, e)
	}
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
	if !slices.EqualFunc(got, want.Log, func(a, b entry) bool { return a.String() == b.String() }) {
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

func procAlive(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(string(data), ')')
	return i >= 0 && i+2 < len(data) && data[i+2] != 'Z'
}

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

func (r *replayRun) probe(s modelState) error {
	before, err := r.db.events(r.ctx, r.sid)
	if err != nil {
		return err
	}
	if len(before) != len(s.Log) {
		return fmt.Errorf("the log holds %d rows, the model's %d", len(before), len(s.Log))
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
		if err != nil || !dup || seq != before[i].Seq {
			return fmt.Errorf("delivery %s again answered seq %d dup %t err %v, want seq %d dup", e.Delivery, seq, dup, err, before[i].Seq)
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
				resultSeq = before[i].Seq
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

// replayModule and replayStep name what quint-replay-sample.sh samples: the model's own
// `replayStep`, its state machine walked only by the components the replay has harness steps for,
// so a sampled trace holds no stop, reaper, launch-ticket or model-attempt action the replay cannot
// drive. This is the replay's population, not the model's
// full verification. The archive's options.txt must name both.
const (
	replayModule = modelModule
	replayStep   = "replayStep"
)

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

func quintTraces(t *testing.T, opts modelreplay.RunOptions) []modelreplay.Trace {
	t.Helper()
	path := os.Getenv("LEGION_TEST_SIM_TRACES")
	if path == "" {
		modelreplay.Quint(t)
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
	want := fmt.Sprintf("%s --main=%s --step=%s --n-traces=%d --max-samples=%d --max-steps=%d --seed=%s",
		opts.Main, replayModule, replayStep, opts.Traces, opts.Samples, opts.Steps, opts.Seed)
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
				// The late Run is exRun, or exRunOpensOnly when no generation is open to refuse it in.
				if n := len(trace.States); n > 0 && trace.States[n-1].Action == "exRunOpensOnly" {
					last = "exRunOpensOnly"
				} else {
					last = "exRun"
				}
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

var modelActions = []string{
	"clientSend", "gwCommit", "gwAck", "gwCancel", "gwCrash",
	"acquire", "markMayHaveRun", "settleUnreachable", "settleLostRun", "startTurn", "reply", "applyCancel", "compact", "sendRun", "sendKill",
	"pause", "driverFenced", "driverCrash", "expireOrphan",
	"exRun", "exRunOpensOnly", "exStart", "exReconcile", "exKill", "procExit", "exCollect", "exForget", "exCrash", "exRunCrash",
	"machineLost", "resendReconcile", "toolwrapGateClosed", "toolwrapDie",
}

// refusal is one reason the model's runAdmits refuses a Run, as the executor or the log answers
// it.
type refusal struct {
	name string
	is   func(error) bool
}

func (r refusal) String() string { return r.name }

// modelRefusals are the reasons runAdmits (protocol_executor.qnt) refuses cmd in prev that the
// replay can read from the model's state, each with the answer the executor or the log gives
// for it: the executor's own check of the call's record, then the reservation's checks of the
// lease, a pending stop, a cancelled turn, a start and a result (stop.up.sql). A stop that is
// pending answers ErrStopping, which wraps ErrCancelled, so a cancelled turn is matched only by
// an ErrCancelled that is not a stop's. The spawn rules are not here: a refusal by them fails
// the replay with the executor's answer, to be added when a trace reaches one.
func modelRefusals(prev modelState, cmd command) []refusal {
	c := cmd.Call
	var reasons []refusal
	add := func(name string, is func(error) bool) {
		reasons = append(reasons, refusal{name: name, is: is})
	}
	sentinel := func(want error) func(error) bool {
		return func(err error) bool { return errors.Is(err, want) }
	}
	if prev.Records[c] != "none" {
		add("the call has a record", sentinel(execcmd.ErrHasRecord))
	}
	if prev.LeaseEpoch != cmd.Epoch || !prev.LeaseLive {
		add("the lease is not live under the Run's epoch", sentinel(sessionlog.ErrFenced))
	}
	if prev.StopPending {
		add("a stop is pending", sentinel(sessionlog.ErrStopping))
	}
	if prev.Cancelled[c] {
		add("the call's turn is cancelled", func(err error) bool {
			return errors.Is(err, sessionlog.ErrCancelled) && !errors.Is(err, sessionlog.ErrStopping)
		})
	}
	started, finished := false, false
	for _, e := range prev.Log {
		if e.Call != c {
			continue
		}
		started = started || e.Kind == "tool_started"
		finished = finished || e.Kind == "tool_result"
	}
	if started {
		add("the call started", sentinel(sessionlog.ErrStarted))
	}
	if finished {
		add("the call has a result", sentinel(sessionlog.ErrResultExists))
	}
	return reasons
}
