package daemon

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stepAgent is the engine's read of the agent of a step where it writes the step's end, the one
// write of the record that names a session or a model (workflow.Config.StepAgent): the session the
// claim's machine published (supervise.Machine.View) and the model that answered last in that
// session (supervise.Machine.LastAnswer). It reaches the supervisor through the outbox attach
// stored, so a fact the boot applies before attach reads nothing, as does a claim this daemon does
// not supervise. A retired claim whose machine the supervisor evicted is read from the store
// instead (storedStepAgent), so the end names what the held machine named. It finds the machine
// without the supervisor's lock (supervisedMachine), since the engine reads here inside a fact's
// transaction, which holds the fact lock that a Create holding that lock waits on. Neither read of
// the machine waits on a decision in flight, so the engine's transaction may make them. The session
// is read on both sides of the model, and a model read while the session changed is left out, so
// the pair never names a model with a session it did not serve; the end is the record's one write
// of either, so that record then names no model.
//
// Both come from the agent's own frames, so each is held here to the form Dispatch holds a step's
// agent text to (steprecord.AgentTextHolds), and one outside it is left out of the record rather
// than sent: Dispatch would refuse the whole record over it, and a space or a newline in it would
// shift the columns of `dispatch steps` or forge a line of it.
//
// The session is named only while the claim holds it: a claim the boot could not
// suspend can record another claim's session, or one no claim holds, and its step's record would
// show that session as the one at work, as the role-holder publication would (RoleHolders,
// which leaves it out). The check only reads. It asks the machine first (Machine.Admits: no lock,
// no store call), and where the machine has not seen the answer, as after a restart, it reads
// claim_sessions in the fact's own transaction (record.SessionHeld), one select under a
// savepoint on the connection that already holds the fact lock: no store write, and no wait on
// another connection while that lock is held, where the store's hold (HoldSessions) would write
// through the pool. A read that fails names no session, and the record's end then names none.
func (w *workflowRuntime) stepAgent(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return workflow.StepAgent{}
	}
	machine, ok := r.supervisor.supervisedMachine(token)
	if !ok {
		return w.storedStepAgent(ctx, tx, r, token)
	}
	view := machine.View()
	session := view.Session
	model := machine.LastAnswer().Model
	if machine.View().Session != session {
		model = ""
	}
	if session != "" && !machine.Admits(session, view.SessionFile) && !w.sessionHeld(ctx, tx, view.Claim) {
		session = ""
	}
	return workflow.StepAgent{Session: w.agentText(token, "session", session), Model: w.agentText(token, "model", model)}
}

// storedStepAgent is stepAgent's read of a claim whose machine the supervisor does not hold: the
// stored claim, read in the fact's transaction tx under a savepoint, as sessionHeld reads, so a
// read that fails names nothing and leaves the fact's transaction as it was. Only a retired claim
// is named, since the supervisor evicts only a retired claim's machine; any other claim it does not
// hold is one this daemon does not supervise, which reads nothing. The session is named on the
// held machine's check (sessionHeld, which a held machine asks only where it has not seen the
// answer), and the model is the one the machine kept with the claim's retirement
// (supervise.Claim.AnsweredModel), which the held machine named (LastAnswer). The engine always
// passes its fact's transaction; with none this reads nothing.
func (w *workflowRuntime) storedStepAgent(ctx context.Context, tx pgx.Tx, r *outbox, token claim.Token) workflow.StepAgent {
	if tx == nil || r.supervisor.store == nil {
		return workflow.StepAgent{}
	}
	c, found, err := storedClaimIn(ctx, tx, r.supervisor.store, r.project, token)
	if err != nil {
		w.log.Warn("legion step record names no agent: the read of its claim failed", "claim", string(token), "error", err)
		return workflow.StepAgent{}
	}
	if !found || c.State != supervise.StateRetired {
		return workflow.StepAgent{}
	}
	session := c.Session
	if session != "" && !w.sessionHeld(ctx, tx, c) {
		session = ""
	}
	return workflow.StepAgent{Session: w.agentText(token, "session", session), Model: w.agentText(token, "model", c.AnsweredModel)}
}

