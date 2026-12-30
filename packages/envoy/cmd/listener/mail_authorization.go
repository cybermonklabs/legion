package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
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
	hidden, err := a.deps.privateProjects.holdOf(a.request).hidesSession(a.deps.sessions, a.deps.known, sessionID)
	return err == nil && !hidden
}

func (a *mailAuthorization) reads(topic string) bool {
	if a == nil {
		return true
	}
	if role, ok := roleframe.RoleOfTopic(topic); ok && edgeRoleRefusal(a.request, role) != nil {
		return false
	}
	refused, err := a.deps.privateProjects.holdOf(a.request).topicRefused("", topic)
	return err == nil && !refused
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

func registrationContinuity(held session.Admission, caller ciphertoken.Caller, key, proof string) error {
	if recorded, _, allowed, _ := held.RegistrationKey(key, proof, caller.ActsForPersonOf(held.KeyPrincipal())); recorded != "" && !allowed {
		return errRegistrationContinuity
	}
	return nil
}

func checkedRegistrationAuthority(ctx context.Context, r *http.Request, known *session.KnownSessions, sessionID, proof string) (session.Admission, error) {
	caller, _ := brokerCaller(r)
	readOnly := errors.New("registration continuity checked")
	var checked session.Admission
	admission, err := known.AdmitRegistration(ctx, sessionID, requestPrincipal(r), nil, func(held session.Admission) error {
		if err := registrationContinuity(held, caller, caller.KeyThumbprint, proof); err != nil {
			return err
		}
		checked = held
		return readOnly
	})
	if errors.Is(err, readOnly) {
		return checked, nil
	}
	return admission, err
}

func ownSessionAuthority(ctx context.Context, r *http.Request, known *session.KnownSessions, sessionID string, unavailable func() error) (session.Admission, bool, error) {
	admission, err := checkedRegistrationAuthority(ctx, r, known, sessionID, "")
	if !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		return admission, false, err
	}
	if unavailable != nil {
		err = unavailable()
	} else {
		err = nil
	}
	return admission, true, err
}

func registrationCleanupAuthority(ctx context.Context, r *http.Request, d *listenerDeps, sessionID, proof string) error {
	admission, err := checkedRegistrationAuthority(ctx, r, d.known, sessionID, proof)
	if err != nil {
		return err
	}
	if err := unboundRegistrationAuthority(ctx, r, d.sessions, sessionID); err != nil {
		return err
	}
	return unboundRecordAuthority(r, d.privateProjects.holdOf(r), admission)
}

func registrationAuthorityInOutage(ctx context.Context, r *http.Request, d *listenerDeps, sessionID, proof string, budgetEnds time.Time) error {
	clk := d.clk()
	ctx, cancel := clock.WithShownTimeout(clk, ctx, budgetEnds.Sub(clk.Now())/outageReadShare)
	defer cancel()
	return registrationCleanupAuthority(ctx, r, d, sessionID, proof)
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

var identityPrincipalPrefix = strings.TrimSuffix(ciphertoken.IdentityPrincipal("-"), "-")

func unboundRecordAuthority(r *http.Request, hold *privateHold, admission session.Admission) error {
	if _, bound := brokerCaller(r); bound || hold == nil {
		return nil
	}
	record := admission.Registration()
	projects := record.ScopeProjects()
	unscopedToken := record.Scope == nil && record.Principal != "" && !strings.HasPrefix(record.Principal, identityPrincipalPrefix)
	if len(projects) == 0 && !unscopedToken {
		return nil
	}
	private, err := hold.unnamed()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(private, func(project string) bool { return unscopedToken || slices.Contains(projects, project) }) {
		return errRegistrationContinuity
	}
	return nil
}

func unboundScopeUnknown(ctx context.Context, d *listenerDeps, hold *privateHold, sessionID string) (bool, error) {
	entry, found, err := d.sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return !found || !mailScope(entry, hold.source.now()).known, nil
}

var errPrivateScopeLoss = errors.New("the claim or registration would remove a stored private project while the known-session store is unavailable")

func entryAdmittedWithoutKnownSessions(hold *privateHold, entry session.SessionEntry) error {
	hold = hold.asIssued()
	for _, project := range entry.Projects {
		refused, err := hold.refuses(project)
		if err != nil {
			return err
		}
		if refused {
			return errPrivateScopeLoss
		}
	}
	return nil
}

func admittedWithoutKnownSessions(ctx context.Context, d *listenerDeps, hold *privateHold, sessionID string) error {
	if hold == nil {
		return nil
	}
	entry, found, err := d.sessions.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		return err
	}
	return entryAdmittedWithoutKnownSessions(hold, entry)
}

func sessionMutationHidden(ctx context.Context, r *http.Request, private *privateProjects, sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	if caller, bound := brokerCaller(r); bound && caller.Session == sessionID {
		_, _, err := ownSessionAuthority(ctx, r, known, sessionID, nil)
		return false, err
	}
	return private.holdOf(r).hidesNamed(sessions, known, sessionID)
}

func roleClaimHidden(ctx context.Context, r *http.Request, d *listenerDeps, sessionID string) (bool, bool, error) {
	if caller, bound := brokerCaller(r); bound && caller.Session == sessionID {
		_, unavailable, err := ownSessionAuthority(ctx, r, d.known, sessionID, func() error {
			return admittedWithoutKnownSessions(ctx, d, d.privateProjects.holdOf(r), sessionID)
		})
		return false, unavailable, err
	}
	hidden, err := sessionMutationHidden(ctx, r, d.privateProjects, d.sessions, d.known, sessionID)
	return hidden, false, err
}

var errClaimAuthorityUnsettled = errors.New("the refreshed registration and its known-session record do not identify the same authority. Register again or retry")

func refreshedClaimAdmitted(ctx context.Context, r *http.Request, d *listenerDeps, sessionID string, refreshed session.SessionEntry, registration session.ClaimRegistration) (session.ClaimRegistration, bool, error) {
	if caller, bound := brokerCaller(r); !bound || caller.Session != sessionID {
		return registration, false, nil
	}
	authority, unavailable, err := ownSessionAuthority(ctx, r, d.known, sessionID, func() error {
		return entryAdmittedWithoutKnownSessions(d.privateProjects.holdOf(r), refreshed)
	})
	if err == nil && !unavailable && d.known != nil {
		caller, _ := brokerCaller(r)
		if !registration.AuthoritySettled(authority, requestPrincipal(r), caller.KeyThumbprint) {
			return registration, false, errClaimAuthorityUnsettled
		}
		registration = registration.WithAuthority(authority)
	}
	return registration, unavailable, err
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
