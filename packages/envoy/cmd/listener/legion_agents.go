package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/pace"
)

type legionAgentRegistry struct {
	logger             *logging.Logger
	openBucket         func(context.Context, *nats.Conn) (*legionagents.Store, error)
	conn               atomic.Pointer[nats.Conn]
	state              atomic.Pointer[legionAgentState]
	failing            string
	missing            pace.Repeat
	reconnected        chan struct{}
	firstWait, maxWait time.Duration
	stop               context.CancelFunc
	retried            chan struct{}
}

type legionAgentState struct {
	store       *legionagents.Store
	unavailable string
}

const (
	legionAgentRetryFirstWait = time.Second
	legionAgentRetryMaxWait   = time.Minute
)

func openLegionAgentRegistry(conn *nats.Conn, logger *logging.Logger, opts ...legionagents.Option) *legionAgentRegistry {
	return startLegionAgentRegistry(conn, logger, func(ctx context.Context, conn *nats.Conn) (*legionagents.Store, error) {
		return legionagents.Open(ctx, conn, opts...)
	}, legionAgentRetryFirstWait, legionAgentRetryMaxWait)
}

func startLegionAgentRegistry(conn *nats.Conn, logger *logging.Logger, openBucket func(context.Context, *nats.Conn) (*legionagents.Store, error), firstWait, maxWait time.Duration) *legionAgentRegistry {
	ctx, stop := context.WithCancel(context.Background())
	r := &legionAgentRegistry{
		logger:      logger,
		openBucket:  openBucket,
		reconnected: make(chan struct{}, 1),
		firstWait:   firstWait,
		maxWait:     maxWait,
		stop:        stop,
		retried:     make(chan struct{}),
	}
	r.conn.Store(conn)
	if r.open(ctx, firstWait) {
		stop()
		close(r.retried)
		return r
	}
	go r.retry(ctx)
	return r
}

func (r *legionAgentRegistry) open(ctx context.Context, next time.Duration) bool {
	conn := r.conn.Load()
	store, err := r.openBucket(ctx, conn)
	if err != nil {
		reason := fmt.Sprintf("envoy: the legion agent registry is unavailable: could not open the %s bucket (a missing grant is the usual cause): %v", bus.LegionAgentBucket, err)
		r.state.Store(&legionAgentState{unavailable: reason})
		repeat := false
		if bus.BucketMissing(err) {
			repeat = r.missing.Due(time.Now(), next)
		} else {
			r.missing.End()
		}
		if r.failing != "open" || repeat {
			r.failing = "open"
			r.logger.Error("legion agent registry unavailable: could not open the "+bus.LegionAgentBucket+" bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background",
				slog.String("bucket", bus.LegionAgentBucket), slog.String("error", err.Error()))
		}
		return false
	}
	r.missing.End()
	r.state.Store(&legionAgentState{store: store})
	if latest := r.conn.Load(); latest != conn {
		if err := store.Reopen(context.Background(), latest); err != nil {
			reason := fmt.Sprintf("envoy: the legion agent registry is unavailable: it opened the %s bucket, then could not move it to the new NATS connection: %v", bus.LegionAgentBucket, err)
			r.state.Store(&legionAgentState{unavailable: reason})
			if r.failing != "move" {
				r.failing = "move"
				r.logger.Error("legion agent registry did not move to the new NATS connection, so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background",
					slog.String("bucket", bus.LegionAgentBucket), slog.String("error", err.Error()))
			}
			return false
		}
	}
	r.logger.Info("legion agent registry opened", slog.String("bucket", bus.LegionAgentBucket))
	return true
}

func (r *legionAgentRegistry) retry(ctx context.Context) {
	defer close(r.retried)
	wait := r.firstWait
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.reconnected:
			wait = r.firstWait
		case <-timer.C:
			wait = min(wait*2, r.maxWait)
		}
		if r.open(ctx, wait) {
			return
		}
		timer.Reset(wait)
	}
}

func (r *legionAgentRegistry) close(context.Context) {
	if r.stop == nil {
		return
	}
	r.stop()
}

func (r *legionAgentRegistry) reconnect(ctx context.Context, conn *nats.Conn) error {
	r.conn.Store(conn)
	if store := r.state.Load().store; store != nil {
		return store.Reopen(ctx, conn)
	}
	select {
	case r.reconnected <- struct{}{}:
	default:
	}
	return nil
}

