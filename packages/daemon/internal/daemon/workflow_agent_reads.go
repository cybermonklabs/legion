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
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stepAgent is the engine's read of the agent of a step where it writes the step's end, the one
// write of the record that names a session or a model (workflow.Config.StepAgent): the session the
// claim's machine published (supervise.Machine.View) and the model that answered last in that
// session (supervise.Machine.LastAnswer). It reaches the supervisor through the outbox attach
// stored, so a fact the boot applies before attach reads nothing, as does a claim this daemon does
// not supervise. It finds the machine without the supervisor's lock (supervisedMachine), since the
// engine reads here inside a fact's transaction, which holds the fact lock that a Create holding
// that lock waits on. Neither read of the machine waits on a decision in flight, so the engine's
// transaction may make them. The session is read on both sides of the model, and a model read while
// the session changed is left out, so the pair never names a model with a session it did not serve;
// the end is the record's one write of either, so that record then names no model.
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
		return workflow.StepAgent{}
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

// noTotalsLine is the message of the log line of a read of an agent's totals that gave none.
const noTotalsLine = "workflow: a read of an agent's calls gave no totals"

// readTotals is the engine's read, before a fact's transaction, of the totals of each live launch
// of agents (workflow.Config.ReadTotals). It reaches the supervisor through the outbox attach
// stored, so a fact the boot applies before attach reads nothing.
//
// A claim the daemon does not supervise, or whose machine records no process, is skipped. A launch
// with no connection fails at once. Every other launch is read on a goroutine of its own, and all
// of them share one context. The read's clock (totalsClock) ends that context at streamDrainBound,
// and the timer is stopped once every read has returned. So the whole fact waits at most that
// bound, however many agents it reads.
//
// A read answered by a launch other than the one the machine records is dropped. Each read that
// gives no totals writes one line at once, with its reason and how long it waited on the read's
// clock. Each answer is stamped with that clock's time. It answers the reads that gave totals.
func (w *workflowRuntime) readTotals(ctx context.Context, agents []claim.Token) workflow.FactReads {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil
	}
	clock := w.totalsClock
	if clock == nil {
		clock = supervise.RealClock{}
	}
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
	for _, agent := range agents {
		machine, ok := r.supervisor.supervisedMachine(agent)
		if !ok {
			continue
		}
		view := machine.View()
		if view.Locator == nil {
			continue
		}
		conn, ok := r.supervisor.deps.Conns.Conn(agent)
		if !ok {
			w.logNoTotals(agent, view.Generation, "no connection", clock.Now().Sub(started))
			continue
		}
		launches = append(launches, &launchRead{token: agent, generation: view.Generation, conn: conn})
	}
	reads := workflow.FactReads{}
	if len(launches) > 0 {
		bounded, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		bound := clock.AfterFunc(streamDrainBound, func() { cancel(errTotalsBound) })
		var read sync.WaitGroup
		for _, launch := range launches {
			read.Go(func() {
				launch.totals, launch.err = launch.conn.ModelTotals(bounded)
				launch.at = clock.Now()
			})
		}
		read.Wait()
		bound.Stop()
		for _, launch := range launches {
			switch {
			case launch.err != nil:
				w.logNoTotals(launch.token, launch.generation, totalsFailure(launch.err), launch.at.Sub(started))
			case launch.totals.Generation != launch.generation:
				w.logNoTotals(launch.token, launch.generation, "another launch answered", launch.at.Sub(started))
			default:
				reads[record.LaunchKey{Claim: launch.token, Generation: launch.generation}] = record.LaunchRead{Totals: launch.totals.Totals, At: launch.at}
			}
		}
	}
	if w.totalsRead != nil {
		w.totalsRead(agents, reads)
	}
	return reads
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
