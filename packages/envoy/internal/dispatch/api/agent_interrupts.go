package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type agentInterruptInput struct {
	TurnID string `json:"turn_id" required:"true"`
}

type agentInterruptResponse struct {
	TurnID    string                  `json:"turn_id"`
	Outcome   agentstream.StopOutcome `json:"outcome" enum:"stopped,nothing_to_stop,cannot_stop"`
	Withdrawn *[]string               `json:"withdrawn,omitempty"`
	Reason    string                  `json:"reason,omitempty"`
}

type agentInterruptNoAnswerResponse struct {
	Code  string `json:"code" enum:"AGENT_NO_ANSWER"`
	Error string `json:"error"`
	Cause string `json:"cause,omitempty" enum:"no_responder,timeout,unreadable"`
}

const stopAnswerWait = time.Duration(contracts.AgentStreamInterruptAnswerMS) * time.Millisecond

const lateStopAnswerWindow = time.Duration(contracts.AgentStreamInterruptLateAnswerMS) * time.Millisecond

const stopPressTimeQuery = `select clock_timestamp()`

type pressTime struct {
	done chan struct{}
	at   time.Time
	err  error
}

func (s *server) readPressTime(ctx context.Context, deadline time.Time) *pressTime {
	press := &pressTime{done: make(chan struct{})}
	clock := s.clock()
	read, cancel := clock.WithDeadline(poolguard.ForConcurrentWorker(detachedFrom(ctx)), deadline)
	s.goReadWorker(func() {
		defer close(press.done)
		defer cancel()
		press.err = s.deps.Store.Pool.QueryRow(read, stopPressTimeQuery).Scan(&press.at)
	})
	return press
}

func (p *pressTime) wait(ctx context.Context) (time.Time, error) {
	select {
	case <-p.done:
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	}
	if p.err != nil {
		return time.Time{}, fmt.Errorf("read stop press time: %w", p.err)
	}
	return p.at, nil
}

