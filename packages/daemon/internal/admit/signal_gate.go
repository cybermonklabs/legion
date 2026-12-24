package admit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (a *Admission) UseSignals(read func(ctx context.Context, tx pgx.Tx, at time.Time) (signals.Snapshot, bool, error)) {
	a.signalRead = read
}

type passGate struct {
	p0Bound   *int
	kind      signals.PassKind
	bySignals bool
	snapshot  signals.Snapshot
	flow      *flowPassGate
}

func (a *Admission) gateFor(ctx context.Context, tx pgx.Tx, kind signals.PassKind) (passGate, error) {
	bound, err := a.p0BoundAt(ctx, tx)
	if err != nil {
		return passGate{}, err
	}
	gate := passGate{p0Bound: bound, kind: kind, flow: new(flowPassGate)}
	if a.signalRead == nil && len(a.flow.targets) == 0 {
		return gate, nil
	}
	at := a.now()
	if len(a.flow.targets) != 0 {
		if gate.flow, err = a.readFlowGate(ctx, tx, at); err != nil {
			return passGate{}, err
		}
	}
	if a.signalRead == nil {
		return gate, nil
	}
	snapshot, bySignals, err := a.signalRead(ctx, tx, at)
	if err != nil {
		return passGate{}, fmt.Errorf("read the signals of the %s pass at %s: %w", kind, at.Format(time.RFC3339), err)
	}
	gate.snapshot, gate.bySignals = snapshot, bySignals
	gate.snapshot.At = at
	return gate, nil
}

func (g passGate) asEvent() passGate {
	g.kind = signals.PassEvent
	return g
}

func (a *Admission) readRankedRestartOpenings(ctx context.Context, tx pgx.Tx, gate *flowPassGate, line []record.LineEntry) error {
	if gate.openings != nil {
		return nil
	}
	for _, entry := range line {
		if entry.Kind == record.LineMemberRestart {
			var err error
			gate.openings, err = a.store.FlowOpeningsTx(ctx, tx, a.project)
			return err
		}
	}
	return nil
}

func (g *flowPassGate) opensRankedRestart(entry record.LineEntry) bool {
	return g != nil && entry.Kind == record.LineMemberRestart && g.openings[entry.Issue.Key].Opens(entry.Issue, entry.Holds)
}
