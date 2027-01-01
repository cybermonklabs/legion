package core

import (
	"context"
	"encoding/json"
	"errors"

	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	Judge CapabilityJudge `json:"-" dispatch:"private"`
	judgeOption
}

var JudgedRoutes = map[string]judgedRoute{}

type judgeOption struct {
	ReadsTargets bool `json:"-" dispatch:"private"`
}

var JudgeReadsTargets = judgeOption{ReadsTargets: true}

func DeclareCapabilityJudge(route string, judge CapabilityJudge, options ...judgeOption) bool {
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

func MissingRowAtCall(err error, atCall *RuleAtCall) (*RuleAtCall, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return atCall, nil
	}
	return nil, err
}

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

type RefusedBatch struct {
	Err error `json:"-" dispatch:"private"`
}

func (r RefusedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.Err }

func (r RefusedBatch) Query() (pgx.Rows, error) { return nil, r.Err }

func (r RefusedBatch) QueryRow() pgx.Row { return RefusedRow(r) }

func (r RefusedBatch) Close() error { return r.Err }

func (RefusedBatch) Tx() pgx.Tx { return nil }

type StepTargetRead uint8

const (
	TargetsRead StepTargetRead = iota
	TargetUnread
	TargetUnreadInHandler
)

func ReadBodyProject(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (StepTargetRead, error) {
	if step.Route.Scope != routing.ScopeProjectInBody || step.Decoded == nil {
		return TargetsRead, nil
	}
	var body struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(step.Decoded.Raw, &body) != nil {
		return TargetsRead, nil
	}
	project := strings.TrimSpace(body.Project)
	if project == "" {
		return TargetsRead, nil
	}
	found, sees, err := ReadCallerRow(ctx, q, routing.ProjectPathProject, StepPath{"key": project}, caller.Viewer)
	if err != nil || !found || !sees {
		return TargetUnread, err
	}
	return TargetsRead, nil
}
