package requestkit

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type PlannedStep struct {
	Route  *core.ApiRoute `json:"-" dispatch:"private"`
	Path   string         `json:"-" dispatch:"private"`
	Values core.StepPath  `json:"-" dispatch:"private"`
	Body   []byte         `json:"-" dispatch:"private"`
	Call   CommandCall    `json:"-" dispatch:"private"`
}

const (
	ReasonTargetNotReadable core.StepReason = "TARGET_NOT_READABLE"
	ReasonInputRefused      core.StepReason = "INPUT_REFUSED"
	reasonInputNotResolved  core.StepReason = "INPUT_NOT_RESOLVED"
	reasonRuleAtCall        core.StepReason = "RULE_AT_CALL"
)

const (
	VerdictAllowed = "allowed"
	VerdictDenied  = "denied"
	verdictAtCall  = "at-call"
)

func AllowedStep() core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: VerdictAllowed}
}

func DeniedStep(refusal HandlerRefusal) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: VerdictDenied, Code: refusal.Code, Message: refusal.Message}
}

func UnreadableTargetStep() core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: ReasonTargetNotReadable}
}

func InputRefusedStep(refusal HandlerRefusal, input string) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: ReasonInputRefused, Code: refusal.Code, Input: input, Message: refusal.Message}
}

func InputNotResolvedStep(input, why string) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonInputNotResolved, Input: input, Message: why}
}

func AtCallStep(atCall *core.RuleAtCall) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonRuleAtCall, Code: atCall.Code.Name(), Message: atCall.Detail}
}

func MissingTargetUnreadable(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ErrStepTargetUnreadable
	}
	return err
}

var ErrStepReadsStandIn = errors.New("a rule of the step reads an argument that the check has no value for")

// StandInQueryer refuses a read that names one of standIns, and makes every other on tx.
type StandInQueryer struct {
	Tx       pgx.Tx         `json:"-" dispatch:"private"`
	StandIns []core.StandIn `json:"-" dispatch:"private"`
}

func (q StandInQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return standInReads{Queryer: q.Tx, names: q.names}.QueryRow(ctx, sql, args...)
}

func (q StandInQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return standInReads{Queryer: q.Tx, names: q.names}.Query(ctx, sql, args...)
}

func (q StandInQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if q.names(queued.Arguments) {
			return core.RefusedBatch{Err: ErrStepReadsStandIn}
		}
	}
	return q.Tx.SendBatch(ctx, batch)
}

// WithOwnerReads reads on the transaction as the tables' owner, and refuses what the other reads refuse.
func (q StandInQueryer) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	return standInReads{Queryer: q.Tx, names: q.names}.WithOwnerReads(ctx, rule, read)
}

type standInReads struct {
	store.Queryer
	names func(args []any) bool
}

func (r standInReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if r.names(args) {
		return core.RefusedRow{Err: ErrStepReadsStandIn}
	}
	return r.Queryer.QueryRow(ctx, sql, args...)
}

func (r standInReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if r.names(args) {
		return nil, ErrStepReadsStandIn
	}
	return r.Queryer.Query(ctx, sql, args...)
}

func (r standInReads) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, r.Queryer, rule, func(owner store.Queryer) error {
		return read(standInReads{Queryer: owner, names: r.names})
	})
}

func (q StandInQueryer) names(args []any) bool {
	return slices.ContainsFunc(args, func(arg any) bool {
		if pointed, held := arg.(*string); held && pointed != nil {
			arg = *pointed
		}
		sent := fmt.Sprint(arg)
		return slices.ContainsFunc(q.StandIns, func(held core.StandIn) bool { return strings.Contains(sent, held.Id) })
	})
}

// IndexedPathBytes is how much of indexedBytes a call's path may take: the index of the spent proofs
// also holds the proof's id and the rest of the call's address.
const IndexedPathBytes = 2000

func JudgesNoRuleOfItsOwn(*core.Server, context.Context, core.Queryer, core.RuleCaller, core.RuleStep) (*core.RuleAtCall, error) {
	return nil, nil
}

func HeldUnlessNotFound(err error) (bool, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.Status() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}
