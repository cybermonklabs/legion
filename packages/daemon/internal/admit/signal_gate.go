package admit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// UseSignals registers read, which answers the signals this pass admits new runs by at the moment
// of the pass: the snapshot of each signal's reading and limit (signals.Snapshot), and whether
// admission by signals is on. Each pass asks it once, before it judges the line (promoteHolds), so
// a change is in force from the next pass on. The snapshot's At is the moment of the pass. read
// reads through the pass's own transaction tx, so it sees what the fact that started the pass
// wrote, and an error it answers ends the pass with that error, which rolls the fact back.
//
// Where it answers false, or no function is registered, the pass admits ordinary new runs
// below the ceiling. The daemon registers its live reader at boot and reads the switch there.
// Where it answers true, the pass decides those runs in the rule's SignalsMode (passGate.mode).
// A permitted continuation never reaches signals, and a signal never takes a holder's slot.
//
// It registers read alone, with no live signals and no deadline beside it: no pass keeps a record
// of changes or a deadline, a report or a turn edge keeps no mark of the series-moved rule, and
// every firing of a deadline runs its pass.
func (a *Admission) UseSignals(read func(ctx context.Context, tx pgx.Tx, at time.Time) (signals.Snapshot, bool, error)) {
	a.signalRead, a.live, a.armDeadline = read, nil, nil
}

// passGate is what one admission pass reads once, before it judges the line, and every judgement
// of the pass shares: the kind of the fact whose pass it is, and the signals it admits new runs by
// (UseSignals) with whether admission by signals is on.
type passGate struct {
	kind      signals.PassKind
	bySignals bool
	snapshot  signals.Snapshot
}

// mode is the mode the pass decides ordinary new runs in under rule: the rule's
// (record.SlotRule.SignalsMode) where admission by signals is on, and signals.Off, the ceiling
// alone, where it is off. The tick's bar on new runs (signals.StartsNewRuns, promoteHolds) and
// each new run's verdict (capHold) both read it, so the two judge the pass in one mode.
func (g passGate) mode(rule record.SlotRule) signals.Mode {
	if !g.bySignals {
		return signals.Off
	}
	return rule.SignalsMode(g.snapshot.Mode)
}

// gateFor reads the signals through the pass's transaction at the later of the admission
// clock and the firing deadline. commitDeadline explains why the firing is a lower bound.
func (a *Admission) gateFor(ctx context.Context, tx pgx.Tx, kind signals.PassKind, firing time.Time) (passGate, error) {
	gate := passGate{kind: kind}
	if a.signalRead == nil {
		return gate, nil
	}
	at := a.now()
	if at.Before(firing) {
		at = firing
	}
	snapshot, bySignals, err := a.signalRead(ctx, tx, at)
	if err != nil {
		return passGate{}, fmt.Errorf("read the signals of the %s pass at %s: %w", kind, at.Format(time.RFC3339), err)
	}
	gate.snapshot, gate.bySignals = snapshot, bySignals
	gate.snapshot.At = at
	return gate, nil
}

// asEvent is the gate as the pass of an event judges it, whatever kind of pass reads it: the stall
// measure asks whether the line could move, which a tick's own bar on a new run must not answer
// for it.
func (g passGate) asEvent() passGate {
	g.kind = signals.PassEvent
	return g
}
