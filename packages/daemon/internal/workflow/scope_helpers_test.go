package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func firstScope(ctx context.Context, tx pgx.Tx, e *Engine, issue record.Issue) (TaskScope, error) {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return TaskScope{}, err
	}
	if len(scopes) == 0 {
		return TaskScope{}, fmt.Errorf("read %s at generation %d: its plan holds no task", issue.Key, issue.Generation)
	}
	return scopes[0], nil
}

func (e *Engine) startPromotedOn(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) error {
	s, err := e.PromotedScope(ctx, tx, issue, role)
	if err != nil {
		return err
	}
	_, err = e.StartPromotedWorker(ctx, tx, s, role, false, nil)
	return err
}

func (e *Engine) sendOwedOn(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, entry record.Run) error {
	s, err := e.PromotedScope(ctx, tx, issue, role)
	if err != nil {
		return err
	}
	return e.SendOwedEntry(ctx, tx, s, role, entry)
}

func (e *Engine) repairSilenceOn(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.RoleRun, entry record.Run,
	fact intake.WorkerSilent, now time.Time,
) error {
	s, err := e.PromotedScope(ctx, tx, issue, fact.Role)
	if err != nil {
		return err
	}
	return e.repairSilence(ctx, tx, s, issue, run, entry, fact, now)
}

func (e *Engine) ownerOn(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, run record.RoleRun) (suspendedOwner, error) {
	s, err := e.PromotedScope(ctx, tx, issue, role)
	return suspendedOwner{scope: s, root: issue, role: role, run: run}, err
}

func agentClaim(t *testing.T, key string, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", key, agent)
	if err != nil {
		t.Fatalf("the claim of %s on %s: %v", agent, key, err)
	}
	return token
}

func startClaim(t *testing.T, key string, start record.SuperviseRequest) claim.Token {
	t.Helper()
	token, err := start.ClaimOf("legion", key)
	if err != nil {
		t.Fatalf("the claim of the start %+v of %s: %v", start, key, err)
	}
	return token
}
