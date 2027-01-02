package supervise

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

type owedClaimWrite struct {
	reports      []owedReport
	retire       string
	completion   PhaseCompletion
	after        afterRecord
	startRefusal taskStartRefusal
}

type taskStartRefusal struct {
	binding                 string
	generation              uint64
	checkoutNeedsScopeProof bool
}

func (m *Machine) withOwedTaskStartRefusal(ctx context.Context) context.Context {
	if m.owedWrite != nil && m.owedWrite.startRefusal.binding != "" {
		return context.WithValue(ctx, refusedTaskStart{}, m.owedWrite.startRefusal)
	}
	return ctx
}

// WriteOwedTaskStartRefusal records an unwritten start before recovery tries to settle its binding.
func (m *Machine) WriteOwedTaskStartRefusal(ctx context.Context, generation uint64) error {
	m.mu.Lock()
	defer m.unlock()
	if m.claim.Generation != generation || m.owedWrite == nil {
		return nil
	}
	refusal := m.owedWrite.startRefusal
	if refusal.binding == "" || refusal.generation != generation {
		return nil
	}
	return m.persist(ctx)
}

type owedReport struct {
	state ClaimState
	claim Claim
	// ifOver makes the report only where the write that lands leaves the claim over (overWrite), with that mark.
	ifOver bool
}

const owedWriteLine = "supervise: a claim write the database did not take"

const repairedWriteLine = "supervise: a claim write landed, so the claim write the database did not take is owed no longer"

const RefusedWriteLine = "supervise: a claim write the store refused"

const claimWriteAgainLine = "supervise: a claim write the bound cut short; making it again in this decision"

func (m *Machine) oweWrite(method string, err error) {
	if m.owedWrite == nil {
		m.owedWrite = &owedClaimWrite{}
	}
	m.logStoreFailure(m.ctx, err, slog.LevelWarn, storeFailureLines{owedWriteLine, owedWriteLine}, "store", method, "owed", true)
}

func (m *Machine) claimWriteFailed(method string, err error) error {
	if err != nil && m.sortWriteFailure(method, err) == WriteOwed {
		m.oweWrite(method, err)
	}
	return err
}

func (m *Machine) writeFailed(method string, err error) error {
	if err != nil {
		m.sortWriteFailure(method, err)
	}
	return err
}

func (m *Machine) sortWriteFailure(method string, err error) WriteFailure {
	kind := writeFailureOf(err)
	if kind == WriteRefused {
		m.refusedWrite(method, err)
	}
	return kind
}

func (m *Machine) refusedWrite(method string, err error, more ...any) {
	if m.refusal != nil {
		return
	}
	sqlstate, constraint := refusalOf(err)
	m.refusal = &claimRefusal{store: method, err: err}
	if superseded := supersededBy(err); superseded != nil {
		m.logSuperseded(superseded)
		return
	}
	attrs := append([]any{"store", method, "stored", m.rowState, "refused", m.claim.State,
		"generation", m.claim.Generation, "sqlstate", sqlstate, "constraint", constraint, "error", err}, more...)
	m.log.Error(RefusedWriteLine, attrs...)
	if m.deps.ClaimWriteRefused != nil {
		m.deps.ClaimWriteRefused(WriteRefusal{Claim: copyClaim(m.claim), Store: method, Stored: m.rowState,
			SQLState: sqlstate, Constraint: constraint, Err: err})
	}
}

func (m *Machine) oweDurableState(state ClaimState) {
	if m.owedWrite == nil {
		return
	}
	m.owedWrite.reports = append(m.owedWrite.reports, owedReport{state: state, claim: copyClaim(m.claim)})
}

func (m *Machine) repair(ctx context.Context) {
	if m.owedWrite == nil {
		return
	}
	if m.owedWrite.retire == "" {
		if !m.repairWrite(ctx) {
			return
		}
	}
	if m.owedWrite != nil && m.owedWrite.retire != "" {
		m.repairRetirement(ctx)
	}
}

func (m *Machine) repairWrite(ctx context.Context) bool {
	var method string
	var err error
	if m.claim.Pending != nil {
		method = m.pendingWriteMethod()
		err = m.putClaimAndPending(ctx)
	} else {
		method = m.claimWriteMethod()
		err = m.putClaim(ctx)
	}
	if err == nil {
		return true
	}
	m.repairFailed(method, err)
	return false
}

