package main

// An edge request is held to the projects Dispatch just answered for its agent token.
// A same-project session or role can be named only after the session registry's leader
// confirms its record; the cache can have seen a copy of a record the server republished.
// Shared listeners use the private-project rule for broker tokens.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// The reasons an edge refusal carries (listenerwire.EdgeRefusal.Reason).
const (
	edgeGitHubNotServed          = "github_not_served"
	edgeTopicNotInProject        = "topic_not_in_project"
	edgeTopicNotPublished        = "topic_not_published"
	edgeRoleNotInProject         = "role_not_in_project"
	edgeSessionNotInProject      = "session_not_in_project"
	edgeLegionRegistryNotWritten = "legion_registry_not_written"
	edgeSenderNotSession         = "sender_not_session"
)

// edgeRefusal is one answer an edge rule gives a request it refuses, with the Retry-After it
// carries in whole seconds, 0 for none.
type edgeRefusal struct {
	status     int
	body       listenerwire.EdgeRefusal
	retryAfter int
}

// refuseEdge is the refusal of reason under status, its sentence message, about the request
// fields expected.
func refuseEdge(status int, reason, message string, expected ...string) *edgeRefusal {
	return &edgeRefusal{status: status, body: listenerwire.EdgeRefusal{Error: message, Reason: reason, Expected: expected}}
}

func (e *edgeRefusal) write(w http.ResponseWriter) {
	if e.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.retryAfter))
	}
	writeJSON(w, e.status, e.body)
}

func (e *edgeRefusal) record(w http.ResponseWriter, record *requestRecord) {
	if e.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.retryAfter))
	}
	record.refuseWith(w, e.status, outcomeCapabilityRefused, e.body)
}

// edgeHoldKey is the context key that marks a request an edge listener admitted.
type edgeHoldKey struct{}

type edgeHold struct {
	token  agenttoken.Caller
	logger *logging.Logger
}

func withEdgeHold(ctx context.Context, caller agenttoken.Caller, logger *logging.Logger) context.Context {
	return context.WithValue(ctx, edgeHoldKey{}, edgeHold{token: caller, logger: logger})
}

func heldProjects(r *http.Request) ([]string, bool) {
	hold, held := r.Context().Value(edgeHoldKey{}).(edgeHold)
	return hold.token.Projects, held
}

type edgeScope struct {
	projects []string
	logger   *logging.Logger
}

func edgeScopeOf(r *http.Request) *edgeScope {
	hold, ok := r.Context().Value(edgeHoldKey{}).(edgeHold)
	if !ok {
		return nil
	}
	return &edgeScope{projects: hold.token.Projects, logger: hold.logger}
}

// shows reports whether the scope shows the session whose entry is entry: its record names its own
// key (session.SessionEntry.SessionID) and the token that registered it
// (session.SessionEntry.Projects) lists one of the scope's projects. An entry no token's list was
// recorded on, one an earlier build wrote among them, is no project's, and so is one that names no
// key: a record naming no key cannot be told from another session's record the server copied under
// this one, so the edge grants no project on it (session.DecodeEntry reads such a record with no
// SessionID). The cache alone cannot say the record is a writer's; showsConfirmed adds the leader
// read that does. A nil scope shows every session.
func (s *edgeScope) shows(entry session.SessionEntry) bool {
	return s == nil || (entry.SessionID != "" && slices.ContainsFunc(entry.Projects, func(project string) bool { return slices.Contains(s.projects, project) }))
}

// showsConfirmed is shows, and for a session it would show, confirmed by sessionID's newest message
// on the bucket's stream, read from the stream's leader with the headers stored with it
// (session.SessionRegistry.StoredByWriter). sessionID is the key the decision is about - the list
// row's key, the send's target, the registry route's id - never the key a cached record names: a
// record the server wrote, or one a cached entry still shows under projects a newer write dropped,
// is judged by the record the leader holds for the key now. shows is re-judged on that leader record,
// so the session is granted only when the leader's newest message is a writer's registration the
// scope shows. A message the server wrote, one that does not decode as the key's registration, or
// none, reads as no session's, and so does a key the leader refused or held no message for
// (nats.ErrKeyNotFound, bus.ErrRefused). A read that did not answer is returned as an error, not as
// an absence, so a caller answers the bus-unavailable 503 it answers for any read that did not
// answer, never the 404 of a session it does not show nor a silent drop from a list; that error
// names no session (confirmUnanswered). A nil scope shows every session, and an entry the cache
// would not show, both cost no read.
func (s *edgeScope) showsConfirmed(ctx context.Context, sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry) (bool, error) {
	if s == nil {
		return true, nil
	}
	if !s.shows(entry) {
		return false, nil
	}
	stored, ok, err := sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		return false, s.confirmUnanswered(sessionID, err)
	}
	return ok && s.shows(stored), nil
}

