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
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// legionAgentRegistry is the Legion agent registry the /v1/legion/agents routes serve: its store
// once the legion_agents bucket opened, or the reason it did not. A listener that cannot open the
// bucket, its NATS grant lacking it being the usual cause, serves every other route and answers
// these 503 naming that reason, since no other route depends on the registry (Dispatch reads an
// issue's Legion agents from its own role-holder records). While it has no store it opens the
// bucket again in the background (retry), after a backoff and at once after every NATS connection
// event, so a JetStream timeout, a slow first create, or a grant applied by a configuration reload
// with no reconnect each serves once the open succeeds.
type legionAgentRegistry struct {
	logger *logging.Logger
	// openBucket opens the bucket on a connection, under the retry's context: legionagents.Open
	// with the listener's options. moveStore moves the store an open returned to a later
	// connection: legionagents.Store's Reopen.
	openBucket func(context.Context, *nats.Conn) (*legionagents.Store, error)
	moveStore  func(*legionagents.Store, context.Context, *nats.Conn) error
	// conn is the connection the next open uses, the latest a connection event brought.
	conn  atomic.Pointer[nats.Conn]
	state atomic.Pointer[legionAgentState]
	// failing is what the last open failed at, "open" or "move", or empty when it has not failed, so
	// each kind of failure logs once rather than at each retry. Only the open in progress reads or
	// writes it, and there is never more than one.
	failing string
	// reconnected wakes the retry at once after a connection event.
	reconnected chan struct{}
	// firstWait and maxWait bound the retry's backoff, which doubles from one to the other.
	firstWait, maxWait time.Duration
	// stop ends the retry, and retried is closed once it has returned.
	stop    context.CancelFunc
	retried chan struct{}
}

// legionAgentState is the store, or, while it is nil, why the routes answer 503.
type legionAgentState struct {
	store       *legionagents.Store
	unavailable string
}

// The backoff between the retries of an open that failed: 1 s, doubling to 1 min.
const (
	legionAgentRetryFirstWait = time.Second
	legionAgentRetryMaxWait   = time.Minute
)

// openLegionAgentRegistry opens the registry's bucket on conn. A bucket it cannot open logs one
// ERROR and leaves the registry unavailable rather than ending the start, and the open is retried
// in the background until it succeeds or close ends it.
func openLegionAgentRegistry(conn *nats.Conn, logger *logging.Logger, opts ...legionagents.Option) *legionAgentRegistry {
	return startLegionAgentRegistry(conn, logger, func(ctx context.Context, conn *nats.Conn) (*legionagents.Store, error) {
		return legionagents.Open(ctx, conn, opts...)
	}, (*legionagents.Store).Reopen, legionAgentRetryFirstWait, legionAgentRetryMaxWait)
}

