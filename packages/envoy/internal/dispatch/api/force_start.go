package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type forceStartInput struct {
	Actor *model.Actor `json:"actor"`
}

type forceStartStartedInput struct {
	State      string       `json:"state" required:"true"`
	Generation *int64       `json:"generation,omitempty" minimum:"0"`
	Actor      *model.Actor `json:"actor"`
}

type forceStartRefusedInput struct {
	State      string       `json:"state" required:"true"`
	Generation *int64       `json:"generation,omitempty" minimum:"0"`
	Code       string       `json:"code" required:"true"`
	Message    string       `json:"message" required:"true"`
	Actor      *model.Actor `json:"actor"`
}

type forceStartDecisionInput struct {
	State      string
	Generation *int64
	Code       string
	Message    string
	Actor      *model.Actor
}

// This point belongs to request_keys, not a second idempotency store. Both writes
// bind it in the transaction that commits their event. Each route chooses its replay.
type forceStartRecoveryRequestID struct {
	RequestID string `json:"force_start_request_id"`
}

// forceStartIssue reads only routing and access facts, never admission policy.
// It takes the same resolved project visibility as the issue's existing reads.
func forceStartIssue(ctx context.Context, tx pgx.Tx, caller model.Actor, key string) (string, []string, error) {
	var project string
	var labels []string
	if err := tx.QueryRow(ctx, `select project_key, labels from issues where key = $1`, key).Scan(&project, &labels); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, errorf(apicode.IssueNotFound, "issue not found")
		}
		return "", nil, err
	}
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		return "", nil, err
	}
	if !slices.Contains(viewer.Sees, project) {
		return "", nil, errorf(apicode.IssueNotFound, "issue not found")
	}
	return project, labels, nil
}

func (s *server) createForceStart(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	actor, ok := credentialPerson(w, r, caller)
	if !ok {
		return
	}
	actor, ok = actSessionFromBody(w, r, actor, v2Body[forceStartInput](r).Actor)
	if !ok {
		return
	}
	kind, _ := s.credentialOf(r)
	credentialKind := "cookie"
	switch kind {
	case credentialPersonalToken:
		credentialKind = "personal_token"
	case credentialBrokerToken:
		credentialKind = "broker_token"
	}
	request, err := s.recordForceStart(outlivingTheClient(r), r.PathValue("key"), caller, actor, credentialKind)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerForceStart(w, r, request.RequestID)
}

