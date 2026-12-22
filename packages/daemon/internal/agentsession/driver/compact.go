package driver

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// WithCompactionMethods registers the methods compiled into this deployment.
func WithCompactionMethods(methods ...compact.Method) Option {
	return func(d *Driver) {
		for _, m := range methods {
			d.compaction.Methods[m.Name()] = m
		}
	}
}

func (s *session) compact(e core.Compact) error {
	order, err := compact.Order(s.def, s.d.cfg.CompactionOrder, e.Method)
	if err != nil {
		return s.write(event.KindCompactionFailed, event.CompactionFailed{
			Order: []event.Method{event.Method(e.Method)}, Attempts: []event.Attempt{}, Reason: err.Error(),
		})
	}

	st, f := s.at(e.CoversTo)
	route := s.compactionRoute()
	target := requestTarget(route)
	covered := s.window.Through(e.CoversTo)
	tail := s.window.Events[len(covered.Events):]
	head := s.newWindowHead()
	var current event.WindowHead
	if covered.Checkpoint == nil || covered.Checkpoint.WindowHead == nil {
		current = reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.allowed))
	}
	window, err := reqctx.Build(current, covered, target)
	if err != nil {
		return fmt.Errorf("build covered request: %w", err)
	}
	window.Time, window.OutputTokens = s.d.cfg.ModelTime, s.d.cfg.OutputTokens
	readable, err := reqctx.Items(covered, reqctx.Target{})
	if err != nil {
		return fmt.Errorf("read covered window items: %w", err)
	}
	var notes *event.DocRevision
	doc, found, err := s.log().Newest(s.ctx(), s.id, event.KindDocRevision, e.CoversTo)
	if err != nil {
		return fmt.Errorf("read notes at seq %d: %w", e.CoversTo, err)
	}
	if found {
		body, err := event.Decode[event.DocRevision](doc.Body)
		if err != nil {
			return fmt.Errorf("decode notes at seq %d: %w", doc.Seq, err)
		}
		notes = &body
	}
	caller := s.d.cfg.Model
	if caller == nil {
		caller = agentloop.Call
	}
	threshold := s.compactAt()
	if fit := int(float64(route.Entry.ContextWindow) * windowShare); fit > 0 && (threshold <= 0 || fit < threshold) {
		// Clear the trigger without losing headroom on a smaller fallback route.
		threshold = fit
	}
	summaryInput, summaryOutput := s.summaryBudget()
	in := compact.Input{
		Session: s.id, CoversTo: e.CoversTo, Window: window, Source: covered, Readable: readable,
		Model: route, Threshold: threshold, Notes: notes, NotesSeq: doc.Seq,
		TurnInputs: coveredTurnInputs(s.state, e.CoversTo), Log: s.log(), Models: caller, Summarize: s.summarize,
		SummaryInputTokens: summaryInput, SummaryOutputTokens: summaryOutput,
		Estimate: func(name compact.Name, res compact.Result) (int, error) {
			cp := event.Checkpoint{Method: event.Method(name), CoversToSeq: e.CoversTo,
				WindowHead: &head, WindowItems: res.WindowItems, Provider: res.Provider, Frames: len(res.Frames)}
			return estimateCompaction(cp, res, tail, route)
		},
	}
	before := window
	if len(tail) > 0 {
		before, err = reqctx.Build(current, s.window, target)
		if err != nil {
			return fmt.Errorf("build request before compaction: %w", err)
		}
	}
	tokensBefore := modelcall.RouteRequestTokens(before, route)
	name, res, attempts, ok := s.d.compaction.Run(s.ctx(), in, order)
	if err := s.ctx().Err(); err != nil {
		return err
	}
	var spent event.Usage
	for _, attempt := range attempts {
		if attempt.Usage != nil {
			spent = addUsage(spent, *attempt.Usage)
		}
	}
	if !ok {
		methods := make([]event.Method, len(order))
		for i, name := range order {
			methods[i] = event.Method(name)
		}
		return s.write(event.KindCompactionFailed, event.CompactionFailed{Order: methods, Attempts: attempts, Usage: spent,
			Reason: "no method of the order produced a checkpoint"})
	}
	if res.WindowItems == nil {
		res.WindowItems = []event.Item{}
	}
	cp := event.Checkpoint{
		Method: event.Method(name), CoversToSeq: e.CoversTo, CoreState: core.EncodeState(st),
		WindowHead: &head, WindowItems: res.WindowItems, Provider: res.Provider, Frames: len(res.Frames),
		TokensBefore: tokensBefore, TokensAfter: res.TokensAfter, Usage: &spent, Attempts: attempts, Totals: f.totals,
	}
	if cp.Totals.ChangedFiles == nil {
		cp.Totals.ChangedFiles = []string{}
	}
	if f.turn.Turn > 0 {
		cp.Turn = &f.turn
	}
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, cp)
	if err != nil {
		return err
	}
	ev.Raw = res.Raw
	if _, err := s.log().WriteFramed(s.ctx(), s.id, s.lease.epoch, ev, res.Frames); err != nil {
		return fmt.Errorf("write %s: %w", ev.Kind, err)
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
			if turn.ModelID == route.Model.ID && turn.Provider == route.Provider && turn.API == string(route.Model.Endpoint.Kind) {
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

func estimateCompaction(cp event.Checkpoint, res compact.Result, tail []event.Event, route modelcall.Route) (int, error) {
	candidate := reqctx.Window{Checkpoint: &cp, CheckpointRaw: res.Raw, Events: tail}
	if err := candidate.SetFrames(res.Frames); err != nil {
		return 0, err
	}
	req, err := reqctx.Build(*cp.WindowHead, candidate, requestTarget(route))
	if err != nil {
		return 0, err
	}
	return modelcall.RouteRequestTokens(req, route), nil
}

// summaryBudget reserves room for a reply in the largest known route's window.
// Smaller routes that fit still get tried first.
func (s *session) summaryBudget() (input, output int) {
	var window int
	for _, route := range s.routes {
		window = max(window, route.Entry.ContextWindow)
	}
	output = s.d.cfg.OutputTokens
	if window > 0 {
		output = min(output, max(1, window/8))
		// A tiny known window still has a bound; zero would allow an unbounded transcript.
		input = max(1, window-output)
	}
	return input, output
}

// summarize keeps soft compaction on the definition's model fallback path.
func (s *session) summarize(ctx context.Context, req modelcall.Request) (string, event.Usage, error) {
	if s.setupErr != nil {
		return "", event.Usage{}, s.setupErr
	}
	req.Time = s.d.cfg.ModelTime
	// Summary requests contain only text, so their estimate does not depend on the API kind.
	size := modelcall.RequestTokens(req, "") + req.OutputTokens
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
