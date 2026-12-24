package main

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

const (
	edgeGitHubNotServed          = "github_not_served"
	edgeTopicNotInProject        = "topic_not_in_project"
	edgeTopicNotPublished        = "topic_not_published"
	edgeRoleNotInProject         = "role_not_in_project"
	edgeSessionNotInProject      = "session_not_in_project"
	edgeLegionRegistryNotWritten = "legion_registry_not_written"
	edgeSenderNotSession         = "sender_not_session"
)

type edgeRefusal struct {
	status     int
	body       listenerwire.EdgeRefusal
	retryAfter int
}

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

func (e *edgeRefusal) writeRegistration(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, cause registrationRefusal) {
	refusals.count(r, cause)
	e.write(w)
}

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

func (s *edgeScope) shows(entry session.SessionEntry) bool {
	return s == nil || (entry.SessionID != "" && slices.ContainsFunc(entry.Projects, func(project string) bool { return slices.Contains(s.projects, project) }))
}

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

func (s *edgeScope) roles(roles []string) []string {
	if s == nil {
		return roles
	}
	return slices.DeleteFunc(slices.Clone(roles), func(role string) bool { return !roleOfProjects(role, s.projects) })
}

func (s *edgeScope) topics(sessionID string, topics []string) []string {
	if s == nil {
		return topics
	}
	return edgeShownTopics(s.projects, sessionID, topics)
}

func (s *edgeScope) showsIssue(issue string) bool {
	if s == nil {
		return true
	}
	_, ok := issueOfProjects(issue, s.projects)
	return ok
}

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

func (s *edgeScope) confirmUnanswered(sessionID string, err error) error {
	s.logger.Warn("edge listener could not confirm a session's stored record from the stream's leader; its answer names no session",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &edgeHolderHidden{text: "confirm a session's stored record from the bucket's stream leader", err: err}
}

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

func (s *edgeScope) namesHolderConfirmed(ctx context.Context, sessions *session.SessionRegistry, holderID string) (bool, error) {
	entry, _ := sessions.Lookup(holderID)
	return s.showsConfirmed(ctx, sessions, holderID, entry)
}

func (s *edgeScope) unresolved(role string, err error, logger *logging.Logger) error {
	if s == nil {
		return err
	}
	return hideUnresolvedHolder(logger, "edge listener could not read a role holder's session; its answer names no holder", role, err)
}

func unresolvedHolder(scope *edgeScope, private *privateHold, role string, err error, logger *logging.Logger) error {
	if scope == nil && private.mayHide() {
		return hideUnresolvedHolder(logger, "listener could not read a role holder's session for a broker token the private rule holds; its answer names no holder", role, err)
	}
	return scope.unresolved(role, err, logger)
}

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

func hideHolder(logger *logging.Logger, line, role, holder, text string, err error) error {
	logger.Warn(line, slog.String("role", role), slog.String("holder_session_id", holder), slog.String("error", err.Error()))
	return &edgeHolderHidden{text: text, err: err}
}

type edgeHolderHidden struct {
	text string
	err  error
}

func (e *edgeHolderHidden) Error() string { return e.text }

func (e *edgeHolderHidden) Unwrap() error { return e.err }

func issueOfProjects(issue string, projects []string) (string, bool) {
	project, ok := contracts.IssueProject(issue)
	return project, ok && slices.Contains(projects, project)
}

func roleOfProjects(role string, projects []string) bool {
	project, _ := contracts.ParseRoleClaimKey(role)
	return slices.Contains(projects, project)
}

func roleNameOfProjects(role string, projects []string) (contracts.RoleClaimName, bool) {
	claim, err := contracts.RoleClaimOf(role)
	return claim, err == nil && slices.Contains(projects, claim.Project)
}

func (h *edgeTopicHold) releasedRoleWarning(role string) string {
	if h.private != nil {
		return fmt.Sprintf("role %s was released and not renewed: it works for a private project the access token does not name", role)
	}
	return fmt.Sprintf("role %s was released and not renewed: a session at the edge holds only roles of %s", role, strings.Join(h.projects, ", "))
}

const edgeReleaseFailedPrefix = "envoy: a role claim of a project the session's token does not list could not be released and stands, so the session is not registered here"

func writeEdgeReleaseRefusal(ctx context.Context, w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, err error) {
	if !storeAnswered(ctx, err) {
		refusals.writeBusUnavailable(w, r, refusedEdgeBusUnavailable, err)
		return
	}
	w.Header().Set("Retry-After", "1")
	refusals.writeError(w, r, refusedEdgeReleaseFailed, http.StatusServiceUnavailable, fmt.Sprintf("%s: %s", edgeReleaseFailedPrefix, err))
}

func (h *edgeTopicHold) holdsRole(role string) bool {
	if h != nil && h.private != nil {
		return h.private.holdsRole(role)
	}
	return h == nil || roleOfProjects(role, h.projects)
}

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

func unknownSession(sessionID string) listenerwire.NoLiveSessionRefusal {
	return listenerwire.NoLiveSessionRefusal{
		Error: contracts.NoLiveSession + " " + sessionID + "; this listener does not know when it last registered",
		State: session.Gone,
	}
}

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

func (h *edgeTopicHold) answerPrivateOutage(ctx context.Context, w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, registry *store.Registry, sessions *session.SessionRegistry, machineID string, err error) {
	h.logger.Warn("listener could not read which projects are private, and the registration follows a topic that needs it; the registration is refused 503",
		slog.String("session_id", h.sessionID), slog.Any("projects", h.projects), slog.String("error", err.Error()))
	registry.RecordRenewalFailures(h.sessionID, err)
	owns := func(entry session.SessionEntry) bool {
		return entry.MachineID == machineID && entry.BrokerToken && entry.CredentialRecorded() &&
			(slices.Equal(entry.Projects, h.projects) ||
				slices.Equal(slices.Sorted(slices.Values(entry.Projects)), slices.Sorted(slices.Values(h.projects))))
	}
	if err := sessions.RenewWithin(ctx, h.sessionID, owns, sentSeries(h.checkCounters.RecordWrites, "term", "private_outage_renewal")); err != nil {
		h.logger.Warn("listener could not renew the session's entry through the outage of a read its registration needs",
			slog.String("session_id", h.sessionID), slog.String("error", err.Error()))
	}
	privateProjectsUnknownRefusal().writeRegistration(w, r, refusals, refusedPrivateProjectsUnknown)
}

func (h *edgeTopicHold) followed() string {
	if h.private != nil {
		return "a session follows no topic of a private project its access token does not name, and no wildcard that reaches one"
	}
	return fmt.Sprintf("a session at the edge follows its own agent subject, exact subjects for its task subagents, and the topics of %s. The edge serves no GitHub topic", strings.Join(h.projects, ", "))
}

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

const listenerLanePrefix = bus.NotificationTopicPrefix + "envoy."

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

func edgeLegionWriteRefusal(r *http.Request) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeLegionRegistryNotWritten, "the Legion agent registry is not written at the edge")
}

func registeringProjects(r *http.Request) []string {
	if caller, ok := agentCallerOf(r); ok {
		return caller.Projects
	}
	if caller, ok := brokerCaller(r); ok && len(caller.Projects) > 0 {
		return caller.Projects
	}
	return []string{}
}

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