func (s *server) createAgentInterrupt(w http.ResponseWriter, r *http.Request) {
	clock := s.clock()
	started := clock.Now()
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	ctx := outlivingTheClient(r)
	sessionID, problem := interruptSessionID(r.PathValue("session_id"))
	if problem != "" {
		writeError(w, r, apicode.SessionIDInput, problem)
		return
	}
	allowed, err := s.mayRelaySession(ctx, r, sessionID, s.requestViewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !allowed {
		writeAgentInterruptNoResponder(w, r)
		return
	}
	input := v2Body[agentInterruptInput](r)
	if !agentstream.ValidTurnID(input.TurnID) {
		writeError(w, r, apicode.InterruptInput, fmt.Sprintf("turn_id must contain 1 to %d characters", contracts.AgentStreamTurnIDChars))
		return
	}
	warnOfALoneCR(r, "turn_id", input.TurnID)
	if s.deps.AgentStream == nil {
		writeError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}

	deadline := clock.Now().Add(stopAnswerWait)
	press := s.readPressTime(ctx, deadline)
	frame, err := s.waitForAgentStop(ctx, actor, sessionID, input.TurnID, started, deadline, press)
	elapsed := clock.Now().Sub(started)

	outcome, cause := "no_answer", ""
	var counts withdrawalCounts
	var recordError bool
	defer func() {
		logCtx := detachedFrom(ctx)
		s.detached.Go(func() {
			s.logAgentStop(logCtx, "dispatch: agent stop", actor, sessionID, input.TurnID, outcome, cause, elapsed, counts, recordError)
		})
	}()
	switch {
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		writeAgentInterruptNoResponder(w, r)
		return
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		writeAgentInterruptNoAnswer(w, r, "the session did not answer the stop request in time. The turn may still stop.", cause)
		return
	case err != nil:
		cause = "transport"
		writeError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request a stop")
		return
	}
	answer, valid := agentstream.ParseInterruptAnswer(frame)
	var response agentInterruptResponse
	if valid {
		partialWriteRecipients(r.Context())
		outcome = string(answer.Outcome)
		response = agentInterruptResponse{TurnID: input.TurnID, Outcome: answer.Outcome, Reason: answer.Reason}
		if answer.Outcome == agentstream.Stopped {
			write, cancelWrite := clock.WithTimeout(ctx, s.keyedRunLimit())
			defer cancelWrite()
			var withdrawn []string
			withdrawn, counts, err = s.recordWithdrawals(write, actor, sessionID, input.TurnID, answer.Withdrawn, press)
			recordError = err != nil
			response.Withdrawn = &withdrawn
		}
	} else {
		cause = "unreadable"
	}
	allowed, checkErr := s.mayRelaySession(ctx, r, sessionID, func(ctx context.Context) (model.Viewer, error) {
		return s.resolveSocketViewer(ctx, s.requestReader(r))
	})
	if checkErr != nil {
		s.writeHandlerError(w, r, checkErr)
		return
	}
	if !allowed {
		outcome, cause = "no_answer", "no_responder"
		writeAgentInterruptNoResponder(w, r)
		return
	}
	if !valid {
		writeAgentInterruptNoAnswer(w, r, "the session returned an invalid stop answer", cause)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

func interruptSessionID(raw string) (sessionID, problem string) {
	sessionID, problem = agentStreamSessionID(raw)
	if problem == "" && len(sessionID) != 36 {
		problem = "session_id must be a session uuid"
	}
	return sessionID, problem
}

// mayRelaySession reports whether the caller may read what the session answers. While nothing is restricted it reads no
// access, so that a failed read cannot take the place of an answer that the session gave. A route asks again after its
// wait for the session, since a first restriction can come during it.
func (s *server) mayRelaySession(
	ctx context.Context, r *http.Request, sessionID string, viewerOf func(context.Context) (model.Viewer, error),
) (bool, error) {
	if s.nothingRestricted() {
		return true, nil
	}
	viewer, err := viewerOf(ctx)
	if err != nil {
		return false, err
	}
	return s.interruptSessionReadable(ctx, r, viewer, sessionID)
}

func (s *server) interruptSessionReadable(ctx context.Context, r *http.Request, viewer model.Viewer, sessionID string) (bool, error) {
	reader := s.requestReader(r)
	reader.Viewer = &viewer
	return s.socketReadsSession(socketReaderContext(ctx, reader), sessionID)
}

func isInterruptRoute(route apiRoute) bool {
	return route.Method == http.MethodPost && route.Pattern == versionPrefix(route.Version)+"/agents/{session_id}/interrupts"
}

func (s *server) keyedInterruptSession(held heldRequestKey) (string, bool) {
	if held.recovery != nil || held.sourceRelation != "" || held.sourceID != "" {
		return "", false
	}
	route, request, found := s.legacyKeyedRoute(held)
	if !found || !isInterruptRoute(route) {
		return "", false
	}
	sessionID, problem := interruptSessionID(request.PathValue("session_id"))
	return sessionID, problem == ""
}

func (s *server) authorizeStoredInterrupt(w http.ResponseWriter, r *http.Request, _ int, _ []byte) bool {
	sessionID, problem := interruptSessionID(r.PathValue("session_id"))
	if problem != "" {
		return true
	}
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if resolved {
		allowed, err := s.interruptSessionReadable(r.Context(), r, viewer, sessionID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if allowed {
			return true
		}
	}
	writeAgentInterruptNoResponder(w, r)
	return false
}

func writeAgentInterruptNoResponder(w http.ResponseWriter, r *http.Request) {
	writeAgentInterruptNoAnswer(w, r, "no session is listening for the stop request", "no_responder")
}

func writeAgentInterruptNoAnswer(w http.ResponseWriter, r *http.Request, message, cause string) {
	code, status := refusalPair(r, apicode.AgentNoAnswer)
	WriteJSON(w, status, agentInterruptNoAnswerResponse{Code: code, Error: message, Cause: cause})
}

func (s *server) waitForAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, started, deadline time.Time, press *pressTime) (agentstream.Frame, error) {
	clock := s.clock()
	wait, cancelWait := clock.WithDeadline(ctx, deadline)
	defer cancelWait()

	detachedCtx := detachedFrom(ctx)
	cutoff := deadline.Add(lateStopAnswerWindow)
	reply, cancelReply := clock.WithDeadline(detachedCtx, cutoff)
	type result struct {
		frame agentstream.Frame
		err   error
	}
	transport := make(chan result, 1)
	answers := make(chan result)
	s.detached.Go(func() {
		defer cancelReply()
		var answer result
		select {
		case answer = <-transport:
			if wait.Err() == nil && clock.Now().Before(deadline) {
				select {
				case answers <- answer:
					return
				case <-wait.Done():
				}
			}
		case <-wait.Done():
			select {
			case answer = <-transport:
			case <-reply.Done():
				return
			case <-s.lifetime.Done():
				return
			}
		}
		if answer.err != nil || reply.Err() != nil {
			return
		}

		late, cancelLate := context.WithCancel(detachedCtx)
		defer cancelLate()
		stopCancelLate := context.AfterFunc(s.lifetime, cancelLate)
		defer stopCancelLate()
		if s.lifetime.Err() == nil {
			s.recordLateAgentStop(late, actor, sessionID, turnID, answer.frame, press, started, cutoff)
		}
	})
	go func() {
		frame, err := s.deps.AgentStream.Interrupt(wait, reply, sessionID, turnID)
		transport <- result{frame, err}
	}()
	select {
	case answer := <-answers:
		return answer.frame, answer.err
	case <-wait.Done():
		return nil, wait.Err()
	}
}

func (s *server) recordLateAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, frame agentstream.Frame, press *pressTime, started, cutoff time.Time) {
	answer, valid := agentstream.ParseInterruptAnswer(frame)
	clock := s.clock()
	now := clock.Now()
	if !valid || !now.Before(cutoff) {
		return
	}
	var counts withdrawalCounts
	var err error
	if answer.Outcome == agentstream.Stopped {
		write, cancelWrite := clock.WithTimeout(poolguard.ForConcurrentWorker(store.WithoutBeforeCommit(ctx)), s.keyedRunLimit())
		_, counts, err = s.recordWithdrawals(write, actor, sessionID, turnID, answer.Withdrawn, press)
		cancelWrite()
	}
	s.logAgentStop(ctx, "dispatch: late agent stop answer", actor, sessionID, turnID, string(answer.Outcome), "", now.Sub(started), counts, err != nil)
}

type withdrawalCounts struct{ recorded, skipped int }

func (s *server) logAgentStop(ctx context.Context, message string, actor model.Actor, sessionID, turnID, outcome, cause string, elapsed time.Duration, counts withdrawalCounts, recordError bool) {
	callerKind, actingSession := "person", ""
	if actor.Act != nil {
		callerKind, actingSession = "agent", actor.Act.Session
	}
	plugin, version, pluginError := "", "", "listener not configured"
	if s.deps.Envoy != nil {
		var err error
		plugin, version, err = s.deps.Envoy.SessionPlugin(ctx, sessionID)
		switch {
		case err == nil:
			pluginError = ""
		case errors.Is(err, envoy.ErrNotFound):
			pluginError = "session not found"
		default:
			pluginError = "registry read failed"
		}
	}
	attrs := []slog.Attr{
		slog.String("session_id", sessionID), slog.String("caller_kind", callerKind),
		slog.String("person", actor.ID), slog.String("acting_session", actingSession),
		slog.String("session_plugin", plugin), slog.String("session_plugin_version", version),
		slog.String("turn_id", turnID), slog.String("outcome", outcome),
		slog.Int("withdrawn_recorded", counts.recorded), slog.Int("withdrawn_skipped", counts.skipped),
		slog.Int64("elapsed_ms", elapsed.Milliseconds()),
	}
	if cause != "" {
		attrs = append(attrs, slog.String("cause", cause))
	}
	if pluginError != "" {
		attrs = append(attrs, slog.String("session_plugin_error", pluginError))
	}
	if recordError {
		attrs = append(attrs, slog.Bool("record_error", true))
	}
	s.log().LogAttrs(ctx, slog.LevelInfo, message, attrs...)
}

func (s *server) recordWithdrawals(ctx context.Context, actor model.Actor, sessionID, turnID string, ids []string, press *pressTime) ([]string, withdrawalCounts, error) {
	withdrawn := make([]string, 0, len(ids))
	counts := withdrawalCounts{skipped: len(ids)}
	if len(ids) == 0 {
		return withdrawn, counts, nil
	}
	valid := make([]string, 0, len(ids))
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		if len(id) != 36 {
			continue
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		if _, duplicate := seen[parsed]; duplicate {
			continue
		}
		seen[parsed] = struct{}{}
		valid = append(valid, parsed.String())
	}
	if len(valid) == 0 {
		return withdrawn, counts, nil
	}

	pressedAt, err := press.wait(ctx)
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	defer tx.Rollback(ctx)
	visibleRows, err := tx.Query(ctx, `
		select m.id::text from messages m
		where m.id = any($1::uuid[]) and exists (
			select from message_deliveries d
			where d.message_id = m.id and d.session_id = $2 and d.created_at <= $3
		)
	`, valid, sessionID, pressedAt)
	if err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("read visible withdrawals: %w", err)
	}
	visibleIDs, err := pgx.CollectRows(visibleRows, pgx.RowTo[string])
	if err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("read visible withdrawals: %w", err)
	}
	visible := make(map[string]bool, len(visibleIDs))
	for _, id := range visibleIDs {
		visible[id] = true
	}
	var changes []model.Event
	var published []model.Event
	err = store.AsOwner(ctx, tx, store.OwnerRecordsWithdrawals, func(tx pgx.Tx) error {
		ownerRows, err := tx.Query(ctx, `
			select m.id::text, m.issue_key from messages m
			where m.id = any($1::uuid[]) and exists (
				select from message_deliveries d
				where d.message_id = m.id and d.session_id = $2 and d.created_at <= $3
			)
		`, valid, sessionID, pressedAt)
		if err != nil {
			return fmt.Errorf("read withdrawal owners: %w", err)
		}
		var owners []model.Event
		var matched []string
		for ownerRows.Next() {
			var id string
			var issueKey *string
			if err := ownerRows.Scan(&id, &issueKey); err != nil {
				ownerRows.Close()
				return fmt.Errorf("read withdrawal owners: %w", err)
			}
			matched = append(matched, id)
			if issueKey != nil {
				owners = append(owners, model.Event{IssueKey: issueKey})
			}
		}
		if err := ownerRows.Err(); err != nil {
			return fmt.Errorf("read withdrawal owners: %w", err)
		}
		if len(matched) == 0 {
			return nil
		}
		if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("lock withdrawal owners: %w", err)
		}
		if err := lockWithdrawnMessages(ctx, tx, matched); err != nil {
			return fmt.Errorf("lock withdrawn messages: %w", err)
		}
		rows, err := tx.Query(ctx, `
			select m.id::text, m.issue_key, coalesce(m.target, ''), d.attempt, d.withdrawn_at is not null
			from unnest($1::uuid[]) with ordinality as wanted(id, position)
			join messages m on m.id = wanted.id
			cross join lateral (
				select attempt, withdrawn_at from message_deliveries
				where message_id = m.id and session_id = $2
					and created_at <= $3
				order by attempt desc limit 1
			) d
			order by wanted.position
		`, valid, sessionID, pressedAt)
		if err != nil {
			return fmt.Errorf("read attempts to stop session: %w", err)
		}
		var changeIDs []string
		var attempts []int32
		for rows.Next() {
			var message model.Message
			var target string
			var attempt int32
			var alreadyWithdrawn bool
			if err := rows.Scan(&message.ID, &message.IssueKey, &target, &attempt, &alreadyWithdrawn); err != nil {
				rows.Close()
				return fmt.Errorf("read attempt to stop session: %w", err)
			}
			if visible[message.ID] {
				withdrawn = append(withdrawn, message.ID)
			}
			if !alreadyWithdrawn {
				by := actor
				if !visible[message.ID] {
					by.Act, by.Origin = nil, nil
				}
				changes = append(changes, messageEvent(message, "message.withdrawn", by, model.MessageWithdrawnEventPayload{
					MessageID: message.ID, Attempt: int(attempt), SessionID: sessionID, Target: target, TurnID: turnID,
				}))
				changeIDs = append(changeIDs, message.ID)
				attempts = append(attempts, attempt)
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read attempts to stop session: %w", err)
		}
		if len(changes) == 0 {
			return nil
		}
		updated, err := tx.Exec(ctx, `
			update message_deliveries d set withdrawn_at = now()
			from unnest($1::uuid[], $2::int[]) as wanted(id, attempt)
			where d.message_id = wanted.id and d.attempt = wanted.attempt and d.withdrawn_at is null
		`, changeIDs, attempts)
		if err != nil {
			return fmt.Errorf("record message withdrawals: %w", err)
		}
		if updated.RowsAffected() != int64(len(changes)) {
			return fmt.Errorf("recorded %d withdrawals of %d locked attempts", updated.RowsAffected(), len(changes))
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			for i, event := range changes {
				if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) {
					changes[i] = written
					if visible[changeIDs[i]] {
						published = append(published, written)
					}
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("append message withdrawals: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	if len(changes) == 0 {
		return withdrawn, counts, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("commit message withdrawals: %w", err)
	}
	s.publish(ctx, published...)
	return withdrawn, withdrawalCounts{recorded: len(changes), skipped: len(ids) - len(changes)}, nil
}
