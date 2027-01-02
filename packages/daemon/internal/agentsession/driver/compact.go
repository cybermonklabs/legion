package driver

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func WithCompactionMethods(methods ...compact.Method) Option {
	return func(d *Driver) {
		for _, method := range methods {
			d.compaction.Methods[method.Name()] = method
		}
	}
}

type compaction struct {
	coversTo int64
	options  compactionOptions
	order    []compact.Name
	head     event.WindowHead
	next     *session
	keep     []string
	frames   []event.FrameSource
	before   int
	method   compact.Name
	result   compact.Result
	attempts []event.Attempt
	ok       bool
}

type compactionOptions struct {
	requestSeq      int64
	summaryRoutes   []modelcall.Route
	notice          string
	refusedReplySeq int64
	overflowRetry   core.CallModel
}

type manualCompaction struct {
	seq       int64
	method    event.Method
	cancelled bool
	recovered bool
	deferTurn int64
}

func (s *session) setManualCompaction(ev event.Event) error {
	if err := ev.CheckLayout(); err != nil {
		return err
	}
	req, err := event.Decode[event.CompactRequested](ev.Body)
	if err != nil {
		return fmt.Errorf("decode compact request %d: %w", ev.Seq, err)
	}
	s.manual = manualCompaction{seq: ev.Seq, method: req.Method}
	return nil
}

// restoreManualCompaction uses the durable pending bit and the indexed newest
// request at the loaded revision. A checkpoint may have covered that request.
func (s *session) restoreManualCompaction() error {
	if !s.head.CompactPending || s.head.State != sessionlog.StateOpen {
		return nil
	}
	ev, found, err := s.log().Newest(s.ctx(), s.id, event.KindCompactRequested, s.head.HeadSeq)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: pending compaction has no request", sessionlog.ErrHistory)
	}
	if err := s.setManualCompaction(ev); err != nil {
		return historyFault(err)
	}
	s.manual.recovered = true
	if ev.Seq < s.fed {
		// Cancel events covered by the checkpoint will not be fed during replay.
		cancel, found, err := s.log().Newest(s.ctx(), s.id, event.KindCancelRequested, s.fed)
		if err != nil {
			return err
		}
		s.manual.cancelled = found && cancel.Seq > ev.Seq
	}
	return nil
}

func (s *session) observeManualCompaction(ev event.Event, live bool) error {
	if live && ev.Kind == event.KindCompactRequested {
		return s.setManualCompaction(ev)
	}
	if s.manual.seq == 0 || ev.Seq <= s.manual.seq {
		return nil
	}
	switch ev.Kind {
	case event.KindCancelRequested, event.KindCloseRequested:
		s.manual.cancelled = true
	case event.KindCheckpoint, event.KindCompactionFailed:
		result, err := event.Decode[struct {
			RequestSeq int64 `json:"request_seq"`
		}](ev.Body)
		if err != nil {
			return err
		}
		if result.RequestSeq == s.manual.seq {
			s.manual = manualCompaction{}
		}
	}
	return nil
}

// startManualCompaction asks the core for a fresh boundary only after the log
// batch has been fed, including any automatic result written during a scan.
func (s *session) startManualCompaction() (bool, error) {
	req := s.manual
	if req.seq == 0 || s.model != nil || s.state.Compacting {
		return false, nil
	}
	fail := func(reason string) error {
		return s.write(event.KindCompactionFailed, event.CompactionFailed{
			RequestSeq: req.seq, Order: []event.Method{}, Attempts: []event.Attempt{}, Reason: reason,
		})
	}
	if req.cancelled || s.state.Session != core.SessionOpen {
		return true, fail(event.ReasonCompactionNotStarted)
	}
	if req.deferTurn == s.state.Turn && req.deferTurn != 0 && s.state.Phase != core.Idle {
		return false, nil
	}
	boundary, reason := core.CompactionBoundary(s.state)
	if reason != "" {
		// A request made behind an in-flight input can survive the process that was answering it.
		// Do not acknowledge a missing boundary until that earlier turn has had a chance to finish.
		if reason == core.ReasonNothingToCompact && req.recovered &&
			s.state.Phase == core.Running && s.state.Calling && len(s.state.Started) > 0 && s.state.Started[0] < req.seq {
			s.manual.deferTurn = s.state.Turn
			return false, nil
		}
		return true, fail(reason)
	}
	return true, s.compactWithOptions(boundary, string(req.method), compactionOptions{requestSeq: req.seq})
}

