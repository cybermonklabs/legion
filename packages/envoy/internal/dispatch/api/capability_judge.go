package api

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// judgeStep judges one step of a call. A step that still sends a stand-in at its end is judged only
// by the rules that do not read it: their refusal stands, and otherwise the answer is the
// stand-in's.
func (s *server) judgeStep(ctx context.Context, tx pgx.Tx, r *http.Request, caller core.RuleCaller, planned requestkit.PlannedStep, judge core.CapabilityJudge) (core.CapabilityStepAnswer, error) {
	step := core.RuleStep{Route: planned.Route, Path: planned.Values, SentPath: planned.Path, Body: planned.Body, File: planned.Call.File, StandIns: planned.Call.StandIns, Linked: planned.Call.Linked,
		RefusalOf: func(err error) (int, string, string) {
			refusal := requestkit.Of(s.Server).HandlerRefusalOf(nil, err)
			return refusal.Status, refusal.Code, refusal.Message
		}}
	var q core.Queryer = tx
	if len(step.StandIns) > 0 {
		q = requestkit.StandInQueryer{Tx: tx, StandIns: step.StandIns}
	}
	if caller.Broker && len(step.SentPath) > requestkit.IndexedPathBytes {
		answer := requestkit.AtCallStep(core.RuleAtCallOf(apicode.ProofStoreUnavailable,
			"the store of spent proofs keeps the call's address in an index, which may not hold one this long"))
		answer.Path = step.KnownPath()
		return answer, nil
	}
	if planned.Call.Closing != nil {
		judge = requestkit.JudgesNoRuleOfItsOwn
	}
	answer, err := s.judgeRules(ctx, q, r, caller, &step, judge, routeLayerTable())
	pending := step.Pending()
	if pending == nil {
		pending = planned.Call.Closing
	}
	refused := answer.Verdict == requestkit.VerdictDenied || answer.Reason == requestkit.ReasonTargetNotReadable || answer.Reason == requestkit.ReasonInputRefused
	switch {
	case errors.Is(err, requestkit.ErrStepReadsStandIn) && pending != nil:
		answer = *pending
	case err != nil:
		return core.CapabilityStepAnswer{}, err
	case !refused && pending != nil:
		answer = *pending
	case answer.Verdict == requestkit.VerdictAllowed:
		if value := step.LongValue(caller.Human); value != nil {
			answer = requestkit.AtCallStep(core.RuleAtCallOf(value.Code,
				value.Name+" may be too long for its index, and only the write finds out whether the index holds it"))
		}
	}
	if path := step.KnownPath(); answer.Reason != requestkit.ReasonTargetNotReadable {
		answer.Path = path
	}
	return answer, nil
}

func (s *server) judgeRules(ctx context.Context, q core.Queryer, r *http.Request, caller core.RuleCaller, step *core.RuleStep, judge core.CapabilityJudge, layers []routeLayer) (core.CapabilityStepAnswer, error) {
	route := step.Route
	unread := false
	refused := func(err error) (core.CapabilityStepAnswer, error) {
		if errors.Is(err, requestkit.ErrStepReadsStandIn) {
			return core.CapabilityStepAnswer{}, err
		}
		refusal := requestkit.Of(s.Server).HandlerRefusalOf(r, err)
		if refusal.Status >= http.StatusInternalServerError {
			return core.CapabilityStepAnswer{}, err
		}
		if leftOut := step.LeftOutRefusal(err); leftOut != nil {
			if unread {
				return requestkit.UnreadableTargetStep(), nil
			}
			return requestkit.AtCallStep(&core.RuleAtCall{Code: leftOut.Code, Detail: leftOut.Message}), nil
		}
		return requestkit.DeniedStep(refusal), nil
	}
	inputRefused := func(err error) (core.CapabilityStepAnswer, error) {
		refusal := requestkit.Of(s.Server).HandlerRefusalOf(r, err)
		if refusal.Status >= http.StatusInternalServerError {
			return core.CapabilityStepAnswer{}, err
		}
		var member *requestkit.BodyInputRefusal
		input := ""
		if errors.As(err, &member) {
			input = member.Input
		}
		return requestkit.InputRefusedStep(refusal, input), nil
	}
	for _, layer := range slices.Backward(layers) {
		if !layer.applies(*route) {
			continue
		}
		judged, err := layer.judge(s, ctx, q, caller, step, step.Body)
		switch {
		case errors.Is(err, core.ErrStepTargetUnreadable):
			return requestkit.UnreadableTargetStep(), nil
		case err != nil:
			return core.CapabilityStepAnswer{}, err
		case judged.Refusal != nil:
			return refused(judged.Refusal)
		case judged.InputRefusal != nil:
			return inputRefused(judged.InputRefusal)
		case judged.UnreadInHandler:
			unread, q = true, core.RefusedQueryer{Err: core.ErrStepTargetUnreadable, Authority: q}
		case judged.Unreadable, unread && judged.AtCall != nil:
			return requestkit.UnreadableTargetStep(), nil
		case judged.AtCall != nil:
			return requestkit.AtCallStep(judged.AtCall), nil
		case judged.Marked != nil:
			ctx = judged.Marked
		}
	}
	atCall, err := judge(s.Server, ctx, q, caller, *step)
	switch {
	case atCall != nil && err != nil:
		return core.CapabilityStepAnswer{}, fmt.Errorf("the judge of %s %s answered a rule at call and an error: %w", route.Method, route.Pattern, err)
	case errors.Is(err, core.ErrStepTargetUnreadable):
		return requestkit.UnreadableTargetStep(), nil
	case errors.Is(err, apiissues.ErrResultReceiptSnapshot):
		if unread {
			return requestkit.UnreadableTargetStep(), nil
		}
		return core.CapabilityStepAnswer{}, err
	case err != nil:
		return refused(err)
	case unread:
		return requestkit.UnreadableTargetStep(), nil
	case atCall != nil:
		return requestkit.AtCallStep(atCall), nil
	}
	return requestkit.AllowedStep(), nil
}