// hidesConfirmed answers a session read, as entry with err, hidden with showsConfirmed's leader read: a session the scope does not show,
// confirmed by the record the leader holds for sessionID, and one the bucket holds no record of
// (nats.ErrKeyNotFound), are hidden as a session no listener has heard of (unknownSession).
// sessionID is the key the decision is about. A read that did not answer, the confirmation's own
// among them, is returned as an error, not as hidden, so the route answers the bus-unavailable 503;
// the confirmation's names no session (confirmUnanswered).
// A nil scope hides nothing.
func (s *edgeScope) hidesConfirmed(ctx context.Context, sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry, err error) (bool, error) {
	if s == nil {
		return false, nil
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return true, nil
	}
	if err != nil {
		return false, nil
	}
	shown, confErr := s.showsConfirmed(ctx, sessions, sessionID, entry)
	if confErr != nil {
		return false, confErr
	}
	return !shown, nil
}

// roles is the roles among roles, each named by its claim's key, that work for one of the scope's
// projects (roleOfProjects), in their order: roles itself for a nil scope.
func (s *edgeScope) roles(roles []string) []string {
	if s == nil {
		return roles
	}
	return slices.DeleteFunc(slices.Clone(roles), func(role string) bool { return !roleOfProjects(role, s.projects) })
}

// topics is the topics among topics, those of sessionID's interest record, that the scope shows
// (edgeShownTopics): topics itself for a nil scope.
func (s *edgeScope) topics(sessionID string, topics []string) []string {
	if s == nil {
		return topics
	}
	return edgeShownTopics(s.projects, sessionID, topics)
}

// showsIssue reports whether the scope shows what a read says of issue: an issue of one of its
// projects, the first rule showsAgentConfirmed holds an entry to. The role read answers its role
// token's project's answering flag by it (legionAgentRoleHandler). A nil scope shows every issue.
func (s *edgeScope) showsIssue(issue string) bool {
	if s == nil {
		return true
	}
	_, ok := issueOfProjects(issue, s.projects)
	return ok
}

// showsAgentConfirmed reports whether the scope shows a Legion agent registry entry with the agent's session confirmed by its stored record: the
// issue the entry works is of one of the scope's projects, and the entry's session is a session of
// that issue's project, confirmed by its stored record (sessionInProject, through
// session.SessionRegistry.StoredByWriter), so a record the server wrote reads as no session. An
// entry is a record any writer of the registry's bucket can store, naming any session under any
// issue, so the issue it names says nothing of whose session it names: a chosen entry naming an
// in-house session under an outside project's issue would otherwise show that session's id, a title
// its writer chose and its live state to the outside session. Its replacement (replaced_by,
// replaced_at) is read from the other entries of its role token, records of the same kind, so it is
// shown only when it too is a session of that project, and answered as none otherwise. A
// confirmation read that did not answer is returned as an error that names no session
// (confirmUnanswered), so the route answers the bus-unavailable 503. A nil scope shows every entry.
func (s *edgeScope) showsAgentConfirmed(ctx context.Context, sessions *session.SessionRegistry, agent legionagents.Agent) (legionagents.Agent, bool, error) {
	if s == nil {
		return agent, true, nil
	}
	project, ok := issueOfProjects(agent.Issue, s.projects)
	if !ok {
		return legionagents.Agent{}, false, nil
	}
	shown, err := sessionInProject(ctx, sessions, agent.SessionID, project)
	if err != nil {
		return legionagents.Agent{}, false, s.confirmUnanswered(agent.SessionID, err)
	}
	if !shown {
		return legionagents.Agent{}, false, nil
	}
	if agent.ReplacedBy != nil {
		replaced, err := sessionInProject(ctx, sessions, *agent.ReplacedBy, project)
		if err != nil {
			return legionagents.Agent{}, false, s.confirmUnanswered(*agent.ReplacedBy, err)
		}
		if !replaced {
			agent.ReplacedBy, agent.ReplacedAt = nil, nil
		}
	}
	return agent, true, nil
}

