package main

// edge_bound.go is a shared listener's hold of a session an edge listener forwards with its
// caller's Dispatch agent token, once apiAuth admitted the request on the edge hop (edge_hop.go).
//
//   - The hold: the request is held as a limited member's is (withLimitedHold, project_scope.go),
//     with E the projects Dispatch answered for the token, and two rules of its own: no GitHub
//     topic is followed (listenerwire.EdgeReasonGitHubNotServed), and the binding.
//   - The binding: an agent token names a person, not a session, so the session's record is the
//     one place that says which token's session it is (session.SessionEntry.Edge). The first
//     edge-forwarded registration of an id acquires it before it changes anything of the session
//     (bindEdgeRegistration, session.SessionRegistry.BindEdgeWithin), refused where the id's
//     known-session record names another principal, and every later edge-forwarded request acts
//     only on a session whose record names its token (edgeSessionNotBound), refused 403
//     session_not_bound otherwise. A registration reads the binding again at the bucket's leader
//     before each change another credential's session could suffer (reconfirmEdgeBinding), a
//     role claim's write and an unsubscribe's interest row are checked against it once they
//     landed and taken back where it moved (requestChangeCheck), a delete removes the record only
//     at a revision bound to the token (session.DeleteConditions.EdgeToken), and no edge request
//     changes this replica's admissions (sessionDelivery.admit), so a credential that took the
//     session after the first read loses nothing to the token's request. The session's relay and
//     reply subjects are spelled from the record alone (deliverySubjectOf, replySubjectOf), so the
//     NATS auth service's grant, which is spelled with the token a connection presents
//     (natsgrant.EdgeSession), holds the binding too.
//   - The recheck: every edge-forwarded request on a bound session, and the edge's check of it
//     (edgeCheckHandler), writes Dispatch's answer on the record when its projects changed or the
//     record's answer is edgeRecheckEvery old (recheckEdgeRecord), and the relay sends the session
//     a frame only while that answer is younger than agenttoken.AnswerLife, of a project it names
//     (sessionRelays.edgeBoundVerdict), and drops the topics of a project it no longer names
//     (sessionRelays.scheduleEdgeTopicDrop, dropUnservedEdgeTopics).
//   - The bound: one person holds at most edgeSessionsPerPerson live edge-bound sessions, and a
//     first registration past it is refused 429 edge_sessions_at_bound. It holds against first
//     registrations that arrive at once, on any number of shared listeners: each creates its
//     record first, and is admitted only on the count of the person's records that precede its
//     own in the session bucket's order of revisions, which every replica's copy reads alike
//     (bindEdgeRegistration, session.SessionRegistry.EdgeSessionsAheadOf).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// edgeRecheckEvery is how old the answer an edge-bound session's record holds may grow before
	// an edge-forwarded request on the session writes its own answer there, though the projects
	// are unchanged (recheckEdgeRecord): the edge's socket asks Dispatch and forwards its check
	// every relaySocketCheckDefault, so a live socket keeps the record's answer within this of
	// now, well inside agenttoken.AnswerLife, past which the relay holds the session's frames.
	edgeRecheckEvery = 15 * time.Second
	// edgeRecheckWriteTimeout bounds the recheck's write of the record, a leader read and a write.
	edgeRecheckWriteTimeout = 2 * time.Second
	// edgeSessionsPerPerson is how many live edge-bound sessions one person holds on the shared
	// listeners at most: the sockets one person opens on one edge replica
	// (relaySocketMaxPerCaller), so the consumers an outside person adds to ENVOY_NOTIFICATIONS
	// are bounded too. It holds against first registrations that arrive at once, on any number
	// of shared listeners, since each is counted against the person's records that precede its
	// own in the session bucket's order of revisions (bindEdgeRegistration).
	edgeSessionsPerPerson = relaySocketMaxPerCaller
	// edgeSessionsCountWait bounds a first edge registration's wait for this listener's copy of
	// the session bucket to apply the record it created, and the count that follows
	// (session.SessionRegistry.EdgeSessionsAheadOf), inside the registration's budget, so the
	// release of that record after a refusal keeps the rest of the budget.
	edgeSessionsCountWait = 2 * time.Second
	// edgeSessionsRetryAfter is the Retry-After, in seconds, of a registration refused at that
	// bound: a slot frees when one of the person's sessions deregisters or stops registering.
	edgeSessionsRetryAfter = 60
	// edgeTokenPrincipalPrefix opens the principal an edge-forwarded agent token acts as
	// (requestPrincipal), edge-token:<token id>, never the edge's own platform subject.
	edgeTokenPrincipalPrefix = "edge-token:"
)

