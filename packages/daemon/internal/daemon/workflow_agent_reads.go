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

const noTotalsLine = "workflow: a read of an agent's calls gave no totals"

const totalsReplyBound = 250 * time.Millisecond

var errTotalsReplyBound = errors.New("the read of an agent's calls had no answer within its reply bound")

func replyBoundCuts(v supervise.ClaimView, pods runtime.PodEndIntent) bool {
	if v.State != supervise.StateWorking || v.Stopping || len(v.OwedStops) > 0 || v.PodReplacement.Operation != "" ||
		v.ProcessGone || v.ProcessEnded.Generation == v.Generation {
		return false
	}
	return pods == nil || v.Locator == nil || v.Locator.Sandbox == nil || !pods.MeansToEndPod(v.Locator.Sandbox.PodUID)
}

func (w *workflowRuntime) readTotals(ctx context.Context, agents []claim.Token) (workflow.FactReads, workflow.FactPendingFinals) {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil, nil
	}
	sup := r.supervisor
	clock := w.readClock()
	started := clock.Now()
	pods, _ := sup.deps.Runtime.(runtime.PodEndIntent)
	type launchRead struct {
		token      claim.Token
		generation uint64
		machine    *supervise.Machine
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
		launches = append(launches, &launchRead{token: agent, generation: view.Generation, machine: machine, conn: conn})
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
				stopWait := func() {}
				launch.totals, launch.err = launch.conn.ModelTotals(bounded, func() context.Context {
					reply, cancelReply := context.WithCancelCause(bounded)
					replyBound := clock.AfterFunc(totalsReplyBound, func() {
						if replyBoundCuts(launch.machine.View(), pods) {
							cancelReply(errTotalsReplyBound)
						}
					})
					stopWait = func() {
						replyBound.Stop()
						cancelReply(nil)
					}
					return reply
				})
				stopWait()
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
	case errors.Is(err, errTotalsReplyBound):
		return "no answer within the reply bound"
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
