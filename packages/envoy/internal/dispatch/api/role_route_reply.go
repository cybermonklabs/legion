package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

const replyForbiddenSession = "session may reply only to its own delivery, to one sent for a role it holds while it is live, or to one the listener handed it from a session it replaced"

func attemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

type roleHolderReply struct {
	route string
	named bool
}

func (r roleHolderReply) allows(route string) bool {
	return r.named && r.route == route
}

func (s *server) roleHolderReplyOf(r *http.Request, actor model.Actor, id, query string, args ...any) (roleHolderReply, error) {
	if _, err := uuid.Parse(id); err != nil {
		return roleHolderReply{}, nil
	}
	var route string
	var attemptSession *string
	err := s.Deps.Store.Pool.QueryRow(r.Context(), query, append([]any{id}, args...)...).Scan(&route, &attemptSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return roleHolderReply{}, nil
	}
	if err != nil {
		return roleHolderReply{}, fmt.Errorf("read the route and the attempt that the reply to %s answers: %w", id, err)
	}
	principal, err := s.callerPrincipal(r)
	if err != nil {
		return roleHolderReply{}, err
	}
	return s.lookUpRoleHolderReply(r.Context(), route, attemptSession, actor, principal)
}

func (s *server) callerPrincipal(r *http.Request) (string, error) {
	actor, resolved, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", err
	}
	if !resolved || actor.Credential == nil {
		return "", nil
	}
	return actor.Credential.Principal, nil
}

func (s *server) lookUpRoleHolderReply(ctx context.Context, route string, attemptSession *string, actor model.Actor, actsFor string) (roleHolderReply, error) {
	verdict := roleHolderReply{route: route}
	parsed, err := model.ParseRoute(route)
	if err != nil || s.Deps.Envoy == nil || (attemptSession != nil && *attemptSession == actor.ID) {
		return verdict, nil
	}
	switch parsed.Kind {
	case "role":
		holder, err := s.Deps.Envoy.Role(ctx, parsed.ID)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery: %s", route, err.Error())
		}
		verdict.named = err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive
	case "session":
		if attemptSession == nil {
			return verdict, nil
		}
		successors, err := s.sessionSuccessors(ctx, *attemptSession)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery: %s", *attemptSession, err.Error())
		}
		if err == nil && successors.ReadPending {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery", *attemptSession)
		}
		verdict.named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}

const successorLookupsAtOnce = 8

type successorLookupsKey struct{}

type successorLookups struct {
	ctx   context.Context
	slots chan struct{}
	mu    sync.Mutex
	calls map[string]*successorLookup
}

type successorLookup struct {
	done   chan struct{}
	answer listenerwire.SessionSuccessors
	err    error
}

func withSuccessorLookups(ctx context.Context) context.Context {
	if ctx.Value(successorLookupsKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, successorLookupsKey{}, &successorLookups{
		ctx: ctx, slots: make(chan struct{}, successorLookupsAtOnce), calls: make(map[string]*successorLookup),
	})
}

func (s *server) sessionSuccessors(ctx context.Context, target string) (listenerwire.SessionSuccessors, error) {
	lookups, _ := ctx.Value(successorLookupsKey{}).(*successorLookups)
	if lookups == nil {
		return s.Deps.Envoy.Successors(ctx, target)
	}
	lookups.mu.Lock()
	call, found := lookups.calls[target]
	if !found {
		call = &successorLookup{done: make(chan struct{})}
		lookups.calls[target] = call
		go call.run(lookups, s.Deps.Envoy, target)
	}
	lookups.mu.Unlock()
	select {
	case <-call.done:
		return call.answer, call.err
	case <-ctx.Done():
		return listenerwire.SessionSuccessors{}, ctx.Err()
	}
}

func (call *successorLookup) run(lookups *successorLookups, client dispatchenvoy.Directory, target string) {
	defer close(call.done)
	select {
	case lookups.slots <- struct{}{}:
		defer func() { <-lookups.slots }()
	case <-lookups.ctx.Done():
		call.err = lookups.ctx.Err()
		return
	}
	if call.err = lookups.ctx.Err(); call.err == nil {
		call.answer, call.err = client.Successors(lookups.ctx, target)
	}
}
