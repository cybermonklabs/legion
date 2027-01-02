package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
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

// modelResult is the end of a run beside the session's loop: a model call's, with the seq of each
// attempt it recorded, in order, and any reply left for the loop, or a compaction's.
type modelResult struct {
	run        *modelRun
	seqs       []int64
	pending    event.Event
	out        modelcall.Outcome
	err        error
	compaction *compaction
}

// callModel starts the model call of a turn's step. Each attempt is written as a model_reply,
// fenced, before the next route is tried. A cancellation keeps spend but not a partial reply.
func (s *session) callModel(e core.CallModel) error {
	if !s.stillCalling(e) || s.stopAtTurnDeadline() {
		return nil
	}
	limit := s.d.cfg.MaxModelSteps
	if s.def.ModelCalls > 0 {
		limit = min(limit, s.def.ModelCalls)
	}
	if e.Step > int64(limit) {
		return s.failReply(e, event.CodeStepLimit, fmt.Errorf("the turn used its %d model steps", limit))
	}
	if s.setupErr != nil {
		return s.failReply(e, event.CodeProviderError, s.setupErr)
	}
	if s.extensionErr != nil {
		return s.failReply(e, event.CodeProviderError, s.extensionErr)
	}
	if err := s.repairRefusedHistory(); err != nil {
		return err
	}
	current := s.currentWindowHead()
	routes := s.routes
	var prepared modelcall.Request
	var buildErrors []error
	size := 0
	prepare := func() {
		prepared, buildErrors, size = modelcall.Request{}, nil, 0
		for _, route := range routes {
			req, err := s.window.Build(current, reqctx.RouteTarget(route), s.base)
			if err != nil {
				buildErrors = append(buildErrors, err)
				continue
			}
			prepared = req
			size = s.requestTokensFor(req, route)
			break
		}
	}
	if s.model == nil {
		prepare()
		if s.retried != e {
			if err := s.compactIfFull(size); err != nil {
				return err
			}
		}
	}
	if s.model != nil {
		// The compaction runs beside the loop: the step is called once it has ended.
		s.queue = slices.Insert(s.queue, 0, core.Effect(e))
		return nil
	}
	if s.state.Compacting {
		// A compaction the core asked for waits in the queue (a client's request read during the
		// model call): call the step after it, compacted, not with the request that was cut.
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
	if s.extensionErr != nil {
		return s.failReply(e, event.CodeProviderError, s.extensionErr)
	}
	if s.d.hooks.beforeModel != nil {
		beforeHooks := s.fed
		if err := s.d.hooks.beforeModel(s, e); err != nil {
			return err
		}
		if !s.stillCalling(e) {
			return nil
		}
		if s.extensionErr != nil {
			return s.failReply(e, event.CodeProviderError, s.extensionErr)
		}
		if s.fed != beforeHooks {
			current, routes = s.currentWindowHead(), s.routes
			prepare()
		}
	}
	if s.stopAtTurnDeadline() {
		return nil
	}
	ctx, cancel := context.WithCancel(s.workContext())
	outputLimit := s.def.OutputTokens
	requestSeq := s.fed
	sid, turn, step := s.id, int(e.Turn), int(e.Step)
	live := s.d.live
	epoch := s.lease.epoch
	workspaceChanges := s.window.WorkspaceChanges
	configure := func(req modelcall.Request, route modelcall.Route) modelcall.Request {
		req.Time, req.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
		req.MaxOutputTokens = lowerOutputLimit(req.MaxOutputTokens, outputLimit)
		if route.Model.ToolChanges {
			req.ToolChanges = workspaceChanges(current, req)
		}
		first := true
		req.OnText = func(text string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if text != "" {
				live.Delta(sid, turn, step, false, text, epoch, first)
				first = false
			}
			return nil
		}
		if _, disabled := live.(noLive); !disabled {
			prefix := callIDPrefix(e.Turn, e.Step)
			req.OnToolInput = func(id, name string, snapshot json.RawMessage) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				live.ToolInput(sid, turn, step, scopedCallID(prefix, callIDChars.ReplaceAllString(id, "_"), ""), name, snapshot, epoch)
				return nil
			}
		}
		return req
	}
	firstBuilt := len(buildErrors)
	if firstBuilt < len(routes) {
		prepared = configure(prepared, routes[firstBuilt])
	}
	window, base := s.window, s.base
	run := &modelRun{turn: e.Turn, step: e.Step, cancel: cancel}
	s.model = run
	client := s.client()
	done, lease := s.modelDone, s.lease
	go func() {
		var result modelResult
		result.run = run
		defer func() { done <- result }()
		defer catchSessionPanic(&result.err)
		request := func(route modelcall.Route) (modelcall.Request, error) {
			if err := ctx.Err(); err != nil {
				return modelcall.Request{}, err
			}
			if firstBuilt < len(routes) && route.Route == routes[firstBuilt].Route {
				if err := lease.mark(ctx); err != nil && ctx.Err() == nil {
					return modelcall.Request{}, err
				}
				return prepared, nil
			}
			req, err := window.Build(current, reqctx.RouteTarget(route), base)
			if err != nil {
				return modelcall.Request{}, err
			}
			return configure(req, route), nil
		}
		defer cancel()
		var written []int64
		var pending event.Event
		out, err := client.Call(ctx, routes, size, request, func(a modelcall.Attempt) error {
			if ctx.Err() != nil {
				if (!run.cancelled.Load() && !errors.Is(context.Cause(ctx), errTurnDeadline)) || a.Result.AttemptUsage() == (agentloop.Usage{}) {
					return nil
				}
				a.Err, a.Code = ctx.Err(), event.CodeCancelled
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
			if !a.Answered() && len(written) < len(routes) && a.Code != event.CodeContextOverflow && a.Code != event.CodeCancelled && a.HistoryRefusal == "" {
				live.AttemptFailed(sid, turn, step, fmt.Sprintf("%s failed (%s); the next model is tried", a.Route.Route, a.Code))
			}
			return nil
		}, buildErrors...)
		result.seqs, result.pending, result.out, result.err = written, pending, out, err
	}()
	return nil
}

func (s *session) currentWindowHead() event.WindowHead {
	if s.policyHead != nil {
		return *s.policyHead
	}
	head := reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.base))
	head.WorkspaceAtOpen = s.workspace != nil
	for _, name := range s.base {
		if s.workspaceTool(name) {
			head.WorkspaceTools = append(head.WorkspaceTools, name)
		}
	}
	return head
}

