package driver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// modelRun is a model call running beside the session's loop.
type modelRun struct {
	turn, step int64
	cancel     context.CancelFunc
	// cancelled is set when a cancel request stopped the call.
	cancelled atomic.Bool
}

func (m *modelRun) stop() {
	m.cancelled.Store(true)
	m.cancel()
}

// modelResult is a model call's end, its recorded attempt seqs and any reply left for the loop.
type modelResult struct {
	run     *modelRun
	seqs    []int64
	pending event.Event
	out     modelcall.Outcome
	err     error
}

// callModel starts the model call of a turn's step. Each attempt is written as a model_reply,
// fenced, before the next route is tried; an attempt a cancel request stopped is not written.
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
	if err := s.compactIfFull(); err != nil {
		return err
	}
	if !s.stillCalling(e) {
		// The compaction stopped the turn: it failed, or its spend reached the cost limit, whose
		// cancel_applied is not written yet. No model call is made after the core read either.
		return nil
	}
	if s.setupErr != nil {
		return s.failReply(e, event.CodeProviderError, s.setupErr)
	}
	// Every route's request is built from the window as it stands now, so the one request_seq
	// recorded on each attempt names what each was sent.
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
	firstReq, err := s.window.Build(current, reqctx.Target{API: firstRoute.Model.Endpoint.Kind, Model: firstRoute.Model.ID})
	if err != nil {
		return s.failReply(e, event.CodeProviderError, fmt.Errorf("build the request: %w", err))
	}
	// The active call owns projection builds until modelFinished.
	window := s.window
	firstReq = configure(firstReq, firstRoute)
	ctx, cancel := context.WithCancel(s.ctx())
	run := &modelRun{turn: e.Turn, step: e.Step, cancel: cancel}
	s.model = run
	client := s.client()
	// A route whose known context window cannot hold the request is skipped with no call.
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
			req, err := window.Build(current, reqctx.Target{API: route.Model.Endpoint.Kind, Model: route.Model.ID})
			return configure(req, route), err
		}
		defer cancel()
		var written []int64
		var pending event.Event
		out, err := client.Call(ctx, routes, size, request, func(a modelcall.Attempt) error {
			if ctx.Err() != nil {
				return nil
			}
			a.Result.Step.Blocks = sessionCallIDs(a.Result.Step.Blocks, e.Turn, e.Step)
			ev, err := modelcall.ReplyEvent(turn, step, requestSeq, a)
			if err != nil {
				return err
			}
			// The session loop owns the state needed to plan a tool. Failed attempts still
			// commit here before the client can try another route.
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
			if !a.Answered() && len(written) < len(routes) && a.Code != event.CodeContextOverflow {
				live.AttemptFailed(sid, turn, step, fmt.Sprintf("%s failed (%s); the next model is tried", a.Route.Route, a.Code))
			}
			return nil
		})
		result.seqs, result.pending, result.out, result.err = written, pending, out, err
	}()
	return nil
}

// stillCalling says whether the core still wants e: an event fed after it was queued, such as a
// cancel read in the same catch-up, or a failed compaction, may have stopped its turn.
func (s *session) stillCalling(e core.CallModel) bool {
	st := s.state
	return !st.Lost && !s.stopping && st.Phase == core.Running && st.Cancel == core.CancelNone &&
		st.Calling && st.Turn == e.Turn && st.Step == e.Step
}

