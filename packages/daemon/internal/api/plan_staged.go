package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (s *server) supportsPlanStaging(w http.ResponseWriter, r *http.Request) bool {
	if !s.planStagingSupported(r) {
		s.writeFailure(w, r, http.StatusConflict, "PLAN_STAGING_UNSUPPORTED", "Update the Legion plugin before registering a plan that binds a child workflow.")
		return false
	}
	return true
}

func (s *server) planStagingSupported(r *http.Request) bool {
	contract, stated := statedContract(r)
	return !stated || contract >= entryNumber(planStagedContract)
}

func (s *server) answerPlanReservation(w http.ResponseWriter, r *http.Request, issue, operation string) bool {
	if s.records == nil || s.pool == nil {
		return false
	}
	staged, err := store.ReadOnly(r.Context(), s.pool, "read the plan reservation", func(ctx context.Context, tx pgx.Tx) (*record.StagedPlanVersion, error) {
		own, err := s.records.StagedPlanVersion(ctx, tx, operation)
		if err != nil || own != nil {
			return own, err
		}
		return s.records.PendingStagedPlanVersion(ctx, tx, issue)
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the plan reservation", "issue", issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the plan reservation.")
		return true
	}
	if staged == nil {
		return false
	}
	if staged.Operation != operation {
		s.writeRefusal(w, r, intake.PlanStagingPending(issue, staged.Version, staged.Operation))
		return true
	}
	if !s.supportsPlanStaging(w, r) {
		return true
	}
	status := http.StatusOK
	if staged.State == "pending" {
		status = http.StatusAccepted
	}
	s.writeAnswer(w, r, AnswerPlanRegister, status, PlanRegisterResponse{Staged: &StagedPlanResponse{
		Operation: staged.Operation, State: staged.State, Code: staged.Code, Message: staged.Message,
	}})
	return true
}

func (s *server) planRegistrationContext(w http.ResponseWriter, r *http.Request, issue string, generation uint64, given plan.Plan) (partsOnly, stages, ok bool) {
	if s.records == nil || s.pool == nil {
		return false, false, true
	}
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		binding, bound, err := s.records.SubWorkflowOf(ctx, tx, issue)
		if err != nil {
			return err
		}
		if bound && !binding.View {
			parent, err := s.records.Plan(ctx, tx, binding.Issue, binding.Generation)
			if err != nil {
				return err
			}
			if parent == nil {
				return fmt.Errorf("binding of %s has no declaring plan", issue)
			}
			partsOnly = !parent.MergesTask(binding.Task)
		}
		for _, task := range given.Tasks {
			child := task.SubWorkflowChild()
			if child == "" {
				continue
			}
			held, found, err := s.records.SubWorkflowForTask(ctx, tx, issue, generation, task.ID)
			if err != nil {
				return err
			}
			if !found || held.View || held.Child != child || held.Owner != task.SubOwnerRole() {
				stages = true
				break
			}
		}
		return nil
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the plan's binding context", "issue", issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the plan's sub-workflow bindings.")
		return false, false, false
	}
	return partsOnly, stages, true
}

func (s *server) subOwnerForPlan(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue string) (generation uint64, giver plan.Giver, ok bool) {
	if grant.Issue == issue {
		err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
			held, err := s.records.Issue(ctx, tx, issue)
			if held == nil || err != nil {
				return err
			}
			generation = held.Generation
			stored, err := s.records.Plan(ctx, tx, issue, generation)
			if err == nil {
				giver = intake.SubOwnerGiver(*held, stored, grant.Claim)
			}
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, "api: find the task owned by the plan giver", "issue", issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the task you own.")
			return 0, "", false
		}
	}
	if giver == "" {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_TREE", "A sub-owner can register plans only for the issue containing its task.")
		return 0, "", false
	}
	return generation, giver, true
}

func registrationRefusals(given plan.Plan, deployment plan.Deployment, partsOnly bool, files ...plan.Refusal) []plan.Refusal {
	return plan.RegistrationRefusalsIn(given, deployment, partsOnly, files...)
}
