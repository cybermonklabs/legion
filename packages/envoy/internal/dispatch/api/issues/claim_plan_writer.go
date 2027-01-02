package issues

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) beginClaimPlanWrite(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (pgx.Tx, model.Actor, bool) {
	ctx, key := r.Context(), r.PathValue("key")
	writer, err := s.RequestWriter(r, supplied)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return nil, model.Actor{}, false
	}
	if !writer.Actor.Proven || !core.CredentialProvesSession(writer.Actor) ||
		writer.Credential == nil || writer.Credential.Session != writer.Actor.ID || writer.Credential.Delegated ||
		writer.Credential.Holds(model.ScopeLegionStatus) || strings.HasPrefix(writer.Actor.ID, core.LegionDaemonSessionPrefix) {
		s.WriteHandlerError(w, r, claimPlanWriterRefusal())
		return nil, model.Actor{}, false
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(key))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Actor{}, false
	}
	if err := checkClaimPlanWriter(ctx, tx, key, writer); err != nil {
		_ = tx.Rollback(ctx)
		s.WriteHandlerError(w, r, err)
		return nil, model.Actor{}, false
	}
	return tx, writer.Actor, true
}

func claimPlanWriterRefusal() error {
	return core.Errorf(apicode.StepWriter, "only the proven session holding the issue's ordinary claim can write its claim plan")
}

func checkClaimPlanWriter(ctx context.Context, tx pgx.Tx, key string, writer core.IssueWriter) error {
	if err := core.TaskSourceScope(ctx, tx, writer, key); err != nil {
		return err
	}
	var scan issuekit.ClaimScan
	var closed bool
	targets := append(scan.Targets(), &closed)
	if err := tx.QueryRow(ctx, `select `+issuekit.IssueClaimColumns+`, i.closed_at is not null from issues i where i.key = $1`, key).Scan(targets...); err != nil {
		return core.IssueNotFoundOf(err, key)
	}
	claim, err := scan.Resolve(key)
	if err != nil {
		return err
	}
	if claim == nil || !claim.Actor.Proven || !claim.Actor.SameAs(writer.Actor) {
		return claimPlanWriterRefusal()
	}
	if closed {
		return core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	managed, err := core.LegionManagedStatus(ctx, tx, key)
	if err != nil {
		return err
	}
	holder, err := core.ReadTaskPlanHolder(ctx, tx, key)
	if err != nil {
		return err
	}
	selected, err := workflowstore.NewestPlan(ctx, tx, key)
	if err != nil {
		return err
	}
	if managed || holder.Recorded || selected != nil {
		return core.Errorf(apicode.StepWriter, "a claim plan cannot be written on an issue managed by Legion or with a recorded Legion plan")
	}
	return nil
}
