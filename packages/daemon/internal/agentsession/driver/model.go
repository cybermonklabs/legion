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
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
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
	if steps := s.modelSteps(); e.Step > int64(steps) {
		return s.failReply(e, event.CodeStepLimit, fmt.Errorf("the turn used its %d model steps", steps))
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
	limits := s.def.Limits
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
		if n := limits.OutputTokens; n > 0 && (req.MaxOutputTokens == 0 || n < req.MaxOutputTokens) {
			req.MaxOutputTokens = n
		}
		req.StreamLimit, req.ReplyLimit = limits.StreamBytes, limits.ReplyBytes
		req.OnText = func(text string) error {
			live.Delta(sid, turn, step, false, text)
			return nil
		}
		req.OnWait = func(until time.Time) {
			live.Wait(sid, turn, until, waitRateLimited)
		}
		req.OnPace = func(until time.Time) {
			live.Wait(sid, turn, until, waitPacer)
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

// client makes the session's model calls: a session whose model calls count against a daily
// budget, as one under a turn cost limit, calls only routes with input and output prices.
func (s *session) client() modelcall.Client {
	c := modelcall.Client{Model: s.d.cfg.Model, Tracer: s.d.cfg.Tracer, Pacer: s.d.cfg.Pacer,
		RequirePrice: s.d.cfg.CostLimit > 0 || s.head.Spec.BudgetKey != "",
		Session:      modelcall.Session{ID: s.id, Root: s.head.Spec.Root, Agent: s.head.Spec.Agent}}
	if s.state.Phase == core.Running && s.state.Cancel == core.CancelNone {
		c.CostLimit, c.Spent = s.d.cfg.CostLimit, s.facts.turn.Usage.CostUSD
	}
	return c
}

func (s *session) compactIfFull() error {
	at := s.compactAt()
	if at <= 0 || s.state.Compacting || s.requestTokens() <= at {
		return nil
	}
	if fixed := s.fixedTokens(); len(s.routes) > 0 && s.routes[0].Entry.ContextWindow > 0 && fixed > at*4/5 {
		if !s.fixedWarned {
			s.fixedWarned = true
			s.d.cfg.Logger.Warn("driver: compaction cannot make room: the window's fixed part alone passes 80% of the compaction size",
				"session", s.id, "fixed_tokens", fixed, "compact_at", at)
		}
		return nil
	}
	if !s.compactionCanShrink() {
		if !s.shrinkWarned {
			s.shrinkWarned = true
			s.d.cfg.Logger.Warn("driver: compaction cannot make room: no method of the order finds anything to compact",
				"session", s.id, "compact_at", at)
		}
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

func (s *session) compactionCanShrink() bool {
	_, effects := core.Step(s.state, core.ContextFull{})
	e, ok := core.Compact{}, false
	if len(effects) == 1 {
		e, ok = effects[0].(core.Compact)
	}
	if !ok {
		return true
	}
	at := s.compactionSize()
	sizing := s.imageEstimate()
	head := s.newWindowHead()
	base, before := s.compactionSizes(&head, e.CoversTo, sizing)
	shake := s.shakeOptions(sizing)
	for _, method := range s.def.CompactionOrder(event.Method(e.Method)) {
		switch method {
		case event.MethodShake:
			items, err := reqctx.Shake(s.window, e.CoversTo, shake)
			if err == nil && before-(base+sizing.itemTokens(items)) >= s.methodMinimum(method) {
				return true
			}
		case event.MethodSoft:
			opts := reqctx.SoftOptions{KeepRecentTokens: s.keepTokens(at), Tokens: shake.Tokens}
			if summarizes, err := reqctx.SoftSummarizes(s.window, e.CoversTo, opts); summarizes || err != nil {
				return true
			}
		}
	}
	return false
}

func (s *session) compactionSize() int {
	at := s.compactAt()
	if window := largestWindow(s.routes); at <= 0 || (window > 0 && window < at) {
		at = window
	}
	return at
}

func (s *session) fixedTokens() int {
	if s.window.Checkpoint != nil && s.window.Checkpoint.WindowHead != nil {
		return windowHeadTokens(s.window.Checkpoint.WindowHead)
	}
	head := reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.base))
	return windowHeadTokens(&head)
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

const defaultReserveTokens = 16384

func keepRecentTokens(keep, at, window int, ratio float64) int {
	if keep <= 0 {
		return 0
	}
	if window > 0 && at > 0 {
		band := at * 4 / 5
		floor := min(reserveTokens(window), defaultReserveTokens)
		tail := band / 2
		if band > floor {
			tail = band - floor
		}
		keep = min(keep, max(1, tail))
	}
	if ratio > 1 {
		keep = max(1, int(float64(keep)/ratio))
	}
	return keep
}

func reserveTokens(window int) int {
	proportional := max(1, window*15/100)
	if reserve := max(window*15/100, defaultReserveTokens); reserve < window-proportional {
		return reserve
	}
	return proportional
}

type compaction struct {
	e        core.Compact
	options  compactionOptions
	order    []event.Method
	head     event.WindowHead
	best     candidate
	have     bool
	attempts []event.Attempt
	spent    event.Usage
}

type compactionOptions struct {
	summaryRoutes   []modelcall.Route
	notice          string
	refusedReplySeq int64
}

type candidate struct {
	method  event.Method
	items   []event.Item
	usage   event.Usage
	tokens  int
	attempt int
}

func (s *session) compact(e core.Compact) error {
	return s.compactWithOptions(e, compactionOptions{})
}

func (s *session) compactWithOptions(e core.Compact, options compactionOptions) error {
	if err := s.lease.unmark(s.ctx()); err != nil {
		return err
	}
	c := &compaction{e: e, options: options, order: s.def.CompactionOrder(event.Method(e.Method)), head: s.newWindowHead(),
		attempts: []event.Attempt{}}
	at := s.compactionSize()
	sizing := s.imageEstimate()
	base, before := s.compactionSizes(&c.head, e.CoversTo, sizing)
	run := s.methods(at, sizing, options.summaryRoutes)
	minimum := s.methodMinimum
	ctx, cancel := context.WithCancel(s.ctx())
	model := &modelRun{cancel: cancel}
	s.model = model
	done, logger, sid := s.modelDone, s.d.cfg.Logger, s.id
	go func() {
		defer cancel()
		c.choose(ctx, run, base, before, at, sizing.itemTokens, minimum, func(method event.Method, err error) {
			logger.Warn("driver: compaction method fell through", "session", sid, "method", method, "error", err)
		})
		done <- modelResult{run: model, compaction: c}
	}()
	return nil
}

func (s *session) compactionSizes(head *event.WindowHead, coversTo int64, sizing imageEstimate) (base, before int) {
	base = windowHeadTokens(head)
	before = base
	if cp := s.window.Checkpoint; cp != nil {
		before += sizing.itemTokens(cp.WindowItems)
	}
	for _, ev := range s.window.Events {
		if ev.Seq > coversTo {
			base += sizing.eventTokens(ev)
		}
		before += sizing.eventTokens(ev)
	}
	return base, before
}

func (s *session) methodMinimum(method event.Method) int {
	if method == event.MethodShake {
		return max(1, s.d.cfg.ShakeMinSavings)
	}
	return 0
}

func (c *compaction) choose(ctx context.Context, run func(context.Context, event.Method, int64) ([]event.Item, event.Usage, error),
	base, before, at int, size func([]event.Item) int, minimum func(event.Method) int, failed func(event.Method, error)) {
	for _, method := range c.order {
		items, usage, err := run(ctx, method, c.e.CoversTo)
		c.spent = addUsage(c.spent, usage)
		if err != nil {
			failed(method, err)
			c.attempts = append(c.attempts, event.Attempt{Method: method, Reason: err.Error(), Usage: usage})
			if ctx.Err() != nil {
				break
			}
			continue
		}
		after := base + size(items)
		if min := minimum(method); min > 0 && before-after < min {
			c.attempts = append(c.attempts, event.Attempt{Method: method, Usage: usage,
				Reason: fmt.Sprintf("left the request at about %d tokens from %d, less than %d smaller", after, before, minimum(method))})
			continue
		}
		current := candidate{method, items, usage, after, len(c.attempts)}
		if at <= 0 || after <= at*4/5 {
			c.best, c.have = current, true
			break
		}
		if !c.have || after < c.best.tokens {
			c.best, c.have = current, true
		}
		c.attempts = append(c.attempts, event.Attempt{Method: method, Usage: usage,
			Reason: fmt.Sprintf("left the request at about %d tokens, above the recovery band %d of the compaction size %d", after, at*4/5, at)})
	}
}

func (s *session) compactFinished(r modelResult) error {
	s.model = nil
	if err := s.ctx().Err(); err != nil {
		return err
	}
	c, e := r.compaction, r.compaction.e
	reason := "no method of the order produced a checkpoint"
	if r.run.cancelled.Load() {
		c.have = false
		reason = "a cancel or close request stopped the compaction"
	}
	if c.have {
		attempts := c.attempts
		if c.best.attempt < len(attempts) {
			attempts = slices.Delete(attempts, c.best.attempt, c.best.attempt+1)
		}
		state, f := s.at(e.CoversTo)
		items := c.best.items
		if c.options.notice != "" {
			items = append([]event.Item{event.Text(event.RoleUser, c.options.notice)}, items...)
		}
		ev, err := reqctx.Checkpoint(c.best.method, e.CoversTo, items, core.EncodeState(state), c.head)
		if err != nil {
			return err
		}
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			return err
		}
		cp.Attempts, cp.Usage, cp.Totals = attempts, c.best.usage, f.totals
		cp.HistoryRefusalSeq = c.options.refusedReplySeq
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
	order := c.order
	if order == nil {
		order = []event.Method{}
	}
	failed := event.CompactionFailed{Order: order, Attempts: c.attempts, Usage: c.spent, Reason: reason}
	if !r.run.cancelled.Load() {
		failed.HistoryRefusalSeq = c.options.refusedReplySeq
	}
	return s.write(event.KindCompactionFailed, failed)
}

func largestWindow(routes []modelcall.Route) int {
	window := 0
	for _, route := range routes {
		window = max(window, route.Entry.ContextWindow)
	}
	return window
}

func (s *session) summaryRoutesOf(summaryRoutes []modelcall.Route) []modelcall.Route {
	if summaryRoutes != nil {
		return summaryRoutes
	}
	return s.routes
}

func (s *session) methods(at int, sizing imageEstimate, summaryRoutes []modelcall.Route) func(context.Context, event.Method, int64) ([]event.Item, event.Usage, error) {
	window, shake, keep := s.window.ForCompaction(), s.shakeOptions(sizing), s.keepTokens(at)
	largest, output := largestWindow(s.summaryRoutesOf(summaryRoutes)), s.d.cfg.OutputTokens
	summarize := s.summarizer(summaryRoutes)
	return func(ctx context.Context, method event.Method, coversTo int64) ([]event.Item, event.Usage, error) {
		switch method {
		case event.MethodShake:
			items, err := reqctx.Shake(window, coversTo, shake)
			return items, event.Usage{}, err
		case event.MethodSoft:
			var spent event.Usage
			output := output
			if largest > 0 {
				output = min(output, max(1, largest/8))
				if largest <= output {
					return nil, spent, errors.New("no model window can fit a soft compaction request")
				}
			}
			opts := reqctx.SoftOptions{MaxInputTokens: max(0, largest-output), KeepRecentTokens: keep, Tokens: shake.Tokens}
			items, err := reqctx.Soft(ctx, window, coversTo, opts, func(ctx context.Context, req modelcall.Request) (string, error) {
				req.OutputTokens = output
				req.MaxOutputTokens = output
				summary, usage, err := summarize(ctx, req)
				spent = addUsage(spent, usage)
				return summary, err
			})
			return items, spent, err
		}
		return nil, event.Usage{}, fmt.Errorf("this release does not run the compaction method %q", method)
	}
}

func (s *session) shakeOptions(sizing imageEstimate) reqctx.ShakeOptions {
	var skills []string
	for _, skill := range s.reqHead.Skills {
		skills = append(skills, skill.Path)
	}
	return reqctx.ShakeOptions{ProtectTokens: s.d.cfg.ShakeProtectTokens, MinSavings: s.d.cfg.ShakeMinSavings,
		Protected: []string{tools.History}, ProtectedPaths: skills,
		Tokens: func(item event.Item) int { return sizing.itemTokens([]event.Item{item}) }}
}

func (s *session) keepTokens(at int) int {
	active := 0
	if len(s.routes) > 0 {
		active = s.routes[0].Entry.ContextWindow
	}
	return keepRecentTokens(s.d.cfg.KeepRecentTokens, at, active, s.meteredRatio())
}

func (s *session) summarizer(summaryRoutes []modelcall.Route) func(context.Context, modelcall.Request) (string, event.Usage, error) {
	setupErr, routes, client, kind, bound, lease := s.setupErr, s.summaryRoutesOf(summaryRoutes), s.client(), s.apiKind(), s.d.cfg.ModelTime, s.lease
	if summaryRoutes != nil && len(routes) == 0 {
		setupErr = errors.New("no summary route")
	}
	return func(ctx context.Context, req modelcall.Request) (string, event.Usage, error) {
		if setupErr != nil {
			return "", event.Usage{}, setupErr
		}
		req.Time = bound
		size := modelcall.RequestTokens(req, kind) + req.OutputTokens
		out, err := client.Call(ctx, routes, size, func(modelcall.Route) (modelcall.Request, error) {
			if err := lease.mark(ctx); err != nil && ctx.Err() == nil {
				return req, err
			}
			return req, nil
		}, nil)
		var spent event.Usage
		for _, a := range out.Attempts {
			spent = addUsage(spent, modelcall.Usage(a.Result.AttemptUsage()))
		}
		if err != nil {
			return "", spent, err
		}
		if out.Answer == nil {
			if out.Code == event.CodeContextOverflow {
				return "", spent, fmt.Errorf("no model wrote the summary: %s: %w", out.Code, reqctx.ErrContextOverflow)
			}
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
}
