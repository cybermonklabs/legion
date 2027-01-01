package core

import (
	"context"

	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type StepReason string

type RuleAtCall struct {
	Code   apicode.Code `json:"-" dispatch:"private"`
	Detail string       `json:"-" dispatch:"private"`
}

func RuleAtCallOf(code apicode.Code, detail string) *RuleAtCall {
	return &RuleAtCall{Code: code, Detail: detail}
}

type CapabilityJudge func(s *Server, ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error)

type judgedRoute struct {
	Judge       CapabilityJudge `json:"-" dispatch:"private"`
	JudgeOption `dispatch:"private"`
}

var JudgedRoutes = map[string]judgedRoute{}

type JudgeOption struct {
	ReadsTargets bool `json:"-" dispatch:"private"`
}

func DeclareCapabilityJudge(route string, judge CapabilityJudge, options ...JudgeOption) bool {
	if _, declared := JudgedRoutes[route]; declared {
		panic("api: a second capability judge declared for " + route)
	}
	declared := judgedRoute{Judge: judge}
	for _, option := range options {
		if option.ReadsTargets {
			declared.ReadsTargets = true
		}
	}
	JudgedRoutes[route] = declared
	return true
}

var ErrStepTargetUnreadable = errors.New("a target of the step is missing or unreadable to its caller")

// RefusedQueryer answers every read with Err. The rule of who may name a session reads through Authority, where
// it is set.
type RefusedQueryer struct {
	Err       error   `json:"-" dispatch:"private"`
	Authority Queryer `json:"-" dispatch:"private"`
}

func (q RefusedQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return RefusedRow{Err: q.Err}
}

func (q RefusedQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, q.Err
}

func (q RefusedQueryer) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return RefusedBatch{Err: q.Err}
}

// WithOwnerReads refuses a read as the tables' owner with Err too.
func (q RefusedQueryer) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q)
}

type RefusedBatch struct {
	Err error `json:"-" dispatch:"private"`
}

func (r RefusedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.Err }

func (r RefusedBatch) Query() (pgx.Rows, error) { return nil, r.Err }

func (r RefusedBatch) QueryRow() pgx.Row { return RefusedRow(r) }

func (r RefusedBatch) Close() error { return r.Err }

func (RefusedBatch) Tx() pgx.Tx { return nil }
