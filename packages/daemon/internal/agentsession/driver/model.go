package driver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

type modelRun struct {
	turn, step int64
	cancel     context.CancelFunc
	cancelled  atomic.Bool
}

func (m *modelRun) stop() {
	m.cancelled.Store(true)
	m.cancel()
}

type modelResult struct {
	run        *modelRun
	seqs       []int64
	pending    event.Event
	out        modelcall.Outcome
	err        error
	compaction *compaction
}

func (s *session) callModel(e core.CallModel) error {
	if !s.stillCalling(e) {
		return nil
	}
	if e.Step > int64(s.d.cfg.MaxModelSteps) {
		return s.failReply(e, event.CodeStepLimit, fmt.Errorf("the turn used its %d model steps", s.d.cfg.MaxModelSteps))
	}
	if s.setupErr != nil {
		return s.failReply(e, event.CodeProviderError, s.setupErr)
	}
	if err := s.repairRefusedHistory(); err != nil {
		return err
	}
	if err := s.compactIfFull(); err != nil {
		return err
	}
	if s.model != nil {
		s.queue = slices.Insert(s.queue, 0, core.Effect(e))
		return nil
	}
	if s.state.Compacting {
		if i := slices.IndexFunc(s.queue, func(eff core.Effect) bool { _, ok := eff.(core.Compact); return ok }); i >= 0 {
			s.queue = slices.Insert(s.queue, i+1, core.Effect(e))
			return nil
		}
	}
	if !s.stillCalling(e) {
		return nil
	}
	if s.setupErr != nil {
		return s.failReply(e, event.CodeProviderError, s.setupErr)
	}
	requestSeq := s.fed
	var current event.WindowHead
	if s.policyHead != nil {
		current = *s.policyHead
	} else {
		current = reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.base))
		current.WorkspaceAtOpen = s.workspace != nil
		current.WorkspaceTools = s.workspaceTools(s.base)
	}
	sid, turn, step := s.id, int(e.Turn), int(e.Step)
	live := s.d.live
	workspaceChanges := s.window.WorkspaceChanges
	configure := func(req modelcall.Request, route modelcall.Route) modelcall.Request {
		req.Time, req.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
		if route.Model.ToolChanges {
			req.ToolChanges = workspaceChanges(current, req)
		}
		req.OnText = func(text string) error {
			live.Delta(sid, turn, step, false, text)
			return nil
		}
		req.OnWait = func(until time.Time) {
			live.Wait(sid, turn, until, "the provider's rate limit")
		}
		return req
	}
	firstRoute := s.routes[0]
	firstReq, err := s.window.Build(current, reqctx.RouteTarget(firstRoute))
	if err != nil {
		return s.failReply(e, event.CodeProviderError, fmt.Errorf("build the request: %w", err))
	}
	window := s.window
	firstReq = configure(firstReq, firstRoute)
	ctx, cancel := context.WithCancel(s.ctx())
	run := &modelRun{turn: e.Turn, step: e.Step, cancel: cancel}
	s.model = run
	client := s.client()
	routes, done, size, lease := s.routes, s.modelDone, s.requestTokens(), s.lease
	go func() {
		var result modelResult
		result.run = run
		defer func() { done <- result }()
		defer catchSessionPanic(&result.err)
		request := func(route modelcall.Route) (modelcall.Request, error) {
			if route.Route == firstRoute.Route {
				if err := lease.mark(ctx); err != nil && ctx.Err() == nil {
					return firstReq, err
				}
				return firstReq, nil
			}
			req, err := window.Build(current, reqctx.RouteTarget(route))
			return configure(req, route), err
		}
		defer cancel()
		var written []int64
		var pending event.Event
		out, err := client.Call(ctx, routes, size, request, func(a modelcall.Attempt) error {
			if ctx.Err() != nil {
				if !run.cancelled.Load() || a.Result.AttemptUsage() == (agentloop.Usage{}) {
					return nil
				}
				a.Err, a.Code = ctx.Err(), event.CodeCancelled
			}
			a.Result.Step.Blocks = sessionCallIDs(a.Result.Step.Blocks, e.Turn, e.Step)
			ev, err := modelcall.ReplyEvent(turn, step, requestSeq, a)
			if err != nil {
				return err
			}
			if len(written) == 0 && a.Answered() && a.Code != event.CodeOutputLimit &&
				slices.ContainsFunc(a.Result.Step.Blocks, func(b agentloop.Block) bool { return b.Kind == agentloop.ToolCallBlock }) {
				pending = ev
				return nil
			}
			seq, err := s.commit(ev)
			if err != nil {
				return err
			}
			written = append(written, seq)
			if !a.Answered() && len(written) < len(routes) && a.Code != event.CodeContextOverflow && a.Code != event.CodeCancelled && a.HistoryRefusal == "" {
				live.AttemptFailed(sid, turn, step, fmt.Sprintf("%s failed (%s); the next model is tried", a.Route.Route, a.Code))
			}
			return nil
		})
		result.seqs, result.pending, result.out, result.err = written, pending, out, err
	}()
	return nil
}