// startLegionAgentRegistry opens the bucket on conn through openBucket, and, when that fails,
// starts the retry with a backoff doubling from firstWait to maxWait. Every open, the first
// included, runs under the retry's context, so close ends an open that waits on the cluster. A
// store moves to a later connection through moveStore.
func startLegionAgentRegistry(conn *nats.Conn, logger *logging.Logger, openBucket func(context.Context, *nats.Conn) (*legionagents.Store, error),
	moveStore func(*legionagents.Store, context.Context, *nats.Conn) error, firstWait, maxWait time.Duration,
) *legionAgentRegistry {
	ctx, stop := context.WithCancel(context.Background())
	r := &legionAgentRegistry{
		logger:      logger,
		openBucket:  openBucket,
		moveStore:   moveStore,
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

// open opens the bucket on the latest connection under ctx, and reports whether the registry has
// its store. A connection event that lands during the open moves the store to the new connection:
// the event's hook stores the connection before it reads the state, and open stores the state
// before it reads the connection, so one of the two sees the other's. A move open makes that fails
// leaves the registry without a store, and the retry opens the bucket again on the latest
// connection: that event's hook found no store to move and only woke the retry, so no later event
// is owed.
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
		if err := r.moveStore(store, context.Background(), latest); err != nil {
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

// retry opens the bucket again until it opens or ctx ends: after a backoff doubling from firstWait
// to maxWait, and at once, from firstWait again, after a connection event. It is the one open after
// the first, so no two opens run at once.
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

// close ends the retry, and an open under way with it, since every open runs under the retry's
// context. main adds it as a drain hook. It does not wait for that open to return: an open that
// ends after close only stores the registry's state.
func (r *legionAgentRegistry) close(context.Context) {
	if r.stop == nil {
		return
	}
	r.stop()
}

// reconnect is the registry's reconnect hook. A store it has moves to conn under ctx, the hook's
// run, failing the hook as any other store's move does; a registry without one wakes the retry to
// open the bucket on conn in the background, so an open that fails again holds up no other hook
// for its 10 s, and fails no hook run, which the bus would retry without end.
func (r *legionAgentRegistry) reconnect(ctx context.Context, conn *nats.Conn) error {
	r.conn.Store(conn)
	if store := r.state.Load().store; store != nil {
		return r.moveStore(store, ctx, conn)
	}
	select {
	case r.reconnected <- struct{}{}:
	default:
	}
	return nil
}

// serving is the store the routes read and write, or false once it has answered the 503 naming
// why there is none.
func (r *legionAgentRegistry) serving(w http.ResponseWriter) (*legionagents.Store, bool) {
	state := r.state.Load()
	if state.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, state.unavailable)
		return nil, false
	}
	return state.store, true
}

// store is the store the routes read and write, nil while the bucket is not open. It is what a
// caller that has no response to write asks: the Legion hand-off, which answers as it does
// without a registry (handOffToLegion).
func (r *legionAgentRegistry) store() *legionagents.Store { return r.state.Load().store }

// legionAgentBatchFailure is a batch write that failed after some entries may have been written
// (legionagents.PartialWriteError): written counts those, and every write is idempotent, so the
// caller sends the batch again once the failure is one to retry. Code is listenerwire.APIError's,
// listenerwire.CodeMalformedRecord for a stored entry that does not decode and absent otherwise.
type legionAgentBatchFailure struct {
	Code    string `json:"code,omitempty"`
	Error   string `json:"error"`
	Written int    `json:"written"`
}

// answerLegionAgent is one registry entry as a read answers it (listenerwire.LegionAgentAnswer):
// its live is the session's own registration state, as every reader of the session registry
// judges it (session.StateOf through SessionRegistry.Lookup, sessionIsLive), never membership of
// the session cache or of the registry, and its answering is its project's flag
// (legionProjectAnswers).
func answerLegionAgent(sessions *session.SessionRegistry, agent legionagents.Agent, answering bool) listenerwire.LegionAgentAnswer {
	_, state := sessions.Lookup(agent.SessionID)
	return listenerwire.LegionAgentAnswer{LegionAgent: agent, Live: sessionIsLive(state), Answering: answering}
}

// answerLegionAgents is a listing as a read answers it, reading each project's answering record
// once however many of the listing's entries it holds. projects holds the flags the read has
// already read, by project, and gains each one this reads.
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

// legionProjectAnswers reports whether project last stated that its daemon answers for its
// stopped agents: its answering record's flag, false when it holds none. It is the one rule of
// whether a project answers: each read answers an entry's answering by it, and the hand-off reads
// it before it hands a stopped agent's message to that project's daemon
// (legionHandoff.answeringAgent). Its error is a record the bucket did not answer or one that does
// not decode (legionagents.ErrMalformedRecord), which the read answers as it answers either of
// those on any other record (writeLegionAgentError).
func legionProjectAnswers(ctx context.Context, registry *legionagents.Store, project string) (bool, error) {
	record, found, err := registry.Project(ctx, project)
	return found && record.Answering, err
}

// legionAgentReadContext bounds a whole registry read, a session key and its role token's listing
// among them, to legionagents.ReadTimeout: every call the store makes on the bucket takes this
// context, a listing's watch included, so a read the bucket does not answer is a 503 inside the
// listener's 10 s HTTP write timeout rather than a dropped connection.
func legionAgentReadContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), legionagents.ReadTimeout)
}

// legionAgentErrorStatus is the status a registry failure answers: a session moved to another issue
// or role is a 409, an invalid name or entry a 400 naming the rule (and, in a batch, the entry's
// index), a batch past legionagents.MaxBatch a 413, a key NATS refuses as writeNATSError answers it
// (a 413 too large, a 400 otherwise), a record the bucket holds that does not decode
// (legionagents.ErrMalformedRecord) listenerwire.FaultStatus, since the bucket answered and will
// answer the same record again, and anything else a read or write the bucket did not answer, a 503
// to retry.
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

// writeLegionAgentError answers a registry call that failed with legionAgentErrorStatus's status. A
// 503 carries `Retry-After: 1` and says the registry did not answer; a record that does not decode
// (legionagents.ErrMalformedRecord, answered listenerwire.FaultStatus) carries no Retry-After,
// since asking again reads the same record, says the registry holds a record it cannot decode,
// which the error names, and carries the code listenerwire.CodeMalformedRecord, so a writer tells
// it from every other 500 and drops that one entry's write rather than send it again. The code is
// read off the error, not off the status, so no other failure that answers the same status carries
// it. A batch that failed after its checks (legionagents.PartialWriteError) answers how many
// entries it wrote whole as `written`, whatever its status.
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