// withAgentHold marks a request an edge forwarded with its caller's agent token, which Dispatch
// answered as caller (apiAuth, admitForwarded): it is held as withLimitedHold holds a limited
// member's request, to E, the projects of caller, with view the listener's envoy_private_projects,
// which gives each project of E its form, and caller the answer every rule of this file reads.
// logger gets what an answer to it hides.
func withAgentHold(ctx context.Context, caller agenttoken.Caller, view *privateProjects, logger *logging.Logger) context.Context {
	return context.WithValue(ctx, edgeHoldKey{}, edgeHold{
		logger:          logger,
		projects:        caller.Projects,
		privateProjects: view,
		agent:           &caller,
	})
}

// agentCallerOf is the answer r's agent token was admitted on (withAgentHold), and whether r is
// an edge-forwarded request at all.
func agentCallerOf(r *http.Request) (agenttoken.Caller, bool) {
	hold, held := r.Context().Value(edgeHoldKey{}).(edgeHold)
	if !held || hold.agent == nil {
		return agenttoken.Caller{}, false
	}
	return *hold.agent, true
}

// edgeBindingOf is what a write for caller's own request records of it on its session's record.
func edgeBindingOf(caller agenttoken.Caller) *session.EdgeBinding {
	return session.NewEdgeBinding(caller.TokenID, caller.Owner, caller.AskedAt.UnixMilli())
}

// requestEdgeBinding is the binding a write for r records (edgeBindingOf), nil for a request no
// edge forwarded, whose write ends any binding the record holds.
func requestEdgeBinding(r *http.Request) *session.EdgeBinding {
	if caller, ok := agentCallerOf(r); ok {
		return edgeBindingOf(caller)
	}
	return nil
}

// binding is the binding the hold's registration writes (requestEdgeBinding), nil for a nil hold
// or one of no agent token.
func (h *edgeTopicHold) binding() *session.EdgeBinding {
	if h == nil || h.agent == nil {
		return nil
	}
	return edgeBindingOf(*h.agent)
}

// reconfirm reads the binding of the hold's session again before a change of its registration
// that another credential's session could suffer (reconfirmEdgeBinding), and answers nil for a nil
// hold or one of no agent token, whose registration is bound to nothing.
func (h *edgeTopicHold) reconfirm(ctx context.Context, sessions *session.SessionRegistry) error {
	if h == nil || h.agent == nil {
		return nil
	}
	return reconfirmEdgeBinding(ctx, sessions, h.sessionID, *h.agent)
}

// tokenProjects is the projects and the person of r's verified token, which decide whether r's
// caller sees a closing or private project (projectAnswer.seenBy): a broker token's list and
// person, an edge-forwarded agent token's projects as Dispatch answered them and no person, since
// that answer already holds only the projects the person sees, and none for any other request.
func tokenProjects(r *http.Request) (projects []string, person string, proven bool) {
	if caller, ok := agentCallerOf(r); ok {
		return caller.Projects, "", true
	}
	if caller, ok := brokerCaller(r); ok {
		return caller.Projects, caller.Person, true
	}
	return nil, "", false
}

// agentFollowedTopics is the sentence that says what a session an edge forwarded with an agent
// token follows (edgeTopicHold.followed).
func agentFollowedTopics(projects []string) string {
	return fmt.Sprintf("a session at the edge follows its own agent subject and the topics of %s, and no GitHub topic", strings.Join(projects, ", "))
}

// deliverySubjectOf is sessionID's relay subject, spelled from entry, its record, and from nothing
// else: bus.EdgeDeliverSubject with the record's token for an edge-bound session, and
// bus.DeliverSubject for every other. Every writer of a session's relay subject calls it: the
// relay's frames (publishFrame), the task frame (publishTaskFrame), the connection probe
// (probeSessionConnection) and the registration's answer (registerPass). Its error is an
// edge-bound record whose token or session id is not one subject token, for which it spells no
// subject, and each writer then sends nothing.
func deliverySubjectOf(sessionID string, entry session.SessionEntry) (string, error) {
	if entry.Edge != nil {
		return bus.EdgeDeliverSubject(entry.Edge.Token(), sessionID)
	}
	return bus.DeliverSubject(sessionID), nil
}

// replySubjectOf is the reply subject of one frame or probe sent to sessionID under inbox, spelled
// from entry, its record, as deliverySubjectOf spells the relay subject: bus.EdgeSessionReplySubject
// with the record's token for an edge-bound session, whose edge connection may publish only those
// (bus.EdgeSessionReplies), and bus.SessionReplySubject for every other. Its error is the edge
// builder's, as deliverySubjectOf's is.
func replySubjectOf(inbox, sessionID string, entry session.SessionEntry) (string, error) {
	if entry.Edge != nil {
		return bus.EdgeSessionReplySubject(inbox, entry.Edge.Token(), sessionID)
	}
	return bus.SessionReplySubject(inbox, sessionID), nil
}