func (r *legionAgentRegistry) serving(w http.ResponseWriter) (*legionagents.Store, bool) {
	state := r.state.Load()
	if state.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, state.unavailable)
		return nil, false
	}
	return state.store, true
}

func (r *legionAgentRegistry) store() *legionagents.Store { return r.state.Load().store }

type legionAgentBatchFailure struct {
	Code    string `json:"code,omitempty"`
	Error   string `json:"error"`
	Written int    `json:"written"`
}

func answerLegionAgent(sessions *session.SessionRegistry, agent legionagents.Agent, answering bool) listenerwire.LegionAgentAnswer {
	_, state := sessions.Lookup(agent.SessionID)
	return listenerwire.LegionAgentAnswer{LegionAgent: agent, Live: sessionIsLive(state), Answering: answering}
}

func answerLegionAgents(ctx context.Context, registry *legionagents.Store, sessions *session.SessionRegistry, agents []legionagents.Agent, projects map[string]bool) (listenerwire.LegionAgentList, error) {
	entries := make([]listenerwire.LegionAgentAnswer, len(agents))
	for i, agent := range agents {
		answering, read := projects[agent.LegionProject]
		if !read {
			var err error
			if answering, err = legionProjectAnswers(ctx, registry, agent.LegionProject); err != nil {
				return listenerwire.LegionAgentList{}, err
			}
			projects[agent.LegionProject] = answering
		}
		entries[i] = answerLegionAgent(sessions, agent, answering)
	}
	return listenerwire.LegionAgentList{Entries: entries}, nil
}

func (d *listenerDeps) hidesLegionAgents(r *http.Request, asked legionagents.Entry) (bool, error) {
	if !edgeScopeOf(r, nil).showsIssue(asked.Issue) {
		return true, nil
	}
	refusal := d.privateProjects.holdOf(r).agentRefusal(asked)
	if errors.Is(refusal, errHidden) {
		return true, nil
	}
	return false, refusal
}

func (d *listenerDeps) entryRefusal(hold *privateHold, sessionID string, entry legionagents.Entry) error {
	if refusal := hold.agentRefusal(entry); refusal != nil {
		return refusal
	}
	return d.agentHidden(hold, sessionID)
}

func (d *listenerDeps) agentHidden(hold *privateHold, sessionID string) error {
	if !hold.mayHide() {
		return nil
	}
	entry, err := d.sessions.Get(sessionID)
	if err != nil {
		entry = session.SessionEntry{}
	}
	scopes := []sessionScope{entryScope(entry)}
	if entry.MachineID == "" || !notGone(d.sessions.EntryState(entry)) {
		record, recorded := d.known.Get(sessionID)
		if scopes, _, err = stoppedScopes(d.known, entry, record, recorded); err != nil {
			return hold.unjudged(sessionID)
		}
	}
	for _, scope := range scopes {
		if hidden, err := hold.over(sessionID).hides(scope.projects); err != nil || hidden {
			return cmp.Or(err, errHidden)
		}
	}
	return nil
}

func (d *listenerDeps) shownAgents(hold *privateHold, agents []legionagents.Agent) ([]legionagents.Agent, error) {
	if !hold.mayHide() {
		return agents, nil
	}
	shown := make([]legionagents.Agent, 0, len(agents))
	for _, agent := range agents {
		if err := d.agentHidden(hold, agent.SessionID); errors.Is(err, errHidden) {
			continue
		} else if err != nil {
			return nil, err
		}
		agent.ReplacedBy, agent.ReplacedAt = nil, nil
		if last := len(shown) - 1; last >= 0 && shown[last].RoleToken == agent.RoleToken {
			agent.ReplacedBy, agent.ReplacedAt = &shown[last].SessionID, &shown[last].StartedAt
		}
		shown = append(shown, agent)
	}
	return shown, nil
}

func (d *listenerDeps) shownReplacement(ctx context.Context, registry *legionagents.Store, hold *privateHold, agent legionagents.Agent) (legionagents.Agent, error) {
	if agent.ReplacedBy == nil || !hold.mayHide() {
		return agent, nil
	}
	if err := d.agentHidden(hold, *agent.ReplacedBy); !errors.Is(err, errHidden) {
		return agent, err
	}
	agents, err := registry.ByRoleToken(ctx, agent.RoleToken)
	if err == nil {
		agents, err = d.shownAgents(hold, agents)
	}
	if err != nil {
		return legionagents.Agent{}, err
	}
	agent.ReplacedBy, agent.ReplacedAt = nil, nil
	if listed := slices.IndexFunc(agents, func(other legionagents.Agent) bool { return other.SessionID == agent.SessionID }); listed >= 0 {
		agent.ReplacedBy, agent.ReplacedAt = agents[listed].ReplacedBy, agents[listed].ReplacedAt
	}
	return agent, nil
}

func writeLegionReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPrivateProjectsUnknown) || errors.Is(err, errSessionUnjudged) {
		writePrivateHoldError(w, err)
		return
	}
	writeLegionAgentError(w, err)
}

func warnMalformedEntryHidden(logger *logging.Logger, sessionID string, err error) {
	if errors.Is(err, legionagents.ErrMalformedRecord) {
		logger.Warn("listener answered as without a Legion agent registry entry that does not decode: the entry names no issue to judge the caller by",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func noLegionAgents() listenerwire.LegionAgentList {
	return listenerwire.LegionAgentList{Entries: []listenerwire.LegionAgentAnswer{}}
}

func legionProjectAnswers(ctx context.Context, registry *legionagents.Store, project string) (bool, error) {
	record, found, err := registry.Project(ctx, project)
	return found && record.Answering, err
}

func legionAgentReadContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), legionagents.ReadTimeout)
}

func legionAgentErrorStatus(err error) int {
	var conflict *legionagents.ConflictError
	switch {
	case errors.As(err, &conflict):
		return http.StatusConflict
	case errors.Is(err, legionagents.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, legionagents.ErrTooMany), errors.Is(err, bus.ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, bus.ErrRefused):
		return http.StatusBadRequest
	case errors.Is(err, legionagents.ErrMalformedRecord):
		return listenerwire.FaultStatus
	default:
		return http.StatusServiceUnavailable
	}
}

func writeLegionAgentError(w http.ResponseWriter, err error) {
	status := legionAgentErrorStatus(err)
	message := err.Error()
	code := ""
	switch {
	case errors.Is(err, legionagents.ErrMalformedRecord):
		message = "envoy: the legion agent registry holds a record it cannot decode: " + message
		code = listenerwire.CodeMalformedRecord
	case status == http.StatusServiceUnavailable:
		w.Header().Set("Retry-After", "1")
		message = "envoy: the legion agent registry did not answer: " + message
	}
	var partial *legionagents.PartialWriteError
	if errors.As(err, &partial) {
		writeJSON(w, status, legionAgentBatchFailure{Code: code, Error: message, Written: partial.Written})
		return
	}
	writeJSON(w, status, listenerwire.APIError{Code: code, Error: message})
}

func refuseRegistryWrite(w http.ResponseWriter, r *http.Request, logger *logging.Logger) (project string, refused bool) {
	if refusal := edgeLegionWriteRefusal(r); refusal != nil {
		refusal.write(w)
		return "", true
	}
	refusal, project := registryWriteRule(r, logger)
	if refusal != "" {
		writeJSONError(w, http.StatusForbidden, refusal)
		return "", true
	}
	return project, false
}

func refuseOtherProject(w http.ResponseWriter, project, written string) bool {
	if project == "" || written == project {
		return false
	}
	writeJSONError(w, http.StatusForbidden, fmt.Sprintf("this access token is the Legion daemon of project %s, and may not write the Legion agent registry of project %s", project, written))
	return true
}

// refuseOtherProjectIssue answers 400, not 403, so the daemon's mirror drops this one entry and
// writes the rest of its batch (agenthistory's Mirror splits a batch the listener refuses 400).
func refuseOtherProjectIssue(w http.ResponseWriter, project, issue string) bool {
	cut := strings.LastIndexByte(issue, '-')
	if project == "" || cut < 1 || legionclaim.ProjectToken(issue[:cut]) == project {
		return false
	}
	writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("this access token is the Legion daemon of project %s, and may not write the Legion agent registry entry of issue %s", project, issue), "issue")
	return true
}

func (h *privateHold) legionSessionRefusal(scope sessionScope) error {
	if !scope.known {
		return h.unseen(scope)
	}
	if slices.ContainsFunc(scope.projects, func(project string) bool { return slices.Contains(h.allowed, project) }) {
		return nil
	}
	for _, project := range scope.projects {
		if refused, err := h.refuses(project); err != nil || refused {
			return cmp.Or(err, errHidden)
		}
	}
	return nil
}

