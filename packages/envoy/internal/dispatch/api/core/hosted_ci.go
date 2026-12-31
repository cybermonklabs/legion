package core

import (
	"context"
	"net/http"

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
	return model.Actor{Service: &service, Credential: scopelessCredential}
}

func refusesAllButAHostedJob(_ *Server, r *http.Request, _ model.Actor, _ bool) bool {
	_, admitted := HostedCICallerOf(r.Context())
	return !admitted
}
