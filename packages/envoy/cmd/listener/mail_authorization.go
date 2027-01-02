package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

var errRegistrationContinuity = errors.New("changing the registration principal requires its current key, its current proof, or a token of the person it names; with none of them this session's owner asks an operator to reset it (`nats kv del envoy_known_sessions <session-id>`, then `nats kv del envoy_sessions <session-id>`), which no caller does for itself: packages/envoy/README.md, \"Recovering a session whose registration key is lost\", holds the checks the operator makes first")

var errSessionHeld = errors.New("this listener has no known-session record that says who may change this session, and the session's own registration does not name this caller's key or principal, so nothing was changed. Try again later: the listener accepts the caller once it can read such a record, or once the registration has ended, two hours after its last renewal at the latest")

var errSessionEntryUnread = errors.New("session registry unavailable")

var errMoveUnjudged = errors.New("the registration states a move, which this listener cannot judge without reading the session's known-session record, and it could not confirm that the session's entry names this caller's key, so nothing was changed. Try again once that record can be read")

func refusesCaller(err error) bool {
	return errors.Is(err, errRegistrationContinuity) || errors.Is(err, errSessionHeld) || errors.Is(err, errMoveUnjudged)
}

type entryRule struct {
	principal string
	key       string
	bound     bool
	recorded  bool
	ended     func(session.SessionEntry) bool
}

func callerRule(r *http.Request, admission session.Admission) *entryRule {
	if admission.HeldKey() != "" {
		return nil
	}
	caller, bound := brokerCaller(r)
	return &entryRule{principal: requestPrincipal(r), key: caller.KeyThumbprint, bound: bound, recorded: admission.Recorded()}
}

func (d *listenerDeps) registrationRule(r *http.Request, admission session.Admission) *entryRule {
	rule := callerRule(r, admission)
	if rule != nil {
		rule.ended = d.registrationEnded
	}
	return rule
}

func (d *listenerDeps) registrationEnded(entry session.SessionEntry) bool {
	return d.clk().Now().Sub(time.UnixMilli(entry.UpdatedAt)) >= d.sessions.TTL()
}

func (rule *entryRule) check(entry session.SessionEntry) error {
	if rule == nil || rule.ended != nil && rule.ended(entry) {
		return nil
	}
	owner := entry.OwnerFor(rule.principal, rule.key)
	switch {
	case owner == session.OwnerNone, owner == session.OwnerCaller, rule.recorded && owner != session.OwnerAnother:
		return nil
	case rule.bound, owner == session.OwnerUnnamed:
		return errSessionHeld
	}
	return errRegistrationContinuity
}

func (rule *entryRule) checks() []session.EntryCheck {
	if rule == nil {
		return nil
	}
	return []session.EntryCheck{rule.check}
}

func (rule *entryRule) checkStored(ctx context.Context, sessions *session.SessionRegistry, sessionID string) (session.SessionEntry, error) {
	if rule == nil {
		return session.SessionEntry{}, nil
	}
	entry, _, err := sessions.ReadEntry(ctx, sessionID)
	switch {
	case errors.Is(err, bus.ErrRefused):
		return session.SessionEntry{}, fmt.Errorf("%w (%v)", errSessionHeld, err)
	case err != nil:
		return session.SessionEntry{}, err
	}
	return entry, rule.check(entry)
}

func (rule *entryRule) checkRegistered(ctx context.Context, sessions *session.SessionRegistry, sessionID string, unavailable bool) (session.SessionEntry, error) {
	if rule == nil {
		return session.SessionEntry{}, nil
	}
	if !rule.bound && !unavailable {
		if copied, err := sessions.Get(sessionID); err == nil && rule.check(copied) == nil {
			return copied, nil
		}
	}
	entry, _, err := sessions.ReadEntry(ctx, sessionID)
	return entry, rule.checkRead(entry, err)
}

func (rule *entryRule) checkRead(entry session.SessionEntry, err error) error {
	switch {
	case rule == nil, errors.Is(err, bus.ErrRefused):
		return nil
	case err != nil:
		return fmt.Errorf("%w: %w", errSessionEntryUnread, err)
	}
	return rule.check(entry)
}

func entryOwnedBy(ctx context.Context, sessions *session.SessionRegistry, sessionID, _, key string) bool {
	entry, _, err := sessions.ReadEntry(ctx, sessionID)
	return err == nil && entry.NamesKey(key)
}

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
	return a == nil || a.deps.privateProjects.holdOf(a.request).publishRefusal(topic) == nil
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

func checkedRegistrationAuthority(ctx context.Context, r *http.Request, known *session.KnownSessions, sessionID, proof string, moves ...session.RegistrationMove) (session.Admission, error) {
	caller, _ := brokerCaller(r)
	readOnly := errors.New("registration continuity checked")
	var checked session.Admission
	admission, err := known.AdmitRegistration(ctx, sessionID, requestPrincipal(r), nil, func(held session.Admission) (session.StandingEntry, error) {
		if err := registrationContinuity(held, caller, caller.KeyThumbprint, proof); err != nil {
			return nil, err
		}
		checked = held
		return nil, readOnly
	}, moves...)
	if errors.Is(err, readOnly) {
		return checked, nil
	}
	return admission, err
}

type sessionAuthority struct {
	admission   session.Admission
	unavailable bool
	rule        *entryRule
}

