package api

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// capabilityCheckAnswer is what POST /api/v2/me/capability-checks answers: the command asked
// about, the decision its steps and gaps make, each step's verdict and each gap.
type capabilityCheckAnswer struct {
	Command  string                 `json:"command"`
	Decision string                 `json:"decision" enum:"allowed,denied,at-call"`
	Steps    []capabilityStepAnswer `json:"steps"`
	Gaps     []capabilityGapAnswer  `json:"gaps"`
}

// capabilityStepAnswer is one step's verdict: the route its call takes and the path it fills, but
// for a target the caller cannot read, whose step names no path, code or message.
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

// capabilityGapAnswer is one gap: a part of the call no step covers, the input it names, and why.
type capabilityGapAnswer struct {
	Reason  gapReason `json:"reason" enum:"NO_DECLARATION,INPUT_NOT_DECLARED,ROUTE_NOT_CHOSEN"`
	Input   string    `json:"input,omitempty"`
	Message string    `json:"message"`
}

// postCapabilityCheck answers POST /api/v2/me/capability-checks. It resolves the caller as every
// route does, then plans the call's steps and judges each on one read-only repeatable-read
// transaction, so each step reads the same stored state and nothing is written. A going run the
// run layer admitted for the check itself is taken off the context the steps are judged on, so
// each is judged as the call made for no run.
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
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := store.WithRun(r.Context(), "")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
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
	answer := capabilityCheckAnswer{
		Command: request.Command, Steps: make([]capabilityStepAnswer, 0, len(planned)), Gaps: make([]capabilityGapAnswer, 0, len(gaps)),
	}
	for _, step := range planned {
		verdict, err := s.judgeStep(ctx, tx, r, caller, step, capabilityJudges[step.route.Method+" "+step.route.Pattern])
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
	for _, gap := range gaps {
		answer.Gaps = append(answer.Gaps, capabilityGapAnswer{Reason: gap.reason, Input: gap.input, Message: gap.message})
	}
	answer.Decision = capabilityDecision(answer.Steps, len(gaps) > 0)
	WriteJSON(w, http.StatusOK, answer)
}

// stepAnswerOf is step's answer with its verdict: a step whose target the caller cannot read
// names no path.
func stepAnswerOf(step plannedStep, verdict stepVerdict) capabilityStepAnswer {
	answer := capabilityStepAnswer{
		Method: step.route.Method, Route: step.route.Pattern, Path: step.path, Verdict: verdict.verdict,
		Code: verdict.code, Reason: verdict.reason, Input: verdict.input, Message: verdict.message,
	}
	if verdict.reason == reasonTargetNotReadable {
		answer.Path = ""
	}
	return answer
}

// capabilityDecision is the command's decision: denied if a step is denied, else at-call if a step
// is at-call or a part of the call has no step, else allowed.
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