// notBoundRefusal is the 403 session_not_bound of an edge-forwarded request on sessionID, whose
// record its token did not register: its error names the session and no token or project.
func notBoundRefusal(sessionID string) *sessionRefusal {
	return &sessionRefusal{reason: listenerwire.EdgeReasonSessionNotBound,
		message: fmt.Sprintf("session %s is not one this agent token registered, so a request with this token may not act as it", sessionID)}
}

// edgeSessionNotBound is sessionNotBound's rule for an edge-forwarded request of the agent token
// caller acting as sessionID: nil when the record the bucket stream's leader holds for sessionID
// is a writer's and bound to caller's token (session.SessionRegistry.StoredByWriter, so a record
// the server wrote, or one a cache behind still shows, binds nothing), and 403 session_not_bound
// for a session whose record names another token or none, an in-house session's among them, and
// for an id with no record. A read that did not answer is the bus-unavailable 503. An empty
// session is no refusal, as sessionNotBound's: the message routes then refuse a message that
// names no session at the edge (edgeSenderRefusal). A bound session's record takes the answer the
// request was admitted on where it is due (recheckEdgeRecord).
func edgeSessionNotBound(r *http.Request, logger *logging.Logger, sessions *session.SessionRegistry, caller agenttoken.Caller, sessionID string) *sessionRefusal {
	if sessionID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), sendSessionReadTimeout)
	defer cancel()
	entry, written, err := sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		logger.Warn("listener: an edge-forwarded request acts as a session whose registration could not be read",
			slog.String("request_session", sessionID), slog.String("path", r.URL.Path), slog.String("error", err.Error()))
		return &sessionRefusal{unread: fmt.Errorf("read the registration of session %s: %w", sessionID, err)}
	}
	if !written || !entry.BoundTo(caller.TokenID) {
		logger.Warn("listener: an edge-forwarded agent token acts as a session it did not register",
			slog.String("token_id", caller.TokenID), slog.String("request_session", sessionID), slog.String("path", r.URL.Path))
		return notBoundRefusal(sessionID)
	}
	recheckEdgeRecord(r.Context(), logger, sessions, sessionID, entry, caller)
	return nil
}

// recheckEdgeRecord writes caller's answer on sessionID's record, entry as the leader holds it,
// bound to caller's token, when the answer names other projects than the record holds or the
// record's answer is edgeRecheckEvery older than caller's (session.SessionRegistry.
// RecheckEdgeWithin): the record is what the relaying replica holds the session's frames to, so a
// project taken off the token, or the person's loss of access to it, reaches the relay at the
// next request or edge check, and a live token keeps the record's answer young. A write that
// failed is logged and decides nothing of the request: the record still binds the session to the
// token, and the next request or check writes again.
//
// A placeholder, the record a first registration of the session holds the binding with until its
// own write lands (session.SessionEntry.EdgePlaceholder), is nothing to do: its revision is the
// one the count of the person's sessions is fenced on (session.SessionRegistry.
// EdgeSessionsAheadOf), which a write would move, and no relay sends its session a frame by its
// answer, which the registration's own write replaces. So it is not asked to write at all, and
// RecheckEdgeWithin, which reads the record again, writes nothing over one either.
func recheckEdgeRecord(ctx context.Context, logger *logging.Logger, sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry, caller agenttoken.Caller) {
	if entry.EdgePlaceholder() {
		return
	}
	if slices.Equal(entry.Projects, caller.Projects) && caller.AskedAt.Sub(time.UnixMilli(entry.Edge.CheckedAt())) < edgeRecheckEvery {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, edgeRecheckWriteTimeout)
	defer cancel()
	if err := sessions.RecheckEdgeWithin(writeCtx, sessionID, edgeBindingOf(caller), caller.Projects); err != nil {
		logger.Warn("listener could not write the agent token's answer on its session's record; the next request or edge check writes it",
			slog.String("session_id", sessionID), slog.String("token_id", caller.TokenID), slog.String("error", err.Error()))
	}
}