func (s *session) stillCalling(e core.CallModel) bool {
	st := s.state
	return !st.Lost && !s.stopping && st.Phase == core.Running && st.Cancel == core.CancelNone &&
		st.Calling && st.Turn == e.Turn && st.Step == e.Step
}

func (s *session) repairRefusedHistory() error {
	if s.state.Compacting {
		return nil
	}
	var refusedSeq int64
	summaryRoutes := []modelcall.Route{}
	for _, route := range s.routes {
		refused := s.window.RefusedHistory(reqctx.RouteTarget(route))
		if refused.Seq == 0 {
			summaryRoutes = append(summaryRoutes, route)
		} else if !refused.RepairFailed {
			refusedSeq = max(refusedSeq, refused.Seq)
		}
	}
	if refusedSeq == 0 {
		return nil
	}
	for _, eff := range s.apply(core.ContextFull{}) {
		var err error
		switch e := eff.(type) {
		case core.Compact:
			err = s.compactWithOptions(e, compactionOptions{summaryRoutes: summaryRoutes,
				notice: event.HistoryRecoveryNotice, refusedReplySeq: refusedSeq})
		case core.CompactSkipped:
			err = s.write(event.KindCompactionFailed, event.CompactionFailed{Order: []event.Method{}, Attempts: []event.Attempt{},
				Reason: e.Reason, HistoryRefusalSeq: refusedSeq})
		default:
			err = s.do(eff)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *session) modelFinished(r modelResult) error {
	if r.compaction != nil {
		return s.compactFinished(r)
	}
	s.model = nil
	e := core.CallModel{Turn: r.run.turn, Step: r.run.step}
	var p *sessionPanic
	if errors.As(r.err, &p) {
		s.d.cfg.Logger.Error("driver: recovered a model worker panic", "session", s.id, "error", p, "stack", string(p.stack))
		if err := s.catchUp(); err != nil {
			return err
		}
		if r.run.cancelled.Load() || !s.stillCalling(e) {
			return nil
		}
		return s.failReply(e, event.CodeProviderError, fmt.Errorf("internal error in the model call (%w)", p))
	}
	if r.err != nil {
		if errors.Is(r.err, sessionlog.ErrStopping) {
			return s.chargeStoppedAttempt(e, r.out)
		}
		if errors.Is(r.err, sessionlog.ErrAttemptConflict) {
			return s.readAttemptWinner(e, r.out)
		}
		if errors.Is(r.err, context.Canceled) && r.run.cancelled.Load() {
			head, err := s.log().Head(s.ctx(), s.id)
			if err != nil {
				return err
			}
			if len(head.StopPending) != 0 || len(head.HeldBy) != 0 {
				return s.chargeStoppedAttempt(e, r.out)
			}
			return s.catchUp()
		}
		return r.err
	}
	if r.pending.Kind != "" {
		if err := s.commitReplyPlan(e, r.pending); err != nil {
			if errors.Is(err, sessionlog.ErrStopping) {
				return s.chargeStoppedAttempt(e, r.out)
			}
			if errors.Is(err, sessionlog.ErrAttemptConflict) {
				return s.readAttemptWinner(e, r.out)
			}
			return err
		}
	}
	failed := r.out.Answer == nil && !r.run.cancelled.Load() && s.ctx().Err() == nil
	if failed && len(r.seqs) == 0 && r.out.Code != event.CodeCostLimit {
		return s.failReply(e, event.CodeProviderError, errors.New("the model call recorded no attempt"))
	}
	retry := failed && r.out.Code == event.CodeContextOverflow && s.retried != e
	if failed && !retry && r.out.Code != event.CodeCostLimit {
		s.terminal[r.seqs[len(r.seqs)-1]] = faultOf(r.out.Code)
	}
	if err := s.catchUp(); err != nil {
		return err
	}
	s.stopAtCostLimit()
	if !retry || !s.stillCalling(e) {
		return nil
	}
	s.retried = e
	if !s.state.Compacting {
		for _, eff := range s.apply(core.ContextFull{}) {
			if err := s.do(eff); err != nil {
				return err
			}
		}
	}
	return s.callModel(e)
}

func (s *session) commitReplyPlan(e core.CallModel, reply event.Event) error {
	r, err := event.Decode[event.ModelReply](reply.Body)
	if err != nil {
		return err
	}
	atLimit := s.d.cfg.CostLimit > 0 && s.facts.turn.Usage.CostUSD+r.Usage.CostUSD >= s.d.cfg.CostLimit
	if s.stillCalling(e) && r.RequestSeq == s.fed && !atLimit {
		for item := range unansweredCalls(r.Items) {
			id := core.CallID(item.CallID)
			if slices.ContainsFunc(s.state.Calls, func(c core.Call) bool { return c.ID == id }) {
				continue
			}
			plan := s.planItem(item, r.Turn)
			ev, err := event.New(event.KindToolPlanned, event.AuthorDriver, plan)
			if err != nil {
				return err
			}
			if _, err = s.commit(reply, ev); !errors.Is(err, sessionlog.ErrHeadMoved) {
				if err == nil {
					s.planned[id] = plan
				}
				return err
			}
			break
		}
	}
	_, err = s.commit(reply)
	return err
}

func (s *session) failReply(e core.CallModel, code event.TurnCode, cause error) error {
	a := modelcall.Attempt{Err: cause, Code: code}
	if len(s.routes) > 0 {
		a.Route = s.routes[0]
	}
	ev, err := modelcall.ReplyEvent(int(e.Turn), int(e.Step), s.fed, a)
	if err != nil {
		return err
	}
	seq, err := s.commit(ev)
	if err != nil {
		return err
	}
	s.terminal[seq] = faultOf(code)
	return s.catchUp()
}

func (s *session) client() modelcall.Client {
	log, sid, epoch := s.log(), s.id, s.lease.epoch
	c := modelcall.Client{Model: s.d.cfg.Model, Tracer: s.d.cfg.Tracer, RequirePrice: s.d.cfg.CostLimit > 0,
		Session: modelcall.Session{ID: sid, Root: s.head.Spec.Root, Agent: s.head.Spec.Agent},
		BeforeAttempt: func(ctx context.Context) error {
			head, err := log.Head(ctx, sid)
			if err != nil {
				return err
			}
			if head.Epoch != epoch {
				return sessionlog.ErrFenced
			}
			if len(head.StopPending) != 0 || len(head.HeldBy) != 0 {
				return sessionlog.ErrStopping
			}
			return nil
		}}
	if s.state.Phase == core.Running && s.state.Cancel == core.CancelNone {
		c.CostLimit, c.Spent = s.d.cfg.CostLimit, s.facts.turn.Usage.CostUSD
	}
	return c
}
