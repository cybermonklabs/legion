package driver

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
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
	if s.setupErr != nil {
		return s.failReply(e, s.setupErr)
	}
	if err := s.compactIfFull(); err != nil {
		return err
	}
	first := s.routes[0]
	current := reqctx.WindowHead(s.reqHead, tools.Specs(s.allowed))
	req, err := reqctx.Build(current, s.window, reqctx.Target{API: first.Model.Endpoint.Kind, Model: first.Model.ID})
	if err != nil {
		return s.failReply(e, fmt.Errorf("build the request: %w", err))
	}
	req.Time, req.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
	sid, turn, step := s.id, int(e.Turn), int(e.Step)
	live := s.d.live
	req.OnText = func(text string) error {
		live.Delta(sid, turn, step, false, text)
		return nil
	}
	req.OnWait = func(until time.Time) {
		live.Wait(sid, turn, until, "the provider's rate limit")
	}
	ctx, cancel := context.WithCancel(s.ctx())
	run := &modelRun{turn: e.Turn, step: e.Step, cancel: cancel}
	s.model = run
	client := s.client()
	routes, done := s.routes, s.modelDone
	go func() {
		defer cancel()
		var written []int64
		out, err := client.Call(ctx, routes, req, func(a modelcall.Attempt) error {
			if ctx.Err() != nil {
				return nil
			}
			a.Result.Step.Blocks = sessionCallIDs(a.Result.Step.Blocks, e.Turn, e.Step)
			ev, err := modelcall.ReplyEvent(turn, step, a)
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

// modelFinished takes a model call's end: a call no route answered ends its turn at its last
// recorded attempt, unless a cancel request stopped it. Then the log is fed again, from where it
// stopped when the call began.
func (s *session) modelFinished(r modelResult) error {
	s.model = nil
	if r.err != nil {
		return r.err
	}
	if r.out.Answer == nil && !r.run.cancelled.Load() && s.ctx().Err() == nil {
		if len(r.seqs) == 0 {
			return s.failReply(core.CallModel{Turn: r.run.turn, Step: r.run.step}, errors.New("the model call recorded no attempt"))
		}
		s.terminal[r.seqs[len(r.seqs)-1]] = faultOf(r.out.Code)
	}
	return s.catchUp()
}

// failReply records a model call that could not be made, as a failed attempt that ends its turn
// with provider_error.
func (s *session) failReply(e core.CallModel, cause error) error {
	a := modelcall.Attempt{Err: cause, Code: event.CodeProviderError}
	if len(s.routes) > 0 {
		a.Route = s.routes[0]
	}
	ev, err := modelcall.ReplyEvent(int(e.Turn), int(e.Step), a)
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

// compactIfFull tells Step the context is full when the next request would pass CompactAt, and
// carries out the compaction it asks for before the request is built.
func (s *session) compactIfFull() error {
	if s.d.cfg.CompactAt <= 0 || s.state.Compacting || s.estimate() <= s.d.cfg.CompactAt {
		return nil
	}
	effects := s.apply(core.ContextFull{Method: string(compactOrder[0])})
	for _, eff := range effects {
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return nil
}

// estimate is the next request's size in tokens, at four bytes a token: its head, the window's
// opening items and the bodies of the window's events.
func (s *session) estimate() int {
	var n int
	if cp := s.window.Checkpoint; cp != nil {
		if cp.WindowHead != nil {
			n += len(cp.WindowHead.SystemPrompt)
		}
		items, _ := json.Marshal(cp.WindowItems)
		n += len(items)
	}
	for _, ev := range s.window.Events {
		n += len(ev.Body)
	}
	return n / 4
}

// compact writes the checkpoint Step asked for: the items that open the next window, by the
// method asked for or, when it is not run here or fails, the next of the order, ending with shake,
// which calls no model; and the core's state after the event at CoversTo. When no method produced
// a checkpoint, Step learns it, and ends a running turn with context_overflow.
func (s *session) compact(e core.Compact) error {
	for _, method := range methodsFrom(event.Method(e.Method)) {
		items, err := s.windowItems(method, e.CoversTo)
		if err != nil {
			if s.isLost(err) {
				return err
			}
			s.d.cfg.Logger.Warn("driver: compaction method failed; trying the next", "session", s.id, "method", method, "error", err)
			continue
		}
		ev, err := reqctx.Checkpoint(method, e.CoversTo, items, core.EncodeState(s.stateAt(e.CoversTo)), s.newWindowHead())
		if err != nil {
			return err
		}
		return s.writeEvent(ev)
	}
	s.step(core.CompactFailed{})
	return nil
}

// methodsFrom is the compaction order from method on, with shake last if method comes after it.
func methodsFrom(method event.Method) []event.Method {
	i := slices.Index(compactOrder, method)
	if i < 0 {
		return compactOrder
	}
	out := slices.Clone(compactOrder[i:])
	if !slices.Contains(out, event.MethodShake) {
		out = append(out, event.MethodShake)
	}
	return out
}

func (s *session) windowItems(method event.Method, coversTo int64) ([]event.Item, error) {
	switch method {
	case event.MethodShake:
		return reqctx.Shake(s.window, coversTo, reqctx.ShakeOptions{MinBytes: s.d.cfg.ShakeMinBytes})
	case event.MethodSoft:
		return reqctx.Soft(s.ctx(), s.window, coversTo, s.summarize)
	}
	return nil, fmt.Errorf("compaction method %q is not run in this release", method)
}

// summarize asks the session's models for a soft compaction's summary.
func (s *session) summarize(ctx context.Context, req modelcall.Request) (string, error) {
	if s.setupErr != nil {
		return "", s.setupErr
	}
	req.Time, req.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
	out, err := s.client().Call(ctx, s.routes, req, nil)
	if err != nil {
		return "", err
	}
	if out.Answer == nil {
		return "", fmt.Errorf("no model wrote the summary: %s", out.Code)
	}
	var b strings.Builder
	for _, block := range out.Answer.Result.Step.Blocks {
		if block.Kind == agentloop.TextBlock {
			b.WriteString(block.Text)
		}
	}
	return b.String(), nil
}