// refuseRegistryWrite answers a write of the Legion agent registry with its refusal, if it has
// one, and reports whether it answered. The edge refuses every such write 403
// (edgeLegionWriteRefusal); elsewhere a caller whose credential names a session is refused 403
// (registryWriteBySession), which logs that refusal to logger. The edge's rule is read first, so
// a broker token at the edge gets the edge's answer. Each handler that writes the registry calls
// it before it reads the body, so a refused write writes nothing.
func refuseRegistryWrite(w http.ResponseWriter, r *http.Request, logger *logging.Logger) bool {
	if refusal := edgeLegionWriteRefusal(r); refusal != nil {
		refusal.write(w)
		return true
	}
	if refusal := registryWriteBySession(r, logger); refusal != "" {
		writeJSONError(w, http.StatusForbidden, refusal)
		return true
	}
	return false
}

// legionAgentSessionHandler serves /v1/legion/agents/sessions/<session_id>. GET answers the
// session's entry, its replacement within its role token, whether it is live and whether its
// project answers, or `404 {"error":"unknown legion agent <id>"}` when the bucket holds no entry
// for it, or when the read's scope does not show it: the edge's (edgeScope.showsAgentConfirmed), or
// on every other listener a broker token's private rule, which hides an agent of a private project
// the token does not name (privateHold.agentRefusal) and answers 503 private_projects_unknown while
// it cannot tell. PUT records the one entry its body holds, whose session_id must be the path's, and
// answers it as stored, unless it is refused as every registry write may be (refuseRegistryWrite).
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
				// At the edge an agent it does not show - one of another project's issue, or of a
				// session that is no session of its issue's project confirmed by its stored record -
				// is answered as one the registry does not hold (edgeScope.showsAgentConfirmed); a
				// confirmation read that did not answer is the bus-unavailable 503
				// writeLegionAgentError gives it.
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
			if refuseRegistryWrite(w, r, logger) {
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
			registry, ok := d.legionAgents.serving(w)
			if !ok {
				return
			}
			stored, err := registry.Put(r.Context(), entry)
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

// legionAgentRoleHandler serves GET /v1/legion/agents/roles/<role_token>: every session of the role
// token, newest first, the first being its current holder, `[]` when none, and the flag the role
// token's own project last stated in its answering record, entries or none
// (listenerwire.LegionRoleAgentList). The edge answers that flag only for a role whose issue is of
// one of its token's projects (edgeScope.showsIssue), the rule it shows the role's entries by, and
// false for any other. On every other listener a broker token reads no entry of a private project
// it does not name (privateHold.shownAgents), and no flag of a role whose issue is of one; while
// the listener cannot tell, the read is the 503 private_projects_unknown.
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

// legionAgentsHandler serves /v1/legion/agents. GET ?issue=<KEY> answers every session of the
// issue, by role in workflow order, then newest first, `[]` when none, each held to the read's
// scope: the edge's (edgeScope.agentsConfirmed), and on every other listener a broker token's
// private rule, which leaves out each entry of a private project the token does not name
// (privateHold.shownAgents) and answers 503 private_projects_unknown while it cannot tell. PUT
// records a batch,
// `{"entries":[…]}` of at most legionagents.MaxBatch entries in a body of at most apiBodyLimit
// bytes, all validated and checked before the first write, so one bad entry refuses the batch
// with nothing written. A batch that fails after that answers how many entries were written
// (writeLegionAgentError). A PUT is first refused as every registry write may be
// (refuseRegistryWrite).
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
			if refuseRegistryWrite(w, r, logger) {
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
			registry, ok := d.legionAgents.serving(w)
			if !ok {
				return
			}
			stored, err := registry.PutAll(r.Context(), body.Entries)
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

// legionProjectHandler serves PUT /v1/legion/projects/<legion_project>: the project's answering
// record, `{"answering":<bool>,"updated_at":"<RFC 3339 UTC>"}`, which the Legion daemon writes at
// boot and every minute while it answers for the project's stopped agents (legionagents.Project).
// It answers the record as stored. It is refused as every registry write may be
// (refuseRegistryWrite); a path that is not a Legion project token, a body without answering, or
// an updated_at that is not an RFC 3339 UTC time is a 400; and none writes anything.
func legionProjectHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if refuseRegistryWrite(w, r, logger) {
			return
		}
		project := strings.TrimPrefix(r.URL.Path, "/v1/legion/projects/")
		if project == "" {
			writeJSONError(w, http.StatusBadRequest, "legion_project is required", "legion_project")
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
