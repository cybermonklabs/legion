package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type claimPlanInput struct {
	Actor           *model.Actor    `json:"actor,omitempty"`
	ID              string          `json:"id" format:"uuid" required:"true"`
	Version         int             `json:"version" required:"true"`
	PreviousVersion *int            `json:"previous_version" nullable:"false" required:"true"`
	Tasks           []claimPlanTask `json:"tasks" nullable:"false" required:"true"`
}

type claimPlanTask struct {
	ID    string    `json:"id" required:"true"`
	Steps []string  `json:"steps,omitempty"`
	Needs *[]string `json:"needs,omitempty"`
}

func (s *Server) authorizeStoredClaimPlan(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return nil, false
	}
	input := core.V2Body[claimPlanInput](r)
	tx, _, allowed := s.beginClaimPlanWrite(w, r, input.Actor)
	if !allowed {
		return nil, false
	}
	_ = tx.Rollback(r.Context())
	return stored, true
}

func (s *Server) saveClaimPlan(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.UnderDecodedWriteSchema(w, r, s.saveClaimPlanUnderSchema)
}

func (s *Server) saveClaimPlanUnderSchema(w http.ResponseWriter, r *http.Request) {
	ctx, key := r.Context(), r.PathValue("key")
	input := core.V2Body[claimPlanInput](r)
	tx, actor, ok := s.beginClaimPlanWrite(w, r, input.Actor)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	decoder := json.NewDecoder(bytes.NewReader(core.V2BodyBytes(r)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		core.WriteError(w, r, apicode.PlanInput, err.Error())
		return
	}
	if input.PreviousVersion == nil {
		core.WriteError(w, r, apicode.PlanInput, "a claim plan needs previous_version")
		return
	}
	tasks := make([]workflowstore.PlanTask, len(input.Tasks))
	for i, task := range input.Tasks {
		tasks[i] = workflowstore.PlanTask{ID: task.ID, Steps: task.Steps, Needs: task.Needs}
	}
	plan, err := workflowstore.PutClaimPlan(ctx, tx, key, *input.PreviousVersion,
		workflowstore.ClaimPlan{ID: input.ID, Version: input.Version, Tasks: tasks}, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		core.WriteError(w, r, apicode.PlanInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrTaskStale):
		core.WriteError(w, r, apicode.RunReportConflict, err.Error())
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	changed, err := s.AppendEvent(ctx, tx, model.IssueClaimPlanChanged.New(model.Event{IssueKey: &key}, actor, struct{}{}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, changed)
	routing.WriteJSON(w, http.StatusOK, model.StepClaimPlan{ID: plan.ID, Version: plan.Version})
}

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
