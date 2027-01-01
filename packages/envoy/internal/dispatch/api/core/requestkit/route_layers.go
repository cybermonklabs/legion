package requestkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"reflect"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

type LayerJudgement struct {
	Refusal         error            `json:"-" dispatch:"private"`
	InputRefusal    error            `json:"-" dispatch:"private"`
	Unreadable      bool             `json:"-" dispatch:"private"`
	UnreadInHandler bool             `json:"-" dispatch:"private"`
	AtCall          *core.RuleAtCall `json:"-" dispatch:"private"`
	Marked          context.Context  `json:"-" dispatch:"private"`
}

func RouteUsesControllerRule(route core.ApiRoute) bool {
	return RouteWrites(route) && CallerRuleAlternative(route.Caller) == routing.ControllerRule
}

func (*Server) JudgesNothing(context.Context, core.Queryer, core.RuleCaller, *core.RuleStep, []byte) (LayerJudgement, error) {
	return LayerJudgement{}, nil
}

func (s *Server) JudgeBodyDrain(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (LayerJudgement, error) {
	if limit, tooLarge := s.bodyBoundOf(step.Route); int64(len(body)) > limit {
		judged, err := s.JudgeLimitedToken(ctx, q, caller, step, body)
		if err != nil {
			return LayerJudgement{}, err
		}
		var refusal *apicode.Refused
		if errors.As(judged.Refusal, &refusal) {
			_, status, _, _ := apirefusal.RenderCode(step.Route.RefusalFormForAPI(), refusal.Code, refusal.StatusOverride)
			if bodyBoundKeepsStatus(status) {
				return judged, nil
			}
		}
		return LayerJudgement{InputRefusal: tooLarge}, nil
	}
	return LayerJudgement{}, nil
}

func (s *Server) JudgeLimitedToken(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	return LayerJudgement{Refusal: core.LimitedCallerRefusal(limitedGateActor(caller), core.LimitedTokenFactsOf(step.Route), s.LimitedTokenMessages(),
		step.Route.Method, step.Path)}, nil
}

func (*Server) JudgeCallerScopes(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	if step.Route.Sight == routing.SightProjectSettings {
		if err := core.FullMemberRefusal(projectSettingsRefusal, caller.Viewer); err != nil {
			return LayerJudgement{Refusal: err}, nil
		}
	}
	return LayerJudgement{Refusal: callerScopesRefusal(caller.Actor, core.CallerKindFactsOf(step.Route.Caller.Kind))}, nil
}

func (s *Server) JudgeCallerRule(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	rule := step.Route.Caller
	var refusal error
	switch rule.Kind {
	case routing.CallerSignedIn, routing.CallerPerson, routing.CallerFollower, routing.CallerIssueCloser:
		return LayerJudgement{}, nil
	case routing.CallerBearer:
		refusal = core.BearerRefusal(rule)
	case routing.CallerIssueCreator:
		refusal = core.IssueCreateScopeRefusal(core.IssueCreateNeitherScopeText)
	default:
		return LayerJudgement{}, fmt.Errorf("the capability check judges no caller rule %s, which %s %s states", CallerKindName(rule.Kind), step.Route.Method, step.Route.Pattern)
	}
	if !core.CallerKindFactsOf(rule.Kind).Refuses(s.Server, nil, caller.Actor, caller.Human) {
		return LayerJudgement{}, nil
	}
	return LayerJudgement{Refusal: refusal}, nil
}

func (*Server) JudgeCallerRuleLate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	rule := step.Route.Caller
	if rule.Kind == routing.CallerIssueCloser {
		var input core.IssueCloseInput
		if step.Decoded != nil {
			input, _ = step.Decoded.Body.(core.IssueCloseInput)
		}
		if core.IssueCloserRefuses(caller, step.Path.PathValue("key"), input) {
			return LayerJudgement{Refusal: core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)}, nil
		}
		return LayerJudgement{}, nil
	}
	if rule.Kind != routing.CallerFollower || core.ActsForAnySession(caller.Actor, caller.Human) {
		return LayerJudgement{}, nil
	}
	named, _ := step.Decoded.Body.(core.ActorInput)
	if core.WritesAnotherSession(rule, caller.Actor, step.Path, func() (model.Actor, error) { return core.SessionActorOf(ctx, q, caller.Actor, named.Actor) }) {
		return LayerJudgement{Refusal: core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)}, nil
	}
	return LayerJudgement{}, nil
}

func (s *Server) JudgeSignIn(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	if err := core.DeploysScopeRefusal(caller.Credential, step.Route.DeploysScope || step.Route.CallerIntrospection, s.DeploysRefusal); err != nil {
		return LayerJudgement{Refusal: err}, nil
	}
	if step.Route.CallerIntrospection {
		return LayerJudgement{}, nil
	}
	return LayerJudgement{Refusal: core.SignInRefusal(caller.Actor, caller.Broker)}, nil
}

func (s *Server) JudgeOwnerlessComment(ctx context.Context, q core.Queryer, _ core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	if !WritesAComment(*step.Route) {
		return LayerJudgement{}, nil
	}
	return LayerJudgement{Refusal: s.OwnerlessRefusal(ctx, q, step.Path.PathValue("id"))}, nil
}

func (*Server) JudgeCredentialCreationStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	return LayerJudgement{Refusal: credentialCreationStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (*Server) JudgeApproveOnlyStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	return LayerJudgement{Refusal: approveOnlyStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (s *Server) JudgeClosedOwner(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	readable, err := s.closedOwnerRefusal(ctx, q, caller.ReadsProjects, step.Route, step.Path)
	if err != nil {
		return LayerJudgement{Refusal: err}, nil
	}
	return LayerJudgement{Unreadable: !readable}, nil
}

// JudgeApproveOnlyAskAnswer judges a call with no Idempotency-Key as one with it: the handler then
// refuses what the gate leaves to it.
func (s *Server) JudgeApproveOnlyAskAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (LayerJudgement, error) {
	if !step.Route.ApproveApprovalAsks || caller.Credential == nil || !caller.Credential.ApproveOnly {
		return LayerJudgement{}, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, routing.ProjectPathAsk, step.Path, caller.Viewer)
	if err != nil || !found || !sees {
		return LayerJudgement{Unreadable: true}, err
	}
	kind, err := askKind(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return LayerJudgement{}, err
	}
	return LayerJudgement{Refusal: asking.RefuseApproveOnly(kind)}, nil
}

// DecodeFileUpload reads the members of a step whose call sends them as the fields of a multipart
// form, beside its file.
func DecodeFileUpload(route *core.ApiRoute, data []byte) (*core.V2Request, error) {
	decoded := &core.V2Request{BodyRead: true}
	if err := json.Unmarshal(data, &decoded.Members); err != nil {
		return nil, fmt.Errorf("read the members of an upload: %w", err)
	}
	fields := make(map[string][]string, len(decoded.Members))
	for name, value := range decoded.Members {
		text := string(value)
		_ = json.Unmarshal(value, &text)
		fields[name] = []string{text}
	}
	var err error
	decoded.Body, err = DecodeUploadForm(reflect.TypeOf(route.Body.Type), fields)
	return decoded, err
}
