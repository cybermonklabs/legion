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
	// A session the caller does not see answers as a session id that does not exist: no session
	// listens for its stop request, and none is sent (hiddenDeliverySessions).
	hidden, err := hiddenDeliverySessions(r.Context(), maskStore{s.deps.Store}, []string{sessionID})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	ctx := outlivingTheClient(r)
	var frame agentstream.Frame
	if !hidden[sessionID] {
		frame, err = s.waitForAgentStop(ctx, actor, sessionID, input.TurnID, started)
	}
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
	case hidden[sessionID] || errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		if hidden[sessionID] {
			cause = "hidden_session"
		}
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

// recordWithdrawals records the session's withdrawal of each message ids names whose latest
// attempt to sessionID holds none yet, and answers each named message the caller reads that has
// an attempt to sessionID, in the session's order. The database takes locks independently of
// that order: issue owners first (as message corrections and retries do), then message rows by
// ID. The latest attempt is read in a new statement after those locks are held.
//
// The session is the authority on its own queue, so its withdrawal of a message the caller does
// not read is recorded too, as owner bookkeeping in the stop's own transaction (store.AsOwner,
// store.QueueAsOwner): the locks are taken as the owner, so they hold every named message that
// has an attempt to the session, and the issue of each; the latest attempts to the session of the
// named messages the caller does not read are read and marked as the owner; and the
// message.withdrawn of each of those is appended as the owner, in its own message's project, with
// the stop's actor naming no session, so it records no session of the caller's as one that acted
// in a project the caller does not see. A message the caller reads keeps the stop's whole actor.
// Those statements are keyed only by the ids the session named and the session the caller may
// stop: createAgentInterrupt answers a session the caller does not see before any of this runs
// (hiddenDeliverySessions). The answer is the caller's own read under row security (`read.ids`),
// so it names none of those messages and counts none of them, and the events policy judges every
// read of their receipts. The counts it returns, which only the log line reads, count them.
func (s *server) recordWithdrawals(ctx context.Context, actor model.Actor, sessionID, turnID string, ids []string) ([]string, withdrawalCounts, error) {
	counts := withdrawalCounts{skipped: len(ids)}
	if len(ids) == 0 {
		return []string{}, counts, nil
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
		return []string{}, counts, nil
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		ownerRows, err := tx.Query(ctx, `
			select distinct issue_key from messages
			where id = any($1::uuid[]) and issue_key is not null
				and exists (select 1 from message_deliveries d where d.message_id = messages.id and d.session_id = $2)
		`, valid, sessionID)
		if err != nil {
			return fmt.Errorf("read withdrawal owners: %w", err)
		}
		owners, err := pgx.CollectRows(ownerRows, func(row pgx.CollectableRow) (model.Event, error) {
			var event model.Event
			err := row.Scan(&event.IssueKey)
			return event, err
		})
		if err != nil {
			return fmt.Errorf("read withdrawal owners: %w", err)
		}
		if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("lock withdrawal owners: %w", err)
		}
		// A session reply can hold its attempt and need KEY SHARE on the message through its FK.
		if _, err := tx.Exec(ctx, `
			select id from messages
			where id = any($1::uuid[])
				and exists (select 1 from message_deliveries d where d.message_id = messages.id and d.session_id = $2)
			order by id for no key update
		`, valid, sessionID); err != nil {
			return fmt.Errorf("lock withdrawn messages: %w", err)
		}
		return nil
	}); err != nil {
		return nil, withdrawalCounts{}, err
	}
	read, err := readWithdrawalAttempts(ctx, tx, actor, sessionID, turnID, valid)
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	if err := markWithdrawalAttempts(ctx, tx, read); err != nil {
		return nil, withdrawalCounts{}, err
	}
	var unread withdrawalAttempts
	if len(read.ids) < len(valid) {
		answered := make(map[string]bool, len(read.ids))
		for _, id := range read.ids {
			answered[id] = true
		}
		rest := make([]string, 0, len(valid)-len(read.ids))
		for _, id := range valid {
			if !answered[id] {
				rest = append(rest, id)
			}
		}
		// The caller's act names no session on these withdrawals: a session an act names is
		// recorded as one that acted in the message's project (queueSessionProject where the
		// credential proved it, and access.FillSessionProjects wherever the fill cannot rule out a
		// proof), a project the caller does not see, which would keep a session of the caller's from
		// the caller's own browser and show it to that project's limited members.
		unreadActor := actor
		if actor.Act != nil {
			act := *actor.Act
			act.Session, act.SessionProven = "", false
			unreadActor.Act = &act
		}
		if err := store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
			var err error
			if unread, err = readWithdrawalAttempts(ctx, tx, unreadActor, sessionID, turnID, rest); err != nil {
				return err
			}
			return markWithdrawalAttempts(ctx, tx, unread)
		}); err != nil {
			return nil, withdrawalCounts{}, err
		}
	}
	recorded := len(read.events) + len(unread.events)
	if recorded == 0 {
		// The answer names only skipped or already committed withdrawals.
		return read.ids, counts, nil
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range read.events {
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { read.events[i] = written }); err != nil {
				return err
			}
		}
		var err error
		store.QueueAsOwner(batch, func(b *store.WriteBatch) {
			for i, event := range unread.events {
				if err = s.deps.Events.QueueAppend(b, event, func(written model.Event) { unread.events[i] = written }); err != nil {
					return
				}
			}
		})
		return err
	}); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("append message withdrawals: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, withdrawalCounts{}, fmt.Errorf("commit message withdrawals: %w", err)
	}
	s.publish(ctx, append(read.events, unread.events...)...)
	return read.ids, withdrawalCounts{recorded: recorded, skipped: len(ids) - recorded}, nil
}