func (s *session) compact(e core.Compact) error {
	return s.compactWithOptions(e.CoversTo, e.Method, compactionOptions{})
}

func (s *session) compactWithOptions(coversTo int64, method string, opts compactionOptions) error {
	if err := s.lease.unmark(s.ctx()); err != nil {
		return err
	}
	order, err := compact.Order(s.def, s.d.cfg.CompactionOrder, method)
	if err != nil {
		return s.write(event.KindCompactionFailed, event.CompactionFailed{
			RequestSeq: opts.requestSeq, Order: []event.Method{event.Method(method)}, Attempts: []event.Attempt{},
			Reason: err.Error(), HistoryRefusalSeq: opts.refusedReplySeq,
		})
	}
	current := s.currentWindowHead()
	next := s.replacementWindow()
	keep := windowWithdrawal(s.window.Checkpoint)
	head := current
	if next != s || !s.windowBusy() && (s.setupErr == nil && s.extensionErr == nil || !s.definitionLoaded) {
		head = next.newWindowHead(keep)
	} else {
		head.WorkspaceAtOpen = s.workspace != nil
	}
	c := &compaction{coversTo: coversTo, options: opts, order: order, head: head, next: next, keep: keep}
	route := s.compactionRoute()
	if opts.summaryRoutes != nil && len(opts.summaryRoutes) > 0 {
		route = opts.summaryRoutes[0]
	}
	full := s.window.ForCompaction()
	covered := full.Through(coversTo)
	if covered.Checkpoint != nil {
		c.frames = covered.Checkpoint.FrameSources
	}
	tail := full.Events[len(covered.Events):]
	window, err := reqctx.Build(current, covered, reqctx.RouteTarget(route), s.base)
	if err != nil {
		return fmt.Errorf("build covered request: %w", err)
	}
	window.Time, window.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
	if route.Model.ToolChanges {
		window.ToolChanges = covered.WorkspaceChanges(current, window)
	}
	readable, err := reqctx.Items(covered, reqctx.Target{})
	if err != nil {
		return fmt.Errorf("read covered window items: %w", err)
	}
	retained, err := sessionlog.ReadRetainedLine(s.ctx(), s.log(), s.head, s.fed)
	if err != nil {
		return fmt.Errorf("read retained line for compaction at seq %d: %w", s.fed, err)
	}
	doc, found, err := retained.Newest(s.ctx(), s.id, event.KindDocRevision, coversTo)
	if err != nil {
		return fmt.Errorf("read notes at seq %d: %w", coversTo, err)
	}
	var notes *event.DocRevision
	if found {
		body, err := event.Decode[event.DocRevision](doc.Body)
		if err != nil {
			return fmt.Errorf("decode notes at seq %d: %w", doc.Seq, err)
		}
		notes = &body
	}
	before := window
	if len(tail) > 0 {
		before, err = reqctx.Build(current, full, reqctx.RouteTarget(route), s.base)
		if err != nil {
			return fmt.Errorf("build request before compaction: %w", err)
		}
	}
	c.before = modelcall.RouteRequestTokens(before, route)
	at := s.compactionSize()
	if fit := int(float64(route.Entry.ContextWindow) * windowShare); fit > 0 && (at <= 0 || fit < at) {
		at = fit
	}
	in := s.methodOptions(at, s.imageEstimate(), opts.summaryRoutes)
	in.Session, in.CoversTo, in.Window, in.Source = s.id, coversTo, window, full
	in.Readable, in.Model, in.Threshold, in.Before = readable, route, at, c.before
	in.Notes, in.NotesSeq = notes, doc.Seq
	in.TurnInputs, in.Log = coveredTurnInputs(s.state, coversTo), retained
	client := s.client()
	in.Summarize = s.summarizer(opts.summaryRoutes, &client)
	in.Models = sideCaller(&client, s.lease, route, opts.summaryRoutes != nil && len(opts.summaryRoutes) == 0, s.def.OutputTokens)
	in.Estimate = func(name compact.Name, res compact.Result) (int, error) {
		return estimateCompaction(c.checkpoint(name, res), res, full, route)
	}
	runner, done := s.d.compaction, s.modelDone
	ctx, cancel := context.WithCancel(s.workContext())
	model := &modelRun{cancel: cancel}
	s.model = model
	go func() {
		result := modelResult{run: model, compaction: c}
		defer cancel()
		defer func() { done <- result }()
		defer catchSessionPanic(&result.err)
		c.method, c.result, c.attempts, c.ok = runner.Run(ctx, in, order)
	}()
	return nil
}