// confirmUnanswered is err, the error of a leader read confirming sessionID's stored record
// (session.SessionRegistry.StoredByWriter, through showsConfirmed or sessionInProject) that did not
// answer, as an edge answer gives it. err's own text names sessionID, a session the read did not
// confirm and the request may not have named: a role's holder, a row of the session list, a Legion
// agent's session or its replacement, any of which can be another project's session whose record
// the server re-published under one of the token's projects. So the answer is in the listener's own
// words, which name no session (edgeHolderHidden), with err beneath, which still decides the
// answer's status and Retry-After (writeBusUnavailable, writeLegionAgentError), and err goes to the
// scope's log with the session it names.
func (s *edgeScope) confirmUnanswered(sessionID string, err error) error {
	s.logger.Warn("edge listener could not confirm a session's stored record from the stream's leader; its answer names no session",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &edgeHolderHidden{text: "confirm a session's stored record from the bucket's stream leader", err: err}
}

// agentsConfirmed is agents with only the entries whose session the scope shows, each confirmed (showsAgentConfirmed), in their
// order, without those it shows not. A confirmation read that did not answer ends the listing with
// its error, which the route answers as the bus-unavailable 503. A nil scope returns agents as it
// is.
func (s *edgeScope) agentsConfirmed(ctx context.Context, sessions *session.SessionRegistry, agents []legionagents.Agent) ([]legionagents.Agent, error) {
	if s == nil {
		return agents, nil
	}
	shown := agents[:0]
	for _, agent := range agents {
		agent, ok, err := s.showsAgentConfirmed(ctx, sessions, agent)
		if err != nil {
			return nil, err
		}
		if ok {
			shown = append(shown, agent)
		}
	}
	return shown, nil
}

// sessionInProject reports whether sessionID is a live session of project, confirmed by the record
// the stream's leader holds for its key (session.SessionRegistry.StoredByWriter): the cached entry
// lists project and is not gone (a cheap pre-check), and the leader's own record is a writer's
// registration of sessionID that lists project. sessionID is the key the decision is about, never
// the key a cached record names. A session the registry reads gone is no session this answers, as
// the README and the changelog say the edge shows no gone Legion agent even of the token's own
// project. A read that did not answer is returned as its error.
func sessionInProject(ctx context.Context, sessions *session.SessionRegistry, sessionID, project string) (bool, error) {
	entry, state := sessions.Lookup(sessionID)
	if entry.SessionID == "" || state == session.Gone || !slices.Contains(entry.Projects, project) {
		return false, nil
	}
	stored, ok, err := sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return ok && stored.SessionID != "" && slices.Contains(stored.Projects, project), nil
}

// holderConfirmed is result, the resolution of a role's holder, as the scope answers it with the
// leader read every other edge decision uses: a role no claim holds (roles.Unclaimed) is returned
// as it is, and a claimed role's holder is named only when the stream's leader confirms the record
// it holds for the holder's key is a writer's registration the scope shows (showsConfirmed,
// session.SessionRegistry.StoredByWriter). So a record the server wrote at the holder's key, and
// one a cache that trails the bucket still shows under projects a newer write dropped, each read as
// a role no claim holds, which names no holder, process, state, last registration, hand-back or
// claim revision: a holder outside the scope's projects is another project's session, whose id and
// activity the scope shows nobody. A lapsed holder whose session record is gone has no projects to
// show, so it reads as unclaimed too, even where it was a session of one of the scope's projects:
// the rule fails closed, and a claim of the role still takes it from the holder that stopped
// answering. The holder's key is result.Holder, the id the claim names, never the key a cached
// record names. A read that did not answer is returned as an error that names no session
// (confirmUnanswered), so the role read answers the bus-unavailable 503. A nil scope, and a role no
// claim holds, both cost no read.
func (s *edgeScope) holderConfirmed(ctx context.Context, sessions *session.SessionRegistry, result roles.Resolution) (roles.Resolution, error) {
	if result.State == roles.Unclaimed {
		return result, nil
	}
	shown, err := s.showsConfirmed(ctx, sessions, result.Holder, result.Entry)
	if err != nil {
		return roles.Resolution{}, err
	}
	if !shown {
		return roles.Resolution{State: roles.Unclaimed}, nil
	}
	return result, nil
}

// namesHolderConfirmed reports whether a 409 may name holderID, the holder of a role an answer
// names with no resolution beside it: the record the stream's leader holds for holderID is a
// writer's registration the scope shows (showsConfirmed, session.SessionRegistry.StoredByWriter),
// judged on the entry the cache holds of holderID. So a record the server wrote at the holder's
// key, and one a cache that trails the bucket still shows under projects a newer write dropped,
// each name no holder. holderID is the id the claim names, the key the decision is about. A read
// that did not answer is returned as an error that names no session (confirmUnanswered). A nil
// scope names every holder with no read.
func (s *edgeScope) namesHolderConfirmed(ctx context.Context, sessions *session.SessionRegistry, holderID string) (bool, error) {
	entry, _ := sessions.Lookup(holderID)
	return s.showsConfirmed(ctx, sessions, holderID, entry)
}

// unresolved is err, the error of a read of role's holder that failed, as an answer the scope
// holds gives it: a resolution's read of the holder's session that did not answer
// (roles.ReadError at roles.SessionRead, from GET /v1/roles/<role> and a role send), and a soft
// claim's read of the holder's liveness or of the declared predecessor's registration
// (holderSessionUnread, from POST /v1/roles/set). Each names that session in its text, a session
// the scope may not show, so the scope answers it in the listener's own words, which name the
// role and no holder, and logger gets the read's own error (hideUnresolvedHolder). Every other
// error names no holder, and is answered as it is. A nil scope answers err as it is.
func (s *edgeScope) unresolved(role string, err error, logger *logging.Logger) error {
	if s == nil {
		return err
	}
	return hideUnresolvedHolder(logger, "edge listener could not read a role holder's session; its answer names no holder", role, err)
}

// unresolvedHolder is err, the error of a read of role's holder that failed, as the request's
// answer gives it: the edge's (edgeScope.unresolved), and on every other listener, for a broker
// token the private rule may hide a session from (privateHold.mayHide), the same answer in the
// listener's own words, since the read that failed is the one that would tell whether the token
// may see that holder. Any other request is answered err as it is.
func unresolvedHolder(scope *edgeScope, private *privateHold, role string, err error, logger *logging.Logger) error {
	if scope == nil && private.mayHide() {
		return hideUnresolvedHolder(logger, "listener could not read a role holder's session for a broker token the private rule holds; its answer names no holder", role, err)
	}
	return scope.unresolved(role, err, logger)
}

// hideUnresolvedHolder is err as unresolved answers it: a read of the holder's session that did
// not answer, whose text names that session, in the listener's own words (hideHolder), logged under
// line, and every other error as it is.
func hideUnresolvedHolder(logger *logging.Logger, line, role string, err error) error {
	var resolution *roles.ReadError
	var claimRead *holderSessionUnread
	holder := ""
	switch {
	case errors.As(err, &resolution) && resolution.Step == roles.SessionRead:
		holder = resolution.Holder
	case errors.As(err, &claimRead):
		holder = claimRead.holder
	default:
		return err
	}
	return hideHolder(logger, line, role, holder, "read the holder session of role "+role, err)
}

// hideHolder is err, whose text names holder, a holder of role an edge answer may not name, as
// that answer gives it (edgeHolderHidden): text, the listener's own words, and err beneath, which
// decides the answer's status and Retry-After (writeBusUnavailable). logger gets line with err.
func hideHolder(logger *logging.Logger, line, role, holder, text string, err error) error {
	logger.Warn(line, slog.String("role", role), slog.String("holder_session_id", holder), slog.String("error", err.Error()))
	return &edgeHolderHidden{text: text, err: err}
}

// edgeHolderHidden is the error an edge answer gives a failure whose own text names a holder or a
// session the scope may not show (hideHolder, edgeScope.confirmUnanswered): its text is the
// listener's own, and it unwraps to the failure, which decides how the answer is written.
type edgeHolderHidden struct {
	text string
	err  error
}

func (e *edgeHolderHidden) Error() string { return e.text }

func (e *edgeHolderHidden) Unwrap() error { return e.err }

// issueOfProjects is the project of issue's key (contracts.IssueProject), and whether it is one of
// projects. It is the edge's rule for what a registry read says of an issue (showsIssue,
// showsAgentConfirmed).
func issueOfProjects(issue string, projects []string) (string, bool) {
	project, ok := contracts.IssueProject(issue)
	return project, ok && slices.Contains(projects, project)
}

// roleOfProjects reports whether role, named by its claim's key, works for one of projects: the
// project its key gives (contracts.ParseRoleClaimKey) is one of them. It is the edge's rule for a
// role the session already holds, as roleNameOfProjects is for one it names in either form.
func roleOfProjects(role string, projects []string) bool {
	project, _ := contracts.ParseRoleClaimKey(role)
	return slices.Contains(projects, project)
}

// roleNameOfProjects is the claim role, named in either form, names (contracts.RoleClaimOf), and
// whether that claim works for one of projects. It is the edge's rule for a role a session claims,
// reads, publishes to or follows the lane of (edgeRoleRefusal, edgePublishRefusal, edgeTopicRule).
func roleNameOfProjects(role string, projects []string) (contracts.RoleClaimName, bool) {
	claim, err := contracts.RoleClaimOf(role)
	return claim, err == nil && slices.Contains(projects, claim.Project)
}

// releasedRoleWarning is the warning a registration's answer names a role by, one the hold
// released from the session because the session's token may not hold it (releaseRefusedRoles).
func (h *edgeTopicHold) releasedRoleWarning(role string) string {
	if h.private != nil {
		return fmt.Sprintf("role %s was released and not renewed: it works for a private project the access token does not name", role)
	}
	return fmt.Sprintf("role %s was released and not renewed: a session at the edge holds only roles of %s", role, strings.Join(h.projects, ", "))
}

// edgeReleaseFailedPrefix opens the 503 of a registration the edge refused because the bus
// answered the release of the session's claim of another project's role with a record no read can
// decode, or refused that release (writeEdgeReleaseRefusal), so one string matches in a test and
// in a deployed log filter. It is deliberately not busUnansweredPrefix: the bus answered, and an
// operator reading "the message bus did not answer" would go looking for an outage instead of at
// the claim record the rest of the text names.
const edgeReleaseFailedPrefix = "envoy: a role claim of a project the session's token does not list could not be released and stands, so the session is not registered here"

// writeEdgeReleaseRefusal answers a registration whose release of the session's claims of other
// projects' roles failed (edgeTopicHold.releaseRefusedRoles, err) with the retryable 503 either
// way, since the claim stands and the session may not be served while it does. A bus that did not
// answer is the bus-unavailable 503 (writeBusUnavailable); a release the bus answered - a claim
// record no read can decode, a refused key - names that record after edgeReleaseFailedPrefix,
// with Retry-After: 1 as well, since another listener may rewrite or free the claim meanwhile.
func writeEdgeReleaseRefusal(ctx context.Context, w http.ResponseWriter, err error) {
	if !storeAnswered(ctx, err) {
		writeBusUnavailable(w, err)
		return
	}
	w.Header().Set("Retry-After", "1")
	writeJSONError(w, http.StatusServiceUnavailable, fmt.Sprintf("%s: %s", edgeReleaseFailedPrefix, err))
}

// holdsRole reports whether the hold's session may hold role, named by its claim's key: at the
// edge a role of one of the token's projects (roleOfProjects), on any other listener a role of no
// private project the token does not name (privateHold.holdsRole), and every role for a nil hold,
// the registration of a request neither rule holds. It is the one rule the release
// (releaseRefusedRoles) and the renewal (store.Registry.RenewRoleClaims) of a registration read.
func (h *edgeTopicHold) holdsRole(role string) bool {
	if h != nil && h.private != nil {
		return h.private.holdsRole(role)
	}
	return h == nil || roleOfProjects(role, h.projects)
}

// releaseRefusedRoles releases every claim the hold's session holds of a role holdsRole refuses
// (store.Registry.ReleaseRefusedRoleClaims, which weighs the role lanes of the session's stored row
// as this listener's copy of it holds them and the roles the role claim copy names, and reads the
// role bucket while that copy cannot be served), and answers the roles it released. Its error is
// every release that failed. A nil hold releases nothing, and so does a hold off the edge while no
// private project is one its token does not name, or while the list cannot be read, which then
// costs the registration no read of the claims.
func (h *edgeTopicHold) releaseRefusedRoles(ctx context.Context, registry *store.Registry, beforeWrite store.WriteCheck) ([]string, error) {
	if h == nil {
		return nil, nil
	}
	if h.private != nil {
		if unnamed, err := h.private.unnamed(); err != nil || len(unnamed) == 0 {
			return nil, nil
		}
	}
	release, err := registry.ReleaseRefusedRoleClaims(ctx, h.sessionID, h.holdsRole, beforeWrite)
	released := release.Released
	h.scanCause = release.ScanCause
	line := "edge listener released a role claim of a project the session's token does not list"
	if h.private != nil {
		line = "listener released a role claim of a private project the session's token does not name"
	}
	for _, role := range released {
		h.logger.Warn(line, slog.String("session_id", h.sessionID), slog.String("role", role), slog.Any("projects", h.projects))
	}
	return released, err
}

// unknownSession is the 404 a session the edge does not show gets, and a session the private rule
// hides on every other listener (writeHiddenPrivateSession): the answer of a session no listener
// has heard of, naming no state and no last registration, so it tells the caller nothing of a
// session of another project. It never carries handoff (listenerwire.NoLiveSessionRefusal.Handoff),
// which an id no Legion agent registry names does not carry either: the edge hands nothing off,
// and nothing is handed off to a session the caller may not see.
func unknownSession(sessionID string) listenerwire.NoLiveSessionRefusal {
	return listenerwire.NoLiveSessionRefusal{
		Error: contracts.NoLiveSession + " " + sessionID + "; this listener does not know when it last registered",
		State: session.Gone,
	}
}

// The hold checks the requested topics before planning and checks every plan again.
// A plan can include topics stored under a different credential or private-project list.
type edgeTopicHold struct {
	sessionID     string
	projects      []string
	binding       *session.EdgeBinding
	private       *privateHold
	logger        *logging.Logger
	checkCounters productionCheckCounters
	scanCause     error
}

func (h *edgeTopicHold) edgeBinding() *session.EdgeBinding {
	if h == nil {
		return nil
	}
	return h.binding
}

func newEdgeTopicHold(r *http.Request, private *privateProjects, sessionID string, logger *logging.Logger) *edgeTopicHold {
	if hold, ok := r.Context().Value(edgeHoldKey{}).(edgeHold); ok {
		return &edgeTopicHold{sessionID: sessionID, projects: hold.token.Projects, binding: requestEdgeBinding(r), logger: hold.logger}
	}
	hold := private.holdOf(r)
	if hold == nil {
		return nil
	}
	return &edgeTopicHold{sessionID: sessionID, projects: hold.named, private: hold, logger: logger}
}

func (h *edgeTopicHold) reconfirm(ctx context.Context, sessions *session.SessionRegistry) error {
	if h == nil || h.binding == nil {
		return nil
	}
	return reconfirmEdgeBinding(ctx, sessions, h.sessionID, agenttoken.Caller{TokenID: h.binding.Token()})
}

func edgeTopicRule(sessionID string, projects []string, topic string) string {
	switch {
	case bus.IsTaskSubagentAgentTopic(topic):
		if ownTaskSubagentTopic(sessionID, projects, topic) {
			return ""
		}
		return edgeTopicNotInProject
	case ownAgentSubject(sessionID, projects, topic):
		return ""
	case strings.HasPrefix(topic, contracts.GithubTopicPrefix):
		return edgeGitHubNotServed
	case strings.HasPrefix(topic, contracts.AgentTopicPrefix), strings.HasPrefix(topic, listenerLanePrefix):
		return edgeTopicNotInProject
	}
	if lane, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix); isRole && !strings.ContainsAny(lane, "*>") {
		if _, ok := roleNameOfProjects(lane, projects); !ok {
			return edgeTopicNotInProject
		}
		return ""
	}
	if project, _, ok := contracts.SubjectProject(topic); !ok || !slices.Contains(projects, project) {
		return edgeTopicNotInProject
	}
	return ""
}

