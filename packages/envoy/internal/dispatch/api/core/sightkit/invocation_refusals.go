package sightkit

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

type RefusalScopeKey struct{}

type RefusalScope struct {
	Caller     wirekit.ResolvedCaller `json:"-" dispatch:"private"`
	Known      bool                   `json:"-" dispatch:"private"`
	Generation string                 `json:"-" dispatch:"private"`
	OwnStepOut bool                   `json:"-" dispatch:"private"`
}

// LeaveOwnStepOut keeps the step of this request out of the steps that its refusal lists, as the
// first answer does. A refusal that is sent again needs it: its step is committed by then.
func LeaveOwnStepOut(ctx context.Context) {
	if noted, ok := ctx.Value(RefusalScopeKey{}).(*RefusalScope); ok {
		noted.OwnStepOut = true
	}
}

func noteRefusalCaller(ctx context.Context, caller wirekit.ResolvedCaller) {
	if noted, ok := ctx.Value(RefusalScopeKey{}).(*RefusalScope); ok && !noted.Known && caller.Err == nil {
		noted.Caller, noted.Known = caller, true
	}
}

func NoteLimitedCaller(r *http.Request) {
	if caller, ok := r.Context().Value(wirekit.ResolvedCallerKey{}).(wirekit.ResolvedCaller); ok {
		noteRefusalCaller(r.Context(), caller)
	}
}