func sideCaller(client *modelcall.Client, lease *lease, route modelcall.Route, disabled bool, outputLimit int) modelcall.Caller {
	return func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
		if disabled || route.Model.ID == "" {
			return agentloop.CallResult{}, errors.New("no summary route")
		}
		if client.RequirePrice && (route.Model.Price.Input <= 0 || route.Model.Price.Output <= 0) {
			return agentloop.CallResult{}, errors.New("a model with no input or output price cannot use a turn's dollar budget")
		}
		if client.CostLimit > 0 && client.Spent >= client.CostLimit {
			return agentloop.CallResult{}, errors.New("the turn's model budget is spent")
		}
		if err := lease.mark(ctx); err != nil {
			return agentloop.CallResult{}, err
		}
		req.StreamLimit, req.ReplyLimit = modelcall.MaxStreamBytes, modelcall.MaxReplyBytes
		req.OutputTokens = lowerOutputLimit(req.OutputTokens, outputLimit)
		out, err := client.Invoke(ctx, req)
		client.Spent += out.AttemptUsage().CostUSD
		return out, err
	}
}

func (c *compaction) checkpoint(method compact.Name, result compact.Result) event.Checkpoint {
	cp := event.Checkpoint{Method: event.Method(method), CoversToSeq: c.coversTo, WindowHead: &c.head,
		WindowItems: result.WindowItems, Provider: result.Provider, Frames: len(result.Frames),
		RequestSeq: c.options.requestSeq, HistoryRefusalSeq: c.options.refusedReplySeq}
	if retry := c.options.overflowRetry; retry.Turn != 0 {
		cp.OverflowRetry = &event.CompactionRetry{Turn: retry.Turn, Step: retry.Step}
	}
	cp.FrameSources = reqctx.ReferencedFrameSources(c.frames, cp.WindowItems)
	if cp.WindowItems == nil {
		cp.WindowItems = []event.Item{}
	}
	if c.options.notice != "" {
		notice := event.Text(event.RoleUser, c.options.notice)
		if cp.RemoteItem() {
			cp.AfterItems = []event.Item{notice}
		} else {
			cp.WindowItems = slices.Insert(slices.Clip(cp.WindowItems), 0, notice)
		}
	}
	if c.keep != nil {
		// Keep the withdrawal even if the method discarded every earlier item carrying it.
		cp.AfterItems = append(cp.AfterItems, event.ToolsAllowed(c.keep))
	}
	return cp
}

