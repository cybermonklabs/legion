package api

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type capabilityCheckAnswer struct {
	Command  string                 `json:"command"`
	Decision string                 `json:"decision" enum:"allowed,denied,at-call"`
	Steps    []capabilityStepAnswer `json:"steps"`
	Gaps     []capabilityGapAnswer  `json:"gaps"`
}

type capabilityStepAnswer struct {
	Method  string     `json:"method"`
	Route   string     `json:"route"`
	Path    string     `json:"path,omitempty"`
	Verdict string     `json:"verdict" enum:"allowed,denied,at-call"`
	Code    string     `json:"code,omitempty"`
	Reason  stepReason `json:"reason,omitempty" enum:"TARGET_NOT_READABLE,INPUT_REFUSED,RULE_AT_CALL"`
	Input   string     `json:"input,omitempty"`
	Message string     `json:"message,omitempty"`
}

type capabilityGapAnswer struct {
	Reason  gapReason `json:"reason" enum:"NO_DECLARATION,INPUT_NOT_DECLARED,ROUTE_NOT_CHOSEN"`
	Input   string    `json:"input,omitempty"`
	Message string    `json:"message"`
}

func (s *server) postCapabilityCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	caller, err := s.callerOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	request := v2Body[capabilityCheckRequest](r)
	if request.Command == "" {
		writeError(w, r, apicode.InvalidBody, "command is required")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := store.WithRun(r.Context(), "")
	tx, err := pool.BeginTx(asof.WithoutCut(ctx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("begin the capability check's transaction: %w", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if caller, err = caller.withViewer(ctx, tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	planned, gaps, err := s.planCapabilitySteps(ctx, tx, caller, request)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if gaps == nil {
		gaps = []capabilityGapAnswer{}
	}
	answer := capabilityCheckAnswer{
		Command: request.Command, Steps: make([]capabilityStepAnswer, 0, len(planned)), Gaps: gaps,
	}
	for _, step := range planned {
		verdict, err := s.judgeStep(ctx, tx, r, caller, step, judgedRoutes[step.route.Method+" "+step.route.Pattern].judge)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.Steps = append(answer.Steps, stepAnswerOf(step, verdict))
	}
	if err := tx.Rollback(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("end the capability check's transaction: %w", err))
		return
	}
	answer.Decision = capabilityDecision(answer.Steps, len(gaps) > 0)
	WriteJSON(w, http.StatusOK, answer)
}

func stepAnswerOf(step plannedStep, verdict capabilityStepAnswer) capabilityStepAnswer {
	verdict.Method, verdict.Route = step.route.Method, step.route.Pattern
	if verdict.Reason != reasonTargetNotReadable {
		verdict.Path = step.path
	}
	return verdict
}

func capabilityDecision(steps []capabilityStepAnswer, gapped bool) string {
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
