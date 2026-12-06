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

const lateStopAnswerWindow = time.Minute

func (s *server) createAgentInterrupt(w http.ResponseWriter, r *http.Request) {
	clock := s.clock()
	started := clock.Now()
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	sessionID, problem := agentStreamSessionID(r.PathValue("session_id"))
	// Require bare UUID text: uuid.Parse also accepts wrappers that are not subject tokens.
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
	if s.deps.AgentStream == nil {
		writeError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}

	ctx := outlivingTheClient(r)
	frame, err := s.waitForAgentStop(ctx, actor, sessionID, input.TurnID, started)
	elapsed := clock.Now().Sub(started)

	outcome, cause := "no_answer", ""
	var counts withdrawalCounts
	var recordError bool
	defer func() {
		logCtx := detachedFrom(ctx)
		s.detached.goDetached(func() {
			s.logAgentStop(logCtx, "dispatch: agent stop", actor, sessionID, input.TurnID, outcome, cause, elapsed, counts, recordError)
		})
	}()
	switch {
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		writeError(w, r, apicode.AgentNoAnswer, "no session is listening for the stop request")
		return
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		writeError(w, r, apicode.AgentNoAnswer, "the session did not answer the stop request in time. The turn may still stop.")
		return
	case err != nil:
		cause = "transport"
		writeError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request a stop")
		return
	}
	answer, valid := agentstream.ParseInterruptAnswer(frame)
	if !valid {
		cause = "unreadable"
		writeError(w, r, apicode.AgentNoAnswer, "the session returned an invalid stop answer")
		return
	}
	outcome = string(answer.Outcome)
	response := agentInterruptResponse{TurnID: input.TurnID, Outcome: answer.Outcome, Reason: answer.Reason}
	if answer.Outcome == agentstream.Stopped {
		write, cancelWrite := clock.WithTimeout(ctx, s.keyedRunLimit())
		defer cancelWrite()
		var withdrawn []string
		withdrawn, counts, err = s.recordWithdrawals(write, actor, sessionID, input.TurnID, answer.Withdrawn)
		if err != nil {
			recordError = true
			s.writeHandlerError(w, r, err)
			return
		}
		response.Withdrawn = &withdrawn
	}
	WriteJSON(w, http.StatusOK, response)
}

func (s *server) waitForAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, started time.Time) (agentstream.Frame, error) {
	clock := s.clock()
	deadline := clock.Now().Add(time.Duration(contracts.AgentStreamInterruptAnswerMS) * time.Millisecond)
	wait, cancelWait := clock.WithDeadline(ctx, deadline)
	defer cancelWait()

	detachedCtx := detachedFrom(ctx)
	// The cutoff limits collection. An accepted late write has its own limit.
	cutoff := deadline.Add(lateStopAnswerWindow)
	reply, cancelReply := clock.WithDeadline(detachedCtx, cutoff)
	type result struct {
		frame agentstream.Frame
		err   error
	}
	// NATS can block without a context. Only the coordinator that can write
	// withdrawals counts toward shutdown, and transport can finish after it exits.
	transport := make(chan result, 1)
	// An unbuffered handoff gives the HTTP handler ownership only if it is
	// still waiting. Otherwise the coordinator owns any withdrawal write.
	answers := make(chan result)
	s.detached.goDetached(func() {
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
			// Shutdown can now end collection without waiting for the transport.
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
		// A ready late answer can win the select against shutdown.
		if s.lifetime.Err() == nil {
			s.recordLateAgentStop(late, actor, sessionID, turnID, answer.frame, started, cutoff)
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

func (s *server) recordLateAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, frame agentstream.Frame, started, cutoff time.Time) {
	answer, valid := agentstream.ParseInterruptAnswer(frame)
	clock := s.clock()
	now := clock.Now()
	// A ready answer must not win over the grace cutoff, including when the
	// clock has reached the cutoff but the deadline context has not fired yet.
	if !valid || !now.Before(cutoff) {
		return
	}
	var counts withdrawalCounts
	var err error
	if answer.Outcome == agentstream.Stopped {
		// This is not the keyed handler's commit. It must not share the
		// handler's connection mark or try to change its already decided answer.
		write, cancelWrite := clock.WithTimeout(store.ForConcurrentWorker(store.WithoutBeforeCommit(ctx)), s.keyedRunLimit())
		_, counts, err = s.recordWithdrawals(write, actor, sessionID, turnID, answer.Withdrawn)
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
	// The listener client's call window bounds this lookup. Never log its response body.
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
	slog.LogAttrs(ctx, slog.LevelInfo, message, attrs...)
}

// recordWithdrawals marks withdrawn, for each message the session withdrew, the message's newest
// attempt that names the session, or that is queued and names no session while the message's
// target is a role the session holds. An attempt queued for a role with no holder names no session
// until a reply pins it, so the holder that withdraws such a message is the session it was handed
// to. An attempt that names another session is never marked. It reads the listener for the
// session's roles only when a withdrawn message targets a role and has a queued attempt that names
// no session. That read comes before the transaction opens, so no listener call waits inside it.
// With no listener, or when that read fails, only an attempt that names the session is marked; a
// failed read is logged unless the listener has no record of the session.
//
// It preserves the session's order for the response. The database takes locks independently of
// that order: issue owners first (as message corrections and retries do), then message rows by
// ID. The newest attempt is read in a new statement after those locks are held.
func (s *server) recordWithdrawals(ctx context.Context, actor model.Actor, sessionID, turnID string, ids []string) ([]string, withdrawalCounts, error) {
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

	roleTargets := []string{}
	if s.deps.Envoy != nil {
		pool, err := s.readyPool()
		if err != nil {
			return nil, withdrawalCounts{}, err
		}
		var roleQueued bool
		if err := pool.QueryRow(ctx, `
			select exists (
				select 1 from messages m join message_deliveries d on d.message_id = m.id
				where m.id = any($1::uuid[]) and m.target like 'role:%' and d.session_id = '' and d.state = 'queued'
			)
		`, valid).Scan(&roleQueued); err != nil {
			return nil, withdrawalCounts{}, fmt.Errorf("read withdrawn messages queued for a role: %w", err)
		}
		if roleQueued {
			session, err := s.deps.Envoy.Session(ctx, sessionID)
			switch {
			case err == nil:
				roleTargets = make([]string, len(session.Roles))
				for i, role := range session.Roles {
					roleTargets[i] = "role:" + role
				}
			case !errors.Is(err, envoy.ErrNotFound):
				slog.WarnContext(ctx, "dispatch: read the roles of a stopping session", "session_id", sessionID, "error", err)
			}
		}
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	defer tx.Rollback(ctx)
	ownerRows, err := tx.Query(ctx, `select distinct issue_key from messages where id = any($1::uuid[]) and issue_key is not null`, valid)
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
	// A session reply can hold its attempt and need KEY SHARE on the message through its FK.
	if _, err := tx.Exec(ctx, `select id from messages where id = any($1::uuid[]) order by id for no key update`, valid); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("lock withdrawn messages: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select m.id::text, m.issue_key, coalesce(m.target, ''), d.attempt, d.withdrawn_at is not null
		from unnest($1::uuid[]) with ordinality as wanted(id, position)
		join messages m on m.id = wanted.id
		cross join lateral (
			select attempt, withdrawn_at from message_deliveries
			where message_id = m.id and (session_id = $2 or (session_id = '' and state = 'queued' and m.target = any($3::text[])))
			order by attempt desc limit 1
		) d
		order by wanted.position
	`, valid, sessionID, roleTargets)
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
		// The answer names only skipped or already committed withdrawals.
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
