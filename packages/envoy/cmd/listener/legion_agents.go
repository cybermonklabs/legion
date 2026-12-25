package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type legionAgentRegistry struct {
	logger             *logging.Logger
	openBucket         func(context.Context, *nats.Conn) (*legionagents.Store, error)
	conn               atomic.Pointer[nats.Conn]
	state              atomic.Pointer[legionAgentState]
	failing            string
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
	if r.open(ctx) {
		stop()
		close(r.retried)
		return r
	}
	go r.retry(ctx)
	return r
}

func (r *legionAgentRegistry) open(ctx context.Context) bool {
	conn := r.conn.Load()
	store, err := r.openBucket(ctx, conn)
	if err != nil {
		reason := fmt.Sprintf("envoy: the legion agent registry is unavailable: could not open the %s bucket (a missing grant is the usual cause): %v", bus.LegionAgentBucket, err)
		r.state.Store(&legionAgentState{unavailable: reason})
		if r.failing != "open" {
			r.failing = "open"
			r.logger.Error("legion agent registry unavailable: could not open the "+bus.LegionAgentBucket+" bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background",
				slog.String("bucket", bus.LegionAgentBucket), slog.String("error", err.Error()))
		}
		return false
	}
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
		if r.open(ctx) {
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

func guardLegionAffiliation(d *listenerDeps) legionagents.GuardAffiliationWrite {
	return func(ctx context.Context, sessionID, existingGeneration string, creating bool, write func(string) error) error {
		if d.registry == nil {
			return errDispatchReachUnread
		}
		if !creating {
			if existingGeneration != "" {
				pending, err := d.registry.PendingInterestScope(ctx, sessionID)
				if err != nil {
					return err
				}
				if pending.Kind == store.InterestScopeLegion && pending.Generation == existingGeneration {
					if err := settleProvedInterestScope(ctx, d, sessionID, pending, nil); err != nil {
						return err
					}
				}
			}
			return write(existingGeneration)
		}
		if err := recoverPendingInterestScope(ctx, d, sessionID, nil); err != nil {
			return err
		}
		generation, err := d.registry.BeginLegionInterestScope(ctx, sessionID, nil)
		if err != nil {
			return err
		}
		if generation == "" {
			return store.ErrInterestScopeChanged
		}
		if err := d.registry.ArmInterestScope(ctx, sessionID, generation, nil); err != nil {
			return errors.Join(err, d.registry.CancelInterestScope(ctx, sessionID, generation, nil))
		}
		writeErr := write(generation)
		pending := store.PendingInterestScope{
			Generation: generation, Kind: store.InterestScopeLegion, Phase: store.InterestScopeArmed,
		}
		proofErr := settleProvedInterestScope(ctx, d, sessionID, pending, nil)
		if proofErr == nil {
			return nil
		}
		if bus.IsCASConflict(writeErr) {
			return errors.Join(writeErr, d.registry.CancelInterestScope(ctx, sessionID, generation, nil))
		}
		return errors.Join(writeErr, proofErr)
	}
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
			agent, err := registry.Get(ctx, sessionID)
			if err == nil {
				var shown bool
				var confErr error
				if agent, shown, confErr = edgeScopeOf(r, nil).showsAgentConfirmed(ctx, d.sessions, agent); confErr != nil {
					err = confErr
				} else if !shown {
					err = legionagents.ErrNotFound
				} else if refusal := d.privateProjects.holdOf(r).agentRefusal(agent.LegionAgentEntry); errors.Is(refusal, errHiddenAgent) {
					err = legionagents.ErrNotFound
				} else if refusal != nil {
					privateProjectsUnknownRefusal().write(w)
					return
				}
			}
			if errors.Is(err, legionagents.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "unknown legion agent "+sessionID)
				return
			}
			var answering bool
			if err == nil {
				answering, err = legionProjectAnswers(ctx, registry, agent.LegionProject)
			}
			if err != nil {
				writeLegionAgentError(w, err)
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
			stored, err := registry.Put(r.Context(), entry, guardLegionAffiliation(d))
			if err != nil {
				writeLegionAgentError(w, err)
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
		ctx, cancel := legionAgentReadContext(r)
		defer cancel()
		agents, err := registry.ByRoleToken(ctx, token)
		if err != nil {
			writeLegionAgentError(w, err)
			return
		}
		scope, hold := edgeScopeOf(r, nil), d.privateProjects.holdOf(r)
		agents, err = scope.agentsConfirmed(ctx, d.sessions, agents)
		if err != nil {
			writeLegionAgentError(w, err)
			return
		}
		project, issue := legionagents.RoleTokenParts(token)
		issueRefusal := hold.agentRefusal(legionagents.Entry{Issue: issue, RoleToken: token})
		if agents, err = hold.shownAgents(agents); err != nil || (issueRefusal != nil && !errors.Is(issueRefusal, errHiddenAgent)) {
			privateProjectsUnknownRefusal().write(w)
			return
		}
		answering, projects := false, map[string]bool{}
		if scope.showsIssue(issue) && issueRefusal == nil {
			if answering, err = legionProjectAnswers(ctx, registry, project); err != nil {
				writeLegionAgentError(w, err)
				return
			}
			projects[project] = answering
		}
		list, err := answerLegionAgents(ctx, registry, d.sessions, agents, projects)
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
			ctx, cancel := legionAgentReadContext(r)
			defer cancel()
			agents, err := registry.ByIssue(ctx, issue)
			if err != nil {
				writeLegionAgentError(w, err)
				return
			}
			agents, err = edgeScopeOf(r, nil).agentsConfirmed(ctx, d.sessions, agents)
			if err != nil {
				writeLegionAgentError(w, err)
				return
			}
			if agents, err = d.privateProjects.holdOf(r).shownAgents(agents); err != nil {
				privateProjectsUnknownRefusal().write(w)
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
			stored, err := registry.PutAll(r.Context(), body.Entries, guardLegionAffiliation(d))
			if err != nil {
				writeLegionAgentError(w, err)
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