func ownSessionAuthority(ctx context.Context, r *http.Request, known *session.KnownSessions, sessionID string) (sessionAuthority, error) {
	admission, err := checkedRegistrationAuthority(ctx, r, known, sessionID, "")
	unavailable := errors.Is(err, session.ErrKnownSessionsUnavailable)
	if err != nil && !unavailable {
		return sessionAuthority{}, err
	}
	return sessionAuthority{admission: admission, unavailable: unavailable, rule: callerRule(r, admission)}, nil
}

func registrationAuthorityInOutage(ctx context.Context, r *http.Request, d *listenerDeps, sessionID, proof string, budgetEnds time.Time, moves ...session.RegistrationMove) (*entryRule, error) {
	recordCtx, cancelRecord := d.outageRead(ctx, budgetEnds)
	defer cancelRecord()
	admission, err := checkedRegistrationAuthority(recordCtx, r, d.known, sessionID, proof, moves...)
	if errors.Is(err, errRegistrationContinuity) || errors.Is(err, session.ErrRegistrationMoveMismatch) {
		return nil, err
	}
	rule := d.registrationRule(r, admission)
	unavailable := errors.Is(err, session.ErrKnownSessionsUnavailable)
	if err != nil && !unavailable {
		rule.recorded = true
	}
	entryCtx, cancelEntry := d.outageRead(ctx, budgetEnds)
	defer cancelEntry()
	standing, refusal := rule.checkRegistered(entryCtx, d.sessions, sessionID, unavailable)
	switch {
	case refusesCaller(refusal):
		return rule, refusal
	case err != nil && len(moves) > 0 && rule != nil && refusal != nil:
		return rule, fmt.Errorf("%w: %v: %w", err, refusal, errMoveUnjudged)
	case err != nil && len(moves) > 0 && rule != nil && !standing.NamesKey(rule.key):
		return rule, fmt.Errorf("%w: %w", err, errMoveUnjudged)
	case err != nil || refusal != nil:
		return rule, errors.Join(err, refusal)
	}
	return rule, unboundRegistrationAuthority(entryCtx, r, d.sessions, sessionID)
}

func unboundRegistrationAuthority(ctx context.Context, r *http.Request, sessions *session.SessionRegistry, sessionID string) error {
	if _, bound := brokerCaller(r); !bound {
		entry, found, err := sessions.StoredByWriter(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("%w: %w", errSessionEntryUnread, err)
		}
		if found && entry.BrokerToken {
			return errRegistrationContinuity
		}
	}
	return nil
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

// sessionMutationHidden says whether the call may not change sessionID because the caller may not see
// it. For the session's own call it answers the rule of its authority and the session's registration
// as the session bucket's leader holds it, which the write of the session's record after the change
// judges in place of this pod's copy (reconcileTopicsOf): the registration that rule was checked
// against, or where the rule checks none (a key-held session), one read for that write alone. A read
// that fails leaves the write to this pod's copy; a leader that holds no registration leaves it none.
func sessionMutationHidden(ctx context.Context, r *http.Request, private *privateProjects, sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, *entryRule, leaderAnswer, error) {
	if caller, bound := brokerCaller(r); bound && caller.Session == sessionID {
		authority, err := ownSessionAuthority(ctx, r, known, sessionID)
		if err != nil {
			return false, authority.rule, leaderAnswer{}, err
		}
		if authority.rule == nil {
			stored, _, err := sessions.ReadEntry(ctx, sessionID)
			return false, nil, leaderAnswer{entry: stored, read: err == nil}, nil
		}
		stored, err := authority.rule.checkStored(ctx, sessions, sessionID)
		return false, authority.rule, leaderAnswer{entry: stored, read: err == nil}, err
	}
	hidden, err := private.holdOf(r).hidesNamed(sessions, known, sessionID)
	return hidden, nil, leaderAnswer{}, err
}

func roleClaimHidden(ctx context.Context, r *http.Request, d *listenerDeps, sessionID string) (bool, sessionAuthority, error) {
	if caller, bound := brokerCaller(r); !bound || caller.Session != sessionID {
		hidden, _, _, err := sessionMutationHidden(ctx, r, d.privateProjects, d.sessions, d.known, sessionID)
		return hidden, sessionAuthority{}, err
	}
	authority, err := ownSessionAuthority(ctx, r, d.known, sessionID)
	if err != nil {
		return false, authority, err
	}
	entry, err := authority.rule.checkStored(ctx, d.sessions, sessionID)
	if err == nil && authority.unavailable {
		err = entryAdmittedWithoutKnownSessions(d.privateProjects.holdOf(r), entry)
	}
	return false, authority, err
}

var errClaimAuthorityUnsettled = errors.New("the refreshed registration and its known-session record do not identify the same authority. Register again or retry")

func refreshedClaimAdmitted(ctx context.Context, r *http.Request, d *listenerDeps, sessionID string, refreshed session.SessionEntry, registration session.ClaimRegistration) (session.ClaimRegistration, bool, error) {
	if caller, bound := brokerCaller(r); !bound || caller.Session != sessionID {
		return registration, false, nil
	}
	authority, err := ownSessionAuthority(ctx, r, d.known, sessionID)
	if err == nil {
		err = authority.rule.check(refreshed)
	}
	if err != nil {
		return registration, authority.unavailable, err
	}
	if authority.unavailable {
		return registration, true, entryAdmittedWithoutKnownSessions(d.privateProjects.holdOf(r), refreshed)
	}
	if d.known != nil {
		caller, _ := brokerCaller(r)
		if !registration.AuthoritySettled(authority.admission, requestPrincipal(r), caller.KeyThumbprint) {
			return registration, false, errClaimAuthorityUnsettled
		}
		registration = registration.WithAuthority(authority.admission)
	}
	return registration, false, nil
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
