package main

// project_scope.go is the listener's hold of a session to some projects: a limited member's,
// whose broker token's person the view of envoy_private_projects holds to the projects that person
// sees (withLimitedHold, INFRA-6168), and one an edge listener forwarded with its caller's Dispatch
// agent token, held to the projects Dispatch answers that token sees now (withAgentHold,
// edge_bound.go). A request that is not held is one this listener serves as every listener does.
//
// The rules, each read through the hold (heldProjects, edgeScopeOf):
//
//   - The topics a session follows: its own agent subject, a topic of one of its projects, a
//     GitHub topic for a limited member's session and none for an agent token's
//     (listenerwire.EdgeReasonGitHubNotServed), and a Slack topic of one exact channel a project
//     of the hold names in the view (edgeTopicHold, limitedTopicRule). The hold judges the topics
//     the registration names before anything is planned, and every topic of each plan after, the
//     topics the stored row brings in among them, so a topic another listener stored for the
//     session is dropped from its row and its consumer's filter. What a session publishes is
//     narrower: a role subject of its project in the form that names it (edgePublishRefusal). A
//     refused registration names every topic it refused (listenerwire.EdgeRefusal).
//   - Senders: a send or a publish is the session's own, source agent and the token's session
//     (edgeSenderRefusal).
//   - Roles: a claim or a read names a role that works for one of the hold's projects
//     (edgeRoleRefusal), and a role held by a session of none of them reads as one no claim holds
//     in a role read, a role send's answers and a claim's 409, which name neither its holder nor
//     its claim revision (edgeScope.holderConfirmed, edgeScope.namesHolderConfirmed,
//     roleHeldElsewhere); a read of a holder's session that does not answer names no holder either
//     (edgeScope.unresolved). A registration first releases the session's claims of other
//     projects' roles, refused 503 when a release fails (edgeTopicHold.releaseRefusedRoles), renews
//     its hold's projects' roles alone (edgeTopicHold.holdsRole), and a claimant is handed the
//     kept messages of those alone (edgeScope.roles).
//   - Sends: the target session's token lists one of the hold's projects, else the send is
//     answered as to a missing session (edgeScope.hidesConfirmed).
//   - Reads: the session list, the registry, the session rows' roles and topics, a session's
//     successors (shownSuccessors) and the Legion agent routes answer only sessions, roles, topics
//     and agents of the hold's projects (edgeScope), each session shown confirmed by its stored
//     record read from the stream's leader
//     (edgeScope.showsConfirmed, session.SessionRegistry.StoredByWriter), so a record the server
//     wrote at a session's key reads as no session's, and a read that did not answer is the
//     bus-unavailable 503, whose text names no session (edgeScope.confirmUnanswered); the interest
//     list and another session's interests are 403, and the Legion agent registry is not written
//     by a held session.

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
	edgeTopicNotInProject        = "topic_not_in_project"
	edgeTopicNotPublished        = "topic_not_published"
	edgeRoleNotInProject         = "role_not_in_project"
	edgeSessionNotInProject      = "session_not_in_project"
	edgeLegionRegistryNotWritten = "legion_registry_not_written"
	edgeSenderNotSession         = "sender_not_session"
	// sendProjectNotHeld is a send from a token held to one project that names another project
	// (sendHandler): every listener refuses it, since such a token's every send is a message of
	// its own project.
	sendProjectNotHeld = "send_project_not_held"
	// sessionTokenRequired is a request with no broker token that acts as a session whose
	// registration lists a closing or private project (sessionNotBound): every listener refuses
	// it, since only that session's own broker token, or Dispatch's own principal, acts as it.
	sessionTokenRequired = "session_token_required"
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

// edgeHoldKey is the context key that marks a held request.
type edgeHoldKey struct{}

// edgeHold is the mark withLimitedHold or withAgentHold puts on a held request: the logger that
// gets what the scope's answers hide (edgeScope.confirmUnanswered), apiAuth's own, the projects
// (E) the request is held to, and the listener's view of envoy_private_projects. An
// edge-forwarded agent token's request is held as a limited member's is, with E the projects
// Dispatch answered for the token, and agent its answer (edge_bound.go).
type edgeHold struct {
	logger          *logging.Logger
	projects        []string
	privateProjects *privateProjects
	agent           *agenttoken.Caller
}