// reconfirmEdgeBinding reads sessionID's record again at the bucket stream's leader
// (session.SessionRegistry.StoredByWriter), within ctx, the request's own budget, around a change
// an edge-forwarded request of caller's token makes that another credential's session could
// suffer: right before a registration's admission of its principal on the known-session record,
// its release of the role claims the token's projects refuse, and each pass's consumer filter and
// interest row; and once a role claim's write or an unsubscribe's interest row has landed, as the
// check that takes either back (requestChangeCheck). It answers nil while the record is still
// bound to caller's token, a write of the token's own since the first read among them, an error
// wrapping session.ErrEdgeNotBound once it is not (another credential registered the session, or
// claimed a role with it, and so ended the binding, or the record is gone), and an error wrapping
// errBindingUnread for a read the leader did not answer. The first read (bindEdgeRegistration,
// edgeSessionNotBound) fences only the writes of the record itself, whose compare-and-swap refuses
// a record another credential took (session.ErrEdgeNotBound); no change of the known-session
// record, the role bucket, the interest bucket or the consumer can be fenced on the session
// bucket's revision. A read before a change leaves the moment between it and the change; a check
// after one leaves none, since a credential that took the session before the read is seen and the
// change taken back, and one that took it after the read took it from the token's settled change.
//
// A refusal also has this replica's copy of the session bucket read the record from the leader
// (session.SessionRegistry.RefreshFromLeader), which StoredByWriter's read does not apply: what
// the request does after its refusal - the settle of a registration's consumer filter, the
// unsubscribe's refollow, both built from the copy's record (sessionDelivery.privateFilterProjects)
// - then reads the record of the credential that took the session, and not the token's record the
// copy still holds where its watcher has not delivered that credential's write yet. A read that
// fails there leaves the copy to its watcher and changes nothing of the refusal.
func reconfirmEdgeBinding(ctx context.Context, sessions *session.SessionRegistry, sessionID string, caller agenttoken.Caller) error {
	entry, written, err := sessions.StoredByWriter(ctx, sessionID)
	switch {
	case err != nil:
		return fmt.Errorf("%w: read the binding of session %s again from the bucket's stream leader: %w", errBindingUnread, sessionID, err)
	case !written || !entry.BoundTo(caller.TokenID):
		_, _ = sessions.RefreshFromLeader(ctx, sessionID)
		return fmt.Errorf("session %s: %w", sessionID, session.ErrEdgeNotBound)
	}
	return nil
}

// errBindingUnread is wrapped by reconfirmEdgeBinding's error for a read of a session's binding the
// bucket stream's leader did not answer.
var errBindingUnread = errors.New("the session's binding could not be read again")

// requestChangeCheck is the check of a change r makes on sessionID once the change has landed
// (store.WriteCheck): for a request an edge forwarded with its caller's agent token, a read of the
// session's binding again at the bucket stream's leader (reconfirmEdgeBinding), whose refusal has
// the store take the change back at the revision it landed at; nil, no check, for every other
// request. A role claim's write (roleSetHandler) and an unsubscribe's interest row (the
// unsubscribe route) take it, neither of which the session bucket's revision fences.
func requestChangeCheck(r *http.Request, sessions *session.SessionRegistry, sessionID string) store.WriteCheck {
	caller, forwarded := agentCallerOf(r)
	if !forwarded {
		return nil
	}
	return func(ctx context.Context) error {
		return reconfirmEdgeBinding(ctx, sessions, sessionID, caller)
	}
}

// movedBinding reports whether err is reconfirmEdgeBinding's refusal: the session's binding moved
// to another credential, or could not be read again (refuseMovedBinding answers either).
func movedBinding(err error) bool {
	return errors.Is(err, session.ErrEdgeNotBound) || errors.Is(err, errBindingUnread)
}

// refuseMovedBinding answers an edge-forwarded request whose binding, read again around a change
// (reconfirmEdgeBinding), no longer holds or could not be read, with nothing of its own changed: 403
// session_not_bound for a session another credential took since the request's first read, and
// the bus-unavailable 503 for a read that did not answer.
func refuseMovedBinding(w http.ResponseWriter, logger *logging.Logger, sessionID, path string, err error) {
	if errors.Is(err, session.ErrEdgeNotBound) {
		logger.Warn("listener refused an edge-forwarded request: another credential took the session since its binding was read",
			slog.String("session_id", sessionID), slog.String("path", path))
		notBoundRefusal(sessionID).write(w, "session_id")
		return
	}
	logger.Warn("listener could not read again the binding of an edge-forwarded request's session; the request is refused 503",
		slog.String("session_id", sessionID), slog.String("path", path), slog.String("error", err.Error()))
	writeBusUnavailable(w, err)
}

// errEdgeSessionsAtBound and errEdgeKnownAsAnother are the refusals of a first edge-forwarded
// registration's own checks before its create (bindEdgeRegistration): the person holds
// edgeSessionsPerPerson live edge-bound sessions already in this listener's copy, or the id's
// known-session record names another principal. The count after the create, in the session
// bucket's order of revisions, holds the bound against first registrations that arrive at once on
// any number of shared listeners; this one refuses a person at the bound before any record is
// written.
var (
	errEdgeSessionsAtBound = errors.New("the agent token's person holds as many live sessions at the edge as the shared listeners hold for one person")
	errEdgeKnownAsAnother  = errors.New("the session's known-session record names another principal")
)

