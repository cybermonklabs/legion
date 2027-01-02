package sandbox

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type observer struct {
	dirty map[claim.Token]bool
	wake  chan struct{}
}

func (o *observer) mark(token claim.Token) {
	o.dirty[token] = true
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (r *Runtime) join(loc runtime.Locator) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.watch[loc.Claim] = loc
	delete(r.dispatchTokenUnread, loc.Claim)
	if r.observer != nil {
		r.observer.mark(loc.Claim)
	}
}

func (r *Runtime) launcherReported(token claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.launcherChanged)
	r.launcherChanged = make(chan struct{})
	if r.observer != nil {
		r.observer.mark(token)
	}
}

func (r *Runtime) adopt(locs []runtime.Locator, whole bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, loc := range locs {
		if _, ok := r.watch[loc.Claim]; ok {
			continue
		}
		r.watch[loc.Claim] = loc
		if r.dispatch.Broker {
			r.dispatchTokenUnread[loc.Claim] = loc.Incarnation
		}
		if r.observer != nil {
			r.observer.mark(loc.Claim)
		}
	}
	if whole {
		r.dispatchTokensReconciled = true
	}
	r.tellEndReadings()
}

func (r *Runtime) forget(token claim.Token) {
	r.mu.Lock()
	delete(r.watch, token)
	delete(r.sessions, token)
	delete(r.dispatchTokenUnread, token)
	live, moved := r.keepDispatchToken(token, "", false)
	r.mu.Unlock()
	r.logLiveDispatchTokens(live, moved)
}

func (r *Runtime) forgetIf(loc runtime.Locator) {
	r.mu.Lock()
	if current, ok := r.watch[loc.Claim]; ok && current.Incarnation == loc.Incarnation {
		delete(r.watch, loc.Claim)
	}
	if named, ok := r.sessions[loc.Claim]; ok && named.incarnation == loc.Incarnation {
		delete(r.sessions, loc.Claim)
	}
	if unread, ok := r.dispatchTokenUnread[loc.Claim]; ok && unread == loc.Incarnation {
		delete(r.dispatchTokenUnread, loc.Claim)
	}
	live, moved := len(r.dispatchTokenClaims), false
	if held, ok := r.dispatchTokenClaims[loc.Claim]; ok && held == loc.Incarnation {
		live, moved = r.keepDispatchToken(loc.Claim, "", false)
	}
	r.mu.Unlock()
	r.logLiveDispatchTokens(live, moved)
}

func (r *Runtime) recorded(token claim.Token) (runtime.Locator, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	loc, ok := r.watch[token]
	return loc, ok
}

type launchedSession struct {
	incarnation, session string
}

func (r *Runtime) nameSession(loc runtime.Locator, l launch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	session := ""
	switch {
	case r.agentSecrets == nil || r.agentSecrets.ExchangeAudience == "":
	case l.runsClaude():
		session = l.claude.session
	case l.runsOMP():
		session = l.omp.session
	}
	if session == "" {
		delete(r.sessions, loc.Claim)
		return
	}
	r.sessions[loc.Claim] = launchedSession{incarnation: loc.Incarnation, session: session}
}

func (r *Runtime) LaunchSession(loc runtime.Locator) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	named, ok := r.sessions[loc.Claim]
	if !ok || named.incarnation != loc.Incarnation {
		return "", false
	}
	return named.session, true
}

func (r *Runtime) DispatchTokens() DispatchTokens {
	r.mu.Lock()
	defer r.mu.Unlock()
	return DispatchTokens{
		TransitionLaunches: r.transitionLaunches, LastTransitionLaunch: r.lastTransitionLaunch,
		LiveLaunches: len(r.dispatchTokenClaims),
		Complete:     r.dispatchTokensReconciled && len(r.dispatchTokenUnread) == 0,
	}
}

func (r *Runtime) launchedDispatchToken(loc runtime.Locator, carried bool) {
	if !r.dispatch.Broker {
		return
	}
	r.mu.Lock()
	live, moved := r.keepDispatchToken(loc.Claim, loc.Incarnation, carried)
	if carried {
		r.transitionLaunches++
		r.lastTransitionLaunch = r.now()
	}
	launches := r.transitionLaunches
	r.mu.Unlock()
	if carried {
		r.log.Warn("sandbox: a launch into a pod with no exchange identity carries the transition Dispatch token",
			"claim", loc.Claim, "pod", loc.Sandbox.Name, "transitionLaunches", launches, "liveLaunchesWithDispatchToken", live)
	}
	r.logLiveDispatchTokens(live, moved)
}

func (r *Runtime) observeDispatchToken(loc runtime.Locator, carried bool) {
	if !r.dispatch.Broker {
		return
	}
	r.mu.Lock()
	if current, ok := r.watch[loc.Claim]; !ok || current.Incarnation != loc.Incarnation {
		r.mu.Unlock()
		return
	}
	if unread, ok := r.dispatchTokenUnread[loc.Claim]; ok && unread == loc.Incarnation {
		delete(r.dispatchTokenUnread, loc.Claim)
	}
	live, moved := r.keepDispatchToken(loc.Claim, loc.Incarnation, carried)
	r.mu.Unlock()
	r.logLiveDispatchTokens(live, moved)
}

func (r *Runtime) keepDispatchToken(token claim.Token, incarnation string, carried bool) (live int, moved bool) {
	if !r.dispatch.Broker {
		return 0, false
	}
	before := len(r.dispatchTokenClaims)
	if carried {
		r.dispatchTokenClaims[token] = incarnation
	} else {
		delete(r.dispatchTokenClaims, token)
	}
	return len(r.dispatchTokenClaims), len(r.dispatchTokenClaims) != before
}

func (r *Runtime) logLiveDispatchTokens(live int, moved bool) {
	if moved {
		r.log.Info("sandbox: live launches carrying a Dispatch token", "count", live)
	}
}

func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	r.mu.Lock()
	if r.observer != nil {
		r.mu.Unlock()
		return nil, errors.New("sandbox runtime: already observed; one Observe runs at a time")
	}
	o := &observer{dirty: map[claim.Token]bool{}, wake: make(chan struct{}, 1)}
	for token := range r.watch {
		o.mark(token)
	}
	r.observer = o
	r.mu.Unlock()

	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		defer func() {
			r.mu.Lock()
			r.observer = nil
			r.mu.Unlock()
		}()
		tick := time.NewTicker(r.probeInterval)
		defer tick.Stop()
		for {
			for {
				loc, ok := r.nextDirty(o)
				if !ok {
					break
				}
				obs := r.evaluate(ctx, loc)
				closed := false
				if obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess {
					closed, _ = r.TaskScopeEnd(ctx, loc, loc.Sandbox.Generation)
				}
				if current, ok := r.recorded(loc.Claim); !ok || current.Incarnation != loc.Incarnation {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case out <- obs:
				}
				if closed {
					r.forgetIf(loc)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-o.wake:
			case <-tick.C:
				r.mu.Lock()
				for token := range r.watch {
					o.mark(token)
				}
				r.mu.Unlock()
			}
		}
	}()
	return out, nil
}

func (r *Runtime) nextDirty(o *observer) (runtime.Locator, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(o.dirty) > 0 {
		tokens := make([]claim.Token, 0, len(o.dirty))
		for token := range o.dirty {
			tokens = append(tokens, token)
		}
		token := slices.Min(tokens)
		delete(o.dirty, token)
		if loc, ok := r.watch[token]; ok {
			return loc, true
		}
	}
	return runtime.Locator{}, false
}