// withLimitedHold marks a request a limited member's session made (apiAuth): every rule here
// holds it to projects (E, as privateProjects.limitation answers it: while the view is current,
// the projects the person sees, keeping each closing or private one only where the token lists
// it; while it is not, each project the last valid limited-members value names for the person
// whose last record in the view the session sees), while GitHub topics pass and a Slack topic
// passes for one exact channel that a project of E names in view.
func withLimitedHold(ctx context.Context, projects []string, view *privateProjects, logger *logging.Logger) context.Context {
	return context.WithValue(ctx, edgeHoldKey{}, edgeHold{
		logger:          logger,
		projects:        projects,
		privateProjects: view,
	})
}

// heldProjects is the projects r is held to, E, and whether it is held at all.
func heldProjects(r *http.Request) ([]string, bool) {
	hold, held := r.Context().Value(edgeHoldKey{}).(edgeHold)
	return hold.projects, held
}

// edgeScope is what a held request may read: the projects of its hold (heldProjects), and the
// private-projects view that says which topics stand. It is nil for a request that is not held,
// and each method answers a nil scope as every listener answers, so a read route asks it
// unconditionally and writes no branch of its own; only the answers a session with no entry gets
// test the scope itself (hidesConfirmed). logger gets what its answers hide (confirmUnanswered).
// agent is the answer an agent token's hold carries (withAgentHold), nil for a limited member's.
type edgeScope struct {
	projects        []string
	privateProjects *privateProjects
	logger          *logging.Logger
	agent           *agenttoken.Caller
}

