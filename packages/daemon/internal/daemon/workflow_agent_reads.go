package daemon

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) stepAgent(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return workflow.StepAgent{}
	}
	machine, ok := r.supervisor.supervisedMachine(token)
	if !ok {
		return w.storedStepAgent(ctx, tx, r, token)
	}
	view := machine.View()
	session := view.Session
	if session != "" && !machine.Admits(session, view.SessionFile) && !w.sessionHeld(ctx, tx, view.Claim) {
		session = ""
	}
	return workflow.StepAgent{Session: w.agentText(token, "session", session), Model: w.agentText(token, "model", view.AnsweredModel)}
}

func (w *workflowRuntime) storedStepAgent(ctx context.Context, tx pgx.Tx, r *outbox, token claim.Token) workflow.StepAgent {
	if tx == nil || r.supervisor.store == nil {
		return workflow.StepAgent{}
	}
	c, found, err := storedClaimIn(ctx, tx, r.supervisor.store, r.project, token)
	if err != nil {
		w.log.Warn("legion step record names no agent: the read of its claim failed", "claim", string(token), "error", err)
		return workflow.StepAgent{}
	}
	if !found || !supervise.ClaimOver(&c) {
		return workflow.StepAgent{}
	}
	session := c.Session
	if session != "" && !w.sessionHeld(ctx, tx, c) {
		session = ""
	}
	return workflow.StepAgent{Session: w.agentText(token, "session", session), Model: w.agentText(token, "model", c.AnsweredModel)}
}

func storedClaimIn(ctx context.Context, tx pgx.Tx, claims *store.Store, project string, token claim.Token) (supervise.Claim, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	c, found, err := claims.ClaimOfProjectTx(ctx, sp, project, token)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	if err := sp.Commit(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return c, found, nil
}

func (w *workflowRuntime) sessionHeld(ctx context.Context, tx pgx.Tx, c supervise.Claim) bool {
	if tx == nil {
		return false
	}
	held, err := record.SessionHeld(ctx, tx, c.Project, c.Token, c.Session, c.SessionFile)
	if err != nil {
		w.log.Warn("legion step record names no session: the read of whether its claim holds it failed", "claim", string(c.Token), "error", err)
	}
	return held
}

func (w *workflowRuntime) agentText(token claim.Token, field, text string) string {
	if text == "" || steprecord.AgentTextHolds(text) {
		return text
	}
	quoted, _ := redact.Bytes(text, 256)
	w.log.Warn("legion step record leaves out an agent's text outside its form", "claim", string(token), "field", field,
		"bytes", len(text), "text", strconv.Quote(quoted))
	return ""
}
