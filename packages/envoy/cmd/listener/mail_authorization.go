package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

var errRegistrationContinuity = errors.New("changing the registration principal requires its current key, its current proof, or a token of the person it names; with none of them this session's owner asks an operator to reset its record (`nats kv del envoy_known_sessions <session-id>`), which no caller does for itself: packages/envoy/README.md, \"Recovering a session whose registration key is lost\", holds the checks the operator makes first")

type mailAuthorizationKey struct{}

type mailAuthorization struct {
	deps    *listenerDeps
	request *http.Request
}

func authorizeMailRequest(r *http.Request, d *listenerDeps) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), mailAuthorizationKey{}, &mailAuthorization{deps: d, request: r}))
}

func mailAuthorizationOf(ctx context.Context) *mailAuthorization {
	authorization, _ := ctx.Value(mailAuthorizationKey{}).(*mailAuthorization)
	return authorization
}

func (a *mailAuthorization) names(sessionID string) bool {
	if a == nil || sessionID == "" {
		return true
	}
	if owner, alias := contracts.TaskSubagentOwner(sessionID); alias {
		sessionID = owner
	}
	if caller, bound := brokerCaller(a.request); bound && caller.Session == sessionID {
		return true
	}
	hidden, err := a.deps.privateProjects.holdOf(a.request).hidesSession(a.deps.sessions, a.deps.known, sessionID)
	return err == nil && !hidden
}

func (a *mailAuthorization) roles(held []string) []string {
	if a == nil {
		return held
	}
	held = edgeScopeOf(a.request, nil).roles(held)
	hold := a.deps.privateProjects.holdOf(a.request)
	shown := make([]string, 0, len(held))
	for _, role := range held {
		if allowed, err := hold.holds(role); err == nil && allowed {
			shown = append(shown, role)
		}
	}
	return shown
}

func (a *mailAuthorization) envelope(item contracts.Envelope) contracts.Envelope {
	if a == nil || item.Sender == nil {
		return item
	}
	if !a.names(item.Sender.SessionID) {
		item.Sender = &contracts.EnvelopeSender{SessionID: item.Sender.SessionID}
		return item
	}
	sender := *item.Sender
	sender.Roles = a.roles(sender.Roles)
	item.Sender = &sender
	return item
}

func registrationAuthority(ctx context.Context, r *http.Request, known *session.KnownSessions, sessionID, proof string) error {
	caller, _ := brokerCaller(r)
	readOnly := errors.New("registration continuity checked")
	_, err := known.AdmitRegistration(ctx, sessionID, requestPrincipal(r), nil, func(held session.Admission) error {
		if key, _, allowed, _ := held.RegistrationKey(caller.KeyThumbprint, proof, caller.ActsForPersonOf(held.KeyPrincipal())); key != "" && !allowed {
			return errRegistrationContinuity
		}
		return readOnly
	})
	if err != nil && !errors.Is(err, readOnly) {
		return err
	}
	return nil
}

func registrationCleanupAuthority(ctx context.Context, r *http.Request, d *listenerDeps, sessionID, proof string) error {
	if err := registrationAuthority(ctx, r, d.known, sessionID, proof); err != nil {
		return err
	}
	return unboundRegistrationAuthority(ctx, r, d.sessions, sessionID)
}

func unboundRegistrationAuthority(ctx context.Context, r *http.Request, sessions *session.SessionRegistry, sessionID string) error {
	if _, bound := brokerCaller(r); !bound {
		entry, found, err := sessions.StoredByWriter(ctx, sessionID)
		if err != nil {
			return err
		}
		if found && entry.BrokerToken {
			return errRegistrationContinuity
		}
	}
	return nil
}

func registrationLosesPrivateScope(ctx context.Context, d *listenerDeps, hold *privateHold, sessionID string) (bool, error) {
	entry, found, err := d.sessions.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		return false, err
	}
	for _, project := range entry.Projects {
		if refused, err := hold.refuses(project); err != nil || refused {
			return refused, err
		}
	}
	return false, nil
}

func sessionMutationHidden(ctx context.Context, r *http.Request, private *privateProjects, sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	if caller, bound := brokerCaller(r); bound && caller.Session == sessionID {
		return false, registrationAuthority(ctx, r, known, sessionID, "")
	}
	return private.holdOf(r).hidesNamed(sessions, known, sessionID)
}

func writeSessionMutationError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, errRegistrationContinuity) {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	if errors.Is(err, errPrivateProjectsUnknown) {
		writePrivateHoldError(w, err)
		return
	}
	writeStoreError(ctx, w, err, http.StatusServiceUnavailable)
}