func (m *Machine) repairRetirement(ctx context.Context) {
	id, c := m.owedWrite.retire, m.stored()
	if completion := m.owedWrite.completion; completion.Revision != 0 && completion.Revision == c.WorkRevision && completion.Session == c.Session {
		c.CompletedPhase = completion
		c.CompletionWrite = completion
	}
	err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) { return m.deps.Store.RetireDelivery(ctx, c, id) })
	switch {
	case err == nil:
		m.confirmWork(c.WorkAdvance)
		if c.CompletionWrite.Revision != 0 {
			m.claim.CompletedPhase = c.CompletionWrite
		}
		m.retirementLanded(ctx, c.State, c.TurnOutcomes)
	case errors.Is(err, ErrNoSuchDelivery):
		m.log.Warn("supervise: the owed retirement's delivery is no longer in the row; the claim write it carried is made alone",
			"delivery", id, "error", err)
		m.owedWrite.retire = ""
		m.repairWrite(ctx)
	case errors.Is(err, ErrOtherDelivery):
		m.dropOwedWrite("RetireDelivery", err)
	default:
		m.recorded(ctx, err)
		m.repairFailed("RetireDelivery", err)
	}
}

func (m *Machine) repairFailed(method string, err error) {
	if writeFailureOf(err) == WriteOwed {
		m.oweWrite(method, err)
		return
	}
	m.dropOwedWrite(method, err)
}

func (m *Machine) armPauseOwedRetry() {
	if !m.pauseRetryOwed() {
		return
	}
	if a, armed := m.timers[TimerPause]; armed {
		if fired, ok := m.Deciding().(Timer); !ok || fired.Kind != TimerPause || fired.Seq != a.seq {
			return
		}
	}
	m.arm(TimerPause, m.deps.Timeouts.Probe, "")
}

func (m *Machine) pauseRetryOwed() bool {
	if m.owedWrite != nil && m.pauseOwed != 0 {
		return true
	}
	return m.cutShortEnd != nil && m.endCutStartShort(*m.cutShortEnd)
}

func (m *Machine) dropOwedWrite(method string, err error) {
	m.refusedWrite(method, err, "droppedReports", len(m.owedWrite.reports))
	m.owedWrite = nil
}

func (m *Machine) settleOwedWrite(ctx context.Context, method string) {
	if m.owedWrite == nil {
		return
	}
	reports, retire, completion, after := m.owedWrite.reports, m.owedWrite.retire, m.owedWrite.completion, m.owedWrite.after
	m.owedWrite = nil
	if retire != "" {
		m.owedWrite = &owedClaimWrite{retire: retire, completion: completion}
	}
	m.log.Info(repairedWriteLine, "store", method, "state", m.claim.State)
	m.act(ctx, after)
	m.makeOwedReports(reports)
}

func (m *Machine) makeOwedReports(reports []owedReport) {
	for _, r := range reports {
		if r.claim.Generation != m.claim.Generation {
			m.log.Info("supervise: an owed report is dropped; the claim has left the generation it was owed at",
				"state", r.state, "generation", r.claim.Generation)
			continue
		}
		if r.ifOver {
			if !ClaimOver(&m.claim) {
				continue
			}
			r.claim.Over = true
		}
		m.report(r.claim, r.state)
	}
}

type WriteFailure int

const (
	WriteOwed WriteFailure = iota + 1
	WriteRefused
)

func (f WriteFailure) String() string {
	switch f {
	case WriteOwed:
		return "owed"
	case WriteRefused:
		return "refused"
	default:
		return "none"
	}
}

type RowRefusedError struct {
	Rule string
	Err  error
}

func (e *RowRefusedError) Error() string {
	if e.Err == nil {
		return "the store refused the row (" + e.Rule + ")"
	}
	return e.Err.Error()
}

func (e *RowRefusedError) Unwrap() error { return e.Err }

const (
	RuleBigintFit     = "bigint-fit"
	RuleInt4Fit       = "int4-fit"
	RuleJSONEncode    = "json-encode"
	RuleWorkRevision  = "work-revision"
	RulePauseStop     = "pause-stop"
	RuleOtherDelivery = "other-delivery"
	RuleStaleWriter   = "stale-writer"
)

var errWritesWait = errors.New("supervise: the claim's writes wait out the probe interval after a refused write")

type WriteRefusal struct {
	Claim      Claim
	Store      string
	Stored     ClaimState
	SQLState   string
	Constraint string
	Err        error
}

func claimWriteFault(err error) *fault.Error {
	var rowErr *RowRefusedError
	code := ""
	switch {
	case errors.As(err, &rowErr):
		code = rowErr.Rule
		if code == "" || code == fault.WritesWait {
			code = "row_refused"
		}
	case errors.Is(err, errWritesWait):
		code = fault.WritesWait
	}
	return fault.PostgresCode(fault.ClaimWrite, code, err)
}

func writeFailureOf(err error) WriteFailure {
	if err == nil {
		return 0
	}
	switch claimWriteFault(err).Class {
	case fault.Transient:
		return WriteOwed
	case fault.Permanent, fault.CallerFault:
		return WriteRefused
	}
	return 0
}

func refusalOf(err error) (sqlstate, constraint string) {
	var rowErr *RowRefusedError
	if errors.As(err, &rowErr) {
		return "", rowErr.Rule
	}
	if errors.Is(err, ErrOtherDelivery) {
		return "", RuleOtherDelivery
	}
	return fault.SQLState(err), fault.ClaimWriteConstraint(err)
}