// stillCalling says whether the core still wants e: an event fed after it was queued, such as a
// cancel read in the same catch-up, or a failed compaction, may have stopped its turn.
func (s *session) stillCalling(e core.CallModel) bool {
	st := s.state
	return !st.Lost && !s.stopping && st.Phase == core.Running && st.Cancel == core.CancelNone &&
		st.Calling && st.Turn == e.Turn && st.Step == e.Step
}

// repairRefusedHistory starts the compaction that opens a new window when a route of the session
// refused this window's history for good: a plain history refusal, which ended an earlier turn
// after Client.Call's one retry without opaque items. The next request to that route would be
// refused again, so the session compacts by its order before the turn's model call. The summary
// runs on the routes that did not refuse (none leaves only methods with no model call), and the
// new window opens with a notice that tells the model why. A compaction that finds nothing to
// compact, or that fails, is recorded against the refusal, so the repair runs once per refusal;
// Client.Call then sends the window to no route that refused it. A repair that fails stops its turn
// history_refused, as the core reads the refusal on its compaction_failed (translate).
func (s *session) repairRefusedHistory() error {
	if s.model != nil || s.state.Compacting {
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
			err = s.compactWithOptions(e.CoversTo, e.Method, compactionOptions{summaryRoutes: summaryRoutes,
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
	if s.stopAtTurnDeadline() {
		return s.catchUp()
	}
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
			var err error
			if repair, ok := eff.(core.Compact); ok {
				err = s.compactWithOptions(repair.CoversTo, repair.Method, compactionOptions{overflowRetry: e})
			} else {
				err = s.do(eff)
			}
			if err != nil {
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
	if s.stopAtTurnDeadline() {
		return nil
	}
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
	c := modelcall.Client{Model: s.d.cfg.Model, Tracer: s.d.cfg.Tracer, Pacer: s.d.cfg.Pacer,
		RequirePrice: s.d.cfg.CostLimit > 0 || s.d.cfg.Budgets.Limit(s.head.Spec.BudgetKey) > 0,
		Session:      modelcall.Session{ID: s.id, Root: s.head.Spec.Root, Agent: s.head.Spec.Agent}}
	c.OnWait, c.CheckLease = s.modelWaitHandlers()
	// A pending cancellation runs ahead of queued work. After that stop is recorded, a
	// compaction can still answer the session's request, outside the stopped turn's budget.
	if s.state.Phase == core.Running && s.state.Cancel == core.CancelNone {
		c.CostLimit, c.Spent = s.d.cfg.CostLimit, s.facts.turn.Usage.CostUSD
	}
	return c
}

// compactIfFull tells Step the context is full when the next request would pass the compaction
// size, and carries out the compaction it asks for before the request is built. Two dead ends make
// no compaction and warn once each, and the request goes ahead, as Oh My Pi's threshold check skips
// a compaction that cannot make room: when the model's window is known and the window's fixed part
// (system prompt, rules, skills and tool schemas) alone passes the recovery band, 80% of the
// compaction size (#thresholdFixedContextDeadEnd); and when no method of the order would make the
// request smaller (compactionCanShrink), as prepareCompaction finds nothing to summarize and the
// shake nothing to drop. A request too large for the model's window still compacts, through the
// window's own trigger (modelFinished).
func (s *session) compactIfFull(size int) error {
	at := s.compactAt()
	if at <= 0 || s.state.Compacting || size <= at {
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

// compactionCanShrink says whether a method of the session's order would make the request smaller
// at the boundary a ContextFull asks for now, with no model call: a shake that frees at least its
// minimum, or a soft compaction with covered conversation to summarize. Where Step would not ask
// for a compaction, Step's own answer stands; a soft compaction that cannot read the window says
// yes, so the compaction reports the fault; a method this release does not run cannot.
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
	head := s.currentWindowHead()
	base, before := s.compactionSizes(&head, e.CoversTo, sizing)
	shake := s.shakeOptions(sizing)
	order, err := compact.Order(s.def, s.d.cfg.CompactionOrder, e.Method)
	if err != nil {
		return true
	}
	for _, method := range order {
		switch event.Method(method) {
		case event.MethodShake:
			items, err := reqctx.Shake(s.window, e.CoversTo, shake)
			if err == nil && before-(base+sizing.itemTokens(items)) >= s.methodMinimum(event.MethodShake) {
				return true
			}
		case event.MethodSoft:
			opts := reqctx.SoftOptions{KeepRecentTokens: s.keepTokens(at), Tokens: shake.Tokens}
			if summarizes, err := reqctx.SoftSummarizes(s.window, e.CoversTo, opts); summarizes || err != nil {
				return true
			}
		default:
			if m := s.d.compaction.Methods[method]; m != nil && e.CoversTo > 0 {
				covered := s.window.Through(e.CoversTo)
				route := s.compactionRoute()
				window, err := reqctx.Build(s.currentWindowHead(), covered, reqctx.RouteTarget(route), s.base)
				if err != nil {
					return true
				}
				readable, err := reqctx.Items(covered, reqctx.Target{})
				if err != nil {
					return true
				}
				if ok, _ := m.Available(compact.Input{Model: route, Source: covered, Window: window, Readable: readable, CoversTo: e.CoversTo}); ok {
					return true
				}
			}
		}
	}
	return false
}

// compactionSize is the size a compaction works to: compactAt, or the largest route's window where
// that is smaller or compactAt is unset.
func (s *session) compactionSize() int {
	at := s.compactAt()
	if window := largestWindow(s.routes); at <= 0 || (window > 0 && window < at) {
		at = window
	}
	return at
}

// fixedTokens is the size of the head the window's requests carry.
func (s *session) fixedTokens() int {
	if s.window.Checkpoint != nil && s.window.Checkpoint.WindowHead != nil {
		return windowHeadTokens(s.window.Checkpoint.WindowHead)
	}
	head := reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.base))
	return windowHeadTokens(&head)
}

// compactAt is the request size, in estimated tokens, above which the session compacts: the
// configured one, or by default windowShare of the context window of the model the first route
// calls; 0 with no route, or where the model table does not give the window, as Oh My Pi's
// shouldCompact compacts nothing automatically for an unknown window.
func (s *session) compactAt() int {
	if s.d.cfg.CompactAt != CompactAtWindow {
		return s.d.cfg.CompactAt
	}
	if len(s.routes) == 0 {
		return 0
	}
	return int(float64(s.routes[0].Entry.ContextWindow) * windowShare)
}

// defaultReserveTokens is the reserve Oh My Pi holds back for a defaulted setting
// (DEFAULT_RESERVE_TOKENS, packages/agent/src/compaction/compaction.ts).
const defaultReserveTokens = 16384

// keepRecentTokens is how much of the window's newest part a soft compaction at compaction size at
// keeps word for word, of the keep the deployment sets, on a model of context window window, as Oh
// My Pi's prepareCompaction caps keepRecentTokens: the compacted request must land in the recovery
// band, 80% of the compaction size, so the tail gets what the band leaves after the reserve floor,
// or half the band when the floor fills it. Where the provider counted the window's newest
// metered request at ratio times the local estimate, ratio above 1, the keep shrinks by it. An
// unknown window leaves keep as it is; a keep of 0 keeps none.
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

// reserveTokens is Oh My Pi's resolveBudgetReserveTokens for a defaulted reserve: 15% of the window
// or 16,384, whichever is larger, or 15% where the larger leaves the window no prompt.
func reserveTokens(window int) int {
	proportional := max(1, window*15/100)
	if reserve := max(window*15/100, defaultReserveTokens); reserve < window-proportional {
		return reserve
	}
	return proportional
}

// compactionSizes is, in estimated tokens, the part of the next request a compaction at coversTo
// keeps as it is (head and the events after coversTo), and the whole request before it (that and
// the window's opening items and covered events).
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

// methodMinimum is how much smaller a method's checkpoint must make the next request: the shake's
// MinSavings, and at least a token. Soft's own minimum is that it summarizes at least one covered
// item, which reqctx.Soft enforces ("nothing to summarize", as Oh My Pi's prepareCompaction makes
// no compaction then), not a size: Oh My Pi keeps a summary longer than a short conversation.
func (s *session) methodMinimum(method event.Method) int {
	if method == event.MethodShake {
		return max(1, s.d.cfg.ShakeMinSavings)
	}
	return 0
}

// largestWindow is the largest context window of routes, 0 where none is known.
func largestWindow(routes []modelcall.Route) int {
	window := 0
	for _, route := range routes {
		window = max(window, route.Entry.ContextWindow)
	}
	return window
}

// summaryRoutesOf is the routes a soft compaction's summary calls: summaryRoutes where not nil,
// else the session's routes.
func (s *session) summaryRoutesOf(summaryRoutes []modelcall.Route) []modelcall.Route {
	if summaryRoutes != nil {
		return summaryRoutes
	}
	return s.routes
}

func (s *session) methodOptions(at int, sizing imageEstimate, summaryRoutes []modelcall.Route) compact.Input {
	shake := s.shakeOptions(sizing)
	largest, output := largestWindow(s.summaryRoutesOf(summaryRoutes)), s.d.cfg.OutputTokens
	var unavailable string
	if largest > 0 {
		output = min(output, max(1, largest/8))
		if largest <= output {
			unavailable = "no model window can fit a soft compaction request"
		}
	}
	return compact.Input{
		ShakeOptions:    &shake,
		ShakeMinimum:    s.methodMinimum(event.MethodShake),
		SoftOptions:     reqctx.SoftOptions{KeepRecentTokens: s.keepTokens(at), Tokens: shake.Tokens},
		SoftUnavailable: unavailable, SummaryInputTokens: max(0, largest-output), SummaryOutputTokens: output,
	}
}

// shakeOptions is what the session's shake runs with, items sized as sizing sizes them: Oh My
// Pi's automatic shake, which keeps the history tool's outputs and the reads of the skills' files.
func (s *session) shakeOptions(sizing imageEstimate) reqctx.ShakeOptions {
	var skills []string
	for _, skill := range s.reqHead.Skills {
		skills = append(skills, skill.Path)
	}
	return reqctx.ShakeOptions{ProtectTokens: s.d.cfg.ShakeProtectTokens, MinSavings: s.d.cfg.ShakeMinSavings,
		Protected: []string{tools.History}, ProtectedPaths: skills,
		Tokens: func(item event.Item) int { return sizing.itemTokens([]event.Item{item}) }}
}

// keepTokens is how much of the window's newest part a soft compaction at compaction size at keeps
// word for word, on the window of the model the first route calls (keepRecentTokens).
func (s *session) keepTokens(at int) int {
	active := 0
	if len(s.routes) > 0 {
		active = s.routes[0].Entry.ContextWindow
	}
	return keepRecentTokens(s.d.cfg.KeepRecentTokens, at, active, s.meteredRatio())
}

// summarizer answers what asks the session's models for a soft compaction's summary, and answers
// what the attempts spent, with the routes and the client as they stand now: summaryRoutes where
// not nil, an empty list leaving no route, so the summary fails at once. The summary's request is
// built when a route asks for it, so the lease is marked resumed then, before the call.
func (s *session) summarizer(summaryRoutes []modelcall.Route, client *modelcall.Client) func(context.Context, modelcall.Request) (string, event.Usage, error) {
	setupErr, routes, kind, bound, lease := s.setupErr, s.summaryRoutesOf(summaryRoutes), s.apiKind(), s.d.cfg.ModelTime, s.lease
	outputLimit := s.def.OutputTokens
	if summaryRoutes != nil && len(routes) == 0 {
		setupErr = errors.New("no summary route")
	}
	return func(ctx context.Context, req modelcall.Request) (string, event.Usage, error) {
		if setupErr != nil {
			return "", event.Usage{}, setupErr
		}
		req.Time = bound
		req.MaxOutputTokens = lowerOutputLimit(req.MaxOutputTokens, outputLimit)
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
		client.Spent += spent.CostUSD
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
