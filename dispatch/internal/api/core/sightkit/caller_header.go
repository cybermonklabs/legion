package sightkit

import (
	"context"
	"sync"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type HeldCallerKey struct{}

// HeldCaller keeps the caller that a request's credential resolved to, for the answer to name.
type HeldCaller struct {
	Guard    sync.Mutex  `json:"-" dispatch:"private"`
	Resolved bool        `json:"-" dispatch:"private"`
	Actor    model.Actor `json:"-" dispatch:"private"`
	Human    bool        `json:"-" dispatch:"private"`
}

// HeldCallerOf is the place ctx keeps its resolved caller, or nil.
func HeldCallerOf(ctx context.Context) *HeldCaller {
	held, _ := ctx.Value(HeldCallerKey{}).(*HeldCaller)
	return held
}

// HoldCaller keeps the caller that ctx's request resolved to, the last one of several.
func HoldCaller(ctx context.Context, actor model.Actor, human bool) {
	held := HeldCallerOf(ctx)
	if held == nil {
		return
	}
	held.Guard.Lock()
	held.Resolved, held.Actor, held.Human = true, actor, human
	held.Guard.Unlock()
}

// HoldSignedInPerson retains a successful foreground sign-in even when a later lookup fails.
func HoldSignedInPerson(ctx context.Context, login string) {
	HoldCaller(ctx, SignedInPerson(login), true)
}

// ForgetCaller leaves ctx's request with no resolved caller for its answer to name.
func ForgetCaller(ctx context.Context) {
	if held := HeldCallerOf(ctx); held != nil {
		held.Guard.Lock()
		held.Resolved, held.Actor, held.Human = false, model.Actor{}, false
		held.Guard.Unlock()
	}
	if noted, ok := ctx.Value(RefusalScopeKey{}).(*RefusalScope); ok {
		noted.Caller, noted.Known = wirekit.ResolvedCaller{}, false
	}
}

// Caller is the caller held kept, and whether it kept one.
func (held *HeldCaller) Caller() (actor model.Actor, human, resolved bool) {
	held.Guard.Lock()
	defer held.Guard.Unlock()
	return held.Actor, held.Human, held.Resolved
}

func SignedInPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: PersonCredential, Proven: true}
}
