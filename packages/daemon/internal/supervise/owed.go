package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

type owedClaimWrite struct {
	reports    []owedReport
	stops      []PauseStop
	retire     string
	completion PhaseCompletion
	after      afterRecord
}

type owedReport struct {
	state ClaimState
	claim Claim
}

const owedWriteLine = "supervise: a claim write the database did not take"

const repairedWriteLine = "supervise: a claim write the database did not take was made"

// RefusedWriteLine is the one message a claim write the rule refuses is logged under, at Error
// (refusedWrite): the store, the server or the driver judged the row memory holds, so the same
// write fails again for as long as memory holds it (fault.ClaimWrite). Its attributes are
// the store call, the state the row last held (Machine.rowState), the state memory held at the
// refusal, the claim's generation, the SQLSTATE (empty for a refusal the store made in Go, and for
// a retirement it refused over another delivery), the constraint the server names or the store's
// rule word (RowRefusedError.Rule, RuleOtherDelivery; refusalOf), and the error; a refused repair
// adds what the dropped mark held. It is pinned as a constant for the reason owedWriteLine is: a
// search for it is the search for every refused claim write, and each one is a defect of the
// daemon or of its schema that a person has to read. It is exported because the
// claim-write-refused notice names it whole, for its controller to find (workflow's
// claimWriteRefusedReason), so the line logged and the line named are one constant.
const RefusedWriteLine = "supervise: a claim write the store refused"

const claimWriteAgainLine = "supervise: a claim write the bound cut short; making it again in this decision"

func (m *Machine) oweWrite(method string, err error) {
	if m.owedWrite == nil {
		m.owedWrite = &owedClaimWrite{}
	}
	if errors.Is(err, context.Canceled) && m.ctx.Err() != nil {
		m.log.Info(owedWriteLine, "store", method, "error", err, "owed", true)
		return
	}
	m.log.Warn(owedWriteLine, "store", method, "error", err, "owed", true)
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
	if m.owedWrite.retire == "" || len(m.owedWrite.stops) > 0 {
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
	err := m.writeClaim(ctx, func(ctx context.Context) error { return m.deps.Store.RetireDelivery(ctx, c, id) })
	switch {
	case err == nil:
		m.confirmWork(c.WorkAdvance)
		if c.CompletionWrite.Revision != 0 {
			m.claim.CompletedPhase = c.CompletionWrite
		}
		m.retirementLanded(ctx, c.State)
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

func (m *Machine) dropOwedWrite(method string, err error) {
	m.refusedWrite(method, err, "droppedReports", len(m.owedWrite.reports), "droppedStops", len(m.owedWrite.stops))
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
	m.log.Info(repairedWriteLine, "store", method)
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
		m.report(r.claim, r.state)
	}
}

// WriteFailure is the disposition of a failed claim write under fault.ClaimWrite. The zero value is no
// failure: the kind of a nil error.
type WriteFailure int

const (
	// WriteOwed is a failure that can end while memory stays as it is: the database or the schema
	// failed, not the row memory holds. Memory keeps its state, and the write is made again at the
	// claim's next decision (repair).
	WriteOwed WriteFailure = iota + 1
	// WriteRefused is a failure the row memory holds caused: the server, the store or the driver
	// judged it, so the same write fails again for as long as memory holds it.
	WriteRefused
)

// String is the kind's word, for a log line and a test's message.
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

// RowRefusedError is a claim write the store refused itself, in Go, before it sent a statement:
// a value that fits no column of its type, a value whose JSON does not encode, and a pause's stop
// whose records the store does not take. The store judged the row memory holds, as a server's CHECK
// does, so fault.ClaimWrite refuses it; without the type it would carry no
// SQLSTATE, the rule would owe it, and the repair would make the same refused write at every
// decision of the claim. Rule is a short stable word naming the check (RuleBigintFit, RuleInt4Fit,
// RuleJSONEncode, RulePauseStop), which stands where a server's refusal names its constraint
// (refusalOf). Err is the store's own error, which this one wraps.
type RowRefusedError struct {
	Rule string
	Err  error
}

// Error is the store's own error's text.
func (e *RowRefusedError) Error() string {
	if e.Err == nil {
		return "the store refused the row (" + e.Rule + ")"
	}
	return e.Err.Error()
}

// Unwrap is the store's own error.
func (e *RowRefusedError) Unwrap() error { return e.Err }

// The rule words of the store's own refusals (RowRefusedError.Rule), and of the one refusal of the
// store's that no RowRefusedError carries (RuleOtherDelivery).
const (
	// RuleBigintFit is a uint64 past the bigint column that holds it.
	RuleBigintFit = "bigint-fit"
	// RuleInt4Fit is an int past the integer column that holds it, which the store checks before
	// the statement so the driver's own refusal of the value (pgx's pgtype) is never reached.
	RuleInt4Fit = "int4-fit"
	// RuleJSONEncode is a value of a json or jsonb column that encoding/json does not encode.
	RuleJSONEncode = "json-encode"
	// RuleWorkRevision is a work operation or completion that no longer matches the stored revision.
	RuleWorkRevision = "work-revision"
	// RulePauseStop is a project pause's stop whose records the store does not take
	// (Deps.PauseStopped): a stop that names no claim, a backstop of another issue or role, a
	// lock of no issue key, a pause no row holds.
	RulePauseStop = "pause-stop"
	// RuleOtherDelivery is a retirement the store refused because the claim's row holds another
	// delivery than the one the retirement deletes (ErrOtherDelivery), which a repair's retirement
	// meets (repairRetirement). The store ran its statements to find that, so it is no refusal
	// made before a statement and no RowRefusedError carries it: refusalOf names it for the
	// sentinel.
	RuleOtherDelivery = "other-delivery"
)

var errWritesWait = errors.New("supervise: the claim's writes wait out the probe interval after a refused write")

// WriteRefusal is one claim write the rule refused, as the machine tells it
// (Deps.ClaimWriteRefused): the fields of RefusedWriteLine, and the claim the store refused, whose
// state and generation are the line's refused state and generation.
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
