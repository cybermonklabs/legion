package admit

import (
	"context"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type flowConfig struct {
	targets map[string]*big.Rat
	reasons func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)
}

func (a *Admission) UseFlowTargets(targets map[string]*big.Rat, reasons func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)) {
	a.flow = flowConfig{targets: targets, reasons: reasons}
}

type flowPosition struct {
	inFlight int
	limit    int
}

type flowPassGate struct {
	names     record.FlowSnapshot
	positions map[string]flowPosition
	openings  map[string]record.FlowOpening
}

func (a *Admission) readFlowGate(ctx context.Context, tx pgx.Tx, at time.Time) (*flowPassGate, error) {
	if len(a.flow.targets) == 0 {
		return nil, nil
	}
	holds, err := store.FlowHoldsTx(ctx, tx, a.project)
	if err != nil || !holds {
		return nil, err
	}
	var reasons map[string][]string
	if a.flow.reasons != nil {
		var err error
		reasons, err = a.flow.reasons(ctx, tx, at)
		if err != nil {
			return nil, err
		}
	}
	snapshot, err := a.store.FlowReadingsTx(ctx, tx, a.project, at, reasons)
	if err != nil {
		return nil, err
	}
	targets := snapshot.FlowTargets(a.flow.targets)
	positions := make(map[string]flowPosition, len(targets))
	for _, reading := range snapshot.Readings {
		repo := strings.ToLower(reading.Repo)
		if target := targets[repo]; target != nil && len(reading.Reasons) == 0 {
			positions[repo] = flowPosition{inFlight: reading.InFlight, limit: signals.FlowLimit(reading.Delivered, target)}
		}
	}
	if len(positions) == 0 {
		return nil, nil
	}
	openings, err := a.store.FlowOpeningsTx(ctx, tx, a.project)
	if err != nil {
		return nil, err
	}
	snapshot.Runs, snapshot.Readings = nil, nil
	return &flowPassGate{names: snapshot, positions: positions, openings: openings}, nil
}

func (g *flowPassGate) repository(repo string) string {
	return strings.ToLower(g.names.Repository(repo))
}

func (g *flowPassGate) holds(entry record.LineEntry) bool {
	if g == nil || entry.Issue.Repo == "" || (!promotedFlowKind(entry.Kind) && entry.Kind != record.LineMemberRestart) {
		return false
	}
	position, on := g.positions[g.repository(entry.Issue.Repo)]
	return on && position.inFlight >= position.limit && g.openings[entry.Issue.Key].Opens(entry.Issue, entry.Holds)
}

func promotedFlowKind(kind record.LineKind) bool {
	return kind == record.LineQueuedRoot || kind == record.LineFirstPhase
}

func (a *Admission) openPromotedFlowRun(ctx context.Context, tx pgx.Tx, gate *flowPassGate, entry record.LineEntry, now time.Time) error {
	if !promotedFlowKind(entry.Kind) {
		return nil
	}
	return a.openAdmissionFlowRun(ctx, tx, gate, entry.Issue, now, entry.Holds)
}

func (a *Admission) openAdmissionFlowRun(ctx context.Context, tx pgx.Tx, gate *flowPassGate, issue record.Issue, now time.Time, holds bool) error {
	id, err := a.store.OpenFlowRun(ctx, tx, issue, now, "admission", holds)
	if err != nil || id == 0 || gate == nil {
		return err
	}
	delete(gate.openings, issue.Key)
	repo := gate.repository(issue.Repo)
	if position, on := gate.positions[repo]; on {
		position.inFlight++
		gate.positions[repo] = position
	}
	return nil
}

type memberReturnPolicy struct {
	gate   *flowPassGate
	ranked bool
}

func (g *flowPassGate) ranksMemberRestart(issue record.Issue) bool {
	if g == nil || issue.Repo == "" {
		return false
	}
	_, on := g.positions[g.repository(issue.Repo)]
	return on && g.openings[issue.Key].Opens(issue, false)
}

func (a *Admission) FlowPendingVersion() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stamps
}

func (a *Admission) FlowPendingIssues() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) == 0 {
		return nil
	}
	keys := make([]string, 0, len(a.pending))
	for key := range a.pending {
		keys = append(keys, key)
	}
	return keys
}

func (a *operation) changeFlowHolds(ctx context.Context, tx pgx.Tx, change intake.FlowHoldsChanged) ([]string, *intake.Refusal, error) {
	if err := store.RecordFlowHoldsTx(ctx, tx, a.project, change.Holds, change.By, change.Reason, change.At); err != nil {
		return nil, nil, err
	}
	_, released, err := a.promote(ctx, tx)
	return released, nil, err
}

// PromoteFlowWrites completes an exclusive repository-follow transaction, which does not have
// an intake handler chain. It pays one pass for the whole batch if any correction moved a run.
func (a *Admission) PromoteFlowWrites(ctx context.Context, tx pgx.Tx) error {
	if !record.TakeFlowOpportunity(ctx) {
		return nil
	}
	ctx = a.OpenFact(ctx)
	ctx = context.WithValue(ctx, factReadsKey{}, new(int))
	op := operation{Admission: a, fact: factRun{name: "repository follow", began: a.now()}}
	_, released, err := op.promoteWritten(ctx, tx)
	if err != nil {
		return err
	}
	if err := op.endPass(ctx, tx, released, false, true); err != nil {
		return err
	}
	op.endFact(ctx)
	return a.SettleFact(ctx, tx)
}