func recordedScopes(ctx context.Context, sessions *session.SessionRegistry, known *session.KnownSessions, sessionID string) ([]sessionScope, error) {
	entry, _, err := sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if entry.MachineID != "" && notGone(sessions.EntryState(entry)) {
		return []sessionScope{entryScope(entry)}, nil
	}
	record, recorded, err := known.Read(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	scopes, _, err := stoppedScopes(known, entry, record, recorded)
	return scopes, err
}

func (d *listenerDeps) givesWay(ctx context.Context, stored, next legionagents.Entry) (bool, error) {
	from, to := strings.ToUpper(stored.LegionProject), strings.ToUpper(next.LegionProject)
	if from == to || d.known == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, legionagents.ReadTimeout)
	defer cancel()
	scopes, err := recordedScopes(ctx, d.sessions, d.known, next.SessionID)
	if err != nil {
		return false, err
	}
	names := func(project string) bool {
		return slices.ContainsFunc(scopes, func(scope sessionScope) bool { return slices.Contains(scope.projects, project) })
	}
	return names(to) && !names(from), nil
}

func (d *listenerDeps) legionSessionWriteRefusal(ctx context.Context, hold *privateHold, sessionID string) error {
	scopes, err := recordedScopes(ctx, d.sessions, d.known, sessionID)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		if err := hold.legionSessionRefusal(scope); err != nil {
			return err
		}
	}
	return nil
}

func (d *listenerDeps) legionWriteRefusal(r *http.Request, hold *privateHold, registry *legionagents.Store, entry legionagents.Entry) error {
	issueProject, _ := contracts.IssueProject(entry.Issue)
	for _, project := range []string{strings.ToUpper(entry.LegionProject), issueProject} {
		if refused, err := hold.refuses(project); err != nil || refused {
			return cmp.Or(err, errHidden)
		}
	}
	ctx, cancel := legionAgentReadContext(r)
	defer cancel()
	stored, err := registry.Entry(ctx, entry.SessionID)
	switch {
	case err == nil:
		refusal := hold.agentRefusal(stored)
		if refusal == nil || !slices.Contains(hold.allowed, strings.ToUpper(entry.LegionProject)) {
			return refusal
		}
		if givesWay, err := d.givesWay(ctx, stored, entry); err != nil || givesWay {
			return err
		}
		return refusal
	case errors.Is(err, legionagents.ErrNotFound), errors.Is(err, legionagents.ErrMalformedRecord):
		return d.legionSessionWriteRefusal(ctx, hold, entry.SessionID)
	default:
		return err
	}
}

func (d *listenerDeps) refuseHeldEntries(w http.ResponseWriter, r *http.Request, registry *legionagents.Store, entries ...legionagents.Entry) bool {
	hold := d.privateProjects.holdOf(r)
	if !hold.mayHide() || len(entries) > legionagents.MaxBatch {
		return false
	}
	for _, entry := range entries {
		if err := d.legionWriteRefusal(r, hold, registry, entry); err != nil {
			writeLegionWriteError(w, hold, heldLegionWrite(entry.SessionID, err))
			return true
		}
	}
	return false
}

func heldLegionWrite(sessionID string, refusal error) error {
	if !errors.Is(refusal, errHidden) {
		return refusal
	}
	return fmt.Errorf("%w: this request's credential may not write the registry entry of session %s", legionagents.ErrInvalid, sessionID)
}

func writeLegionWriteError(w http.ResponseWriter, hold *privateHold, err error) {
	var conflict *legionagents.ConflictError
	if errors.As(err, &conflict) {
		if refusal := hold.agentRefusal(legionagents.Entry{Issue: conflict.Issue}); refusal != nil {
			held := heldLegionWrite(conflict.SessionID, refusal)
			var partial *legionagents.PartialWriteError
			if errors.As(err, &partial) {
				held = &legionagents.PartialWriteError{Written: partial.Written, Total: partial.Total, Err: held}
			}
			err = held
		}
	}
	if errors.Is(err, errPrivateProjectsUnknown) {
		privateProjectsUnknownRefusal().write(w)
		return
	}
	writeLegionAgentError(w, err)
}

func legionAgentSessionHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/legion/agents/sessions/")
		if sessionID == "" {
			writeJSONError(w, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		switch r.Method {
		case http.MethodGet:
			registry, ok := d.legionAgents.serving(w)
			if !ok {
				return
			}
			ctx, cancel := legionAgentReadContext(r)
			defer cancel()
			reading := d.privateProjects.holdOf(r)
			scope, hold := edgeScopeOf(r, nil), reading.own(sessionID)
			entry, err := registry.Entry(ctx, sessionID)
			if err == nil || errors.Is(err, legionagents.ErrMalformedRecord) {
				read := err
				if shown, confErr := scope.showsAgentConfirmed(ctx, d.sessions, entry); confErr != nil {
					err = confErr
				} else if !shown {
					err = legionagents.ErrNotFound
				} else if refusal := d.entryRefusal(hold, sessionID, entry); errors.Is(refusal, errHidden) {
					err = legionagents.ErrNotFound
				} else if refusal != nil {
					writePrivateHoldError(w, refusal)
					return
				}
				if errors.Is(err, legionagents.ErrNotFound) {
					warnMalformedEntryHidden(logger, sessionID, read)
				}
			}
			if errors.Is(err, legionagents.ErrNotFound) {
				if hold.blind() {
					privateProjectsUnknownRefusal().write(w)
					return
				}
				writeJSONError(w, http.StatusNotFound, "unknown legion agent "+sessionID)
				return
			}
			var agent legionagents.Agent
			if err == nil {
				agent, err = registry.WithReplacement(ctx, entry)
				err = scope.malformedConfirmed(ctx, d.sessions, entry.Issue, err)
			}
			if err == nil {
				agent, err = scope.replacementConfirmed(ctx, d.sessions, agent)
			}
			if err == nil && agent.ReplacedBy != nil && errors.Is(reading.agentRefusal(entry), errPrivateProjectsUnknown) {
				privateProjectsUnknownRefusal().write(w)
				return
			}
			if err == nil {
				agent, err = d.shownReplacement(ctx, registry, hold, agent)
			}
			var answering bool
			if err == nil {
				answering, err = legionProjectAnswers(ctx, registry, agent.LegionProject)
			}
			if err != nil {
				writeLegionReadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, answerLegionAgent(d.sessions, agent, answering))
		case http.MethodPut:
			project, refused := refuseRegistryWrite(w, r, logger)
			if refused {
				return
			}
			if err := legionagents.ValidateSessionID(sessionID); err != nil {
				writeLegionAgentError(w, err)
				return
			}
			var entry legionagents.Entry
			if !decodeAPIBody(w, r, &entry) {
				return
			}
			if entry.SessionID != sessionID {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("session_id %q is not the path's %q", entry.SessionID, sessionID), "session_id")
				return
			}
			if refuseOtherProject(w, project, entry.LegionProject) || refuseOtherProjectIssue(w, project, entry.Issue) {
				return
			}
			registry, ok := d.legionAgents.serving(w)
			if !ok {
				return
			}
			if d.refuseHeldEntries(w, r, registry, entry) {
				return
			}
			stored, err := registry.Put(r.Context(), entry, legionagents.WithGivesWay(d.givesWay))
			if err != nil {
				writeLegionWriteError(w, d.privateProjects.holdOf(r), err)
				return
			}
			writeJSON(w, http.StatusOK, stored)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

func legionAgentRoleHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		token := strings.TrimPrefix(r.URL.Path, "/v1/legion/agents/roles/")
		if token == "" {
			writeJSONError(w, http.StatusBadRequest, "role_token is required", "role_token")
			return
		}
		registry, ok := d.legionAgents.serving(w)
		if !ok {
			return
		}
		if err := legionagents.ValidateRoleToken(token); err != nil {
			writeLegionAgentError(w, err)
			return
		}
		project, issue := legionagents.RoleTokenParts(token)
		hidden, err := d.hidesLegionAgents(r, legionagents.Entry{Issue: issue, RoleToken: token})
		if err != nil {
			privateProjectsUnknownRefusal().write(w)
			return
		}
		if hidden {
			writeJSON(w, http.StatusOK, listenerwire.LegionRoleAgentList{LegionAgentList: noLegionAgents()})
			return
		}
		ctx, cancel := legionAgentReadContext(r)
		defer cancel()
		agents, err := registry.ByRoleToken(ctx, token)
		agents, err = edgeScopeOf(r, nil).agentsConfirmed(ctx, d.sessions, issue, agents, err)
		if err == nil {
			agents, err = d.shownAgents(d.privateProjects.holdOf(r), agents)
		}
		if err != nil {
			writeLegionReadError(w, err)
			return
		}
		answering, err := legionProjectAnswers(ctx, registry, project)
		if err != nil {
			writeLegionAgentError(w, err)
			return
		}
		list, err := answerLegionAgents(ctx, registry, d.sessions, agents, map[string]bool{project: answering})
		if err != nil {
			writeLegionAgentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, listenerwire.LegionRoleAgentList{LegionAgentList: list, Answering: answering})
	}
}

func legionAgentsHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			issue := r.URL.Query().Get("issue")
			if issue == "" {
				writeJSONError(w, http.StatusBadRequest, "issue is required", "issue")
				return
			}
			registry, ok := d.legionAgents.serving(w)
			if !ok {
				return
			}
			if err := legionagents.ValidateIssue(issue); err != nil {
				writeLegionAgentError(w, err)
				return
			}
			hidden, err := d.hidesLegionAgents(r, legionagents.Entry{Issue: issue})
			if err != nil {
				privateProjectsUnknownRefusal().write(w)
				return
			}
			if hidden {
				writeJSON(w, http.StatusOK, noLegionAgents())
				return
			}
			ctx, cancel := legionAgentReadContext(r)
			defer cancel()
			agents, err := registry.ByIssue(ctx, issue)
			agents, err = edgeScopeOf(r, nil).agentsConfirmed(ctx, d.sessions, issue, agents, err)
			if err == nil {
				agents, err = d.shownAgents(d.privateProjects.holdOf(r), agents)
			}
			if err != nil {
				writeLegionReadError(w, err)
				return
			}
			list, err := answerLegionAgents(ctx, registry, d.sessions, agents, map[string]bool{})
			if err != nil {
				writeLegionAgentError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, list)
		case http.MethodPut:
			project, refused := refuseRegistryWrite(w, r, logger)
			if refused {
				return
			}
			var body listenerwire.LegionAgentBatch
			if !decodeAPIBody(w, r, &body) {
				return
			}
			if body.Entries == nil {
				writeJSONError(w, http.StatusBadRequest, "entries is required", "entries")
				return
			}
			for _, entry := range body.Entries {
				if refuseOtherProject(w, project, entry.LegionProject) || refuseOtherProjectIssue(w, project, entry.Issue) {
					return
				}
			}
			registry, ok := d.legionAgents.serving(w)
			if !ok {
				return
			}
			if d.refuseHeldEntries(w, r, registry, body.Entries...) {
				return
			}
			stored, err := registry.PutAll(r.Context(), body.Entries, legionagents.WithGivesWay(d.givesWay))
			if err != nil {
				writeLegionWriteError(w, d.privateProjects.holdOf(r), err)
				return
			}
			writeJSON(w, http.StatusOK, listenerwire.LegionAgentBatch{Entries: stored})
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

func legionProjectHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writable, refused := refuseRegistryWrite(w, r, logger)
		if refused {
			return
		}
		project := strings.TrimPrefix(r.URL.Path, "/v1/legion/projects/")
		if project == "" {
			writeJSONError(w, http.StatusBadRequest, "legion_project is required", "legion_project")
			return
		}
		if refuseOtherProject(w, writable, project) {
			return
		}
		if err := legionagents.ValidateProject(project); err != nil {
			writeLegionAgentError(w, err)
			return
		}
		if refused, err := d.privateProjects.holdOf(r).refuses(strings.ToUpper(project)); err != nil {
			privateProjectsUnknownRefusal().write(w)
			return
		} else if refused {
			writeJSONError(w, http.StatusForbidden, fmt.Sprintf("project %s is private, and this request's credential does not name it", project))
			return
		}
		var body listenerwire.LegionProjectRequest
		if !decodeAPIBody(w, r, &body) {
			return
		}
		if body.Answering == nil {
			writeJSONError(w, http.StatusBadRequest, "answering is required", "answering")
			return
		}
		registry, ok := d.legionAgents.serving(w)
		if !ok {
			return
		}
		stored, err := registry.PutProject(r.Context(), project, legionagents.Project{Answering: *body.Answering, UpdatedAt: body.UpdatedAt})
		if err != nil {
			writeLegionAgentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, stored)
	}
}