func (s *server) recordForceStart(ctx context.Context, key string, caller, actor model.Actor, credentialKind string) (model.ForceStartRequest, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.ForceStartRequest{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		return model.ForceStartRequest{}, err
	}
	project, labels, err := forceStartIssue(ctx, tx, caller, key)
	if err != nil {
		return model.ForceStartRequest{}, err
	}
	if _, err := legion.GetSettings(ctx, tx, project); err != nil {
		if errors.Is(err, legion.ErrNoSettings) {
			return model.ForceStartRequest{}, errorf(apicode.LegionNotConfigured,
				"this issue's project has no Legion daemon; configure its daemon before requesting Force start")
		}
		return model.ForceStartRequest{}, err
	}
	now := s.clock().Now().UTC()
	request := model.ForceStartRequest{
		RequestID: uuid.NewString(), Project: project, Issue: key, Labels: labels,
		Actor: actor.Recorded(), CredentialKind: credentialKind, Scopes: slices.Clone(caller.Credential.Scopes),
		CreatedAt: now, Deadline: now.Add(contracts.ForceStartRequestWindow),
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(key).event(model.ForceStartRequested, request.Actor, request))
	if err != nil {
		return model.ForceStartRequest{}, err
	}
	// Append owns sequence allocation. Its returned sequence is authoritative even
	// if other events preceded this one in the same transaction.
	request.LastSeq = event.Seq
	actorJSON, err := json.Marshal(request.Actor)
	if err != nil {
		return model.ForceStartRequest{}, err
	}
	if _, err := tx.Exec(ctx, `
		insert into force_start_requests (request_id, project_key, issue_key, event_seq, labels,
			actor, credential_kind, scopes, created_at, deadline)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, request.RequestID, project, key, event.Seq, labels, actorJSON, credentialKind, request.Scopes, now, request.Deadline); err != nil {
		return model.ForceStartRequest{}, fmt.Errorf("record authorized Force start request: %w", err)
	}
	if err := bindRequestKeyRecovery(ctx, tx, forceStartRecoveryRequestID{RequestID: request.RequestID}); err != nil {
		return model.ForceStartRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.ForceStartRequest{}, err
	}
	s.publish(ctx, event)
	return request, nil
}

func errForceStartRequestNotFound() error {
	return errorf(apicode.ForceStartRequestNotFound, "Force start request not found for this issue")
}

func readForceStart(ctx context.Context, q queryer, key, id string) (model.ForceStartRequestState, error) {
	var state model.ForceStartRequestState
	var actorJSON []byte
	var decisionState *string
	var generation *int64
	var code, message *string
	request := &state.Request
	err := q.QueryRow(ctx, `
		select r.request_id::text, r.project_key, r.issue_key, r.event_seq, r.labels, r.actor,
			r.credential_kind, r.scopes, r.created_at, r.deadline,
			d.state, d.generation, d.code, d.message
		from force_start_requests r left join force_start_decisions d using (request_id)
		where r.request_id = $1 and r.issue_key = $2
	`, id, key).Scan(&request.RequestID, &request.Project, &request.Issue, &request.LastSeq,
		&request.Labels, &actorJSON, &request.CredentialKind, &request.Scopes, &request.CreatedAt, &request.Deadline,
		&decisionState, &generation, &code, &message)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, errForceStartRequestNotFound()
	}
	if err != nil {
		return state, fmt.Errorf("read Force start request: %w", err)
	}
	if err := json.Unmarshal(actorJSON, &request.Actor); err != nil {
		return state, fmt.Errorf("read Force start attribution: %w", err)
	}
	if decisionState != nil {
		state.Result = &model.ForceStartResult{RequestID: request.RequestID, Issue: key,
			State: *decisionState, Generation: generation, Code: *code, Message: *message}
	}
	return state, nil
}

func (s *server) forceStartForRequest(r *http.Request, id string) (model.ForceStartRequestState, error) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		return model.ForceStartRequestState{}, err
	}
	// A malformed opaque id is absent, never a PostgreSQL input error.
	if _, err := uuid.Parse(id); err != nil {
		return model.ForceStartRequestState{}, errForceStartRequestNotFound()
	}
	pool, err := s.readyPool()
	if err != nil {
		return model.ForceStartRequestState{}, err
	}
	tx, err := pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return model.ForceStartRequestState{}, err
	}
	defer tx.Rollback(r.Context())
	if _, _, err := forceStartIssue(r.Context(), tx, caller, r.PathValue("key")); err != nil {
		return model.ForceStartRequestState{}, err
	}
	return readForceStart(r.Context(), tx, r.PathValue("key"), id)
}

func (s *server) getForceStart(w http.ResponseWriter, r *http.Request) {
	state, err := s.forceStartForRequest(r, r.PathValue("request_id"))
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

// answerForceStart subscribes before its final read. The relay is sourced from
// PostgreSQL notifications, not this process's broker. Every wake causes a durable
// read. A lost relay is resubscribed and never interpreted as a daemon decision.
func (s *server) answerForceStart(w http.ResponseWriter, r *http.Request, id string) {
	state, err := s.forceStartForRequest(r, id)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if state.Result != nil {
		WriteJSON(w, http.StatusCreated, state.Result)
		return
	}
	wait, stop := s.clock().WithTimeout(r.Context(), max(0, state.Request.Deadline.Sub(s.clock().Now())))
	defer stop()
	for wait.Err() == nil {
		feed, err := s.eventRelay.subscribe(wait, liveEventsBuffer)
		if err != nil {
			break
		}
		result, err := s.waitForceStart(wait, r, id, feed)
		feed.cancel()
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if result != nil {
			WriteJSON(w, http.StatusCreated, result)
			return
		}
	}
	// The deadline bounds waiting, not an existing daemon decision. Read once more
	// to cover a commit whose notification raced the deadline or a relay failure.
	if errors.Is(r.Context().Err(), context.Canceled) {
		return // A disconnected caller receives no terminal outcome.
	}
	if r.Context().Err() == nil {
		state, err = s.forceStartForRequest(r, id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if state.Result != nil {
			WriteJSON(w, http.StatusCreated, state.Result)
			return
		}
	}
	WriteJSON(w, http.StatusCreated, model.ForceStartResponse{
		RequestID: id, Issue: state.Request.Issue, State: "pending",
	})
}

func (s *server) waitForceStart(ctx context.Context, r *http.Request, id string, feed relaySubscription) (*model.ForceStartResult, error) {
read:
	for {
		state, err := s.forceStartForRequest(r.WithContext(ctx), id)
		if ctx.Err() != nil {
			return nil, nil
		}
		if err != nil || state.Result != nil {
			return state.Result, err
		}
		for {
			select {
			case <-ctx.Done():
				return nil, nil
			case <-feed.ended:
				return nil, nil
			case wake, open := <-feed.events:
				if !open {
					return nil, nil
				}
				if wake.Event.Type == model.ForceStartDecided && wake.Event.IssueKey != nil && *wake.Event.IssueKey == r.PathValue("key") {
					continue read
				}
			}
		}
	}
}

func (s *server) replayForceStart(w http.ResponseWriter, r *http.Request, point forceStartRecoveryRequestID, _ []byte) {
	s.answerForceStart(w, r, point.RequestID)
}

// replayForceStartDecision answers a repeat of the daemon's keyed decision with its stored result,
// read as the first publication wrote it rather than through person visibility. Only a keyed
// request reaches it, through the keyed layer, and gateForceStartPublisher has held every keyed
// request to the issue's project's own daemon before that layer read its key.
func (s *server) replayForceStartDecision(w http.ResponseWriter, r *http.Request, point forceStartRecoveryRequestID, _ []byte) {
	if _, err := uuid.Parse(point.RequestID); err != nil {
		s.writeHandlerError(w, r, errForceStartRequestNotFound())
		return
	}
	state, err := readForceStart(r.Context(), s.deps.Store.Pool, r.PathValue("key"), point.RequestID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state.Result)
}

// forceStartPublisher is the writer of a Force start decision PUT and the decision its body
// carries, once that writer is held to the route's one rule: the broker-proven Legion daemon of the
// issue's own project (ownProjectDaemon). It answers the refusal itself, and false, for a caller
// that does not resolve or names a session it may not act as; for an issue no one has, or one of a
// private project, 404 ISSUE_NOT_FOUND, so a writer it refuses cannot tell the two apart; and for
// any other writer, 403 ROLE_HOLDER_FORBIDDEN. It is the one check of the rule ahead of the write's
// transaction: gateForceStartPublisher makes it for a keyed request before the keyed layer reads
// the key, and putForceStartDecision for every request, an unkeyed one among them.
// storeForceStartDecision holds the writer to ownProjectDaemon again under the issue's owner lock,
// against the project the request recorded.
func (s *server) forceStartPublisher(w http.ResponseWriter, r *http.Request) (issueWriter, forceStartDecisionInput, bool) {
	var input forceStartDecisionInput
	switch body := v2BodyArm(r).(type) {
	case forceStartStartedInput:
		input = forceStartDecisionInput{State: body.State, Generation: body.Generation, Actor: body.Actor}
	case forceStartRefusedInput:
		input = forceStartDecisionInput{State: body.State, Generation: body.Generation,
			Code: body.Code, Message: body.Message, Actor: body.Actor}
	default:
		s.writeHandlerError(w, r, fmt.Errorf("Force start state body was decoded as %T", body))
		return issueWriter{}, input, false
	}
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return issueWriter{}, input, false
	}
	project, private, err := issueProject(r.Context(), s.deps.Store.Pool, r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return issueWriter{}, input, false
	}
	if project != "" && ownProjectDaemon(writer, project) {
		return writer, input, true
	}
	if project == "" || private {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return issueWriter{}, input, false
	}
	writeError(w, r, apicode.RoleHolderForbidden,
		"only this project's Legion daemon may publish a Force start decision, using its own broker credential holding legion-status")
	return issueWriter{}, input, false
}

// gateForceStartPublisher holds a keyed Force start decision PUT (apiRoute.ForceStartPublisher) to
// its one writer (forceStartPublisher) before the keyed layer looks its key up, claims it or
// replays what it holds. A key belongs to its caller's owner or service, not its session
// (requestKeyLogin), and the daemon publishes under the fixed key legion-force-start:<request id>
// (packages/daemon/internal/dispatch/force_start.go). Without this gate another session of the
// daemon's owner that sent the PUT first would have its 403 kept under that key for 24 hours, and
// the daemon's own publication would be answered that 403, or 422 KEY_REUSED for another body.
//
// register wraps it just outside the keyed layer, after the decoder has read the body within its
// bound, so it reads the body's actor as the handler reads it. A request with no key, or with a
// malformed one, is not judged here: the first does no keyed lookup and the handler holds it to
// the same check, and the second is the keyed layer's 400 KEY_INVALID before any key is read. The
// daemon's own repeat passes, so the keyed layer answers it from its key as it answers every
// repeat (replayForceStartDecision).
func (s *server) gateForceStartPublisher(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if !route.ForceStartPublisher {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, keyed, err := requestKeyHeader(r); !keyed || err != nil {
			next(w, r)
			return
		}
		if _, _, held := s.forceStartPublisher(w, r); held {
			next(w, r)
		}
	}
}

func (s *server) putForceStartDecision(w http.ResponseWriter, r *http.Request) {
	writer, input, held := s.forceStartPublisher(w, r)
	if !held {
		return
	}
	if (input.State != "started" && input.State != "refused") ||
		(input.Generation != nil && *input.Generation < 0) ||
		(input.State == "refused" && (strings.TrimSpace(input.Code) == "" || strings.TrimSpace(input.Message) == "")) {
		writeError(w, r, apicode.ForceStartDecisionInput,
			"state must be started or refused; refused requires a prerequisite code and message")
		return
	}
	id := r.PathValue("request_id")
	if _, err := uuid.Parse(id); err != nil {
		s.writeHandlerError(w, r, errForceStartRequestNotFound())
		return
	}
	result, err := s.storeForceStartDecision(r.Context(), r.PathValue("key"), id, writer, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, result)
}

func (s *server) storeForceStartDecision(ctx context.Context, key, id string, writer issueWriter, input forceStartDecisionInput) (*model.ForceStartResult, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		return nil, err
	}
	state, err := readForceStart(ctx, tx, key, id)
	if err != nil {
		return nil, err
	}
	if !ownProjectDaemon(writer, state.Request.Project) {
		return nil, errorf(apicode.RoleHolderForbidden, "only this project's proven daemon may publish its decision")
	}
	result := model.ForceStartResult{RequestID: state.Request.RequestID, Issue: key, State: input.State,
		Generation: input.Generation, Code: input.Code, Message: input.Message}
	if state.Result != nil {
		before := state.Result
		sameGeneration := (before.Generation == nil && result.Generation == nil) ||
			(before.Generation != nil && result.Generation != nil && *before.Generation == *result.Generation)
		if before.State != result.State || !sameGeneration || before.Code != result.Code || before.Message != result.Message {
			return nil, errorf(apicode.ForceStartDecisionConflict, "this request already has a different daemon decision")
		}
		if err := bindRequestKeyRecovery(ctx, tx, forceStartRecoveryRequestID{RequestID: id}); err != nil {
			return nil, err
		}
		return before, tx.Commit(ctx)
	}
	// Publication may be delayed beyond the request deadline or a later generation.
	// Dispatch stores the daemon's committed decision, never rejudges its admission.
	event, err := s.appendEvent(ctx, tx, issueOwner(key).event(model.ForceStartDecided, writer.actor, result))
	if err != nil {
		return nil, err
	}
	publishedBy, err := json.Marshal(writer.actor)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		insert into force_start_decisions (request_id, state, generation, code, message, event_seq, published_by)
		values ($1, $2, $3, $4, $5, $6, $7)
	`, id, result.State, result.Generation, result.Code, result.Message, event.Seq, publishedBy); err != nil {
		return nil, fmt.Errorf("store Force start decision: %w", err)
	}
	if err := bindRequestKeyRecovery(ctx, tx, forceStartRecoveryRequestID{RequestID: id}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.publish(ctx, event)
	return &result, nil
}

func (s *server) getForceStartGrants(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[pageQuery](r)
	rows, total, err := s.deps.Store.ForceStartGrants(r.Context(), query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	grants := make([]model.ForceStartGrant, len(rows))
	for index, row := range rows {
		grants[index] = model.ForceStartGrant{GrantedBy: row.GrantedBy, GrantedAt: row.GrantedAt}
		if row.Person != "" {
			grants[index].Holder.Person = row.Person
		} else {
			grants[index].Holder.Token = &model.ForceStartGrantToken{Owner: row.TokenOwner, ID: row.TokenID}
		}
	}
	WriteJSON(w, http.StatusOK, page[model.ForceStartGrant]{Items: grants, Total: total, Limit: query.Limit, Offset: query.Offset})
}
