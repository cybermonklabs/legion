package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) postCapabilityCheck(w http.ResponseWriter, r *http.Request) {
	caller, err := requestkit.Of(s.Server).CallerOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	request := core.V2Body[requestkit.CapabilityCheckRequest](r)
	if request.Command == "" {
		core.WriteError(w, r, apicode.InvalidBody, "command is required")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := store.WithRun(r.Context(), "")
	answer, err := s.readCapabilitySteps(ctx, r, pool, caller, request)
	if errors.Is(err, apiissues.ErrResultReceiptSnapshot) {
		ctx = apiissues.Of(s.Server).PrepareResultCIAbsence(ctx)
		answer, err = s.readCapabilitySteps(ctx, r, pool, caller, request)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readCapabilitySteps(ctx context.Context, r *http.Request, pool *store.Pool, caller core.RuleCaller, request requestkit.CapabilityCheckRequest) (requestkit.CapabilityCheckAnswer, error) {
	tx, err := pool.Snapshot(asof.WithoutCut(ctx))
	if err != nil {
		return requestkit.CapabilityCheckAnswer{}, fmt.Errorf("begin the capability check's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if caller, err = caller.WithViewer(ctx, tx); err != nil {
		return requestkit.CapabilityCheckAnswer{}, err
	}
	planned, gaps, err := usecases.Of(s.Server).PlanCapabilitySteps(caller, request)
	if err != nil {
		return requestkit.CapabilityCheckAnswer{}, err
	}
	if gaps == nil {
		gaps = []requestkit.CapabilityGapAnswer{}
	}
	answer := requestkit.CapabilityCheckAnswer{
		Command: request.Command, Steps: make([]core.CapabilityStepAnswer, 0, len(planned)), Gaps: gaps,
	}
	for _, step := range planned {
		verdict, stepErr := s.judgeStep(ctx, tx, r, caller, step, core.JudgedRoutes[step.Route.Method+" "+step.Route.Pattern].Judge)
		if errors.Is(stepErr, requestkit.ErrCallNotMade) {
			continue
		}
		if stepErr != nil {
			err = stepErr
			break
		}
		answer.Steps = append(answer.Steps, requestkit.StepAnswerOf(step, verdict))
	}
	if closeErr := tx.Rollback(ctx); closeErr != nil {
		return requestkit.CapabilityCheckAnswer{}, fmt.Errorf("end the capability check's transaction: %w", closeErr)
	}
	if err != nil {
		return requestkit.CapabilityCheckAnswer{}, err
	}
	answer.Decision = requestkit.CapabilityDecision(answer.Steps, len(gaps) > 0)
	return answer, nil
}