// bindEdgeRegistration is the first step of an edge-forwarded registration of body.SessionID,
// taken before it changes anything of the session - its known-session record's principal, its
// role claims, its interest row, its consumer, its entry: it acquires the binding of the session
// to caller's token (session.SessionRegistry.BindEdgeWithin, at the bucket stream's leader). A
// settled record bound to the token already is the session's own registration, a heartbeat among
// them, and is admitted as it stands. A record of another token, or of none (an in-house session),
// is refused 403 session_not_bound. A placeholder bound to the token (session.SessionEntry.
// EdgePlaceholder) is the token's own first registration of the id, still in flight on this
// listener or another: this one is refused 503 first_registration_in_flight with Retry-After, with
// nothing changed, since only the registration that created the placeholder was counted against
// the person's bound, and only it may settle or release it; the client's retry finds the record
// settled, a heartbeat, or gone, a first registration, and a placeholder whose registration ended
// without its write or its release is bound again by the token's next one (BindEdgeWithin). An id
// with no record is a first registration, which BindEdgeWithin admits only after two checks, and
// binds by a create-if-absent: a person holding edgeSessionsPerPerson live edge-bound sessions
// already in this listener's copy is refused 429
// edge_sessions_at_bound with Retry-After, and an id whose known-session record names another
// principal, recorded, is refused 403 session_not_bound, so a token never takes over the
// consumer, and the stored messages, of a session another credential registered. Of two first
// registrations of one id by two tokens, on this listener or any other, the create of exactly one
// lands and the other reads its record bound to the first token and is refused before it changes
// anything: the bucket's revision fences them, which no lock of one listener's could.
//
// The revision fences the bound too, against first registrations of one person's distinct ids
// that arrive at once, on any number of shared listeners: once its create landed, a first
// registration counts the person's live edge-bound records that precede its own in the bucket
// stream's order of revisions (session.SessionRegistry.EdgeSessionsAheadOf, within
// edgeSessionsCountWait), which every replica's copy reads alike. At the bound it releases its
// record and is refused 429 edge_sessions_at_bound, as the check before the create refuses. Of
// such registrations the earliest by revision are admitted, up to the bound, and every later one
// counts them all; the only error is toward refusal, which the client's retry after Retry-After
// repairs. A count that cannot be made, by a copy whose watcher ended or one that does not follow
// its bucket or apply the record within edgeSessionsCountWait, releases the record too and is the
// bus-unavailable 503.
//
// It answers the revision of the record it created, 0 for a record bound already, and false
// when it wrote the refusal: a read or a write the bus did not answer, the known-session record's
// read among them, is the bus-unavailable 503. Its own releases keep to budgetEnds, the end of the
// registration's budget. The caller releases a created record its registration then did not write
// over (session.SessionRegistry.ReleaseEdgeBinding), and reads the binding again before each
// change that follows (edgeTopicHold.reconfirm).
func (d *listenerDeps) bindEdgeRegistration(ctx context.Context, budgetEnds time.Time, w http.ResponseWriter, r *http.Request, body listenerwire.SubscribeRequest, machineID string, caller agenttoken.Caller, logger *logging.Logger) (uint64, bool) {
	principal := requestPrincipal(r)
	entry := sessionEntryFromSubscribe(body, machineID, sessionDeliveryOutcome{}, caller.Projects, "")
	entry.Edge = edgeBindingOf(caller)
	stored, created, err := d.sessions.BindEdgeWithin(ctx, body.SessionID, entry, func() error {
		// The person's settled sessions in this listener's copy: each precedes this create in the
		// bucket's order, so the count after the create counts it too while it stands, and a
		// person at the bound is refused here as that count would refuse, with no record written
		// and then released. It counts no first registration still in flight; the count after the
		// create does.
		if held := d.sessions.LiveEdgeSessionsOf(caller.Owner, body.SessionID); held >= edgeSessionsPerPerson {
			return fmt.Errorf("%w (%d)", errEdgeSessionsAtBound, held)
		}
		record, known, err := d.known.Read(ctx, body.SessionID)
		switch {
		case err != nil:
			return fmt.Errorf("read the known-session record of %s before its first edge registration: %w", body.SessionID, err)
		case known && record.PrincipalRecorded && record.Principal != principal:
			return errEdgeKnownAsAnother
		}
		return nil
	})
	switch {
	case errors.Is(err, errEdgeSessionsAtBound):
		logger.Warn("listener refused an edge-forwarded registration at the bound of one person's sessions",
			slog.String("session_id", body.SessionID), slog.String("owner", caller.Owner), slog.Int("bound", edgeSessionsPerPerson))
		writeEdgeSessionsAtBound(w)
		return 0, false
	case errors.Is(err, errEdgeKnownAsAnother):
		logger.Warn("listener refused an edge-forwarded registration of a session another principal registered",
			slog.String("session_id", body.SessionID), slog.String("token_id", caller.TokenID))
		notBoundRefusal(body.SessionID).write(w, "session_id")
		return 0, false
	case err != nil:
		logger.Warn("listener could not bind an edge-forwarded registration to its agent token; the registration is refused 503",
			slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
		writeBusUnavailable(w, err)
		return 0, false
	case created == 0 && !stored.BoundTo(caller.TokenID):
		logger.Warn("listener refused an edge-forwarded registration of a session its agent token did not register",
			slog.String("session_id", body.SessionID), slog.String("token_id", caller.TokenID))
		notBoundRefusal(body.SessionID).write(w, "session_id")
		return 0, false
	case created == 0 && stored.EdgePlaceholder():
		logger.Warn("listener refused an edge-forwarded registration of a session whose first registration with the same agent token is still in flight",
			slog.String("session_id", body.SessionID), slog.String("token_id", caller.TokenID))
		writeEdgeRegistrationInFlight(w)
		return 0, false
	}
	if created == 0 {
		return 0, true
	}
	countCtx, cancel := d.clk().WithTimeout(ctx, edgeSessionsCountWait)
	ahead, err := d.sessions.EdgeSessionsAheadOf(countCtx, caller.Owner, body.SessionID, created)
	cancel()
	switch {
	case err != nil:
		logger.Warn("listener could not count the sessions ahead of an edge-forwarded first registration; the registration is refused 503",
			slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
		d.releaseEdgeBinding(ctx, budgetEnds, body.SessionID, created, logger)
		writeBusUnavailable(w, err)
		return 0, false
	case ahead >= edgeSessionsPerPerson:
		logger.Warn("listener refused an edge-forwarded registration at the bound of one person's sessions",
			slog.String("session_id", body.SessionID), slog.String("owner", caller.Owner), slog.Int("bound", edgeSessionsPerPerson),
			slog.Int("ahead", ahead))
		d.releaseEdgeBinding(ctx, budgetEnds, body.SessionID, created, logger)
		writeEdgeSessionsAtBound(w)
		return 0, false
	}
	return created, true
}

// writeEdgeSessionsAtBound writes the refusal of a first edge-forwarded registration whose person
// holds edgeSessionsPerPerson live edge-bound sessions already, by either of bindEdgeRegistration's
// counts: 429 edge_sessions_at_bound with Retry-After.
func writeEdgeSessionsAtBound(w http.ResponseWriter) {
	refusal := refuseEdge(http.StatusTooManyRequests, listenerwire.EdgeReasonSessionsAtBound,
		fmt.Sprintf("this agent token's person holds %d live sessions at the edge, the most one person holds; end one, or wait for one to stop registering, and register again", edgeSessionsPerPerson))
	refusal.retryAfter = edgeSessionsRetryAfter
	refusal.write(w)
}

// edgeRegistrationInFlightRetryAfter is the Retry-After, in seconds, of a registration refused
// while its id's first registration with the same token is in flight (bindEdgeRegistration): that
// registration is answered within its budget (sendRequestBudget), so its record is settled or gone
// by then.
const edgeRegistrationInFlightRetryAfter = 1

// writeEdgeRegistrationInFlight writes the refusal of an edge-forwarded registration of an id whose
// first registration with the same agent token is still in flight: 503
// first_registration_in_flight with Retry-After.
func writeEdgeRegistrationInFlight(w http.ResponseWriter) {
	refusal := refuseEdge(http.StatusServiceUnavailable, listenerwire.EdgeReasonFirstRegistrationInFlight,
		"this session's first registration with this agent token has not been answered yet; register again once it has")
	refusal.retryAfter = edgeRegistrationInFlightRetryAfter
	refusal.write(w)
}

// releaseEdgeBinding deletes the record bindEdgeRegistration created at revision for sessionID
// when the registration was then refused before its own entry write landed, on a context the
// client's cannot cancel and the registration's budget bounds. A release that fails is logged:
// the record then binds the session to the token until the token's next registration writes over
// it, or it ages out.
func (d *listenerDeps) releaseEdgeBinding(ctx context.Context, budgetEnds time.Time, sessionID string, revision uint64, logger *logging.Logger) {
	releaseCtx, cancel := withoutCancel(ctx, d.clk(), budgetEnds)
	defer cancel()
	if err := d.sessions.ReleaseEdgeBinding(releaseCtx, sessionID, revision); err != nil {
		logger.Warn("listener could not remove the record of a refused first edge registration",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

// edgeCheckPattern is the edge's check of a session its relay socket serves: POST
// /v1/sessions/<session>/edge-check.
const edgeCheckPattern = "/v1/sessions/{session}/edge-check"

// edgeCheckHandler answers the edge's check of a session (edgeCheckPattern), which the edge
// forwards when a relay socket opens and at each of the socket's rechecks, after Dispatch accepted
// the socket's agent token: served only on an edge-forwarded request, and 404 for every other. It
// answers by its status alone, which is all the edge reads of it (edgeForward.check): 200 with no
// body for a session whose record is bound to the request's token, whose record then takes the
// request's answer where it is due (recheckEdgeRecord), and for an id with no record, with
// nothing written, since the client opens its socket before it registers and the registration's
// create alone binds the id (bindEdgeRegistration). A record of another token, or of none, is 403
// session_not_bound, so the edge closes or refuses the socket. A read that did not answer is the
// bus-unavailable 503.
func edgeCheckHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := agentCallerOf(r)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sessionID := r.PathValue("session")
		if _, valid := bus.SessionConsumerName(sessionID); !valid {
			writeJSONError(w, http.StatusBadRequest, "the session id is no session's", "session")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), sendSessionReadTimeout)
		defer cancel()
		entry, written, err := d.sessions.StoredByWriter(ctx, sessionID)
		switch {
		case err != nil:
			writeBusUnavailable(w, fmt.Errorf("read the registration of session %s: %w", sessionID, err))
			return
		case !written:
			w.WriteHeader(http.StatusOK)
			return
		case !entry.BoundTo(caller.TokenID):
			logger.Warn("listener: the edge checked a session its agent token did not register",
				slog.String("token_id", caller.TokenID), slog.String("request_session", sessionID))
			notBoundRefusal(sessionID).write(w, "session")
			return
		}
		recheckEdgeRecord(r.Context(), logger, d.sessions, sessionID, entry, caller)
		w.WriteHeader(http.StatusOK)
	}
}

// edgeAnswerLive reports whether entry, an edge-bound session's record, holds an answer the relay
// may still act on at now: one asked less than agenttoken.AnswerLife ago (agenttoken.LiveAt of the
// record's edge_checked_at).
func edgeAnswerLive(entry session.SessionEntry, now time.Time) bool {
	return agenttoken.LiveAt(time.UnixMilli(entry.Edge.CheckedAt()), now)
}

// edgeGitHubTopic reports whether topic, a topic or a frame's subject, is a GitHub one, in its
// public form or a private project's (contracts.PublicForm): the one rule of the GitHub topics a
// session at the edge never follows (listenerwire.EdgeReasonGitHubNotServed), read at its
// registration (edgeTopicHold.refused), at each read of a session's topics (edgeScope.topics), at
// each frame (agentFrameVerdict) and at each drop of its unserved topics (unservedTopics).
func edgeGitHubTopic(topic string) bool {
	return strings.HasPrefix(contracts.PublicForm(topic), contracts.GithubTopicPrefix)
}

// agentFrameVerdict is the frame rule for an edge-bound session held to projects, its record's:
// the limited-member rule (limitedFrameVerdict), but a GitHub frame, in either form, which reaches
// no session at the edge, is withheld (edgeGitHubTopic).
func agentFrameVerdict(view *privateProjects, sessionID string, projects []string, subject string, data []byte) frameVerdict {
	if edgeGitHubTopic(subject) {
		return frameDrops(listenerwire.EdgeReasonGitHubNotServed)
	}
	return limitedFrameVerdict(view, sessionID, projects, subject, data)
}

// unservedTopics is the topics among topics, an edge-bound session's interest row, that its
// record's projects no longer serve: every GitHub topic, in either form (edgeGitHubTopic), and each
// other topic the edge's rule refuses under projects (edgeTopicRule), a topic of a project taken
// off the token among them. A Slack topic is judged by the session's next registration
// (limitedTopicRule), since only the view of envoy_private_projects tells its channel's project,
// and a view that cannot tell for a moment must not take the topic away.
func unservedTopics(sessionID string, projects []string, topics []string) []string {
	var unserved []string
	for _, topic := range topics {
		switch {
		case edgeGitHubTopic(topic):
			unserved = append(unserved, topic)
		case strings.HasPrefix(topic, slackTopicPrefix):
		default:
			if edgeTopicRule(sessionID, projects, topic) != "" {
				unserved = append(unserved, topic)
			}
		}
	}
	return unserved
}

// dropUnservedEdgeTopics removes from sessionID's interest row each topic its record, entry,
// bound to an agent token, no longer serves (unservedTopics): a project taken off the token, or
// the person's loss of access to one, which a request's or an edge check's answer wrote there
// (recheckEdgeRecord). refollow then brings the session's known-session record and its
// consumer's filter to what the row holds, as an unsubscribe's do. It answers the topics it
// removed, none where the row holds none to remove, and an error for a read, a removal or a
// refollow that failed; a refollow's error comes beside the topics the removal took.
func dropUnservedEdgeTopics(ctx context.Context, registry *store.Registry, sessionID string, entry session.SessionEntry, refollow func(ctx context.Context) error) ([]string, error) {
	topics, _, err := storedTopics(ctx, registry, sessionID)
	if err != nil {
		return nil, err
	}
	unserved := unservedTopics(sessionID, entry.Projects, topics)
	if len(unserved) == 0 {
		return nil, nil
	}
	removed, err := registry.Remove(ctx, sessionID, unserved, store.RoleReleaseAuthority{})
	if err != nil {
		return nil, err
	}
	return removed, refollow(ctx)
}

// edgeBoundVerdict is the relay's rule for a frame of sessionID, bound to an agent token by its
// record, entry (sessionRelays.relayNATS): the record, which every edge-forwarded request and edge
// check of the token writes Dispatch's answer on (recheckEdgeRecord), is the one source the frame
// is weighed by, so neither this replica's admission nor the view's limitation of a person is read.
// While the record's answer is agenttoken.AnswerLife old or older (edgeAnswerLive) every frame is
// held (privateFrameHold: given back unacknowledged with the nak delay its deliveries earn, and
// weighed again at its redelivery), so a token that is revoked, or whose Dispatch stops answering,
// is sent nothing more and loses nothing; a frame the frame rule cannot place yet, a Slack frame
// whose channel the view cannot tell, is held too. Otherwise the frame is the frame rule's of the
// record's projects (agentFrameVerdict): a frame of a project the record no longer names, a GitHub
// frame among them, is withheld and acknowledged.
func (m *sessionRelays) edgeBoundVerdict(sessionID string, entry session.SessionEntry, msg bus.SessionMessage) (privateFrameVerdict, frameVerdict) {
	if !edgeAnswerLive(entry, m.clk().Now()) {
		return privateFrameHold, frameVerdict{}
	}
	verdict := agentFrameVerdict(m.delivery.privateProjects, sessionID, entry.Projects, msg.Subject, msg.Data)
	if verdict.action == frameHold {
		return privateFrameHold, frameVerdict{}
	}
	return privateFramePass, verdict
}

// scheduleEdgeTopicDrop drops, off the relay's loop, the topics of sessionID's interest row that
// its record, bound to an agent token, no longer serves (dropUnservedEdgeTopics): the relay loop
// asks at every change of a session it relays (apply), so a project taken off the token reaches
// the session's interests and its consumer's filter at the record's change, wherever the answer
// was written. It reads this listener's copies alone to decide whether there is anything to drop,
// so a record that changed nothing of the session's topics costs no bucket call, and it runs one
// drop at a time for each session (edgeDrops), a change that comes while one runs joining it. A
// read or a removal that fails is logged, and the session's next change tries again, since the row
// still holds the topics. A refollow that fails once the removal took the topics is tried again
// up to edgeRefollowAttempts times in all, each on a budget of its own; past that it is logged,
// and the consumer's filter keeps those topics until the session's next registration writes it.
// Meanwhile the relay withholds each frame of a project the record does not name
// (edgeBoundVerdict).
func (m *sessionRelays) scheduleEdgeTopicDrop(sessionID string) {
	entry, err := m.sessions.Get(sessionID)
	if err != nil || entry.Edge == nil {
		return
	}
	row, cached := m.registry.Cached(sessionID)
	if !cached || len(unservedTopics(sessionID, entry.Projects, row.Topics)) == 0 {
		return
	}
	m.edgeDrops.DoChan(sessionID, func() (any, error) {
		refollow := func(ctx context.Context) error {
			recordFollowedTopicsOn(ctx, m.sessions, m.registry, m.cfg.known, sessionID, m.logger)
			return m.delivery.storedFilterWrite(ctx, m.registry, sessionID, filterAfterUnsubscribe)
		}
		ctx, cancel := context.WithTimeout(m.ctx, listenerSendRequestBudget)
		removed, err := dropUnservedEdgeTopics(ctx, m.registry, sessionID, entry, refollow)
		cancel()
		if err != nil && len(removed) == 0 {
			m.logger.Warn("session relay could not drop the topics of a project the edge-bound session's record no longer names; its next change tries again",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
			return nil, nil
		}
		for attempt := 2; err != nil && attempt <= edgeRefollowAttempts && m.ctx.Err() == nil; attempt++ {
			ctx, cancel := context.WithTimeout(m.ctx, listenerSendRequestBudget)
			err = refollow(ctx)
			cancel()
		}
		if err != nil {
			m.logger.Warn("session relay dropped the topics of a project the edge-bound session's record no longer names from its interests, but could not narrow its consumer's filter; the filter keeps them until the session registers again, and the relay withholds their frames meanwhile",
				slog.String("session_id", sessionID), slog.Any("topics", removed), slog.Int("attempts", edgeRefollowAttempts), slog.String("error", err.Error()))
			return nil, nil
		}
		if len(removed) > 0 {
			m.logger.Info("session relay dropped the topics of a project the edge-bound session's record no longer names",
				slog.String("session_id", sessionID), slog.Any("topics", removed), slog.Any("projects", entry.Projects))
		}
		return nil, nil
	})
}

// edgeRefollowAttempts is how many times in all scheduleEdgeTopicDrop writes an edge-bound
// session's known-session record and consumer filter after the removal of its unserved topics.
const edgeRefollowAttempts = 3
