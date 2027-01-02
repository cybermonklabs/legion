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
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

var ErrEdgeNotAdmitted = errors.New("this edge listener does not admit the access token")

func EdgeAdmits(edgeProjects []string, caller ciphertoken.Caller) error {
	switch {
	case caller.ReadOnly:
		return fmt.Errorf("%w: a read-only token acts as no session here", ErrEdgeNotAdmitted)
	case caller.ProjectScope != ciphertoken.ProjectScopeNamed && caller.ProjectScope != ciphertoken.ProjectScopePerson:
		return fmt.Errorf("%w: its project scope is %q, and the edge admits only %s and %s",
			ErrEdgeNotAdmitted, caller.ProjectScope, ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePerson)
	case len(caller.Projects) == 0:
		return fmt.Errorf("%w: it lists no project", ErrEdgeNotAdmitted)
	}
	for _, project := range caller.Projects {
		if !slices.Contains(edgeProjects, project) {
			return fmt.Errorf("%w: it lists project %s, which this edge does not serve", ErrEdgeNotAdmitted, project)
		}
	}
	return nil
}

const (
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

// refuseEdge gives a 503 its reason as its code too: a 503's reason is one of listenerwire's codes.
func refuseEdge(status int, reason, message string, expected ...string) *edgeRefusal {
	refusal := &edgeRefusal{status: status, body: listenerwire.EdgeRefusal{Error: message, Reason: reason, Expected: expected}}
	if status == http.StatusServiceUnavailable {
		refusal.body.Code = reason
	}
	return refusal
}

func (e *edgeRefusal) write(w http.ResponseWriter) {
	if e.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.retryAfter))
	}
	writeJSON(w, e.status, e.body)
}

func (e *edgeRefusal) writeRegistration(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, cause refusal.Cause) {
	refusals.count(r, cause)
	e.write(w)
}

type edgeHoldKey struct{}

type edgeHold struct {
	logger *logging.Logger
}

func withEdgeHold(ctx context.Context, logger *logging.Logger) context.Context {
	return context.WithValue(ctx, edgeHoldKey{}, edgeHold{logger: logger})
}

func heldProjects(r *http.Request) ([]string, bool) {
	if _, held := r.Context().Value(edgeHoldKey{}).(edgeHold); !held {
		return nil, false
	}
	caller, _ := brokerCaller(r)
	return caller.Projects, true
}

type edgeScope struct {
	projects     []string
	repositories *edgeRepositories
	logger       *logging.Logger
}

func edgeScopeOf(r *http.Request, repositories *edgeRepositories) *edgeScope {
	projects, held := heldProjects(r)
	if !held {
		return nil
	}
	hold, _ := r.Context().Value(edgeHoldKey{}).(edgeHold)
	return &edgeScope{projects: projects, repositories: repositories, logger: hold.logger}
}

func (s *edgeScope) shows(entry session.SessionEntry) bool {
	return s == nil || (entry.SessionID != "" && s.serves(entry.Projects))
}

func (s *edgeScope) serves(projects []string) bool {
	return slices.ContainsFunc(projects, func(project string) bool { return slices.Contains(s.projects, project) })
}

