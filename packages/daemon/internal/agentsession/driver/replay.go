package driver

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) restoreReplay(loaded sessionlog.Snapshot) error {
	for _, group := range [...][]event.Event{loaded.Tail, loaded.Inputs, loaded.Calls} {
		for _, ev := range group {
			if err := ev.CheckLayout(); err != nil {
				return err
			}
		}
	}
	var err error
	var floor int64
	var baseFacts facts
	if loaded.Checkpoint != nil {
		s.faultSeq = loaded.Checkpoint.Seq
		if err := loaded.Checkpoint.CheckLayout(); err != nil {
			return err
		}
		cp, err := event.Decode[event.Checkpoint](loaded.Checkpoint.Body)
		if err != nil {
			return fmt.Errorf("checkpoint seq %d: %w", loaded.Checkpoint.Seq, err)
		}
		if cp.CoreStateVersion > core.StateVersion {
			return fmt.Errorf("%w: checkpoint seq %d holds core_state layout %d, newer than this release reads (%d)",
				event.ErrUnsupportedLayout, loaded.Checkpoint.Seq, cp.CoreStateVersion, core.StateVersion)
		}
		if s.state, err = core.Init(cp.CoreStateVersion, cp.CoreState); err != nil {
			return fmt.Errorf("checkpoint seq %d: %w", loaded.Checkpoint.Seq, err)
		}
		floor = cp.CoversToSeq
		baseFacts = factsOf(cp, s.state)
	} else {
		parent := ""
		if s.head.Spec.Parent != nil {
			parent = s.head.Spec.Parent.String()
		}
		s.state = core.State{}
		s.apply(core.Opened{Parent: parent})
	}
	if s.window, err = reqctx.Resume(loaded.Checkpoint, loaded.Tail); err != nil {
		return err
	}
	s.fed = floor
	s.origin, s.facts = snap{seq: floor, state: s.state, facts: baseFacts}, baseFacts
	s.state.Calls = slices.Clone(s.state.Calls)
	return nil
}

func (s *session) replay(loaded sessionlog.Snapshot) error {
	for _, ev := range slices.Concat(loaded.Calls, loaded.Tail) {
		s.index(ev)
	}
	s.refreshAllowed()
	s.terminal = terminalReplies(loaded.Tail)
	for _, ev := range loaded.Tail {
		if err := s.feed(ev, false, true); err != nil {
			return err
		}
	}
	return nil
}
func (s *session) feed(ev event.Event, act, inWindow bool) error {
	if ev.Seq <= s.fed {
		return nil
	}
	s.faultSeq = ev.Seq
	s.fed = ev.Seq
	if s.liveOwn(ev) {
		s.d.live.Committed(ev)
	}
	if !inWindow {
		switch ev.Kind {
		case event.KindCheckpoint:
			if err := s.window.Rebase(ev); err != nil {
				return fmt.Errorf("checkpoint seq %d: %w", ev.Seq, err)
			}
			s.refreshAllowed()
		case event.KindWorkspaceSet:
			set, err := event.Decode[event.WorkspaceSet](ev.Body)
			if err != nil {
				return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
			}
			s.workspace = set.Workspace
			s.window.Append(ev)
		default:
			s.window.Append(ev)
		}
		s.grow()
	}
	if err := s.observeManualCompaction(ev, act); err != nil {
		return err
	}
	s.index(ev)
	replay := s.decoded(ev)
	ce, err := s.translate(replay, s.facts.turn.Refusal)
	if err != nil {
		return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
	}
	if ce != nil {
		effects := s.apply(ce)
		if fenced, ok := ce.(core.CallsFenced); ok && act {
			var missing []core.Effect
			for _, call := range s.state.Calls {
				if call.Status == core.Started && s.startedOn[call.ID] == fenced.Incarnation.Executor &&
					s.startedIncarnation[call.ID] == fenced.Incarnation.ID {
					missing = append(missing, core.MarkMayHaveRun{Call: call.ID})
				}
			}
			effects = append(missing, effects...)
		}
		if act {
			s.queue = append(s.queue, effects...)
		}
	}
	if in, ok := ce.(core.Input); ok {
		replay.Event.Body = nil
		replay.wake = in.Wake
	}
	s.since = append(s.since, replay)
	s.facts.addOwned(replay, s.planned)
	switch ce.(type) {
	case core.Reply, core.Checkpoint:
		if act {
			s.stopAtCostLimit()
		}
	}
	if cp, ok := ce.(core.Checkpoint); ok {
		s.rebase(cp.CoversTo)
		s.forget(cp.CoversTo)
	}
	return nil
}

