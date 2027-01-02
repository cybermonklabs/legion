package driver

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// The agent definition's limits on a turn (agentdef's limits key), which the window head pins
// for the window as it pins the tools, so a driver that takes the session over keeps them.

// The reasons a model call's wait reaches LiveSink.Wait with: its model's token quota, shared by
// every driver on the log (Config.Pacer), or the provider's rate limit and its retry-after.
const (
	waitPacer       = "pacer"
	waitRateLimited = "rate_limited"
)

// modelSteps is the most model steps a turn may take: the definition's model_calls where it sets
// a lower number than the driver's MaxModelSteps, which no definition raises.
func (s *session) modelSteps() int {
	steps := s.d.cfg.MaxModelSteps
	if n := s.def.Limits.ModelCalls; n > 0 && n < steps {
		return n
	}
	return steps
}

// toolCallRefusal is why a call of the tool name in turn does not run, when the turn already
// planned as many calls as a tool_calls key covering name allows, or "" when it may run. Every
// planned call counts, refused ones too: once a key's count reaches its limit, it stays there.
func (s *session) toolCallRefusal(name string, turn int) string {
	limits := s.def.Limits.ToolCalls
	var planned map[string]int
	if s.facts.open && s.facts.turn.Turn == turn {
		planned = s.facts.turn.ToolCalls
	}
	for _, key := range slices.Sorted(maps.Keys(limits)) {
		if !agentdef.MatchTool(key, name) {
			continue
		}
		used := 0
		for called, n := range planned {
			if agentdef.MatchTool(key, called) {
				used += n
			}
		}
		if used >= limits[key] {
			return fmt.Sprintf("This turn reached its limit of %d calls of %s (limits.tool_calls in its agent definition), "+
				"so this call did not run.", limits[key], key)
		}
	}
	return ""
}

// turnDeadline is when the running turn reaches its definition's turn_seconds, counted from its
// turn_started, or zero when no such limit can stop it now.
func (s *session) turnDeadline() time.Time {
	t, st := s.facts.turn, s.state
	if s.def.Limits.TurnSeconds <= 0 || !s.facts.open || t.Started.IsZero() || int64(t.Turn) != st.Turn ||
		st.Phase != core.Running || st.Cancel != core.CancelNone || s.stopping {
		return time.Time{}
	}
	return t.Started.Add(time.Duration(s.def.Limits.TurnSeconds) * time.Second)
}

// stopAtTurnSeconds feeds LimitReached once the running turn passed its deadline, so the turn
// ends cost_limit with limit turn_seconds and its running calls are killed. A model call running
// then is stopped first, and its attempt recorded as cancelled, as a cancel request stops it; the
// loop comes back here once the call returns.
func (s *session) stopAtTurnSeconds() {
	at := s.turnDeadline()
	if at.IsZero() || s.d.cfg.Clock.Now().Before(at) {
		return
	}
	if s.model != nil {
		s.model.stop()
		return
	}
	s.limit = event.LimitTurnSeconds
	s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: s.state.Turn})...)
}

// stopAtDailyBudget feeds LimitReached when turn, which just started, belongs to a session whose
// budget key has spent its day's budget (Config.Budgets), so the turn ends cost_limit with limit
// budget before it calls a model. A key that no budget covers any longer stops every turn. Spend
// is what the log charged the key today, UTC, for the model calls of every session that carries
// it. The turn may still be starting here when a compaction call runs beside it, and its
// turn_started not yet read.
func (s *session) stopAtDailyBudget(turn int64) error {
	st := s.state
	key := s.head.Spec.BudgetKey
	if key == "" || s.stopping || st.Turn != turn || (st.Phase != core.Starting && st.Phase != core.Running) ||
		st.Cancel != core.CancelNone {
		return nil
	}
	if limit := s.d.cfg.Budgets.Limit(key); limit > 0 {
		spent, err := s.log().Spend(s.ctx(), key, time.Time{})
		if err != nil {
			return fmt.Errorf("read budget key %q's spend: %w", key, err)
		}
		if spent < limit {
			return nil
		}
	}
	s.limit = event.LimitBudget
	s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: turn})...)
	return nil
}

// turnTimer is a channel that fires at the running turn's deadline, or nil when there is none.
// It makes a new timer only when the deadline changes, so a loop that selects on it does not spin.
func (s *session) turnTimer() <-chan time.Time {
	at := s.turnDeadline()
	if !at.Equal(s.timerAt) {
		s.stopTurnTimer()
		s.timerAt = at
		if !at.IsZero() {
			s.timer = s.d.cfg.Clock.NewTimerAt(at)
		}
	}
	if s.timer == nil {
		return nil
	}
	return s.timer.C()
}

func (s *session) stopTurnTimer() {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer, s.timerAt = nil, time.Time{}
}