func (h *edgeTopicHold) refusedTopics(topics []string) ([]string, string, error) {
	if h == nil {
		return nil, "", nil
	}
	if h.private != nil {
		return h.private.refusedTopics(h.sessionID, topics)
	}
	var refused []string
	reason := edgeGitHubNotServed
	for _, topic := range topics {
		if why := edgeTopicRule(h.sessionID, h.projects, topic); why != "" && !slices.Contains(refused, topic) {
			refused = append(refused, topic)
			if why != edgeGitHubNotServed {
				reason = why
			}
		}
	}
	return refused, reason, nil
}

func (h *edgeTopicHold) refusal(topics []string) (*edgeRefusal, error) {
	refused, reason, err := h.refusedTopics(topics)
	if err != nil || len(refused) == 0 {
		return nil, err
	}
	reply := refuseEdge(http.StatusForbidden, reason, fmt.Sprintf("%s not followed here: %s",
		strings.Join(refused, ", "), h.followed()), "topics")
	reply.body.Refused = refused
	return reply, nil
}

func (h *edgeTopicHold) holdPlan(plan store.InterestPlan) (store.InterestPlan, []string, error) {
	dropped, _, err := h.refusedTopics(plan.Topics)
	if err != nil {
		return store.InterestPlan{}, nil, err
	}
	if len(dropped) != 0 {
		plan.Topics = slices.DeleteFunc(slices.Clone(plan.Topics), func(topic string) bool { return slices.Contains(dropped, topic) })
		plan.Withheld = dropped
	}
	return plan, dropped, nil
}

