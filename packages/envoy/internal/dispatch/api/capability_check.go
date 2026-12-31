package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type capabilityCheckAnswer struct {
	Command  string                      `json:"command"`
	Decision string                      `json:"decision" enum:"allowed,denied,at-call"`
	Steps    []core.CapabilityStepAnswer `json:"steps"`
	Gaps     []capabilityGapAnswer       `json:"gaps"`
}

type capabilityGapAnswer struct {
	Reason  gapReason `json:"reason" enum:"NO_DECLARATION,INPUT_NOT_DECLARED,ROUTE_NOT_CHOSEN"`
	Input   string    `json:"input,omitempty"`
	Message string    `json:"message"`
}

func (s *server) postCapabilityCheck(w http.ResponseWriter, r *http.Request) {
	caller, err := s.callerOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	request := core.V2Body[capabilityCheckRequest](r)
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
	planned, gaps, err := s.planCapabilitySteps(caller, request)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	steps, err := s.readCapabilitySteps(ctx, r, pool, caller, planned)
	if errors.Is(err, errResultReceiptSnapshot) {
		ctx = s.prepareResultCIAbsence(ctx)
		steps, err = s.readCapabilitySteps(ctx, r, pool, caller, planned)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if gaps == nil {
		gaps = []capabilityGapAnswer{}
	}
	core.WriteJSON(w, http.StatusOK, capabilityCheckAnswer{
		Command: request.Command, Steps: steps, Gaps: gaps,
		Decision: capabilityDecision(steps, len(gaps) > 0),
	})
}

func (s *server) readCapabilitySteps(ctx context.Context, r *http.Request, pool *store.Pool, caller core.RuleCaller, planned []plannedStep) ([]core.CapabilityStepAnswer, error) {
	tx, err := pool.BeginTx(asof.WithoutCut(ctx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the capability check's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if caller, err = caller.WithViewer(ctx, tx); err != nil {
		return nil, err
	}
	steps := make([]core.CapabilityStepAnswer, 0, len(planned))
	for _, step := range planned {
		var verdict core.CapabilityStepAnswer
		verdict, err = s.judgeStep(ctx, tx, r, caller, step, core.JudgedRoutes[step.route.Method+" "+step.route.Pattern].Judge)
		if errors.Is(err, errCallNotMade) {
			err = nil
			continue
		}
		if err != nil {
			break
		}
		steps = append(steps, stepAnswerOf(step, verdict))
	}
	if closeErr := tx.Rollback(ctx); closeErr != nil {
		return nil, fmt.Errorf("end the capability check's transaction: %w", closeErr)
	}
	return steps, err
}

func stepAnswerOf(step plannedStep, verdict core.CapabilityStepAnswer) core.CapabilityStepAnswer {
	verdict.Method, verdict.Route = step.route.Method, step.route.Pattern
	return verdict
}

func capabilityDecision(steps []core.CapabilityStepAnswer, gapped bool) string {
	decision := verdictAllowed
	if gapped {
		decision = verdictAtCall
	}
	for _, step := range steps {
		switch step.Verdict {
		case verdictDenied:
			return verdictDenied
		case verdictAtCall:
			decision = verdictAtCall
		}
	}
	return decision
}