func (s *edgeScope) hidesNamed(sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) (bool, error) {
	if s == nil {
		return false, nil
	}
	entry, state := sessions.Lookup(sessionID)
	if notGone(state) && s.shows(entry) {
		return false, nil
	}
	records := known.Look()
	record, recorded, _ := records.Lookup(sessionID)
	scopes, held, err := stoppedScopes(records, entry, record, recorded)
	hidden := err == nil && (!held || slices.ContainsFunc(scopes, func(scope sessionScope) bool { return !s.serves(scope.projects) }))
	if err == nil && !hidden && records.Unread(sessionID) {
		return false, errRecordUnread
	}
	return hidden, err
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

func (s *edgeScope) hidesRecipient(ctx context.Context, sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry, err error, away nativeRecipient) (bool, error) {
	if s != nil && away.entry.SessionID != "" {
		return !s.shows(away.entry), nil
	}
	hidden, confErr := s.hidesConfirmed(ctx, sessions, sessionID, entry, err)
	if hidden && away.path == pathNotKnown {
		return false, away.err
	}
	return hidden, confErr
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
	return edgeShownTopics(s.repositories, s.projects, sessionID, topics)
}

func (s *edgeScope) showsIssue(issue string) bool {
	if s == nil {
		return true
	}
	_, ok := issueOfProjects(issue, s.projects)
	return ok
}

func (s *edgeScope) showsAgentConfirmed(ctx context.Context, sessions *session.SessionRegistry, agent legionagents.Entry) (bool, error) {
	if s == nil {
		return true, nil
	}
	project, ok := issueOfProjects(agent.Issue, s.projects)
	if !ok {
		return false, nil
	}
	shown, err := sessionInProject(ctx, sessions, agent.SessionID, project)
	if err != nil {
		return false, s.confirmUnanswered(agent.SessionID, err)
	}
	return shown, nil
}

func (s *edgeScope) replacementConfirmed(ctx context.Context, sessions *session.SessionRegistry, agent legionagents.Agent) (legionagents.Agent, error) {
	if s == nil || agent.ReplacedBy == nil {
		return agent, nil
	}
	project, _ := issueOfProjects(agent.Issue, s.projects)
	shown, err := sessionInProject(ctx, sessions, *agent.ReplacedBy, project)
	if err != nil {
		return legionagents.Agent{}, s.confirmUnanswered(*agent.ReplacedBy, err)
	}
	if !shown {
		agent.ReplacedBy, agent.ReplacedAt = nil, nil
	}
	return agent, nil
}

func (s *edgeScope) confirmUnanswered(sessionID string, err error) error {
	s.logger.Warn("edge listener could not confirm a session's stored record from the stream's leader; its answer names no session",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &edgeHolderHidden{text: "confirm a session's stored record from the bucket's stream leader", err: err}
}

func (s *edgeScope) malformedConfirmed(ctx context.Context, sessions *session.SessionRegistry, issue string, err error) error {
	var malformed legionagents.MalformedEntriesError
	switch {
	case s == nil || err == nil:
		return err
	case !errors.As(err, &malformed):
		s.logger.Warn("edge listener could not list Legion agents of its registry; its answer names no agent", slog.String("error", err.Error()))
		return &edgeHolderHidden{text: "list the agents", err: err}
	}
	for _, entry := range malformed {
		shown, confErr := s.showsAgentConfirmed(ctx, sessions, legionagents.Entry{SessionID: entry.SessionID, Issue: issue})
		if confErr != nil {
			return confErr
		}
		if shown {
			return entry.Err
		}
		s.logger.Warn("edge listener left out a Legion agent registry entry that does not decode, of a session it does not show",
			slog.String("session_id", entry.SessionID), slog.String("error", entry.Err.Error()))
	}
	return nil
}

func (s *edgeScope) agentsConfirmed(ctx context.Context, sessions *session.SessionRegistry, issue string, agents []legionagents.Agent, err error) ([]legionagents.Agent, error) {
	if err = s.malformedConfirmed(ctx, sessions, issue, err); err != nil || s == nil {
		return agents, err
	}
	shown := agents[:0]
	for _, agent := range agents {
		ok, err := s.showsAgentConfirmed(ctx, sessions, agent.LegionAgentEntry)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if agent, err = s.replacementConfirmed(ctx, sessions, agent); err != nil {
			return nil, err
		}
		shown = append(shown, agent)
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

func unresolvedHolder(logger *logging.Logger, role string, err error) error {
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
	return hideHolder(logger, "listener could not read the session of a role's holder; its answer names no holder", role, holder, "read the holder session of role "+role, err)
}

func hideHolder(logger *logging.Logger, line, role, holder, text string, err error) error {
	logger.Warn(line, slog.String("role", role), slog.String("holder_session_id", holder), slog.String("error", err.Error()))
	return &edgeHolderHidden{text: text, err: err}
}

func hideClaimant(logger *logging.Logger, line, role, claimant, text string, err error) error {
	logger.Warn(line, slog.String("role", role), slog.String("session_id", claimant), slog.String("error", err.Error()))
	if errors.Is(err, bus.ErrTooLarge) {
		text += ": a stored value would be too large"
	}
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
	if errors.Is(err, errPrivateProjectsUnknown) {
		privateProjectsUnknownRefusal().writeRegistration(w, r, refusals, refusal.PrivateProjectsUnknown)
		return
	}
	if !storeAnswered(ctx, err) {
		refusals.writeBusUnavailable(w, r, refusal.EdgeBusUnavailable, err)
		return
	}
	w.Header().Set("Retry-After", "1")
	refusals.writeJSON(w, r, refusal.EdgeReleaseFailed, http.StatusServiceUnavailable,
		listenerwire.APIError{Code: listenerwire.CodeEdgeReleaseFailed, Error: fmt.Sprintf("%s: %s", edgeReleaseFailedPrefix, err)})
}

func (d *listenerDeps) roleRuleOf(r *http.Request) store.RoleRule {
	projects, edge := heldProjects(r)
	return requestRoleRule(projects, edge, d.privateProjects.holdOf(r))
}

func requestRoleRule(projects []string, edge bool, private *privateHold) store.RoleRule {
	switch {
	case edge:
		return func(role string) (bool, error) { return roleOfProjects(role, projects), nil }
	case private != nil:
		return private.holds
	}
	return nil
}

func (h *edgeTopicHold) roleRule() store.RoleRule {
	if h == nil {
		return nil
	}
	return requestRoleRule(h.projects, h.private == nil, h.private)
}

func (h *edgeTopicHold) releaseRefusedRoles(ctx context.Context, registry *store.Registry) ([]string, error) {
	if h == nil {
		return nil, nil
	}
	if h.private != nil {
		if unnamed, err := h.private.unnamed(); err != nil || len(unnamed) == 0 {
			return nil, nil
		}
	}
	release, err := registry.ReleaseRefusedRoleClaims(ctx, h.sessionID, h.roleRule())
	h.scanCause = release.ScanCause
	h.logReleased(release.Released)
	return release.Released, err
}

func (h *edgeTopicHold) logReleased(roles []string) {
	line := "edge listener released a role claim of a project the session's token does not list"
	if h.private != nil {
		line = "listener released a role claim of a private project the session's token does not name"
	}
	for _, role := range roles {
		h.logger.Warn(line, slog.String("session_id", h.sessionID), slog.String("role", role), slog.Any("projects", h.projects))
	}
}

func (h *edgeTopicHold) refusedRoles(ctx context.Context, registry *store.Registry) (map[string]store.RoleClaim, error) {
	if h == nil || h.private == nil {
		return nil, nil
	}
	if unnamed, err := h.private.unnamed(); err != nil || len(unnamed) == 0 {
		return nil, err
	}
	return registry.RefusedRoleClaims(ctx, h.sessionID, h.roleRule())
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
	tokenProjects []string
	repositories  *edgeRepositories
	private       *privateHold
	logger        *logging.Logger
	clock         clock.Clock
	budgetEnds    time.Time
	answered      []string
	read          bool
	checkCounters productionCheckCounters
	presence      *presenceWriter
	scanCause     error
}

func newEdgeTopicHold(r *http.Request, repositories *edgeRepositories, private *privateProjects, sessionID string, logger *logging.Logger, clk clock.Clock, budgetEnds time.Time) *edgeTopicHold {
	caller, _ := brokerCaller(r)
	projects, held := heldProjects(r)
	if held {
		return &edgeTopicHold{sessionID: sessionID, projects: projects, tokenProjects: caller.NamedProjects(), repositories: repositories, logger: logger, clock: clk, budgetEnds: budgetEnds}
	}
	hold := private.holdOf(r)
	if hold == nil {
		return nil
	}
	return &edgeTopicHold{sessionID: sessionID, projects: hold.allowed, tokenProjects: hold.issued, private: hold, logger: logger, clock: clk, budgetEnds: budgetEnds}
}

func edgeTopicRule(sessionID string, projects []string, topic string) (reason, owner, name string) {
	switch {
	case bus.IsTaskSubagentAgentTopic(topic):
		if ownTaskSubagentTopic(sessionID, projects, topic) {
			return "", "", ""
		}
		return refusal.TopicNotInProject.String(), "", ""
	case ownAgentSubject(sessionID, projects, topic):
		return "", "", ""
	case strings.HasPrefix(topic, contracts.GithubTopicPrefix):
		if owner, name, single := copyrules.GithubSubjectRepository(topic); single {
			return "", owner, name
		}
		return refusal.RepositoryNotInProject.String(), "", ""
	case strings.HasPrefix(topic, contracts.AgentTopicPrefix), strings.HasPrefix(topic, listenerLanePrefix):
		return refusal.TopicNotInProject.String(), "", ""
	}
	if lane, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix); isRole && !strings.ContainsAny(lane, "*>") {
		if _, ok := roleNameOfProjects(lane, projects); !ok {
			return refusal.TopicNotInProject.String(), "", ""
		}
		return "", "", ""
	}
	if project, _, ok := contracts.SubjectProject(topic); !ok || !slices.Contains(projects, project) {
		return refusal.TopicNotInProject.String(), "", ""
	}
	return "", "", ""
}

func (h *edgeTopicHold) refused(ctx context.Context, topics []string) ([]string, string, error) {
	if h.private != nil {
		return h.private.refusedTopics(h.sessionID, topics)
	}
	type githubTopic struct{ topic, owner, name string }
	reasons := make(map[string]string, len(topics))
	var github []githubTopic
	for _, topic := range topics {
		if _, judged := reasons[topic]; judged {
			continue
		}
		reason, owner, name := edgeTopicRule(h.sessionID, h.projects, topic)
		reasons[topic] = reason
		if owner != "" {
			github = append(github, githubTopic{topic: topic, owner: owner, name: name})
		}
	}
	if len(github) > 0 {
		answered, err := h.answer(ctx)
		if err != nil {
			return nil, "", err
		}
		for _, topic := range github {
			if !repositoryAmong(answered, topic.owner, topic.name) {
				reasons[topic.topic] = refusal.RepositoryNotInProject.String()
			}
		}
	}
	var refused []string
	reason := refusal.RepositoryNotInProject.String()
	for _, topic := range topics {
		if reasons[topic] == "" || slices.Contains(refused, topic) {
			continue
		}
		refused = append(refused, topic)
		if reasons[topic] == refusal.TopicNotInProject.String() {
			reason = refusal.TopicNotInProject.String()
		}
	}
	return refused, reason, nil
}

func (h *edgeTopicHold) answer(ctx context.Context) ([]string, error) {
	if h.read {
		return h.answered, nil
	}
	if h.repositories == nil {
		return nil, fmt.Errorf("%w: this listener reads no repository answer", errRepositoriesUnknown)
	}
	readCtx := ctx
	if end := h.budgetEnds; !end.IsZero() {
		if deadline, bounded := ctx.Deadline(); bounded && deadline.Before(end) {
			end = deadline
		}
		var cancel context.CancelFunc
		readCtx, cancel = h.clock.WithDeadline(ctx, end.Add(-sendRequestBound(edgeRegistrationReserve)))
		defer cancel()
	}
	answered, err := h.repositories.readFresh(readCtx, h.projects)
	if err != nil {
		return nil, err
	}
	h.answered, h.read = answered, true
	return answered, nil
}

const edgeRegistrationReserve = time.Second

func (h *edgeTopicHold) refusal(ctx context.Context, topics []string) (*edgeRefusal, error) {
	if h == nil {
		return nil, nil
	}
	refused, reason, err := h.refused(ctx, topics)
	if err != nil || len(refused) == 0 {
		return nil, err
	}
	refusal := refuseEdge(http.StatusForbidden, reason, fmt.Sprintf("%s not followed here: %s",
		strings.Join(refused, ", "), h.followed()), "topics")
	refusal.body.Refused = refused
	return refusal, nil
}

func (h *edgeTopicHold) holdPlan(ctx context.Context, plan store.InterestPlan) (store.InterestPlan, []string, error) {
	if h == nil {
		return plan, nil, nil
	}
	refused, _, err := h.refused(ctx, plan.Topics)
	if err != nil {
		return store.InterestPlan{}, nil, err
	}
	if len(refused) > 0 {
		plan.Topics = slices.DeleteFunc(slices.Clone(plan.Topics), func(topic string) bool { return slices.Contains(refused, topic) })
		plan.Withheld = refused
	}
	return plan, refused, nil
}

func (h *edgeTopicHold) answerRepositoryOutage(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, err error) {
	if h.private != nil {
		h.logger.Warn("listener could not read which projects are private, which the registration needs; the registration is refused 503",
			slog.String("session_id", h.sessionID), slog.Any("projects", h.projects), slog.String("error", err.Error()))
		privateProjectsUnknownRefusal().writeRegistration(w, r, refusals, refusal.PrivateProjectsUnknown)
		return
	}
	h.logger.Warn("edge listener could not read the repositories of the session's projects; the registration is refused 503",
		slog.String("session_id", h.sessionID), slog.Any("projects", h.projects), slog.String("error", err.Error()))
	answer := refuseEdge(http.StatusServiceUnavailable, refusal.RepositoriesUnknown.String(),
		fmt.Sprintf("the repositories of %s's issues could not be read, so no GitHub topic is followed now; register again shortly", strings.Join(h.projects, ", ")))
	if wait, named := serverwait.WaitIn(err); named {
		answer.retryAfter = ratelimit.RetryAfterSeconds(wait)
	}
	answer.writeRegistration(w, r, refusals, refusal.RepositoriesUnknown)
}

func holdOutage(err error) bool {
	return errors.Is(err, errRepositoriesUnknown) || errors.Is(err, errPrivateProjectsUnknown)
}

func (h *edgeTopicHold) renewThroughOutage(ctx context.Context, sessions *session.SessionRegistry, rule *entryRule, present session.SessionEntry, renewRoles func(renewedAt int64)) {
	owns := func(entry session.SessionEntry) bool {
		return entry.MachineID == present.MachineID && sameProjects(entry.Projects, h.tokenProjects) && rule.check(entry) == nil
	}
	renewedAt, err := sessions.RenewWithin(ctx, h.sessionID, owns, sentSeries(h.checkCounters.EdgeSessionWrites, "kind", "renewal"))
	if err != nil {
		h.logger.Warn("listener could not renew the session's entry through the outage of a read its registration needs",
			slog.String("session_id", h.sessionID), slog.String("error", err.Error()))
	}
	if renewedAt == 0 {
		return
	}
	if renewRoles != nil {
		renewRoles(renewedAt)
	}
	h.presence.registered(ctx, present, h.budgetEnds)
}

func (h *edgeTopicHold) followed() string {
	if h.private != nil {
		return "a session follows no explicit topic of a private project its access token does not name; wildcard messages are judged at delivery"
	}
	list := strings.Join(h.projects, ", ")
	return fmt.Sprintf("a session at the edge follows its own agent subject, exact subjects for its task subagents, the topics of %s, and the GitHub topics of one repository each that an issue of %s resolves to", list, list)
}

func (h *edgeTopicHold) droppedWarning(topic string) string {
	return fmt.Sprintf("%s was removed from the session's interests: %s", topic, h.followed())
}

func edgeShownTopics(repositories *edgeRepositories, projects []string, sessionID string, topics []string) []string {
	var standing []string
	if repositories != nil {
		standing, _ = repositories.standing(projects)
	}
	shown := make([]string, 0, len(topics))
	for _, topic := range topics {
		reason, owner, name := edgeTopicRule(sessionID, projects, topic)
		if reason == "" && (owner == "" || repositoryAmong(standing, owner, name)) {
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

func edgeSenderRefusal(r *http.Request, source, sourceSession string) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	caller, _ := brokerCaller(r)
	if (source == "" || source == "agent") && sourceSession != "" && sourceSession == caller.Session {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeSenderNotSession,
		fmt.Sprintf("a session at the edge sends as itself: source agent, or none, and source_session %s", caller.Session), "source", "source_session")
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

func edgeInterestReadRefusal(r *http.Request, sessionID string) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	if caller, ok := brokerCaller(r); ok && sessionID != "" && caller.Session == sessionID {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeSessionNotInProject, "a session at the edge reads its own interests and no other session's")
}

func edgeLegionWriteRefusal(r *http.Request) *edgeRefusal {
	if _, held := heldProjects(r); !held {
		return nil
	}
	return refuseEdge(http.StatusForbidden, edgeLegionRegistryNotWritten, "the Legion agent registry is not written at the edge")
}

func registeringProjects(r *http.Request) session.TokenProjects {
	caller, _ := brokerCaller(r)
	return session.TokenProjects{
		Named:   append([]string{}, caller.NamedProjects()...),
		Refused: caller.RefusedProjects(), CheckedAt: caller.ProjectsCheckedAt,
	}
}

var edgeRefusedSettings = []string{
	"ENVOY_API_TOKEN",
	"ENVOY_DISPATCH_PRINCIPAL",
	"ENVOY_WEBHOOKS",
	"ENVOY_GITHUB_WEBHOOK_SECRET",
	"ENVOY_SLACK_SIGNING_SECRET",
}

const edgeRefusedPrefix = "ENVOY_OIDC_"

func validateEdgeMode(edgeProjects []string, environ []string) error {
	if len(edgeProjects) == 0 {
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
		return fmt.Errorf("%s set beside %s=%s: an edge listener admits a broker token alone and serves no webhook, so unset it",
			strings.Join(names, ", "), config.EdgeProjectsEnvVar, strings.Join(edgeProjects, ","))
	}
	for _, name := range edgeRefusedSettings {
		if strings.TrimSpace(env[name]) != "" {
			return refuse(name)
		}
	}
	if len(oidc) > 0 {
		return refuse(oidc...)
	}
	broker, err := resolveListenerBrokerConfig(func(name string) string { return env[name] })
	if err != nil {
		return fmt.Errorf("%s: %w", config.EdgeProjectsEnvVar, err)
	}
	if !broker.configured() {
		return fmt.Errorf("%s is set and %s is not: an edge listener admits a broker token alone, so it needs %s, %s or %s, and %s",
			config.EdgeProjectsEnvVar, EnvBrokerURL, EnvBrokerURL, EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvPublicURL)
	}
	return nil
}

func runEdgeRepositories(ctx context.Context, d *listenerDeps, machineID string, ticks <-chan time.Time) {
	d.repositories.refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		pruneEdgeInterests(ctx, d, machineID)
		d.repositories.refresh(ctx)
		d.repositories.passes.Add(1)
	}
}

func pruneEdgeInterests(ctx context.Context, d *listenerDeps, machineID string) {
	logger := d.repositories.logger
	items, err := d.registry.List()
	if !d.repositories.notePruneList(err) {
		return
	}
	d.repositories.mu.Lock()
	failing, repairing := d.repositories.unremoved, d.repositories.unrepaired
	d.repositories.mu.Unlock()
	unremoved, unrepaired, listed := map[string]bool{}, map[string][]*session.RestoredTopics{}, map[string]bool{}
	ended := func(sessionID, why string) {
		logger.Info("edge listener no longer removes the interests of a repository that left the session's projects, after its removals failed",
			slog.String("session_id", sessionID), slog.String("why", why))
	}
	// A pending repair is judged by the session bucket's leader alone: this pod's copies of the
	// session bucket and of the interest rows can lag a registration that the leader holds, here or
	// on another listener.
	for sessionID, restored := range repairing {
		moved, err := d.repairEdgeRemoval(ctx, machineID, sessionID, restored)
		switch {
		case err != nil:
			unrepaired[sessionID] = restored
		case moved:
			logger.Info("edge listener no longer repairs the known-session record and consumer filter of a session whose interests it removed",
				slog.String("session_id", sessionID), slog.String("why", "the session is registered on another listener"))
		default:
			logger.Info("edge listener repaired the known-session record and consumer filter of a session whose interests it removed",
				slog.String("session_id", sessionID))
		}
	}
	noteUnrepaired := func(sessionID string, err error, restored *session.RestoredTopics) {
		evidence, pending := unrepaired[sessionID]
		if !pending {
			logger.Warn("edge listener could not bring a session's known-session record and consumer filter in line with its interests after removing some; every refresh tries again until both are written or the session is registered on another listener, and the end of the run is logged",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		if restored != nil {
			evidence = append(evidence, restored)
		}
		unrepaired[sessionID] = evidence
	}
	for _, item := range items {
		listed[item.SessionID] = true
		if item.MachineID != machineID {
			if failing[item.SessionID] {
				ended(item.SessionID, "the session's interests are another listener's")
			}
			continue
		}
		entry, err := d.sessions.Get(item.SessionID)
		leaving, judged := d.githubTopicsLeaving(item.SessionID, entry, item.Topics)
		if err != nil || !judged {
			if failing[item.SessionID] {
				unremoved[item.SessionID] = true
			}
			continue
		}
		if len(leaving) == 0 {
			if failing[item.SessionID] {
				ended(item.SessionID, "no interest of the session is outside its projects' repositories now")
			}
			continue
		}
		removed, restored, unrepairedErr, err := d.removeGithubTopics(ctx, machineID, item.SessionID, leaving, logger)
		if unrepairedErr != nil {
			noteUnrepaired(item.SessionID, unrepairedErr, restored)
		}
		if err != nil {
			unremoved[item.SessionID] = true
			if !failing[item.SessionID] {
				logger.Warn("edge listener could not remove the interests of a repository that left the session's projects; every refresh tries again while the session holds them, and the end of the run is logged, a removal's line or one saying why no removal is needed",
					slog.String("session_id", item.SessionID), slog.Any("topics", leaving), slog.String("error", err.Error()))
			}
			continue
		}
		if len(removed) == 0 {
			if failing[item.SessionID] {
				unremoved[item.SessionID] = true
			}
			continue
		}
		logger.Info("edge listener removed the interests of a repository that left the session's projects",
			slog.String("session_id", item.SessionID), slog.Any("topics", removed))
	}
	for sessionID := range failing {
		if !listed[sessionID] {
			ended(sessionID, "the session's interest record is gone")
		}
	}
	d.repositories.mu.Lock()
	d.repositories.unremoved, d.repositories.unrepaired = unremoved, unrepaired
	d.repositories.mu.Unlock()
}

func (d *listenerDeps) githubTopicsLeaving(sessionID string, entry session.SessionEntry, topics []string) (leaving []string, judged bool) {
	projects, admitted := d.consumers.admissions.of(sessionID)
	repositories, complete := d.repositories.standing(projects)
	if names, narrowing := entryNames(d.sessions, entry, projects); !admitted || !complete || !names || narrowing {
		return nil, false
	}
	for _, topic := range topics {
		if !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			continue
		}
		if !repositoryOfTopicAmong(repositories, topic) {
			leaving = append(leaving, topic)
		}
	}
	return leaving, true
}

// removeGithubTopics brings the known-session record and the consumer's filter in line with the row
// even where it stored every topic again or failed after the removal: a registration can have set the
// filter from the row between the two writes, and the next pass finds nothing to remove. The record's
// write judges the registration that the leader answers after the removal, also where the removal's
// answer was lost, so that a pod whose copy missed the session's stop does not take it for one that
// runs. A removal that may have written the row and then failed, its budget spent included, is
// repaired on a budget of its own (repairEdgeRemoval). unrepaired is why the record or the filter is
// not confirmed in line (settleEdgeRemoval), which the caller keeps to repair at its next pass with
// restored, what the removal stored again, since the row then no longer lists what the removal took.
func (d *listenerDeps) removeGithubTopics(ctx context.Context, machineID, sessionID string, leaving []string, logger *logging.Logger) (left []string, restored *session.RestoredTopics, unrepaired, err error) {
	removeCtx, cancel := context.WithTimeout(ctx, listenerSendRequestBudget)
	defer cancel()
	mutation := &interestMutation{sent: sentSeries(d.checkCounters.RecordWrites, "term", "edge_prune")}
	before, unread := d.followedBeforeRemoval(removeCtx, sessionID)
	removal, err := d.registry.RemoveTopics(removeCtx, sessionID, leaving, mutation)
	if err != nil {
		if removalReconciles(err, mutation) {
			_, unrepaired = d.repairEdgeRemoval(ctx, machineID, sessionID, nil)
		}
		return nil, nil, unrepaired, err
	}
	defer removal.End()
	left, stored, leader, err := d.keepGithubTopicsAllowedSince(removeCtx, sessionID, removal, mutation)
	restored = d.restoredTopics(sessionID, stored, before, unread, logger)
	var evidence []*session.RestoredTopics
	if restored != nil {
		evidence = append(evidence, restored)
	}
	_, unrepaired = d.settleEdgeRemoval(ctx, machineID, sessionID, leader, evidence)
	return left, restored, unrepaired, err
}

// repairEdgeRemoval is settleEdgeRemoval judged by the registration that the session bucket's leader
// answers on the repair's own budget: where that read fails, the repair fails and waits for the next
// pass rather than judge by this pod's copy.
func (d *listenerDeps) repairEdgeRemoval(ctx context.Context, machineID, sessionID string, restored []*session.RestoredTopics) (moved bool, err error) {
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, listenerSendRequestBudget)
	entry, _, err := d.sessions.ReadEntry(readCtx, sessionID)
	cancel()
	if err != nil {
		return false, err
	}
	return d.settleEdgeRemoval(ctx, machineID, sessionID, leaderAnswer{entry: entry, read: true}, restored)
}

var errEdgeRepairUnjudged = errors.New("the session bucket's leader did not answer the session's registration, which says whether the session has a consumer filter to write")

// settleEdgeRemoval brings sessionID's known-session record and its consumer's filter in line with its
// interest row after a removal of its GitHub interests, judged by leader, the registration that the
// session bucket's leader answered. It answers nil only for what it confirmed: the record's write and
// the filter's write both landed, or the leader holds the session's registration on another listener
// (moved), which writes its filter and record from then on. A session that the leader holds no
// registration of still gets its record's topics, with no time of it, and no filter write: it has no
// consumer to keep. Where the leader did not answer, the record's topics are written all the same,
// judged as reconcileTopicsOf judges a caller that did not read the leader, and the repair stays
// pending for the filter, whose write this pod's copy cannot judge. A filter write that lands no
// filter is a failure here, where a registration's lenient write leaves it to the session's next
// heartbeat: the row no longer lists what the removal took, so nothing else would take it off the
// filter. restored is what the removals stored again, oldest first, and the record takes each back
// (session.RestoredTopics).
func (d *listenerDeps) settleEdgeRemoval(ctx context.Context, machineID, sessionID string, leader leaderAnswer, restored []*session.RestoredTopics) (moved bool, err error) {
	if leader.read && leader.entry.MachineID != "" && leader.entry.MachineID != machineID {
		return true, nil
	}
	if len(restored) == 0 {
		restored = []*session.RestoredTopics{nil}
	}
	recordCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, listenerSendRequestBudget)
	defer cancel()
	sent := sentSeries(d.checkCounters.RecordWrites, "term", "edge_prune")
	failures := make([]error, 0, len(restored)+1)
	for _, evidence := range restored {
		failures = append(failures, reconcileTopicsOf(recordCtx, d, sessionID, leader, sent, true, evidence))
	}
	if !leader.read {
		return false, errors.Join(append(failures, errEdgeRepairUnjudged)...)
	}
	failures = append(failures, d.consumers.refollowStrictOf(ctx, d, sessionID, leader.entry))
	return false, errors.Join(failures...)
}

func (d *listenerDeps) keepGithubTopicsAllowedSince(ctx context.Context, sessionID string, removal *store.TopicRemoval, sent bus.Sent) (left, restored []string, leader leaderAnswer, err error) {
	entry, found, err := d.sessions.ReadEntry(ctx, sessionID)
	if err == nil {
		leader = leaderAnswer{entry: entry, read: true}
	}
	if err == nil && !found {
		return removal.Taken, nil, leader, nil
	}
	if err == nil {
		left, _ = d.githubTopicsLeaving(sessionID, entry, removal.Taken)
	}
	allowed := topicsBeside(removal.Taken, left)
	if len(allowed) == 0 {
		return left, nil, leader, err
	}
	restored, restoreErr := removal.Restore(ctx, allowed, sent)
	return left, restored, leader, errors.Join(err, restoreErr)
}

func (e *edgeRepositories) notePruneList(err error) bool {
	e.mu.Lock()
	failed := e.unlisted
	if err != nil {
		e.unlisted++
	} else {
		e.unlisted = 0
	}
	e.mu.Unlock()
	switch {
	case err != nil && failed == 0:
		e.logger.Warn("edge listener could not list the interests a repository may have left; it lists them again at every refresh and logs again once a list answers",
			slog.String("error", err.Error()))
	case err == nil && failed > 0:
		e.logger.Info("edge listener lists the interests again; a repository that left a session's projects leaves its interests from this pass on",
			slog.Int("failed_passes", failed))
	}
	return err == nil
}