func (h *edgeTopicHold) answerPrivateOutage(ctx context.Context, w http.ResponseWriter, registry *store.Registry, sessions *session.SessionRegistry, machineID string, err error) {
	h.logger.Warn("listener could not read which projects are private, and the registration follows a topic that needs it; the registration is refused 503",
		slog.String("session_id", h.sessionID), slog.Any("projects", h.projects), slog.String("error", err.Error()))
	registry.RecordRenewalFailures(h.sessionID, err)
	// Keep the same shared registration alive without renewing its role claims or changing its topics.
	owns := func(entry session.SessionEntry) bool {
		return entry.MachineID == machineID && entry.BrokerToken && entry.CredentialRecorded() &&
			(slices.Equal(entry.Projects, h.projects) ||
				slices.Equal(slices.Sorted(slices.Values(entry.Projects)), slices.Sorted(slices.Values(h.projects))))
	}
	if err := sessions.RenewWithin(ctx, h.sessionID, owns, sentSeries(h.checkCounters.RecordWrites, "term", "private_outage_renewal")); err != nil {
		h.logger.Warn("listener could not renew the session's entry through the outage of a read its registration needs",
			slog.String("session_id", h.sessionID), slog.String("error", err.Error()))
	}
	privateProjectsUnknownRefusal().write(w)
}

