package workflow

import (
	"context"
	"encoding/base32"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var requestAgentEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func RequestClaim(project, issue, requestID string) (claim.Token, error) {
	id, err := uuid.Parse(requestID)
	if err != nil {
		return "", fmt.Errorf("the session request %q of %s: %w", requestID, issue, err)
	}
	return claim.AgentToken(project, issue, claim.Agent("req-"+requestAgentEncoding.EncodeToString(id[:])))
}

func (e *Engine) sessionRequested(ctx context.Context, tx pgx.Tx, fact intake.SessionRequested) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if _, err := e.store.PutIssueEngine(ctx, tx, issue.Key, fact.Engine()); err != nil {
		return intake.Result{}, err
	}
	if issue, err = e.store.Issue(ctx, tx, fact.Issue); err != nil {
		return intake.Result{}, err
	}
	if !issue.A2() || issue.Engine != fact.Engine() || record.OutOfWorkflow(issue.Status) {
		e.logOnCommit(ctx, "workflow: a session request of another run, mode or status starts no session", "issue", issue.Key,
			"request", fact.Request.RequestID, "requested", fact.Engine(), "issue_engine", issue.Engine, "status", issue.Status)
		return intake.Result{}, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return intake.Result{}, err
	}
	token, err := RequestClaim(project, issue.Key, fact.Request.RequestID)
	if err != nil {
		return intake.Result{}, err
	}
	role := claim.Role(fact.Request.Role)
	return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: token,
		Generation: issue.GenerationOf("start", role), Request: &record.SessionStart{ID: fact.Request.RequestID,
			RuntimeHandle: fact.Request.RuntimeHandle, RunEpoch: fact.Request.RunEpoch, ModeEpoch: fact.Request.ModeEpoch}})
}
