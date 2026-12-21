package driver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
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

// modelResult is a model call's end: the seq of each attempt it recorded, in order.
type modelResult struct {
	run  *modelRun
	seqs []int64
	out  modelcall.Outcome
	err  error
}

// callModel starts the model call of a turn's step. Each attempt is written as a model_reply,
// fenced, before the next route is tried; an attempt a cancel request stopped is not written.
func (s *session) callModel(e core.CallModel) error {
	if !s.stillCalling(e) {
		return nil
	}
	if s.setupErr != nil {
		return s.failReply(e, s.setupErr)
	}
	firstRoute := s.routes[0]
	var first modelcall.Request
	var current event.WindowHead
	firstSeq := int64(-1)
	buildFirst := func() (modelcall.Request, error) {
		if firstSeq == s.fed {
			return first, nil
		}
		current = reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.allowed))
		req, err := reqctx.Build(current, s.window, s.target(firstRoute))
		if err == nil {
			first, firstSeq = req, s.fed
		}
		return req, err
	}
	var estimated int
	estimatedSeq := int64(-1)
	estimateFirst := func() (int, error) {
		if estimatedSeq == s.fed {
			return estimated, nil
		}
		size, err := s.requestTokens(buildFirst)
		if err == nil {
			estimated, estimatedSeq = size, s.fed
		}
		return size, err
	}
	if _, err := buildFirst(); err != nil {
		return s.failReply(e, fmt.Errorf("build the request: %w", err))
	}
	if err := s.compactIfFull(estimateFirst); err != nil {
		return err
	}
	if !s.stillCalling(e) {
		// The compaction stopped the turn: it failed, or its spend reached the cost limit, whose
		// cancel_applied is not written yet. No model call is made after the core read either.
		return nil
	}
	// Every route's request is built from the window as it stands now, so the one request_seq
	// recorded on each attempt names what each was sent.
	window, requestSeq := s.window, s.fed
	sid, turn, step := s.id, int(e.Turn), int(e.Step)
	live := s.d.live
	finishRequest := func(req modelcall.Request) modelcall.Request {
		req.Time, req.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
		req.OnText = func(text string) error {
			live.Delta(sid, turn, step, false, text)
			return nil
		}
		req.OnWait = func(until time.Time) {
			live.Wait(sid, turn, until, "the provider's rate limit")
		}
		return req
	}
	firstReq, err := buildFirst()
	if err != nil {
		return s.failReply(e, fmt.Errorf("build the request: %w", err))
	}
	size, err := estimateFirst()
	if err != nil {
		return err
	}
	firstReq = finishRequest(firstReq)
	ctx, cancel := context.WithCancel(s.ctx())
	run := &modelRun{turn: e.Turn, step: e.Step, cancel: cancel}
	s.model = run
	client := s.client()
	// A route whose known context window cannot hold the request is skipped with no call.
	routes, done := s.routes, s.modelDone
	go func() {
		request := func(route modelcall.Route) (modelcall.Request, error) {
			if route.Route == firstRoute.Route {
				return firstReq, nil
			}
			req, err := reqctx.Build(current, window, s.target(route))
			if err != nil {
				return modelcall.Request{}, err
			}
			return finishRequest(req), nil
		}
		defer cancel()
		var written []int64
		out, err := client.Call(ctx, routes, size, request, func(a modelcall.Attempt) error {
			if ctx.Err() != nil {
				return nil
			}
			a.Result.Step.Blocks = sessionCallIDs(a.Result.Step.Blocks, e.Turn, e.Step)
			ev, err := modelcall.ReplyEvent(turn, step, requestSeq, a)
			if err != nil {
				return err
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
		done <- modelResult{run: run, seqs: written, out: out, err: err}
	}()
	return nil
}

func (s *session) target(route modelcall.Route) reqctx.Target {
	return reqctx.Target{
		Provider: route.Provider, API: route.Model.Endpoint.Kind, Model: route.Model.ID, Vision: route.Entry.Vision,
	}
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
	if r.err != nil {
		return r.err
	}
	e := core.CallModel{Turn: r.run.turn, Step: r.run.step}
	failed := r.out.Answer == nil && !r.run.cancelled.Load() && s.ctx().Err() == nil
	if failed && len(r.seqs) == 0 {
		return s.failReply(e, errors.New("the model call recorded no attempt"))
	}
	retry := failed && tooLarge(r.out) && s.retried != e
	if failed && !retry {
		s.terminal[r.seqs[len(r.seqs)-1]] = faultOf(r.out.Code)
	}
	if err := s.catchUp(); err != nil {
		return err
	}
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

// tooLarge says whether a route of a call was too small for the request: the context window cut
// it, or the route was skipped for its known window.
func tooLarge(out modelcall.Outcome) bool {
	for _, a := range out.Attempts {
		if a.Code == event.CodeContextOverflow {
			return true
		}
	}
	return false
}

// failReply records a model call that could not be made, as a failed attempt that ends its turn
// with provider_error.
func (s *session) failReply(e core.CallModel, cause error) error {
	a := modelcall.Attempt{Err: cause, Code: event.CodeProviderError}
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
	s.terminal[seq] = core.FaultProviderError
	return s.catchUp()
}

func (s *session) client() modelcall.Client {
	return modelcall.Client{Model: s.d.cfg.Model, Tracer: s.d.cfg.Tracer,
		Session: modelcall.Session{ID: s.id, Root: s.head.Spec.Root, Agent: s.head.Spec.Agent}}
}

// compactIfFull tells Step the context is full when the next request would pass the compaction
// size, and carries out the compaction it asks for before the request is sent.
func (s *session) compactIfFull(estimate func() (int, error)) error {
	at := s.compactAt()
	if at <= 0 || s.state.Compacting {
		return nil
	}
	size, err := estimate()
	if err != nil {
		return err
	}
	if size <= at {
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

// compact writes the checkpoint Step asked for: the items that open the next window, by the
// methods of the definition's compaction order for the request in turn until one produces them;
// the core's state and the facts as of CoversTo, so a resume from it reports the same sums; the
// head of the next window; what the method spent; and each method that fell through, with why and
// what it spent. When none does, it writes one compaction_failed, which tells Step, and so ends a
// running turn with context_overflow.
func (s *session) compact(e core.Compact) error {
	order := s.def.CompactionOrder(event.Method(e.Method))
	attempts := []event.Attempt{}
	var spent event.Usage
	for _, method := range order {
		items, usage, err := s.windowItems(method, e.CoversTo)
		spent = addUsage(spent, usage)
		if err != nil {
			if s.isLost(err) {
				return err
			}
			s.d.cfg.Logger.Warn("driver: compaction method fell through", "session", s.id, "method", method, "error", err)
			attempts = append(attempts, event.Attempt{Method: method, Reason: err.Error(), Usage: &usage})
			continue
		}
		state, f := s.at(e.CoversTo)
		ev, err := reqctx.Checkpoint(method, e.CoversTo, items, core.EncodeState(state), s.newWindowHead())
		if err != nil {
			return err
		}
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			return err
		}
		cp.Attempts, cp.Usage, cp.Totals = attempts, &usage, f.totals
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

// windowItems runs one compaction method, and answers what its model calls spent.
func (s *session) windowItems(method event.Method, coversTo int64) ([]event.Item, event.Usage, error) {
	switch method {
	case event.MethodShake:
		items, err := reqctx.Shake(s.window, coversTo, reqctx.ShakeOptions{MinBytes: s.d.cfg.ShakeMinBytes})
		return items, event.Usage{}, err
	case event.MethodSoft:
		var spent event.Usage
		items, err := reqctx.Soft(s.ctx(), s.window, coversTo, func(ctx context.Context, req modelcall.Request) (string, error) {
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
	req.Time, req.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
	out, err := s.client().Call(ctx, s.routes, 0, func(modelcall.Route) (modelcall.Request, error) { return req, nil }, nil)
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
	var b strings.Builder
	for _, block := range out.Answer.Result.Step.Blocks {
		if block.Kind == agentloop.TextBlock {
			b.WriteString(block.Text)
		}
	}
	return b.String(), spent, nil
}
