package sightkit

import (
	"context"

	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
)

type RefusalScopeKey struct{}

type RefusalScope struct {
	Caller     wirekit.ResolvedCaller `json:"-" dispatch:"private"`
	Known      bool                   `json:"-" dispatch:"private"`
	Generation string                 `json:"-" dispatch:"private"`
	Passed     bool                   `json:"-" dispatch:"private"`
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
