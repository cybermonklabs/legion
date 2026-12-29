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
	"github.com/jackc/pgx/v5/pgconn"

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

type interruptRecovery struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	Withdrawn []string  `json:"withdrawn"`
	PressedAt time.Time `json:"pressed_at"`
}

func agentInterruptReplay(s *server) keyedReplay {
	return replayKeptOrRecovered(s, s.replayAgentInterrupt)
}

func (s *server) replayAgentInterrupt(w http.ResponseWriter, r *http.Request, point interruptRecovery, _ []byte) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	partialWriteRecipients(r.Context())
	press := &pressTime{done: make(chan struct{}), at: point.PressedAt}
	close(press.done)
	ctx, cancel := s.clock().WithTimeout(outlivingTheClient(r), s.keyedRunLimit())
	defer cancel()
	withdrawn, _, err := s.recordWithdrawals(ctx, actor, point.SessionID, point.TurnID, point.Withdrawn, press)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, agentInterruptResponse{TurnID: point.TurnID, Outcome: agentstream.Stopped, Withdrawn: &withdrawn})
}

func (s *server) createAgentInterrupt(w http.ResponseWriter, r *http.Request) {
	clock := s.clock()
	started := clock.Now()
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	ctx := outlivingTheClient(r)
	sessionID, problem := agentStreamSessionID(r.PathValue("session_id"))
	if problem == "" && len(sessionID) != 36 {
		problem = "session_id must be a session uuid"
	}
	if problem != "" {
		writeError(w, r, apicode.SessionIDInput, problem)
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
		writeAgentInterruptNoAnswer(w, r, "no session is listening for the stop request", cause)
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
	if !valid {
		cause = "unreadable"
		writeAgentInterruptNoAnswer(w, r, "the session returned an invalid stop answer", cause)
		return
	}
	partialWriteRecipients(r.Context())
	outcome = string(answer.Outcome)
	response := agentInterruptResponse{TurnID: input.TurnID, Outcome: answer.Outcome, Reason: answer.Reason}
	if answer.Outcome == agentstream.Stopped {
		ids := validWithdrawalIDs(answer.Withdrawn)
		write, cancelWrite := clock.WithTimeout(ctx, s.keyedRunLimit())
		defer cancelWrite()
		if _, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim); keyed && len(ids) > 0 {
			pressedAt, err := press.wait(write)
			if err != nil {
				recordError = true
				s.writeHandlerError(w, r, err)
				return
			}
			args, _, err := requestKeyRecoveryArgs(ctx, interruptRecovery{
				SessionID: sessionID, TurnID: input.TurnID, Withdrawn: answer.Withdrawn, PressedAt: pressedAt,
			})
			if err == nil {
				var tag pgconn.CommandTag
				tag, err = s.deps.Store.Pool.Exec(write, requestKeyRecoveryUpdate, args...)
				if err == nil && tag.RowsAffected() != 1 {
					err = errRequestKeyTakenOver
				}
			}
			if err != nil {
				recordError = true
				s.writeHandlerError(w, r, err)
				return
			}
		}
		var withdrawn []string
		withdrawn, counts, err = s.recordWithdrawals(write, actor, sessionID, input.TurnID, ids, press)
		if err != nil {
			recordError = true
			s.writeHandlerError(w, r, err)
			return
		}
		counts.skipped += len(answer.Withdrawn) - len(ids)
		response.Withdrawn = &withdrawn
	}
	WriteJSON(w, http.StatusOK, response)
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
		ids := validWithdrawalIDs(answer.Withdrawn)
		_, counts, err = s.recordWithdrawals(write, actor, sessionID, turnID, ids, press)
		if err == nil {
			counts.skipped += len(answer.Withdrawn) - len(ids)
		}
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

func validWithdrawalIDs(ids []string) []string {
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
	return valid
}

func (s *server) recordWithdrawals(ctx context.Context, actor model.Actor, sessionID, turnID string, ids []string, press *pressTime) ([]string, withdrawalCounts, error) {
	withdrawn := make([]string, 0, len(ids))
	counts := withdrawalCounts{skipped: len(ids)}
	if len(ids) == 0 {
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
	ownerRows, err := tx.Query(ctx, `select distinct issue_key from messages where id = any($1::uuid[]) and issue_key is not null`, ids)
	if err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("read withdrawal owners: %w", err)
	}
	owners, err := pgx.CollectRows(ownerRows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		err := row.Scan(&event.IssueKey)
		return event, err
	})
	if err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("read withdrawal owners: %w", err)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("lock withdrawal owners: %w", err)
	}
	if err := lockWithdrawnMessages(ctx, tx, ids); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("lock withdrawn messages: %w", err)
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
	`, ids, sessionID, pressedAt)
	if err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("read attempts to stop session: %w", err)
	}
	var changes []model.Event
	var changeIDs []string
	var attempts []int32
	for rows.Next() {
		var message model.Message
		var target string
		var attempt int32
		var alreadyWithdrawn bool
		if err := rows.Scan(&message.ID, &message.IssueKey, &target, &attempt, &alreadyWithdrawn); err != nil {
			rows.Close()
			return nil, withdrawalCounts{}, fmt.Errorf("read attempt to stop session: %w", err)
		}
		withdrawn = append(withdrawn, message.ID)
		if !alreadyWithdrawn {
			changes = append(changes, messageEvent(message, "message.withdrawn", actor, model.MessageWithdrawnEventPayload{
				MessageID: message.ID, Attempt: int(attempt), SessionID: sessionID, Target: target, TurnID: turnID,
			}))
			changeIDs = append(changeIDs, message.ID)
			attempts = append(attempts, attempt)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("read attempts to stop session: %w", err)
	}
	if len(changes) == 0 {
		return withdrawn, counts, nil
	}
	updated, err := tx.Exec(ctx, `
		update message_deliveries d set withdrawn_at = now()
		from unnest($1::uuid[], $2::int[]) as wanted(id, attempt)
		where d.message_id = wanted.id and d.attempt = wanted.attempt and d.withdrawn_at is null
	`, changeIDs, attempts)
	if err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("record message withdrawals: %w", err)
	}
	if updated.RowsAffected() != int64(len(changes)) {
		return nil, withdrawalCounts{}, fmt.Errorf("recorded %d withdrawals of %d locked attempts", updated.RowsAffected(), len(changes))
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range changes {
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { changes[i] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("append message withdrawals: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("commit message withdrawals: %w", err)
	}
	s.publish(ctx, changes...)
	return withdrawn, withdrawalCounts{recorded: len(changes), skipped: len(ids) - len(changes)}, nil
}
