package sightkit

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var ErrNoAdmittedCaller = errors.New("api: the request reached a layer behind the caller gate with no caller the gate admitted")

type admittedCallerKey struct{}

type admittedCaller struct {
	wirekit.ResolvedCaller
	project ProjectTie
}

func AdmittedCallerOf(r *http.Request) (actor model.Actor, human, ok bool) {
	return AdmittedCallerIn(r.Context())
}

func AdmitCaller(r *http.Request, caller wirekit.ResolvedCaller) *http.Request {
	ctx := r.Context()
	noteRefusalCaller(ctx, caller)
	if _, decided := ctx.Value(wirekit.ResolvedCallerKey{}).(wirekit.ResolvedCaller); !decided {
		ctx = context.WithValue(ctx, wirekit.ResolvedCallerKey{}, caller)
	}
	return r.WithContext(context.WithValue(ctx, admittedCallerKey{}, admittedCaller{ResolvedCaller: caller, project: ProjectOfCaller(r, caller.Actor)}))
}

func AdmittedCallerIn(ctx context.Context) (actor model.Actor, human, ok bool) {
	caller, ok := ctx.Value(admittedCallerKey{}).(admittedCaller)
	return caller.Actor, caller.Human, ok
}

// AdmittedProjectIn is the project that the broker token of the admitted caller is bound to, and ok
// is false where ctx carries no admitted caller.
func AdmittedProjectIn(ctx context.Context) (project ProjectTie, ok bool) {
	caller, ok := ctx.Value(admittedCallerKey{}).(admittedCaller)
	return caller.project, ok
}

func BearerRefusal(rule routing.Caller) error {
	message, _ := BearerRefusalMessage(rule.Refusal)
	return wirekit.Errorf(rule.Refusal, "%s", message)
}

func BearerRefusalMessage(refusal apicode.Code) (message string, known bool) {
	switch refusal {
	case apicode.AcceptForbidden:
		return "accept requires an agent bearer token", true
	case apicode.HandoffForbidden:
		return "a handoff is written by an agent session under a bearer token, naming itself in actor", true
	case apicode.ReplyForbidden:
		return "reply requires an agent bearer token", true
	case apicode.CheckInOtherSession:
		return "a reminder is recorded by the agent session the check-in names, under a bearer token", true
	}
	return "", false
}
