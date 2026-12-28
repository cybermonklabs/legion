package driver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/modelcall"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/reqctx"
	core "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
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
	run  *modelRun
	seqs []int64
	out  modelcall.Outcome
	err  error
}

func (s *session) callModel(e core.CallModel) error {
	if !s.stillCalling(e) {
		return nil
	}
	if s.setupErr != nil {
		return s.failReply(e, s.setupErr)
	}
	if err := s.compactIfFull(); err != nil {
		return err
	}
	if !s.stillCalling(e) {
		return nil
	}
	requestSeq := s.fed
	var current event.WindowHead
	if s.window.Checkpoint == nil || s.window.Checkpoint.WindowHead == nil {
		current = reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.allowed))
	}
	sid, turn, step := s.id, int(e.Turn), int(e.Step)
	live := s.d.live
	configure := func(req modelcall.Request) modelcall.Request {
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
	firstRoute := s.routes[0]
	firstReq, err := s.window.Build(current, reqctx.Target{API: firstRoute.Model.Endpoint.Kind, Model: firstRoute.Model.ID})
	if err != nil {
		return s.failReply(e, fmt.Errorf("build the request: %w", err))
	}
	window := s.window
	firstReq = configure(firstReq)
	ctx, cancel := context.WithCancel(s.ctx())
	run := &modelRun{turn: e.Turn, step: e.Step, cancel: cancel}
	s.model = run
	client := s.client()
	routes, done, size := s.routes, s.modelDone, s.requestTokens()
	go func() {
		request := func(route modelcall.Route) (modelcall.Request, error) {
			if route.Route == firstRoute.Route {
				return firstReq, nil
			}
			req, err := window.Build(current, reqctx.Target{API: route.Model.Endpoint.Kind, Model: route.Model.ID})
			return configure(req), err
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

func (s *session) stillCalling(e core.CallModel) bool {
	st := s.state
	return !st.Lost && !s.stopping && st.Phase == core.Running && st.Cancel == core.CancelNone &&
		st.Calling && st.Turn == e.Turn && st.Step == e.Step
}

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

func tooLarge(out modelcall.Outcome) bool {
	for _, a := range out.Attempts {
		if a.Code == event.CodeContextOverflow {
			return true
		}
	}
	return false
}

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

func (s *session) compactAt() int {
	if s.d.cfg.CompactAt != CompactAtWindow {
		return s.d.cfg.CompactAt
	}
	if len(s.routes) == 0 {
		return 0
	}
	return int(float64(s.routes[0].Entry.ContextWindow) * windowShare)
}

func (s *session) compact(e core.Compact) error {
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
			output = min(output, max(1, window/8))
			if window <= output {
				return nil, spent, errors.New("no model window can fit a soft compaction request")
			}
		}
		input := max(0, window-output)
		items, err := reqctx.Soft(s.ctx(), s.window, coversTo, input, func(ctx context.Context, req modelcall.Request) (string, error) {
			req.OutputTokens = output
			summary, usage, err := s.summarize(ctx, req)
			spent = addUsage(spent, usage)
			return summary, err
		})
		return items, spent, err
	}
	return nil, event.Usage{}, fmt.Errorf("this release does not run the compaction method %q", method)
}

func (s *session) summarize(ctx context.Context, req modelcall.Request) (string, event.Usage, error) {
	if s.setupErr != nil {
		return "", event.Usage{}, s.setupErr
	}
	req.Time = s.d.cfg.ModelTime
	size := modelcall.RequestTokens(req, s.apiKind()) + req.OutputTokens
	out, err := s.client().Call(ctx, s.routes, size, func(modelcall.Route) (modelcall.Request, error) { return req, nil }, nil)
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