// storedClaimIn is token's stored claim of project, read in tx under a savepoint that is released
// on success and rolled back otherwise, so a failed read leaves tx usable.
func storedClaimIn(ctx context.Context, tx pgx.Tx, claims *store.Store, project string, token claim.Token) (supervise.Claim, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	defer sp.Rollback(ctx)
	c, found, err := claims.ClaimOfProjectTx(ctx, sp, project, token)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	if err := sp.Commit(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return c, found, nil
}

// noTotalsLine is the message of the log line of a read of an agent's totals that gave none.
const noTotalsLine = "workflow: a read of an agent's calls gave no totals"

// readTotals is the engine's read, before a fact's transaction, of the totals of each live launch
// of agents (workflow.Config.ReadTotals), and its wait for the writes of their final totals a
// step's end reads (supervisor.finals). It reaches the supervisor through the outbox attach stored,
// so a fact the boot applies before attach reads nothing.
//
// A claim the daemon does not supervise, or whose machine records no process, is skipped. A launch
// with no connection fails at once. Every other launch is read on a goroutine of its own, and all
// of them share one context, while the fact waits for each write of its agents' final totals
// already under way: a launch that ended before the fact. After the reads it waits for the write of
// each launch whose read the shim refused because its harness exited, which the shim sends next
// (shimwire.ModelTotalsExited), and, once the pump has taken every frame the stream read
// (stream.Listener.Pass), for each write of a launch whose connection was gone or closed under the
// read. Only the pump answers that mark, so before it runs (supervisor.pumping), as in the boot's
// replay of terminal facts, the fact asks for none. The read's clock (totalsClock) ends that one
// context at streamDrainBound, which bounds the reads and every wait, and the timer is stopped
// once the fact goes on. So the whole fact waits at most that bound, however many agents it reads.
//
// A read answered by a launch other than the one the machine records is dropped. Each read that
// gives no totals writes one line at once, with its reason and how long it waited on the read's
// clock, and so does each write of final totals the bound left under way (awaitKept). Each answer
// is stamped with that clock's time. It answers the reads that gave totals (FactReads), and marks
// in FactPendingFinals every launch whose final totals are still on the way: each write already
// under way, each read the shim refused because its harness exited, and each gone launch the pump
// passed. The step end awaits those marks.
func (w *workflowRuntime) readTotals(ctx context.Context, agents []claim.Token) (workflow.FactReads, workflow.FactPendingFinals) {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil, nil
	}
	sup := r.supervisor
	clock := w.readClock()
	started := clock.Now()
	type launchRead struct {
		token      claim.Token
		generation uint64
		conn       runtime.Conn
		totals     runtime.LaunchTotals
		err        error
		at         time.Time
	}
	var launches []*launchRead
	var gone []claim.Token
	for _, agent := range agents {
		machine, ok := sup.supervisedMachine(agent)
		if !ok {
			continue
		}
		view := machine.View()
		if view.Locator == nil {
			continue
		}
		conn, ok := sup.deps.Conns.Conn(agent)
		if !ok {
			w.logNoTotals(agent, view.Generation, "no connection", clock.Now().Sub(started))
			gone = append(gone, agent)
			continue
		}
		launches = append(launches, &launchRead{token: agent, generation: view.Generation, conn: conn})
	}
	under := sup.finals.underWay(agents)
	reads := workflow.FactReads{}
	var pending workflow.FactPendingFinals
	if len(launches) > 0 || len(gone) > 0 || len(under) > 0 {
		bounded, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		bound := clock.AfterFunc(streamDrainBound, func() { cancel(errTotalsBound) })
		defer bound.Stop()
		var read sync.WaitGroup
		for _, launch := range launches {
			read.Go(func() {
				launch.totals, launch.err = launch.conn.ModelTotals(bounded)
				launch.at = clock.Now()
			})
		}
		w.awaitKept(bounded, under, clock, started)
		read.Wait()
		var follow []keptWrite
		pending = workflow.FactPendingFinals{}
		for _, write := range under {
			pending[write.key] = true
		}
		for _, launch := range launches {
			key := record.LaunchKey{Claim: launch.token, Generation: launch.generation}
			switch {
			case launch.err != nil:
				reason := totalsFailure(launch.err)
				w.logNoTotals(launch.token, launch.generation, reason, launch.at.Sub(started))
				if finalsFollow(launch.err) {
					if !pending[key] {
						follow = append(follow, sup.finals.expect(key))
					}
					pending[key] = true
				} else if reason == "no connection" {
					gone = append(gone, launch.token)
				}
			case launch.totals.Generation != launch.generation:
				w.logNoTotals(launch.token, launch.generation, "another launch answered", launch.at.Sub(started))
			default:
				reads[key] = record.LaunchRead{Totals: launch.totals.Totals, At: launch.at}
			}
		}
		if len(gone) > 0 && sup.streamPassed != nil && sup.pumping.Load() {
			select {
			case <-sup.streamPassed():
			case <-bounded.Done():
			}
			for _, write := range sup.finals.underWay(gone) {
				if !pending[write.key] {
					follow = append(follow, write)
				}
				pending[write.key] = true
			}
		}
		if len(pending) == 0 {
			pending = nil
		}
		w.awaitKept(bounded, follow, clock, started)
	}
	if w.totalsRead != nil {
		w.totalsRead(agents, reads)
	}
	return reads, pending
}