func (h *edgeTopicHold) followed() string {
	if h.private != nil {
		return "a session follows no topic of a private project its access token does not name, and no wildcard that reaches one"
	}
	return fmt.Sprintf("a session at the edge follows its own agent subject, exact subjects for its task subagents, and the topics of %s. The edge serves no GitHub topic", strings.Join(h.projects, ", "))
}

// droppedWarning is the warning a registration's answer names a stored topic by, one the hold
// dropped from the session's interests (holdPlan).
func (h *edgeTopicHold) droppedWarning(topic string) string {
	return fmt.Sprintf("%s was removed from the session's interests: %s", topic, h.followed())
}

func edgeShownTopics(projects []string, sessionID string, topics []string) []string {
	shown := make([]string, 0, len(topics))
	for _, topic := range topics {
		if edgeTopicRule(sessionID, projects, topic) == "" {
			shown = append(shown, topic)
		}
	}
	return shown
}

// listenerLanePrefix begins every lane of the listener's own (the kept, resume and exception
// lanes, the relay subjects and their receipts), which no session follows at the edge.
const listenerLanePrefix = bus.NotificationTopicPrefix + "envoy."

// ownAgentSubject reports whether topic is sessionID's own agent subject in either form: the old
// form, the new form under every project (contracts.CanonicalTopic writes it with a wildcard), or
// the new form under one of projects.
func ownAgentSubject(sessionID string, projects []string, topic string) bool {
	if topic == contracts.LegacyAgentSubject(sessionID) {
		return true
	}
	rest, found := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if !found {
		return false
	}
	project, target, found := strings.Cut(rest, ".")
	return found && target == sessionID && (project == "*" || slices.Contains(projects, project))
}