func (s *session) stopAtCostLimit() {
	t := s.facts.turn
	if !s.stopping && s.d.cfg.CostLimit > 0 && s.state.Phase == core.Running && s.state.Cancel == core.CancelNone &&
		int64(t.Turn) == s.state.Turn && t.Usage.CostUSD >= s.d.cfg.CostLimit {
		s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: s.state.Turn})...)
	}
}

func (s *session) liveOwn(ev event.Event) bool {
	return ev.Author == event.AuthorDriver && ev.Epoch == s.lease.epoch && ev.Kind != event.KindModelReply
}

func (s *session) flushLive(ctx context.Context) {
	if !s.wrote.Load() {
		return
	}
	evs, err := s.log().Range(ctx, s.id, s.fed+1, math.MaxInt64)
	if err != nil {
		s.d.cfg.Logger.Warn("driver: the live sink may lack events this lease wrote", "session", s.id, "after_seq", s.fed, "error", err)
		return
	}
	for _, ev := range evs {
		if s.liveOwn(ev) {
			s.d.live.Committed(ev)
		}
	}
}

func (s *session) index(ev event.Event) {
	switch ev.Kind {
	case event.KindToolPlanned:
		if p, err := event.Decode[event.ToolPlanned](ev.Body); err == nil {
			s.planned[core.CallID(p.CallID)] = p
		}
	case event.KindToolStarted:
		if st, err := event.Decode[event.ToolStarted](ev.Body); err == nil {
			s.startedOn[core.CallID(st.CallID)] = st.ExecutorID
			if s.startedIncarnation == nil {
				s.startedIncarnation = make(map[core.CallID]string)
			}
			s.startedIncarnation[core.CallID(st.CallID)] = st.ExecutorIncarnation
		}
	}
}

type replayEvent struct {
	event.Event
	wake   bool
	reply  *event.ModelReply
	result *event.ToolResult
}

func (s *session) decoded(ev event.Event) replayEvent {
	out := replayEvent{Event: ev}
	switch ev.Kind {
	case event.KindModelReply:
		if r, err := s.window.Reply(ev); err == nil {
			out.reply, out.Body = &r, nil
		}
	case event.KindToolResult:
		if r, err := s.window.Result(ev); err == nil {
			out.result, out.Body = &r, nil
		}
	}
	return out
}

func (e replayEvent) modelReply() (event.ModelReply, error) {
	if e.reply != nil {
		return *e.reply, nil
	}
	return event.Decode[event.ModelReply](e.Body)
}

func (e replayEvent) toolResult() (event.ToolResult, error) {
	if e.result != nil {
		return *e.result, nil
	}
	return event.Decode[event.ToolResult](e.Body)
}

func (s *session) at(seq int64) (core.State, facts) {
	st, f := s.origin.state, s.origin.facts
	f.seen = nil
	for _, ev := range s.since {
		if ev.Seq > seq {
			break
		}
		if ev.Kind == event.KindInput {
			st, _ = core.Step(st, core.Input{Seq: ev.Seq, Wake: ev.wake})
			continue
		}
		if ce, err := s.translate(ev, f.turn.Refusal); err == nil && ce != nil {
			st, _ = core.Step(st, ce)
		}
		f.addOwned(ev, s.planned)
	}
	return st, f
}

func (s *session) rebase(coversTo int64) {
	st, f := s.at(coversTo)
	s.origin = snap{seq: coversTo, state: st, facts: f}
	i := slices.IndexFunc(s.since, func(ev replayEvent) bool { return ev.Seq > coversTo })
	if i < 0 {
		i = len(s.since)
	}
	s.since = slices.Clone(s.since[i:])
}

func (s *session) forget(coversTo int64) {
	held := make(map[core.CallID]bool, len(s.state.Calls))
	for _, c := range s.state.Calls {
		held[c.ID] = true
	}
	maps.DeleteFunc(s.planned, func(id core.CallID, _ event.ToolPlanned) bool { return !held[id] })
	maps.DeleteFunc(s.replyCalls, func(id core.CallID, _ event.Item) bool { return !held[id] })
	maps.DeleteFunc(s.startedOn, func(id core.CallID, _ string) bool { return !held[id] })
	maps.DeleteFunc(s.startedIncarnation, func(id core.CallID, _ string) bool { return !held[id] })
	maps.DeleteFunc(s.terminal, func(seq int64, _ core.Fault) bool { return seq <= coversTo })
}
