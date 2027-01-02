package sightkit

import (
	"context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var ErrNoAdmittedCaller = errors.New("api: the request reached a layer behind the caller gate with no caller the gate admitted")

type admittedCallerKey struct{}

func AdmittedCallerOf(r *http.Request) (actor model.Actor, human, ok bool) {
	return AdmittedCallerIn(r.Context())
}

func AdmitCaller(r *http.Request, caller wirekit.ResolvedCaller) *http.Request {
	ctx := r.Context()
	noteRefusalCaller(ctx, caller)
	if _, decided := ctx.Value(wirekit.ResolvedCallerKey{}).(wirekit.ResolvedCaller); !decided {
		ctx = context.WithValue(ctx, wirekit.ResolvedCallerKey{}, caller)
	}
	return r.WithContext(context.WithValue(ctx, admittedCallerKey{}, caller))
}

func AdmittedCallerIn(ctx context.Context) (actor model.Actor, human, ok bool) {
	caller, ok := ctx.Value(admittedCallerKey{}).(wirekit.ResolvedCaller)
	return caller.Actor, caller.Human, ok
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
