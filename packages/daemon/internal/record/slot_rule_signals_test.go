package record

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/signals"
)

// signalsRule is the rule that admits below P0 by signals, as a value of the test's own: the
// daemon's own rule with the start of a P0 issue outside the cap and a mode of admission
// (Signals), signals with the cap as a ceiling.
func signalsRule() SlotRule {
	return ruleWith("signals", func(rule *SlotRule) { rule.StartsNow, rule.Signals = true, signals.Ceiling })
}

// The daemon's own rule, and the zero rule that names none, name no mode of admission by signals
// (Signals), so no signal is read for them unless the caller's snapshot names a mode.
func TestTheDaemonsRuleNamesNoSignalsMode(t *testing.T) {
	t.Parallel()
	if MainRule.Signals != signals.Off || (SlotRule{}).OrMain().Signals != signals.Off {
		t.Errorf("the daemon's own rule admits by signals (%q), and it reads none", MainRule.Signals)
	}
}

// SignalsLet is signals.Decide in the rule's own mode, else in the snapshot's: a signal rule admits
// by its own mode whatever the snapshot's, and the daemon's own rule admits by signals only where
// its caller's snapshot names a mode, with MainRule and no other change. A tick starts nothing
// below P0 in either, an event does while no signal that has a limit binds, and the cap is the cap
// where no mode is named.
func TestASignalRuleDecidesInItsOwnModeAndTheDaemonsRuleInTheSnapshots(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.November, 25, 10, 30, 0, 0, time.UTC)
	killsAt := func(value float64) signals.Snapshot {
		return signals.Snapshot{At: now, Readings: map[string]signals.Reading{
			signals.Kills: {Value: signals.Value{Recorded: true, Value: value}, Limit: new(2.0)},
		}}
	}
	binding, under := killsAt(2), killsAt(1)
	moded := func(s signals.Snapshot, mode signals.Mode) signals.Snapshot {
		s.Mode = mode
		return s
	}
	ceilingRule := signalsRule()
	for _, tc := range []struct {
		name   string
		rule   SlotRule
		kind   signals.PassKind
		s      signals.Snapshot
		capped int
		want   signals.Verdict
	}{
		{"main with a snapshot that names no mode: the cap, at a tick too", MainRule, signals.PassTick, binding, 2, signals.Starts},
		{"the zero rule is the daemon's own", SlotRule{}, signals.PassEvent, binding, 2, signals.Starts},
		{"main with a snapshot that names no mode and a full cap", MainRule, signals.PassEvent, under, 3, signals.HeldByCap},
		{"main in the snapshot's ceiling mode, a signal at its limit, an event", MainRule, signals.PassEvent, moded(binding, signals.Ceiling), 2, signals.HeldBySignal},
		{"main in the snapshot's ceiling mode, every signal under, an event", MainRule, signals.PassEvent, moded(under, signals.Ceiling), 2, signals.Starts},
		{"main in the snapshot's ceiling mode, every signal under, a deadline", MainRule, signals.PassDeadline, moded(under, signals.Ceiling), 2, signals.Starts},
		{"main in the snapshot's ceiling mode, every signal under, a tick", MainRule, signals.PassTick, moded(under, signals.Ceiling), 2, signals.HeldByTick},
		{"signals, a signal at its limit, an event", ceilingRule, signals.PassEvent, binding, 2, signals.HeldBySignal},
		{"signals, every signal under, an event", ceilingRule, signals.PassEvent, under, 2, signals.Starts},
		{"signals, every signal under, a deadline", ceilingRule, signals.PassDeadline, under, 2, signals.Starts},
		{"signals, every signal under, a tick", ceilingRule, signals.PassTick, under, 2, signals.HeldByTick},
		{"signals, the holders at the ceiling", ceilingRule, signals.PassEvent, under, 3, signals.HeldByCap},
	} {
		if got := tc.rule.SignalsLet(tc.kind, tc.s, tc.capped, 3); got != tc.want {
			t.Errorf("%s: %q decides %q for an entry below P0 at a pass of kind %q with %d holders, want %q",
				tc.name, tc.rule.Name, got, tc.kind, tc.capped, tc.want)
		}
	}
}