// readClock is the clock of each read of an agent's totals and each wait for final totals:
// totalsClock, or the wall clock in a runtime a test builds by hand.
func (w *workflowRuntime) readClock() supervise.Clock {
	if w.totalsClock == nil {
		return supervise.RealClock{}
	}
	return w.totalsClock
}

// finalsFollow is whether err is a shim's refusal of a read because its harness exited, which the
// shim follows with the launch's final totals (shimwire.ModelTotalsExited).
func finalsFollow(err error) bool {
	var refused *stream.RefusedError
	return errors.As(err, &refused) && refused.Command == shimwire.TypeModelTotals && refused.Reason == shimwire.ModelTotalsExited
}

// finalsWaitLine is the message of the log line of a write of a launch's final totals that was
// still under way, or not yet begun, when a fact's bound ended its wait for it.
const finalsWaitLine = "workflow: a fact goes on before a launch's final totals were kept, so a step it ends may not know that launch's calls yet"

// awaitKept waits for each of writes to end, or for ctx: a fact's one bound (readTotals). Where
// ctx ends first it writes one line for each write still not ended, naming its
// claim and generation and how long the fact had waited on clock since started. With writes to
// wait for, it first runs the test's seam (finalsWaitBegan) with their claims.
func (w *workflowRuntime) awaitKept(ctx context.Context, writes []keptWrite, clock supervise.Clock, started time.Time) {
	if len(writes) == 0 {
		return
	}
	if w.finalsWaitBegan != nil {
		claims := make([]claim.Token, 0, len(writes))
		for _, write := range writes {
			claims = append(claims, write.key.Claim)
		}
		w.finalsWaitBegan(claims)
	}
	for i, write := range writes {
		select {
		case <-write.done:
		case <-ctx.Done():
			for _, left := range writes[i:] {
				select {
				case <-left.done:
				default:
					w.log.Warn(finalsWaitLine, "claim", string(left.key.Claim), "generation", left.key.Generation, "waited", clock.Now().Sub(started))
				}
			}
			return
		}
	}
}

// totalsFailure is the reason a read of a launch's totals that failed with err gave none. A shim
// whose hello did not offer them does not count. A refusal names its words. A read its bound or its
// fact's own context ended had no answer within the bound. That holds for a write the bound cut,
// whose error wraps stream.ErrClosed too (stream's connWriter). Any other closed connection is no
// connection. Any other failed answer is a refusal naming the error.
func totalsFailure(err error) string {
	var refused *stream.RefusedError
	switch {
	case errors.Is(err, stream.ErrNoModelTotals):
		return "the shim does not count"
	case errors.As(err, &refused):
		return "refused: " + refused.Reason
	case errors.Is(err, errTotalsBound), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "no answer within the bound"
	case errors.Is(err, stream.ErrClosed):
		return "no connection"
	}
	return "refused: " + err.Error()
}

// logNoTotals writes the line of a read of agent's launch at generation that gave no totals, for
// reason, after waited on the read's clock.
func (w *workflowRuntime) logNoTotals(agent claim.Token, generation uint64, reason string, waited time.Duration) {
	w.log.Info(noTotalsLine, "claim", string(agent), "generation", generation, "reason", reason, "waited", waited)
}

// sessionHeld is stepAgent's read of whether c holds the session it records, in the fact's
// transaction tx (record.SessionHeld); false for no transaction and for a read that failed, which
// is logged.
func (w *workflowRuntime) sessionHeld(ctx context.Context, tx pgx.Tx, c supervise.Claim) bool {
	if tx == nil {
		return false
	}
	held, err := record.SessionHeld(ctx, tx, c.Project, c.Token, c.Session, c.SessionFile)
	if err != nil {
		w.log.Warn("legion step record names no session: the read of whether its claim holds it failed", "claim", string(c.Token), "error", err)
	}
	return held
}

// agentText is text when it is in the form of a step's agent text (steprecord.AgentTextHolds), and
// "" when it is not, logged with its length and its first 256 bytes, quoted, so an operator can see
// what the record leaves out without the log carrying text of any length. The text comes from the
// agent's frames, so redact.Bytes reads it whole through the URL rule before the cut: a cut made
// first could end inside a URL's userinfo, before its "@", where the log's rule no longer finds it.
func (w *workflowRuntime) agentText(token claim.Token, field, text string) string {
	if text == "" || steprecord.AgentTextHolds(text) {
		return text
	}
	quoted, _ := redact.Bytes(text, 256)
	w.log.Warn("legion step record leaves out an agent's text outside its form", "claim", string(token), "field", field,
		"bytes", len(text), "text", strconv.Quote(quoted))
	return ""
}
