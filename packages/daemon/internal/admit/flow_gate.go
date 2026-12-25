package admit

import (
	"context"
	"maps"
	"math/big"
	"slices"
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
	wake    func(uint64, time.Time)
}

func (a *Admission) UseFlowTargets(targets map[string]*big.Rat, reasons func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)) {
	a.flow.targets, a.flow.reasons = targets, reasons
}

func (a *Admission) UseFlowWake(wake func(uint64, time.Time)) {
	a.flow.wake = wake
}

func (a *Admission) reportFlowWake(ctx context.Context, gate *flowPassGate) {
	wake := a.flow.wake
	if wake == nil {
		return
	}
	var next time.Time
	if gate != nil {
		next = gate.deadline
	}
	pass := a.passes.Add(1)
	afterCommit(ctx, func() { wake(pass, next) })
}

type flowPassGate struct {
	names    record.FlowSnapshot
	readings map[string]record.FlowReading
	openings map[string]record.FlowOpening
	deadline time.Time
	holds    bool
	held     map[string]struct{}
}

func (a *Admission) readFlowGate(ctx context.Context, tx pgx.Tx, at time.Time) (*flowPassGate, error) {
	holds, err := store.FlowHoldsTx(ctx, tx, a.project)
	if err != nil {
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
	targets := snapshot.SetTargetHours(a.flow.targets)
	gate := &flowPassGate{deadline: a.flowAgeOut(snapshot, targets, at), holds: holds, names: snapshot}
	gate.readings = make(map[string]record.FlowReading, len(snapshot.Readings))
	needsOpenings := false
	for _, reading := range snapshot.Readings {
		gate.readings[strings.ToLower(reading.Repo)] = reading
		needsOpenings = needsOpenings || holds && reading.Limit != nil && len(reading.Reasons) == 0
	}
	gate.names.Runs, gate.names.Readings = nil, nil
	if needsOpenings {
		if gate.openings, err = a.store.FlowOpeningsTx(ctx, tx, a.project); err != nil {
			return nil, err
		}
	}
	return gate, nil
}

func (a *Admission) flowAgeOut(snapshot record.FlowSnapshot, targets map[string]*big.Rat, at time.Time) time.Time {
	if a.flow.wake == nil {
		return time.Time{}
	}
	return snapshot.NextAgeOut(targets, at)
}

func (a *Admission) reportPausedFlowWake(ctx context.Context, tx pgx.Tx, kind signals.PassKind) error {
	if kind == signals.PassTick || a.flow.wake == nil {
		return nil
	}
	gate := new(flowPassGate)
	if len(a.flow.targets) != 0 {
		at := a.now()
		snapshot, err := a.store.FlowReadingsTx(ctx, tx, a.project, at, nil)
		if err != nil {
			return err
		}
		gate.deadline = a.flowAgeOut(snapshot, snapshot.SetTargetHours(a.flow.targets), at)
	}
	a.reportFlowWake(ctx, gate)
	return nil
}

func (g *flowPassGate) repository(repo string) string {
	return strings.ToLower(g.names.Repository(repo))
}

func (g *flowPassGate) hold(entry record.LineEntry, kind signals.PassKind) record.SlotPassedReason {
	if g == nil || entry.Issue.Repo == "" || !promotedFlowKind(entry.Kind) {
		return ""
	}
	reading := g.readings[g.repository(entry.Issue.Repo)]
	if !g.holds || reading.Limit == nil || len(reading.Reasons) != 0 || !g.openings[entry.Issue.Key].Opens(entry.Issue, entry.Holds) {
		return ""
	}
	if reading.AtLimit() {
		return record.PassedFlow
	}
	if kind == signals.PassTick {
		return record.PassedFlowTick
	}
	return ""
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
	id, err := a.store.OpenFlowRunID(ctx, tx, issue, now, "admission", holds)
	if err != nil || id == 0 || issue.Repo == "" {
		return err
	}
	return a.recordFlowStart(ctx, tx, gate, issue, id, now, record.FlowStart)
}

// RecordResumedFlowRun records the verification resume's direct start. The new run is already
// present in this transaction, so the reading taken now subtracts that start from its own count.
func (a *Admission) RecordResumedFlowRun(ctx context.Context, tx pgx.Tx, issue record.Issue, id int64, at time.Time) error {
	if issue.Repo == "" {
		return nil
	}
	return a.recordFlowStart(ctx, tx, nil, issue, id, at, record.FlowResumeStart)
}

func (a *Admission) recordFlowStart(ctx context.Context, tx pgx.Tx, gate *flowPassGate, issue record.Issue, id int64, at time.Time, decision record.FlowDecision) error {
	if gate == nil {
		gate = new(flowPassGate)
	}
	if gate.readings == nil {
		read, err := a.readFlowGate(ctx, tx, at)
		if err != nil {
			return err
		}
		*gate = *read
		repo := gate.repository(issue.Repo)
		reading := gate.readings[repo]
		reading.InFlight = max(0, reading.InFlight-1)
		gate.readings[repo] = reading
	}
	repo := gate.repository(issue.Repo)
	reading := gate.readings[repo]
	if reading.Repo == "" {
		reading.Repo = gate.names.Repository(issue.Repo)
	}
	if err := a.writeFlowDecision(ctx, tx, gate.holds, reading, issue.Key, decision, &id, at); err != nil {
		return err
	}
	delete(gate.openings, issue.Key)
	delete(gate.held, issue.Key)
	reading.InFlight++
	gate.readings[repo] = reading
	return nil
}

func (a *Admission) recordFlowHold(ctx context.Context, tx pgx.Tx, gate *flowPassGate, issue record.Issue, at time.Time) error {
	if _, seen := gate.held[issue.Key]; seen {
		return nil
	}
	if gate.held == nil {
		gate.held = make(map[string]struct{})
	}
	gate.held[issue.Key] = struct{}{}
	reading := gate.readings[gate.repository(issue.Repo)]
	first, err := record.MarkFlowHeld(ctx, tx, a.project, issue.Key, reading.Repo, at)
	if err != nil || !first {
		return err
	}
	return a.writeFlowDecision(ctx, tx, gate.holds, reading, issue.Key, record.FlowHold, nil, at)
}

func (a *Admission) writeFlowDecision(ctx context.Context, tx pgx.Tx, holds bool, r record.FlowReading, issue string, decision record.FlowDecision, run *int64, at time.Time) error {
	entry, err := record.WriteFlowEntry(ctx, tx, a.project, decision, record.FlowEntry{
		At: at, Issue: issue, RunID: run, Repo: r.Repo, InFlight: r.InFlight, Delivered: r.Delivered,
		TargetHours: r.TargetHours, Limit: r.Limit, HoldsOn: holds, Known: len(r.Reasons) == 0, Reasons: r.Reasons,
	})
	if err != nil {
		return err
	}
	a.logOnCommit(ctx, "admit: flow "+entry.Kind, "entry_id", entry.ID, "issue", entry.Issue, "run_id", flowLogValue(entry.RunID),
		"repo", entry.Repo, "at", entry.At, "in_flight", entry.InFlight, "delivered", entry.Delivered,
		"target_hours", flowLogValue(entry.TargetHours), "flow_limit", flowLogValue(entry.Limit), "holds_on", entry.HoldsOn,
		"known", entry.Known, "reasons", entry.Reasons, "force", entry.Force, "resume", entry.Resume)
	return nil
}

func flowLogValue[T any](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}

func (a *Admission) refreshFlowOpenings(ctx context.Context, tx pgx.Tx, gate *flowPassGate, wrote bool) error {
	if gate.openings == nil || !wrote {
		return nil
	}
	var err error
	gate.openings, err = a.store.FlowOpeningsTx(ctx, tx, a.project)
	return err
}

func (a *operation) promoteFlowOpportunity(ctx context.Context, tx pgx.Tx, released []string, refusal *intake.Refusal) ([]string, error) {
	if !record.TakeFlowOpportunity(ctx) || a.fact.pass != nil && a.fact.pass.kind != signals.PassTick || refusal != nil {
		return released, nil
	}
	_, more, err := a.promoteWritten(ctx, tx)
	return append(released, more...), err
}

func (a *operation) wroteFlowEntries(ctx context.Context) bool {
	return record.FlowEntriesUnqueued(ctx)
}

func (a *Admission) clearStaleFlowHolds(ctx context.Context, tx pgx.Tx, gate *flowPassGate) error {
	return record.ClearFlowHoldsOutside(ctx, tx, a.project, slices.Collect(maps.Keys(gate.held)))
}

func (a *Admission) recordStartRefusal(ctx context.Context, tx pgx.Tx, gate passGate, held record.SlotHolders, issue record.Issue,
	reason record.SlotPassedReason, now time.Time,
) error {
	switch reason {
	case record.PassedFlow:
		return a.recordFlowHold(ctx, tx, gate.flow, issue, now)
	case record.PassedP0Bound:
		a.logOnCommit(ctx, P0BoundRefusalLine, "issue", issue.Key, "p0_holders", held.P0, "p0_bound", boundWords(gate.p0Bound),
			"other_holders", held.Capped, "cap", a.cap)
	}
	return nil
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
	if !change.Holds {
		if err := record.ClearFlowHoldsOutside(ctx, tx, a.project, nil); err != nil {
			return nil, nil, err
		}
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
