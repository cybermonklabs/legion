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
	ctx, tx, caller, err := s.beginCapabilityCheck(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	planned, gaps, err := s.planCapabilitySteps(caller, request)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if gaps == nil {
		gaps = []capabilityGapAnswer{}
	}
	answer := capabilityCheckAnswer{
		Command: request.Command, Steps: make([]core.CapabilityStepAnswer, 0, len(planned)), Gaps: gaps,
	}
	for _, step := range planned {
		verdict, err := s.judgeStep(ctx, tx, r, caller, step, core.JudgedRoutes[step.route.Method+" "+step.route.Pattern].Judge)
		if errors.Is(err, errCallNotMade) {
			continue
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Steps = append(answer.Steps, stepAnswerOf(step, verdict))
	}
	if err := tx.Rollback(ctx); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("end the capability check's transaction: %w", err))
		return
	}
	answer.Decision = capabilityDecision(answer.Steps, len(gaps) > 0)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) beginCapabilityCheck(ctx context.Context, caller core.RuleCaller) (context.Context, pgx.Tx, core.RuleCaller, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, nil, core.RuleCaller{}, err
	}
	ctx = core.WithRequestViewer(store.WithRun(ctx, ""), caller.Actor)
	tx, err := pool.BeginTx(asof.WithoutCut(ctx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, core.RuleCaller{}, fmt.Errorf("begin the capability check's transaction: %w", err)
	}
	judging, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, nil, core.RuleCaller{}, errors.Join(err, tx.Rollback(ctx))
	}
	caller.Viewer = viewer
	return judging, tx, caller, nil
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