// edgeScopeOf is r's scope, nil for a request that is not held.
func edgeScopeOf(r *http.Request) *edgeScope {
	hold, held := r.Context().Value(edgeHoldKey{}).(edgeHold)
	if !held {
		return nil
	}
	return &edgeScope{
		projects:        hold.projects,
		privateProjects: hold.privateProjects,
		logger:          hold.logger,
		agent:           hold.agent,
	}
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
// (limitedShownTopics), and for an agent token's hold none that is a GitHub topic in either form
// (listenerwire.EdgeReasonGitHubNotServed): an outside agent follows no GitHub topic, and the topics
// of a session it reads, an in-house one of its projects included, name repositories. topics itself
// for a nil scope.
func (s *edgeScope) topics(sessionID string, topics []string) []string {
	if s == nil {
		return topics
	}
	shown := limitedShownTopics(s.privateProjects, s.projects, sessionID, topics)
	if s.agent == nil {
		return shown
	}
	return slices.DeleteFunc(shown, func(topic string) bool {
		return strings.HasPrefix(contracts.PublicForm(topic), contracts.GithubTopicPrefix)
	})
}

// shownProjects is the projects among projects, a shown session's recorded list
// (listenerwire.SessionInfo.Projects), that are the scope's, in their order, so the edge names a
// caller no project its token does not list: projects itself for a nil scope, and nil for a
// session that records no list, which the edge shows no caller (shows).
func (s *edgeScope) shownProjects(projects []string) []string {
	if s == nil || projects == nil {
		return projects
	}
	return slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return !slices.Contains(s.projects, project) })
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
// role and no holder, and logger gets the read's own error (hideHolder). Every other error names
// no holder, and is answered as it is. A nil scope answers err as it is.
func (s *edgeScope) unresolved(role string, err error, logger *logging.Logger) error {
	if s == nil {
		return err
	}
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
	return hideHolder(logger, "edge listener could not read a role holder's session; its answer names no holder",
		role, holder, "read the holder session of role "+role, err)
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

// edgeReleasedRoleWarning is the warning a registration's answer names a role by, one the edge
// released from the session because it works for none of the token's projects
// (edgeTopicHold.releaseRefusedRoles).
func edgeReleasedRoleWarning(role string, projects []string) string {
	return fmt.Sprintf("role %s was released and not renewed: a session at the edge holds only roles of %s", role, strings.Join(projects, ", "))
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

// holdsRole reports whether the hold's session may hold role, named by its claim's key: a role of
// one of the token's projects (roleOfProjects), and every role for a nil hold, the registration
// of a request no edge listener admitted. It is the one rule the release
// (releaseRefusedRoles) and the renewal (store.Registry.RenewRoleClaims) of a registration read.
func (h *edgeTopicHold) holdsRole(role string) bool {
	return h == nil || roleOfProjects(role, h.projects)
}

// releaseRefusedRoles releases every claim the hold's session holds of a role holdsRole refuses
// (store.Registry.ReleaseRefusedRoleClaims, which weighs the role lanes of the session's stored row
// as this listener's copy of it holds them and the roles the role claim copy names, and reads the
// role bucket while that copy cannot be served), and answers the roles it released. Its error is
// every release that failed. A nil hold releases nothing.
func (h *edgeTopicHold) releaseRefusedRoles(ctx context.Context, registry *store.Registry) ([]string, error) {
	if h == nil {
		return nil, nil
	}
	released, err := registry.ReleaseRefusedRoleClaims(ctx, h.sessionID, h.holdsRole)
	for _, role := range released {
		h.logger.Warn("edge listener released a role claim of a project the session's token does not list",
			slog.String("session_id", h.sessionID), slog.String("role", role), slog.Any("projects", h.projects))
	}
	return released, err
}

// unknownSession is the 404 a session the edge does not show gets: the answer of a session no
// listener has heard of, naming no state and no last registration, so it tells the caller
// nothing of a session of another project.
func unknownSession(sessionID string) listenerwire.NoLiveSessionRefusal {
	return listenerwire.NoLiveSessionRefusal{
		Error: contracts.NoLiveSession + " " + sessionID + "; this listener does not know when it last registered",
		State: session.Gone,
	}
}

// edgeTopicHold holds the topics of one registration of sessionID to projects, the hold's: each
// topic is the session's own agent subject in either form, a topic contracts.SubjectProject gives
// one of projects, a GitHub topic for a limited member's session and none for an agent token's, or
// a Slack topic of one exact channel of one of projects (limitedTopicRule). It judges the topics
// the registration names before anything is planned (refusal), and every topic of each plan after
// (holdPlan): a plan merges the row's stored topics in, which another listener may have written
// under a token of other projects, or this one under a token that listed more. A nil hold holds
// nothing: the registration of a request that is not held.
type edgeTopicHold struct {
	sessionID       string
	projects        []string
	privateProjects *privateProjects
	// agent is the answer of an edge-forwarded agent token's registration (withAgentHold), nil
	// for every other: such a session follows no GitHub topic (github_not_served), and its
	// registration writes the binding (binding).
	agent  *agenttoken.Caller
	logger *logging.Logger
}

// newEdgeTopicHold is the hold of r's registration of sessionID, nil for a request that is not
// held. logger gets each role claim the hold releases (releaseRefusedRoles).
func newEdgeTopicHold(r *http.Request, sessionID string, logger *logging.Logger) *edgeTopicHold {
	hold, held := r.Context().Value(edgeHoldKey{}).(edgeHold)
	if !held {
		return nil
	}
	return &edgeTopicHold{
		sessionID:       sessionID,
		projects:        hold.projects,
		privateProjects: hold.privateProjects,
		agent:           hold.agent,
		logger:          logger,
	}
}

// edgeTopicRule is the hold's rule for one topic of sessionID's under projects that is no GitHub
// or Slack topic, which the hold judges first (limitedTopicRule, unservedTopics): the reason a
// refusal of it carries, "" for a topic it takes. Another session's agent subject, the listener's
// own notifications.envoy. lanes and every subject of no project are refused topic_not_in_project.
// A role lane naming one role is read as the claim it names (contracts.RoleClaimOf), as the claim,
// the publish and the role lane read it, so a lane naming under one of projects a Legion role of
// another project is refused; a role lane with a wildcard is read for its project as every other
// topic is (contracts.SubjectProject), a wildcard where the project would be naming none.
func edgeTopicRule(sessionID string, projects []string, topic string) string {
	switch {
	case ownAgentSubject(sessionID, projects, topic):
		return ""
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

// refused is the topics among topics the hold refuses, each once, in their order, and the reason
// a refusal naming them carries: github_not_served when each is a GitHub topic of an agent token's
// session, topic_not_in_project otherwise (limitedTopicRule).
func (h *edgeTopicHold) refused(topics []string) ([]string, string) {
	reasons := make(map[string]string, len(topics))
	for _, topic := range topics {
		if _, judged := reasons[topic]; judged {
			continue
		}
		if h.agent != nil && strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			reasons[topic] = listenerwire.EdgeReasonGitHubNotServed
			continue
		}
		reasons[topic] = limitedTopicRule(h.sessionID, h.projects, h.privateProjects, topic)
	}
	var refused []string
	reason := listenerwire.EdgeReasonGitHubNotServed
	for _, topic := range topics {
		if reasons[topic] == "" || slices.Contains(refused, topic) {
			continue
		}
		refused = append(refused, topic)
		if reasons[topic] == edgeTopicNotInProject {
			reason = edgeTopicNotInProject
		}
	}
	return refused, reason
}

// refusal is the hold of the topics the registration names, or nil: a 403 naming every refused
// topic (listenerwire.EdgeRefusal.Refused), so the client drops exactly those and registers the
// rest again. Nothing is stored for a refused registration.
func (h *edgeTopicHold) refusal(topics []string) *edgeRefusal {
	if h == nil {
		return nil
	}
	refused, reason := h.refused(topics)
	if len(refused) == 0 {
		return nil
	}
	refusal := refuseEdge(http.StatusForbidden, reason, fmt.Sprintf("%s not followed here: %s",
		strings.Join(refused, ", "), h.followed()), "topics")
	refusal.body.Refused = refused
	return refusal
}

// followed is the sentence that says what the hold's session follows, which a refused
// registration and a dropped stored topic name: an edge-forwarded agent token's session follows
// no GitHub topic (agentFollowedTopics), and a limited member's follows every GitHub topic
// (limitedFollowedTopics).
func (h *edgeTopicHold) followed() string {
	if h.agent != nil {
		return agentFollowedTopics(h.projects)
	}
	return limitedFollowedTopics(h.projects)
}

// holdPlan is plan without the topics the hold refuses, and those topics: out of the session
// consumer's filter, and out of the row its write stores (store.InterestPlan.Withheld), which
// takes them out of the row it reads before it merges the plan in. The topics the registration
// named passed refusal already, so what it drops is a topic of the stored row, which the answer's
// warnings name (registeredSession.dropped). It is asked of every plan of the registration, the
// one made again after a conflict among them, whose row another writer stored since.
func (h *edgeTopicHold) holdPlan(plan store.InterestPlan) (store.InterestPlan, []string) {
	if h == nil {
		return plan, nil
	}
	refused, _ := h.refused(plan.Topics)
	if len(refused) > 0 {
		plan.Topics = slices.DeleteFunc(slices.Clone(plan.Topics), func(topic string) bool { return slices.Contains(refused, topic) })
		plan.Withheld = refused
	}
	return plan, refused
}

// limitedFollowedTopics is the sentence that says what a limited member's session follows, which
// a refused registration and a dropped stored topic name.
func limitedFollowedTopics(projects []string) string {
	return fmt.Sprintf("a held session follows its own agent subject, the topics and Slack channels of %s, and GitHub topics", strings.Join(projects, ", "))
}

// droppedWarning is the warning a registration's answer names a stored topic by, one the hold
// dropped from the session's interests (holdPlan).
func (h *edgeTopicHold) droppedWarning(topic string) string {
	return fmt.Sprintf("%s was removed from the session's interests: %s", topic, h.followed())
}

// slackTopicPrefix begins every Slack notification topic.
const slackTopicPrefix = bus.NotificationTopicPrefix + "slack."

// slackSubjectChannel is the channel a Slack subject or topic names, its fourth token
// (notifications.slack.<team>.<channel>.…), and false for one that names no single channel: fewer
// tokens, an empty or multi-token wildcard team (">"), or an empty or wildcard channel. A "*" team
// still matches only that one channel.
func slackSubjectChannel(subject string) (channel string, ok bool) {
	rest, found := strings.CutPrefix(subject, slackTopicPrefix)
	if !found {
		return "", false
	}
	tokens := strings.SplitN(rest, ".", 3)
	if len(tokens) < 2 || tokens[0] == "" || tokens[0] == ">" || tokens[1] == "" || tokens[1] == "*" || tokens[1] == ">" {
		return "", false
	}
	return tokens[1], true
}

// limitedTopicRule is the topic rule for a limited member's session held to projects (E, as
// privateProjects.limitation answers it): a GitHub topic passes, wildcards included, because
// GitHub events belong
// to no project; a Slack topic passes only for one exact channel whose project, as the view reads a
// channel for a limited member (limitedSlackChannel), is one of projects; every other topic follows
// edgeTopicRule.
func limitedTopicRule(sessionID string, projects []string, view *privateProjects, topic string) string {
	switch {
	case strings.HasPrefix(topic, contracts.GithubTopicPrefix):
		return ""
	case strings.HasPrefix(topic, slackTopicPrefix):
		if channel, ok := slackSubjectChannel(topic); ok {
			if project, ok, err := view.limitedSlackChannel(channel); err == nil && ok && slices.Contains(projects, project) {
				return ""
			}
		}
		return edgeTopicNotInProject
	}
	return edgeTopicRule(sessionID, projects, topic)
}

// limitedShownTopics is the topics among topics of sessionID's interest record that a read held
// for a limited member shows (limitedTopicRule).
func limitedShownTopics(view *privateProjects, projects []string, sessionID string, topics []string) []string {
	shown := make([]string, 0, len(topics))
	for _, topic := range topics {
		if limitedTopicRule(sessionID, projects, view, topic) == "" {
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

// edgeSenderRefusal is the edge's rule for who a send or a publish says it is from, or nil: a
// session at the edge sends as itself and as nothing else, so the message's source is agent, or
// left out (contracts.MessageEnvelope writes agent for none), and its source_session is the
// session the token names. A message under another source (dispatch, human, github and the
// rest), or with no source session, would reach its reader as an event or a person's message no
// session sent; the edge refuses it 403 sender_not_session. An edge-forwarded agent token names
// a person and no session, so its message names one of the sessions bound to the token, which
// sessionNotBound holds it to before this rule. Every other listener lets a message name no source
// session, and sessionNotBound alone holds one that names another.
func edgeSenderRefusal(r *http.Request, source, sourceSession string) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	ownSource := source == "" || source == "agent"
	if _, agent := agentCallerOf(r); agent {
		if ownSource && sourceSession != "" {
			return nil
		}
		return refuseEdge(http.StatusForbidden, edgeSenderNotSession,
			"a session at the edge sends as itself: source agent, or none, and source_session a session its agent token registered", "source", "source_session")
	}
	caller, _ := brokerCaller(r)
	if ownSource && sourceSession != "" && sourceSession == caller.Session {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeSenderNotSession,
		fmt.Sprintf("a session at the edge sends as itself: source agent, or none, and source_session %s", caller.Session), "source", "source_session")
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

// edgeInterestReadRefusal is the edge's rule for GET /v1/interests/ and GET
// /v1/interests/<session_id>, or nil: a session at the edge reads its own interest record and no
// other, and lists none; the record it reads shows the topics of its token's projects alone
// (edgeScope.topics, limitedShownTopics). A limited member's own session is the one its broker
// token names. An edge-forwarded agent token's own sessions are those whose record is bound to
// that token, which adminInterestsHandler asks of the record at the bucket's leader, as every
// other forwarded route does (sessionNotBound, edgeSessionNotBound); here it is refused only the
// list, which names no session.
func edgeInterestReadRefusal(r *http.Request, sessionID string) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	if caller, ok := brokerCaller(r); ok && sessionID != "" && caller.Session == sessionID {
		return nil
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
// answers it (the caller's own copy, ciphertoken.Caller.Projects), an edge-forwarded agent
// token's projects as Dispatch answered them (agenttoken.Caller.Projects, sorted, each once), and
// [] for a registration that presented neither or one listing none.
func registeringProjects(r *http.Request) []string {
	if caller, ok := agentCallerOf(r); ok {
		return caller.Projects
	}
	if caller, ok := brokerCaller(r); ok && len(caller.Projects) > 0 {
		return caller.Projects
	}
	return []string{}
}