func ownTaskSubagentTopic(sessionID string, projects []string, topic string) bool {
	owner, ok := contracts.TaskSubagentTopicOwner(topic)
	if !ok || owner != sessionID {
		return false
	}
	project, _, concrete := strings.Cut(topic[len(contracts.AgentTopicPrefix):], ".")
	return !concrete || (project != "*" && slices.Contains(projects, project))
}

// edgePublishRefusal is the edge's publish rule, or nil: a session at the edge publishes only a
// role subject in the form that names the project (notifications.role.<KEY>.<role>), of one of
// its token's projects, for a role that works for that project (contracts.RoleClaimOf): a Legion
// role of the project, or a free-form role under it, whose claim is keyed on the project. A Legion
// role of another project named under this one is refused, since its claim is its own project's.
// A message to a session goes through the send route, and nothing else is published here: a
// Dispatch event of the project, a GitHub, Slack or team subject, and a lane of the listener's own
// are 403 topic_not_published.
func edgePublishRefusal(r *http.Request, topic string) *edgeRefusal {
	projects, held := heldProjects(r)
	if !held {
		return nil
	}
	if lane, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix); isRole {
		if claim, ok := roleNameOfProjects(lane, projects); ok && !claim.Legacy {
			return nil
		}
	}
	return refuseEdge(http.StatusForbidden, edgeTopicNotPublished,
		fmt.Sprintf("%s is not published here: a session at the edge publishes only a role subject of %s, notifications.role.<project>.<role> for a role of that project, and sends to a session through /v1/messages/send",
			topic, strings.Join(projects, ", ")), "topic")
}

