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

func storedClaimIn(ctx context.Context, tx pgx.Tx, claims *store.Store, project string, token claim.Token) (supervise.Claim, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	c, found, err := claims.ClaimOfProjectTx(ctx, sp, project, token)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	if err := sp.Commit(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return c, found, nil
}

func (w *workflowRuntime) finalWriteStarted(key record.LaunchKey) bool {
	r := w.outboxWake.Load()
	return r != nil && r.supervisor != nil && r.supervisor.finals.started(key)
}

const noTotalsLine = "workflow: a read of an agent's calls gave no totals"

func (w *workflowRuntime) openTotals(ctx context.Context) workflow.TotalsWindow {
	clock := w.readClock()
	var bounded context.Context
	var stop func()
	return workflow.TotalsWindow{
		Read: func(agents []claim.Token) (workflow.FactReads, workflow.FactPendingFinals) {
			return w.readTotalsWithin(clock, agents, func() context.Context {
				if bounded == nil {
					var cancel context.CancelCauseFunc
					bounded, cancel = context.WithCancelCause(ctx)
					bound := clock.AfterFunc(streamDrainBound, func() { cancel(errTotalsBound) })
					stop = func() {
						bound.Stop()
						cancel(nil)
					}
				}
				return bounded
			})
		},
		Close: func() {
			if stop != nil {
				stop()
			}
		},
		Err: func() error {
			if bounded != nil {
				return bounded.Err()
			}
			return ctx.Err()
		},
	}
}

func (w *workflowRuntime) readTotalsWithin(clock supervise.Clock, agents []claim.Token, bound func() context.Context) (workflow.FactReads, workflow.FactPendingFinals) {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil, nil
	}
	sup := r.supervisor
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
		bounded := bound()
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
			switch {
			case launch.err != nil:
				generation := launch.totals.Generation
				if generation == 0 {
					generation = launch.generation
				}
				reason := totalsFailure(launch.err)
				w.logNoTotals(launch.token, generation, reason, launch.at.Sub(started))
				if finalsFollow(launch.err) {
					key := record.LaunchKey{Claim: launch.token, Generation: generation}
					if !pending[key] {
						follow = append(follow, sup.finals.expect(key))
					}
					pending[key] = true
				} else if reason == "no connection" {
					gone = append(gone, launch.token)
				}
			default:
				key := record.LaunchKey{Claim: launch.token, Generation: launch.totals.Generation}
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

func (w *workflowRuntime) readClock() supervise.Clock {
	if w.totalsClock == nil {
		return supervise.RealClock{}
	}
	return w.totalsClock
}

func finalsFollow(err error) bool {
	var refused *stream.RefusedError
	return errors.As(err, &refused) && refused.Command == shimwire.TypeModelTotals && refused.Reason == shimwire.ModelTotalsExited
}

const finalsWaitLine = "workflow: a fact goes on before a launch's final totals were kept, so a step it ends may not know that launch's calls yet"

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

func (w *workflowRuntime) logNoTotals(agent claim.Token, generation uint64, reason string, waited time.Duration) {
	w.log.Info(noTotalsLine, "claim", string(agent), "generation", generation, "reason", reason, "waited", waited)
}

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

func (w *workflowRuntime) agentText(token claim.Token, field, text string) string {
	if text == "" || steprecord.AgentTextHolds(text) {
		return text
	}
	quoted, _ := redact.Bytes(text, 256)
	w.log.Warn("legion step record leaves out an agent's text outside its form", "claim", string(token), "field", field,
		"bytes", len(text), "text", strconv.Quote(quoted))
	return ""
}
