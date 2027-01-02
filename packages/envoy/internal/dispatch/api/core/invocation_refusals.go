package core

import (
	"context"

	"net/http"
)

type RefusalCallerKey struct{}

type RefusalCaller struct {
	Caller ResolvedCaller `json:"-" dispatch:"private"`
	Known  bool           `json:"-" dispatch:"private"`
}

func noteRefusalCaller(ctx context.Context, caller ResolvedCaller) {
	if noted, ok := ctx.Value(RefusalCallerKey{}).(*RefusalCaller); ok && !noted.Known && caller.Err == nil {
		noted.Caller, noted.Known = caller, true
	}
}

func noteLimitedCaller(r *http.Request) {
	if caller, ok := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); ok {
		noteRefusalCaller(r.Context(), caller)
	}
}