// modelFinished takes a model call's end: a call no route answered ends its turn at its last
// recorded attempt, unless a cancel request stopped it. Then the log is fed again, from where it
// stopped when the call began. A call no route answered in which a route was too small for the
// request (cut by its context window, or skipped for a known window) is the size trigger's
// backstop instead: the session compacts and the step is called again, once; its attempts end
// nothing. When the step was already called again, its turn ends with its last attempt's code.
func (s *session) modelFinished(r modelResult) error {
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
		return r.err
	}
	if r.pending.Kind != "" {
		if err := s.commitReplyPlan(e, r.pending); err != nil {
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
	// A failed attempt the step retries is fed as no core event, so judge its spend here.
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

// commitReplyPlan attempts the two consecutive writes the loop would normally make. If the
// database head has moved, the reply commits alone and the loop reads the intervening events
// before it decides what to plan. The executor's fenced start is still a separate commit.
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

// failReply records a model call that could not be made and the reason it ends the turn.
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
	c := modelcall.Client{Model: s.d.cfg.Model, Tracer: s.d.cfg.Tracer,
		Session: modelcall.Session{ID: s.id, Root: s.head.Spec.Root, Agent: s.head.Spec.Agent}}
	// A pending cancellation runs ahead of queued work. After that stop is recorded, a
	// compaction can still answer the session's request, outside the stopped turn's budget.
	if s.state.Phase == core.Running && s.state.Cancel == core.CancelNone {
		c.CostLimit, c.Spent = s.d.cfg.CostLimit, s.facts.turn.Usage.CostUSD
	}
	return c
}

// compactIfFull tells Step the context is full when the next request would pass the compaction
// size, and carries out the compaction it asks for before the request is built.
func (s *session) compactIfFull() error {
	at := s.compactAt()
	if at <= 0 || s.state.Compacting || s.requestTokens() <= at {
		return nil
	}
	effects := s.apply(core.ContextFull{})
	for _, eff := range effects {
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return nil
}

// compactAt is the request size, in estimated tokens, above which the session compacts: the
// configured one, or by default windowShare of the context window of the model the first route
// calls; 0 when neither is known.
func (s *session) compactAt() int {
	if s.d.cfg.CompactAt != CompactAtWindow {
		return s.d.cfg.CompactAt
	}
	if len(s.routes) == 0 {
		return 0
	}
	return int(float64(s.routes[0].Entry.ContextWindow) * windowShare)
}

// compact tries each method in order until the next request fits the compaction threshold.
// If no method fits, keep the smallest usable checkpoint; only a failure of every method
// leaves the session without a checkpoint.
func (s *session) compact(e core.Compact) error {
	if err := s.lease.unmark(s.ctx()); err != nil {
		return err
	}
	order := s.def.CompactionOrder(event.Method(e.Method))
	attempts := []event.Attempt{}
	var spent event.Usage
	type candidate struct {
		method  event.Method
		items   []event.Item
		usage   event.Usage
		tokens  int
		attempt int
	}
	var best candidate
	var haveCheckpoint bool
	at := s.compactAt()
	if window := s.largestRouteWindow(); at <= 0 || (window > 0 && window < at) {
		at = window
	}
	head := s.newWindowHead()
	sizing := s.imageEstimate()
	base := windowHeadTokens(&head)
	// Metering after CoversTo describes the old request, not the new checkpoint.
	for _, ev := range s.window.Events {
		if ev.Seq > e.CoversTo {
			base += sizing.eventTokens(ev)
		}
	}
	for _, method := range order {
		items, usage, err := s.windowItems(method, e.CoversTo)
		spent = addUsage(spent, usage)
		if err != nil {
			if s.isLost(err) {
				return err
			}
			s.d.cfg.Logger.Warn("driver: compaction method fell through", "session", s.id, "method", method, "error", err)
			attempts = append(attempts, event.Attempt{Method: method, Reason: err.Error(), Usage: usage})
			continue
		}
		size := base + sizing.itemTokens(items)
		current := candidate{method, items, usage, size, len(attempts)}
		if at <= 0 || size <= at {
			best, haveCheckpoint = current, true
			break
		}
		if !haveCheckpoint || size < best.tokens {
			best, haveCheckpoint = current, true
		}
		attempts = append(attempts, event.Attempt{Method: method, Usage: usage,
			Reason: fmt.Sprintf("left the request at about %d tokens, above the compaction size %d", size, at)})
	}
	if haveCheckpoint {
		if best.attempt < len(attempts) {
			attempts = slices.Delete(attempts, best.attempt, best.attempt+1)
		}
		state, f := s.at(e.CoversTo)
		ev, err := reqctx.Checkpoint(best.method, e.CoversTo, best.items, core.EncodeState(state), head)
		if err != nil {
			return err
		}
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			return err
		}
		cp.Attempts, cp.Usage, cp.Totals = attempts, best.usage, f.totals
		cp.ChildEnd = f.childEnd
		if cp.Totals.ChangedFiles == nil {
			cp.Totals.ChangedFiles = []string{}
		}
		if f.turn.Turn > 0 {
			cp.Turn = &f.turn
		}
		if ev, err = event.New(event.KindCheckpoint, event.AuthorDriver, cp); err != nil {
			return err
		}
		return s.writeEvent(ev)
	}
	if order == nil {
		order = []event.Method{}
	}
	return s.write(event.KindCompactionFailed, event.CompactionFailed{Order: order, Attempts: attempts, Usage: spent,
		Reason: "no method of the order produced a checkpoint"})
}

func (s *session) largestRouteWindow() int {
	window := 0
	for _, route := range s.routes {
		window = max(window, route.Entry.ContextWindow)
	}
	return window
}

// windowItems runs one compaction method, and answers what its model calls spent.
func (s *session) windowItems(method event.Method, coversTo int64) ([]event.Item, event.Usage, error) {
	switch method {
	case event.MethodShake:
		items, err := reqctx.Shake(s.window, coversTo, reqctx.ShakeOptions{MinBytes: s.d.cfg.ShakeMinBytes})
		return items, event.Usage{}, err
	case event.MethodSoft:
		var spent event.Usage
		window := s.largestRouteWindow()
		output := s.d.cfg.OutputTokens
		if window > 0 {
			// The regular reply allowance can exceed a small route's whole context.
			output = min(output, max(1, window/8))
			if window <= output {
				return nil, spent, errors.New("no model window can fit a soft compaction request")
			}
		}
		input := max(0, window-output)
		items, err := reqctx.Soft(s.ctx(), s.window, coversTo, input, func(ctx context.Context, req modelcall.Request) (string, error) {
			req.OutputTokens = output
			req.MaxOutputTokens = output
			summary, usage, err := s.summarize(ctx, req)
			spent = addUsage(spent, usage)
			return summary, err
		})
		return items, spent, err
	}
	return nil, event.Usage{}, fmt.Errorf("this release does not run the compaction method %q", method)
}

// summarize asks the session's models for a soft compaction's summary, and answers what the
// attempts spent.
func (s *session) summarize(ctx context.Context, req modelcall.Request) (string, event.Usage, error) {
	if s.setupErr != nil {
		return "", event.Usage{}, s.setupErr
	}
	req.Time = s.d.cfg.ModelTime
	size := modelcall.RequestTokens(req, s.apiKind()) + req.OutputTokens
	out, err := s.client().Call(ctx, s.routes, size, func(modelcall.Route) (modelcall.Request, error) {
		if err := s.lease.mark(ctx); err != nil && ctx.Err() == nil {
			return req, err
		}
		return req, nil
	}, nil)
	var spent event.Usage
	for _, a := range out.Attempts {
		u := a.Result.Step.Usage
		spent = addUsage(spent, event.Usage{Input: u.Input, Output: u.Output, CacheWrite: u.CacheWrite, CacheRead: u.CacheRead,
			Reasoning: u.Reasoning, CostUSD: u.CostUSD, Metered: u.Metered})
	}
	if err != nil {
		return "", spent, err
	}
	if out.Answer == nil {
		return "", spent, fmt.Errorf("no model wrote the summary: %s", out.Code)
	}
	if out.Answer.Code == event.CodeOutputLimit {
		return "", spent, errors.New("the model cut the compaction summary at its output limit")
	}
	var b strings.Builder
	for _, block := range out.Answer.Result.Step.Blocks {
		if block.Kind == agentloop.TextBlock {
			b.WriteString(block.Text)
		}
	}
	return b.String(), spent, nil
}
