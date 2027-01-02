package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type hostedCICallerKey struct{}

// WithHostedCICaller is ctx carrying caller, the hosted job whose GitHub Actions OIDC token the
// hosted CI resolver admitted for this request.
func WithHostedCICaller(ctx context.Context, caller hostedci.Caller) context.Context {
	return context.WithValue(ctx, hostedCICallerKey{}, caller)
}

// HostedCICallerOf is the hosted job ctx's request was admitted as, and false where the hosted CI
// resolver admitted none: every request but one to a callerHostedCI route that presented an admitted
// token.
func HostedCICallerOf(ctx context.Context) (hostedci.Caller, bool) {
	caller, admitted := ctx.Value(hostedCICallerKey{}).(hostedci.Caller)
	return caller, admitted
}

// HostedCIServicePrefix opens the service a hosted job acts as, before its grant's name.
const HostedCIServicePrefix = "hosted-ci:"

// HostedCIActor is the actor a hosted job acts as: the service hosted-ci:<grant>, with a credential
// that holds no scope, names no person and lists no project, so it acts as nobody and reaches no
// route but the hosted CI routes, whose caller rule asks for the hosted job itself.
func HostedCIActor(caller hostedci.Caller) model.Actor {
	service := HostedCIServicePrefix + caller.Grant.Name
	return model.Actor{Service: &service, Credential: ScopelessCredential}
}

// HostedCITokenStands judges the GitHub Actions OIDC token of r again, as the token's next request
// would be judged: its signature, audience, lifetime and grant (hostedci.Admission.Admit). A write
// that a hosted CI route admitted asks it where every other write resolves its caller again: when
// more of its body comes late (CallerResolvesAgain), before its first storing write after a wait
// (withWriteCredentialCheck), and before that write commits (CredentialStandsOn). The service and
// broker token paths never judge this token, so a refusal is the admission's.
func HostedCITokenStands(ctx context.Context, deps *Deps, r *http.Request) error {
	token, _ := auth.BearerToken(r)
	if _, err := deps.HostedCI.Admit(ctx, token); err != nil {
		return HostedCIAdmissionRefusal(err)
	}
	return nil
}

// HostedCIAdmissionRefusal is the answer to a token that hosted CI admission refused: 401
// OIDC_TOKEN_INVALID for a token the issuer's keys, its audience or its lifetime refuse, 503
// OIDC_ISSUER_UNAVAILABLE for an issuer Dispatch cannot reach, and 403 HOSTED_CI_CALLER_REFUSED
// naming the failed rule.
func HostedCIAdmissionRefusal(err error) error {
	var token *hostedci.TokenRefusal
	var rule *hostedci.RuleRefusal
	switch {
	case errors.As(err, &token):
		return Errorf(apicode.OIDCTokenInvalid, "hosted CI token rejected (%s)", token.Reason)
	case errors.Is(err, hostedci.ErrIssuerUnavailable):
		return Errorf(apicode.OIDCIssuerUnavailable, "the hosted CI token issuer cannot be reached; try again in a minute")
	case errors.As(err, &rule):
		return HostedCIRuleRefusal(rule.Rule, rule.Error())
	}
	return err
}

// HostedCIRuleRefusal is 403 HOSTED_CI_CALLER_REFUSED naming the hosted CI rule that refused.
func HostedCIRuleRefusal(rule, why string) *apicode.Refused {
	return Errorf(apicode.HostedCICallerRefused, "hosted CI rule %s refuses this request: %s", rule, why)
}

func refusesAllButAHostedJob(_ *Server, r *http.Request, _ model.Actor, _ bool) bool {
	_, admitted := HostedCICallerOf(r.Context())
	return !admitted
}