func edgeSenderRefusal(ctx context.Context, sessions *session.SessionRegistry, r *http.Request, source, sourceSession string) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	if (source != "" && source != "agent") || sourceSession == "" {
		return refuseEdge(http.StatusForbidden, edgeSenderNotSession,
			"a session at the edge sends as itself: source agent or none, and its own source_session", "source", "source_session")
	}
	return edgeSessionNotBound(ctx, sessions, sourceSession, r)
}

// edgeRoleRefusal is the edge's role rule for a claim or a read of role, in either form, or nil:
// the project the claim works for (contracts.RoleClaimOf) is one of the token's. What passes is
// claimed and read under the key of that project: the bare name for a Legion role, and
// <project>.<role> for a free-form role under the project.
func edgeRoleRefusal(r *http.Request, role string) *edgeRefusal {
	projects, held := heldProjects(r)
	if !held {
		return nil
	}
	if _, ok := roleNameOfProjects(role, projects); ok {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeRoleNotInProject,
		fmt.Sprintf("role %s is not claimed or read here: it works for no project of %s", role, strings.Join(projects, ", ")), "role")
}

func edgeInterestReadRefusal(ctx context.Context, sessions *session.SessionRegistry, r *http.Request, sessionID string) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	if sessionID != "" {
		return edgeSessionNotBound(ctx, sessions, sessionID, r)
	}
	return refuseEdge(http.StatusForbidden, edgeSessionNotInProject, "a session at the edge reads its own interests and no other session's")
}

// edgeLegionWriteRefusal is the edge's rule for a write of the Legion agent registry, or nil: the
// edge records no Legion agent, since a Legion daemon writes the registry through a listener of
// its own.
func edgeLegionWriteRefusal(r *http.Request) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeLegionRegistryNotWritten, "the Legion agent registry is not written at the edge")
}

// registeringProjects is the projects the registration r makes records on its session's entry
// (session.SessionEntry.Projects): its broker token's list, sorted and each once as the broker
// answers it (the caller's own copy, ciphertoken.Caller.Projects), and [] for a registration that
// presented no broker token or one listing none.
func registeringProjects(r *http.Request) []string {
	if caller, ok := agentCallerOf(r); ok {
		return caller.Projects
	}
	if caller, ok := brokerCaller(r); ok && len(caller.Projects) > 0 {
		return caller.Projects
	}
	return []string{}
}

// The variables an edge listener refuses to start beside: each admits a caller by something other
// than a broker token, or serves a route the edge does not. ENVOY_DISPATCH_PRINCIPAL is among
// them: it names the one identity-token caller whose send may carry a role mark (sendHandler), and
// Dispatch sends through a shared listener, as no session of the edge sends as Dispatch.
var edgeRefusedSettings = []string{
	"ENVOY_API_TOKEN",
	EnvBrokerURL,
	EnvBrokerAccountTokenFile,
	EnvBrokerGoogleAudience,
	"ENVOY_DISPATCH_PRINCIPAL",
	"ENVOY_WEBHOOKS",
	"ENVOY_GITHUB_WEBHOOK_SECRET",
	"ENVOY_SLACK_SIGNING_SECRET",
}

// edgeRefusedPrefix begins every setting of the identity-token credentials (ENVOY_OIDC_ISSUER,
// ENVOY_OIDC_AUDIENCE, ENVOY_OIDC_ACCOUNTS, ENVOY_OIDC_GOOGLE_AUDIENCE, ENVOY_OIDC_GOOGLE_ACCOUNTS
// and any later one), which an edge listener refuses to start beside, as a group.
const edgeRefusedPrefix = "ENVOY_OIDC_"

func validateEdgeMode(dispatchURL string, environ []string) error {
	if dispatchURL == "" {
		return nil
	}
	env := make(map[string]string, len(environ))
	var oidc []string
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
		if strings.HasPrefix(name, edgeRefusedPrefix) && strings.TrimSpace(value) != "" {
			oidc = append(oidc, name)
		}
	}
	slices.Sort(oidc)
	refuse := func(names ...string) error {
		return fmt.Errorf("%s set beside %s: an edge listener admits only Dispatch personal agent tokens and serves no webhook; unset it",
			strings.Join(names, ", "), config.EdgeDispatchURLEnvVar)
	}
	for _, name := range edgeRefusedSettings {
		if strings.TrimSpace(env[name]) != "" {
			return refuse(name)
		}
	}
	if len(oidc) > 0 {
		return refuse(oidc...)
	}
	return nil
}
