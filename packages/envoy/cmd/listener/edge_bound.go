package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	edgeTokenPrincipalPrefix  = "edge-token:"
	edgeSessionNotBoundReason = "session_not_bound"
)

func (a listenerAPIAuth) admitEdge(w http.ResponseWriter, r *http.Request) (agenttoken.Caller, bool) {
	raw, bearer := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !bearer {
		raw = ""
	}
	caller, err := a.edgeTokens.Admit(r.Context(), raw)
	if err == nil {
		return caller, true
	}
	var unavailable *agenttoken.UnavailableError
	switch {
	case errors.As(err, &unavailable):
		wait := max(unavailable.RetryAfter, time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
		writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{
			Code: "agent_token_unanswered", Error: "Dispatch could not check the agent token; try again shortly",
		})
	case errors.Is(err, agenttoken.ErrNotAgentToken):
		refuseEdge(http.StatusUnauthorized, "agent_token_required", "this listener requires a Dispatch personal agent token").write(w)
	default:
		refuseEdge(http.StatusForbidden, "agent_token_refused", "Dispatch did not admit this token for any project").write(w)
	}
	return agenttoken.Caller{}, false
}

func agentCallerOf(r *http.Request) (agenttoken.Caller, bool) {
	hold, ok := r.Context().Value(edgeHoldKey{}).(edgeHold)
	if !ok || hold.token.TokenID == "" {
		return agenttoken.Caller{}, false
	}
	return hold.token, true
}

func edgeBindingOf(c agenttoken.Caller) *session.EdgeBinding {
	return session.NewEdgeBinding(c.TokenID, c.Owner, c.AskedAt.UnixMilli())
}

func requestEdgeBinding(r *http.Request) *session.EdgeBinding {
	caller, _ := agentCallerOf(r)
	return edgeBindingOf(caller)
}

func deliverySubjectOf(sessionID string, binding *session.EdgeBinding) (string, error) {
	if binding == nil {
		return bus.DeliverSubject(sessionID), nil
	}
	return bus.EdgeDeliverSubject(binding.Token(), sessionID)
}

func reconfirmEdgeBinding(ctx context.Context, sessions *session.SessionRegistry, id string, caller agenttoken.Caller) error {
	if !bus.SubjectToken(id) {
		return session.ErrEdgeNotBound
	}
	entry, found, err := sessions.StoredByWriter(ctx, id)
	if err != nil {
		return err
	}
	if !found || !entry.BoundTo(caller.TokenID) {
		return session.ErrEdgeNotBound
	}
	return nil
}

func edgeSessionNotBound(ctx context.Context, sessions *session.SessionRegistry, id string, r *http.Request) *edgeRefusal {
	caller, ok := agentCallerOf(r)
	if !ok {
		return nil
	}
	if err := reconfirmEdgeBinding(ctx, sessions, id, caller); err != nil {
		if errors.Is(err, session.ErrEdgeNotBound) {
			return refuseEdge(http.StatusForbidden, edgeSessionNotBoundReason, "register this session with this agent token before acting for it", "session_id")
		}
		refusal := refuseEdge(http.StatusServiceUnavailable, "session_binding_unanswered", "the listener could not check this session's agent token binding")
		refusal.retryAfter = 1
		return refusal
	}
	return nil
}

func requestChangeCheck(r *http.Request, sessions *session.SessionRegistry, id string) store.WriteCheck {
	caller, ok := agentCallerOf(r)
	if !ok {
		return nil
	}
	return func(ctx context.Context) error { return reconfirmEdgeBinding(ctx, sessions, id, caller) }
}

func interestChangeAuthority(r *http.Request, sessions *session.SessionRegistry, id string) store.WriteCheck {
	if check := requestChangeCheck(r, sessions, id); check != nil {
		return check
	}
	return func(ctx context.Context) error {
		entry, found, err := sessions.StoredByWriter(ctx, id)
		if err != nil {
			return err
		}
		if found && entry.Edge != nil {
			return session.ErrEdgeNotBound
		}
		if found && entry.RegistrationPending {
			return session.ErrRegistrationPending
		}
		return nil
	}
}

func firstRegistrationInFlight() *edgeRefusal {
	refusal := refuseEdge(http.StatusServiceUnavailable, "first_registration_in_flight", "this session's first registration has not finished")
	refusal.retryAfter = 1
	return refusal
}