// withdrawalAttempts is what readWithdrawalAttempts read: the id of each message whose latest
// attempt to the stopped session it found, in the session's order, and, for each of those whose
// attempt holds no withdrawal yet, its message.withdrawn, its id and that attempt.
type withdrawalAttempts struct {
	ids      []string
	events   []model.Event
	marked   []string
	attempts []int32
}

// readWithdrawalAttempts reads on tx, once the withdrawal's locks are held, the latest attempt to
// sessionID of each message of ids that tx reads, in ids' order, and builds the message.withdrawn
// of each one not withdrawn yet: actor's, in its message's own project.
func readWithdrawalAttempts(ctx context.Context, tx pgx.Tx, actor model.Actor, sessionID, turnID string, ids []string) (withdrawalAttempts, error) {
	read := withdrawalAttempts{ids: make([]string, 0, len(ids))}
	rows, err := tx.Query(ctx, `
		select m.id::text, m.issue_key, coalesce(m.target, ''), d.attempt, d.withdrawn_at is not null
		from unnest($1::uuid[]) with ordinality as wanted(id, position)
		join messages m on m.id = wanted.id
		cross join lateral (
			select attempt, withdrawn_at from message_deliveries
			where message_id = m.id and session_id = $2
			order by attempt desc limit 1
		) d
		order by wanted.position
	`, ids, sessionID)
	if err != nil {
		return withdrawalAttempts{}, fmt.Errorf("read attempts to stop session: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var message model.Message
		var target string
		var attempt int32
		var alreadyWithdrawn bool
		if err := rows.Scan(&message.ID, &message.IssueKey, &target, &attempt, &alreadyWithdrawn); err != nil {
			return withdrawalAttempts{}, fmt.Errorf("read attempt to stop session: %w", err)
		}
		read.ids = append(read.ids, message.ID)
		if !alreadyWithdrawn {
			read.events = append(read.events, messageEvent(message, "message.withdrawn", actor, model.MessageWithdrawnEventPayload{
				MessageID: message.ID, Attempt: int(attempt), SessionID: sessionID, Target: target, TurnID: turnID,
			}))
			read.marked = append(read.marked, message.ID)
			read.attempts = append(read.attempts, attempt)
		}
	}
	if err := rows.Err(); err != nil {
		return withdrawalAttempts{}, fmt.Errorf("read attempts to stop session: %w", err)
	}
	return read, nil
}

// markWithdrawalAttempts sets withdrawn_at on tx on each attempt read built a message.withdrawn
// for, the latest attempt to the stopped session of its message, which the withdrawal's locks
// hold.
func markWithdrawalAttempts(ctx context.Context, tx pgx.Tx, read withdrawalAttempts) error {
	if len(read.marked) == 0 {
		return nil
	}
	updated, err := tx.Exec(ctx, `
		update message_deliveries d set withdrawn_at = now()
		from unnest($1::uuid[], $2::int[]) as wanted(id, attempt)
		where d.message_id = wanted.id and d.attempt = wanted.attempt and d.withdrawn_at is null
	`, read.marked, read.attempts)
	if err != nil {
		return fmt.Errorf("record message withdrawals: %w", err)
	}
	if updated.RowsAffected() != int64(len(read.marked)) {
		return fmt.Errorf("recorded %d withdrawals of %d locked attempts", updated.RowsAffected(), len(read.marked))
	}
	return nil
}
