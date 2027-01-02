package driver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) compactIfFull() error {
	for again := true; again; {
		s.recaptured = false
		if err := s.compactOnceIfFull(); err != nil {
			return err
		}
		again = s.recaptured && s.model == nil
	}
	return nil
}

func (s *session) compactOnceIfFull() error {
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
	_, preview := core.Step(s.state, core.ContextFull{})
	var head event.WindowHead
	var compact core.Compact
	var eligible bool
	if len(preview) == 1 {
		compact, eligible = preview[0].(core.Compact)
	}
	if eligible {
		if err := s.lease.unmark(s.ctx()); err != nil {
			return err
		}
		head = s.newWindowHead()
	}
	if eligible && !s.compactionCanShrink(compact, head) {
		if !s.shrinkWarned {
			s.shrinkWarned = true
			s.d.cfg.Logger.Warn("driver: compaction cannot make room: no method of the order finds anything to compact",
				"session", s.id, "compact_at", at)
		}
		return nil
	}
	effects := s.apply(core.ContextFull{})
	for _, eff := range effects {
		if compact, ok := eff.(core.Compact); eligible && ok {
			if err := s.compactWindow(compact, compactionOptions{}, head); err != nil {
				return err
			}
			continue
		}
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) compactionCanShrink(e core.Compact, head event.WindowHead) bool {
	at := s.compactionSize()
	sizing := s.imageEstimate()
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
	stopped  bool
	spent    event.Usage
}

type compactionOptions struct {
	requestSeq      int64
	reservation     uuid.UUID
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
	return s.compactWindow(e, options, s.newWindowHead())
}

func (s *session) compactWindow(e core.Compact, options compactionOptions, head event.WindowHead) error {
	c := &compaction{e: e, options: options, order: s.def.CompactionOrder(event.Method(e.Method)), head: head,
		attempts: []event.Attempt{}}
	if options.requestSeq == 0 {
		admitted, err := s.admitAutomaticCompaction(c)
		if err != nil || !admitted {
			return err
		}
	}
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
			if errors.Is(err, sessionlog.ErrStopping) {
				c.stopped = true
				c.have = false
				break
			}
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
	if c.stopped {
		c.have = false
		reason = event.ReasonStopping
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
		cp.RequestSeq = c.options.requestSeq
		if cp.Totals.ChangedFiles == nil {
			cp.Totals.ChangedFiles = []string{}
		}
		if f.turn.Turn > 0 {
			cp.Turn = &f.turn
		}
		if ev, err = event.New(event.KindCheckpoint, event.AuthorDriver, cp); err != nil {
			return err
		}
		if c.options.reservation != uuid.Nil {
			return s.writeAutomaticOutcome(c.options.reservation, ev)
		}
		return s.writeEvent(ev)
	}
	order := c.order
	if order == nil {
		order = []event.Method{}
	}
	failed := event.CompactionFailed{RequestSeq: c.options.requestSeq, Order: order, Attempts: c.attempts, Usage: c.spent, Reason: reason}
	if !r.run.cancelled.Load() {
		failed.HistoryRefusalSeq = c.options.refusedReplySeq
	}
	if c.options.reservation != uuid.Nil {
		ev, err := event.New(event.KindCompactionFailed, event.AuthorDriver, failed)
		if err != nil {
			return err
		}
		return s.writeAutomaticOutcome(c.options.reservation, ev)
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