func (s *session) compactFinished(r modelResult) error {
	c := r.compaction
	// Completion and a log notice can both be ready. Scan before accepting a
	// manual result so an already logged cancel can still stop this run.
	if c.options.requestSeq != 0 && s.model != nil {
		if err := s.catchUp(); err != nil {
			return err
		}
	}
	expired := s.stopAtTurnDeadline()
	s.model = nil
	if err := s.ctx().Err(); err != nil {
		return err
	}
	reason := "no method of the order produced a checkpoint"
	if r.err != nil {
		c.ok = false
		reason = r.err.Error()
	}
	if r.run.cancelled.Load() {
		c.ok = false
		reason = "a cancel or close request stopped the compaction"
		if expired {
			reason = errTurnDeadline.Error()
		}
	}
	var spent event.Usage
	for _, attempt := range c.attempts {
		if attempt.Usage != nil {
			spent = addUsage(spent, *attempt.Usage)
		}
	}
	if !c.ok {
		methods := make([]event.Method, len(c.order))
		for i, name := range c.order {
			methods[i] = event.Method(name)
		}
		failed := event.CompactionFailed{RequestSeq: c.options.requestSeq, Order: methods, Attempts: c.attempts, Usage: spent, Reason: reason}
		if failed.Attempts == nil {
			failed.Attempts = []event.Attempt{}
		}
		if !r.run.cancelled.Load() {
			failed.HistoryRefusalSeq = c.options.refusedReplySeq
		}
		return s.write(event.KindCompactionFailed, failed)
	}
	st, f := s.at(c.coversTo)
	cp := c.checkpoint(c.method, c.result)
	cp.CoreStateVersion, cp.CoreState = core.StateVersion, core.EncodeState(st)
	cp.TokensBefore, cp.TokensAfter, cp.Attempts, cp.Usage = c.before, c.result.TokensAfter, c.attempts, &spent
	f.stamp(&cp)
	if c.next != nil && c.next != s {
		if err := s.stampWindowDefinition(&cp, c.next); err != nil {
			return err
		}
	}
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, cp)
	if err != nil {
		return err
	}
	ev.Raw = c.result.Raw
	seq, err := s.log().WriteFramed(s.ctx(), s.id, s.lease.epoch, ev, c.result.Frames)
	if err != nil {
		return fmt.Errorf("write %s: %w", ev.Kind, err)
	}
	s.wrote.Store(true)
	if c.next != nil && c.next != s {
		s.pendingWindow = &windowActivation{seq: seq, next: c.next, revision: cp.Definition}
	}
	return s.catchUp()
}

func (s *session) compactionRoute() modelcall.Route {
	if len(s.routes) == 0 {
		return modelcall.Route{}
	}
	if s.state.Phase != core.Idle {
		turn := s.facts.turn
		for _, route := range s.routes {
			if route.Provider == turn.Provider && string(route.Model.Endpoint.Kind) == turn.API && route.Model.ID == turn.ModelID {
				return route
			}
		}
	}
	return s.routes[0]
}

func coveredTurnInputs(state core.State, coversTo int64) []int64 {
	if state.Phase == core.Idle {
		return nil
	}
	seqs := make([]int64, 0, len(state.Started)+len(state.Taken)+len(state.Joined))
	for _, inputs := range [][]int64{state.Started, state.Taken, state.Joined} {
		for _, seq := range inputs {
			if seq <= coversTo {
				seqs = append(seqs, seq)
			}
		}
	}
	slices.Sort(seqs)
	return slices.Compact(seqs)
}

func estimateCompaction(cp event.Checkpoint, res compact.Result, window reqctx.Window, route modelcall.Route) (int, error) {
	candidate := window.WithCandidate(&cp, res.Raw)
	if err := candidate.SetFrames(res.Frames); err != nil {
		return 0, err
	}
	req, err := reqctx.Build(*cp.WindowHead, candidate, reqctx.RouteTarget(route))
	if err != nil {
		return 0, err
	}
	return modelcall.RouteRequestTokens(req, route), nil
}
