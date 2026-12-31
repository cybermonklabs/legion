package core

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type heldCallerKey struct{}

// HeldCaller keeps the caller that a request's credential resolved to, for the answer to name.
type HeldCaller struct {
	guard    sync.Mutex
	resolved bool
	actor    model.Actor
	human    bool
}

// WithHeldCaller is ctx with held as the place its resolved caller is kept, or none where held is nil.
func WithHeldCaller(ctx context.Context, held *HeldCaller) context.Context {
	return context.WithValue(ctx, heldCallerKey{}, held)
}

// HeldCallerOf is the place ctx keeps its resolved caller, or nil.
func HeldCallerOf(ctx context.Context) *HeldCaller {
	held, _ := ctx.Value(heldCallerKey{}).(*HeldCaller)
	return held
}

// HoldCaller keeps the caller that ctx's request resolved to, the last one of several.
func HoldCaller(ctx context.Context, actor model.Actor, human bool) {
	held := HeldCallerOf(ctx)
	if held == nil {
		return
	}
	held.guard.Lock()
	held.resolved, held.actor, held.human = true, actor, human
	held.guard.Unlock()
}

// HoldSignedInPerson retains a successful foreground sign-in even when a later lookup fails.
func HoldSignedInPerson(ctx context.Context, login string) {
	HoldCaller(ctx, signedInPerson(login), true)
}

// KeepHeldCaller is the function that puts back the caller that ctx's request holds now, whatever is
// held on it in between. A write that runs again calls it before each run, so an answer never names a
// person whom only an earlier run accepted.
func KeepHeldCaller(ctx context.Context) (putBack func()) {
	held := HeldCallerOf(ctx)
	if held == nil {
		return func() {}
	}
	actor, human, resolved := held.Caller()
	return func() {
		held.guard.Lock()
		held.resolved, held.actor, held.human = resolved, actor, human
		held.guard.Unlock()
	}
}

// ForgetCaller leaves ctx's request with no resolved caller for its answer to name.
func ForgetCaller(ctx context.Context) {
	if held := HeldCallerOf(ctx); held != nil {
		held.guard.Lock()
		held.resolved, held.actor, held.human = false, model.Actor{}, false
		held.guard.Unlock()
	}
	if noted, ok := ctx.Value(RefusalScopeKey{}).(*RefusalScope); ok {
		noted.Caller, noted.Known = ResolvedCaller{}, false
	}
}

// Caller is the caller held kept, and whether it kept one.
func (held *HeldCaller) Caller() (actor model.Actor, human, resolved bool) {
	held.guard.Lock()
	defer held.guard.Unlock()
	return held.actor, held.human, held.resolved
}

func signedInPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
}