var errEdgePrincipalUnavailable = errors.New("the session's last registered principal could not be read")

func (d *listenerDeps) bindEdgeRegistration(ctx context.Context, r *http.Request, id, machine, admissionToken string) (uint64, *edgeRefusal, error) {
	caller, edge := agentCallerOf(r)
	entry := session.SessionEntry{MachineID: machine, AdmissionToken: admissionToken}
	sent := sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "sessions")
	var checkEdgePrincipal func() error
	if edge {
		if prepared, scoped := preparedDeliveryOf(r.Context()); scoped && prepared.registration.Session == id {
			if err := reconfirmEdgeBinding(ctx, d.sessions, id, caller); err != nil {
				if errors.Is(err, session.ErrEdgeNotBound) {
					return 0, wrongEdgeBinding(), nil
				}
				return 0, nil, err
			}
			return 0, nil, nil
		}
		if !bus.SubjectToken(id) {
			return 0, refuseEdge(http.StatusBadRequest, edgeSessionNotBoundReason, "session_id must be one subject token", "session_id"), nil
		}
		entry.Projects, entry.Edge = caller.Projects, edgeBindingOf(caller)
		entry.AdmissionToken = ""
		sent = sentSeries(d.checkCounters.EdgeSessionWrites, "kind", "binding_create")
		checkEdgePrincipal = func() error {
			principal, state, err := recordedPrincipal(ctx, d.clk(), d.known, id)
			if err != nil {
				return fmt.Errorf("%w: %w", errEdgePrincipalUnavailable, err)
			}
			switch state {
			case principalUnavailable:
				return errEdgePrincipalUnavailable
			case principalUnrecorded:
				return session.ErrEdgeNotBound
			case principalRecorded:
				if principal != edgeTokenPrincipalPrefix+caller.TokenID {
					return session.ErrEdgeNotBound
				}
			}
			return nil
		}
	}
	_, created, err := d.sessions.ReserveRegistration(ctx, id, entry, checkEdgePrincipal, sent)
	switch {
	case errors.Is(err, session.ErrRegistrationPending):
		return 0, firstRegistrationInFlight(), nil
	case errors.Is(err, session.ErrEdgeNotBound):
		return 0, wrongEdgeBinding(), nil
	case errors.Is(err, errEdgePrincipalUnavailable):
		refusal := refuseEdge(http.StatusServiceUnavailable, "session_principal_unanswered", "the listener could not confirm the session's last registered principal")
		refusal.retryAfter = 1
		return 0, refusal, nil
	case err != nil:
		return 0, nil, err
	}
	if edge && created != 0 {
		countCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, 2*time.Second)
		defer cancel()
		ahead, err := d.sessions.EdgeSessionsAheadOf(countCtx, caller.Owner, id, created)
		if err != nil {
			return created, nil, err
		}
		if ahead >= relaySocketMaxPerCaller {
			refusal := refuseEdge(http.StatusTooManyRequests, "edge_sessions_at_bound", fmt.Sprintf("an agent token's person may hold at most %d live edge sessions", relaySocketMaxPerCaller))
			refusal.retryAfter = 60
			return created, refusal, nil
		}
	}
	return created, nil, nil
}

func wrongEdgeBinding() *edgeRefusal {
	return refuseEdge(http.StatusForbidden, edgeSessionNotBoundReason, "this session belongs to a different credential", "session_id")
}

func (d *listenerDeps) releaseEdgeBinding(ctx context.Context, id string, revision uint64, edge bool) {
	if revision == 0 {
		return
	}
	release, cancel := clock.WithShownTimeout(d.clk(), context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	sent := sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "sessions")
	if edge {
		sent = sentSeries(d.checkCounters.EdgeSessionWrites, "kind", "binding_release")
	}
	_ = d.sessions.ReleaseEdgeBinding(release, id, revision, sent)
}

func edgeCheckHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := agentCallerOf(r)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), 2*time.Second)
		defer cancel()
		id := r.PathValue("session")
		if refusal := edgeSessionNotBound(ctx, d.sessions, id, r); refusal != nil {
			refusal.write(w)
			return
		}
		if err := d.sessions.RecheckEdgeWithin(ctx, id, edgeBindingOf(caller), caller.Projects, sentSeries(d.checkCounters.EdgeSessionWrites, "kind", "binding_recheck")); err != nil {
			writeStoreError(ctx, w, err, http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
