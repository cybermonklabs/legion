package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	tx, err := pool.Snapshot(asof.WithoutCut(ctx))
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("begin the capability check's transaction: %w", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if caller, err = caller.WithViewer(ctx, tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	planned, gaps, err := usecases.Of(s.Server).PlanCapabilitySteps(caller, request)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if gaps == nil {
		gaps = []requestkit.CapabilityGapAnswer{}
	}
	answer := requestkit.CapabilityCheckAnswer{
		Command: request.Command, Steps: make([]core.CapabilityStepAnswer, 0, len(planned)), Gaps: gaps,
	}
	for _, step := range planned {
		verdict, err := s.judgeStep(ctx, tx, r, caller, step, core.JudgedRoutes[step.Route.Method+" "+step.Route.Pattern].Judge)
		if errors.Is(err, requestkit.ErrCallNotMade) {
			continue
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Steps = append(answer.Steps, requestkit.StepAnswerOf(step, verdict))
	}
	if err := tx.Rollback(ctx); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("end the capability check's transaction: %w", err))
		return
	}
	answer.Decision = requestkit.CapabilityDecision(answer.Steps, len(gaps) > 0)
	core.WriteJSON(w, http.StatusOK, answer)
}
