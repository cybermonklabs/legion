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

// stopAnswerWait is how long a Stop waits for the session's answer: its answer deadline is this
// long after the request passes its checks.
const stopAnswerWait = time.Duration(contracts.AgentStreamInterruptAnswerMS) * time.Millisecond

const lateStopAnswerWindow = time.Duration(contracts.AgentStreamInterruptLateAnswerMS) * time.Millisecond

// stopPressTimeQuery reads the moment a person pressed Stop from the database's clock.
const stopPressTimeQuery = `select clock_timestamp()`

// pressTime is the moment a person pressed Stop. Delivery attempts are stamped by the database,
// not this host's clock, so the press is read from the database too. The read runs beside the Stop
// (readPressTime): the route adds no database wait to the Stop's path, so a slow or failed
// press-time read never holds the Stop back from the session; a keyed Stop, which is every Stop the
// live view sends, still waits for its key's claim before this route runs. Only a withdrawal waits
// for the press time. The press time is the database's clock when it runs the read, which a
// healthy database does within milliseconds of the Stop; a slow one can run it after the session
// got the Stop, and an attempt made in that gap then counts as the attempt at the press.
type pressTime struct {
	done chan struct{}
	at   time.Time
	err  error
}

// readPressTime starts the read of the press time and returns without waiting for it. The read
// ends by deadline, the Stop's answer deadline, so a late answer finds it ended. It is detached
// from the request (detachedFrom): a keyed Stop whose handler returns early does not cut the read
// mid-query and lose its pool connection. It runs on a hold mark of its own
// (poolguard.ForConcurrentWorker): the request's own mark can hold a connection while it runs, once
// the handler has answered and the keyed write records that answer.
func (s *server) readPressTime(ctx context.Context, deadline time.Time) *pressTime {
	press := &pressTime{done: make(chan struct{})}
	clock := s.clock()
	read, cancel := clock.WithDeadline(poolguard.ForConcurrentWorker(detachedFrom(ctx)), deadline)
	// A read worker, not detached work that shutdown waits out: it only reads, and it ends by
	// deadline.
	s.goReadWorker(func() {
		defer close(press.done)
		defer cancel()
		press.err = s.deps.Store.Pool.QueryRow(read, stopPressTimeQuery).Scan(&press.at)
	})
	return press
}

// wait returns the press time once its read has ended, or ctx's error if ctx ends first.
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
	// The stop reaches the session through the agent stream, a frame with no event, and a write's
	// recipients are read from its events alone (recordWithdrawals appends one only for a message
	// the session withdrew), so the answer cannot name who the write reaches.
	partialWriteRecipients(r.Context())
	outcome = string(answer.Outcome)
	response := agentInterruptResponse{TurnID: input.TurnID, Outcome: answer.Outcome, Reason: answer.Reason}
	if answer.Outcome == agentstream.Stopped {
		write, cancelWrite := clock.WithTimeout(ctx, s.keyedRunLimit())
		defer cancelWrite()
		var withdrawn []string
		withdrawn, counts, err = s.recordWithdrawals(write, actor, sessionID, input.TurnID, answer.Withdrawn, press)
		if err != nil {
			recordError = true
			s.writeHandlerError(w, r, err)
			return
		}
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

// recordLateAgentStop accepts only a valid reply received before cutoff while the server is
// serving. Its separate INFO line uses logAgentStop's correlation fields and withdrawal counts;
// elapsed_ms ends at acceptance of the reply, before any withdrawal write or registry lookup.
func (s *server) recordLateAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, frame agentstream.Frame, press *pressTime, started, cutoff time.Time) {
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
		write, cancelWrite := clock.WithTimeout(poolguard.ForConcurrentWorker(store.WithoutBeforeCommit(ctx)), s.keyedRunLimit())
		_, counts, err = s.recordWithdrawals(write, actor, sessionID, turnID, answer.Withdrawn, press)
		cancelWrite()
	}
	s.logAgentStop(ctx, "dispatch: late agent stop answer", actor, sessionID, turnID, string(answer.Outcome), "", now.Sub(started), counts, err != nil)
}

type withdrawalCounts struct{ recorded, skipped int }

// logAgentStop writes one INFO "dispatch: agent stop" line for each call to the live stream
// relay, or "dispatch: late agent stop answer" for recordLateAgentStop. The ordinary call runs
// after the relay result and any withdrawal write, in detached work that the HTTP response does
// not wait for. elapsed ends when the relay answers or the HTTP wait ends, before database writes
// and this listener-registry lookup.
//
// Both lines name the target session, caller kind, person, acting session, registered plugin
// and version, turn, outcome and withdrawn_recorded/withdrawn_skipped counts. A failed relay
// answer adds cause; registry and withdrawal-write failures add session_plugin_error and
// record_error respectively. Neither failure changes the relay answer.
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
	s.log().LogAttrs(ctx, slog.LevelInfo, message, attrs...)
}

// recordWithdrawals preserves the session's order for the response. The database takes locks
// independently of that order: issue owners first (as message corrections and retries do), then
// message rows by ID. The latest attempt at the press is read after those locks are held. It waits
// for the press time only once the answer names a message it could withdraw, and a press-time read
// that failed or ran out its deadline fails the record.
//
// It runs after the stop request went out and its answer came back, so a busy legacy owner row its
// owner call meets beside an earlier build (store.HoldRowsBusy) is retried here, from the hold to
// the commit, once the row is free (store.RetryHeld), and never by a replay of the whole request
// (replayHeldBusy), which would send the stop request again. ctx bounds the waits as it bounds the
// record.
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
	pool, err := s.readyPool()
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	held, err := store.RetryHeld(ctx, pool, func() (heldWithdrawals, error) {
		return s.recordWithdrawalsHeld(ctx, actor, sessionID, turnID, valid, pressedAt)
	})
	if err != nil {
		return nil, withdrawalCounts{}, err
	}
	return held.withdrawn, withdrawalCounts{recorded: held.recorded, skipped: len(ids) - held.recorded}, nil
}

// heldWithdrawals is what one attempt of recordWithdrawals answered: the messages of the answer it
// found an attempt of at the press, in the answer's order, and how many it recorded withdrawn.
type heldWithdrawals struct {
	withdrawn []string
	recorded  int
}

// recordWithdrawalsHeld is one attempt of recordWithdrawals for the valid ids of the answer, from
// its hold to its commit, in a transaction of its own.
func (s *server) recordWithdrawalsHeld(ctx context.Context, actor model.Actor, sessionID, turnID string, valid []string, pressedAt time.Time) (heldWithdrawals, error) {
	withdrawn := make([]string, 0, len(valid))
	// The issues of the messages own them for good, so they are read on the pool and held before
	// the transaction begins, the owners its first lock takes (lockWithdrawalOwners); a message
	// written between that read and the transaction's is an owner the hold misses, and the hold is
	// read and taken again (beginHoldingAndLock).
	tx, err := s.beginHoldingAndLock(ctx,
		func(ctx context.Context) []store.HoldStep {
			return []store.HoldStep{s.withdrawalOwnersHold(ctx, valid)}
		},
		func(ctx context.Context, tx pgx.Tx) error { return s.lockWithdrawalOwners(ctx, tx, valid) })
	if err != nil {
		return heldWithdrawals{}, err
	}
	defer tx.Rollback(ctx)
	// A session reply can hold its attempt and need KEY SHARE on the message through its FK.
	if _, err := tx.Exec(ctx, `select id from messages where id = any($1::uuid[]) order by id for no key update`, valid); err != nil {
		return heldWithdrawals{}, fmt.Errorf("lock withdrawn messages: %w", err)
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
		return heldWithdrawals{}, fmt.Errorf("read attempts to stop session: %w", err)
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
			return heldWithdrawals{}, fmt.Errorf("read attempt to stop session: %w", err)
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
		return heldWithdrawals{}, fmt.Errorf("read attempts to stop session: %w", err)
	}
	if len(changes) == 0 {
		// The answer names only skipped or already committed withdrawals.
		return heldWithdrawals{withdrawn: withdrawn}, nil
	}
	updated, err := tx.Exec(ctx, `
		update message_deliveries d set withdrawn_at = now()
		from unnest($1::uuid[], $2::int[]) as wanted(id, attempt)
		where d.message_id = wanted.id and d.attempt = wanted.attempt and d.withdrawn_at is null
	`, changeIDs, attempts)
	if err != nil {
		return heldWithdrawals{}, fmt.Errorf("record message withdrawals: %w", err)
	}
	if updated.RowsAffected() != int64(len(changes)) {
		return heldWithdrawals{}, fmt.Errorf("recorded %d withdrawals of %d locked attempts", updated.RowsAffected(), len(changes))
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range changes {
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { changes[i] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return heldWithdrawals{}, fmt.Errorf("append message withdrawals: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return heldWithdrawals{}, fmt.Errorf("commit message withdrawals: %w", err)
	}
	s.publish(ctx, changes...)
	return heldWithdrawals{withdrawn: withdrawn, recorded: len(changes)}, nil
}

// withdrawalOwners reads the issues the messages $1 name: the read lockWithdrawalOwners makes in
// the withdrawal's transaction and withdrawalOwnersHold makes on the pool before it.
const withdrawalOwners = `select distinct issue_key from messages where id = any($1::uuid[]) and issue_key is not null`

// lockWithdrawalOwners takes the owner locks of the issues the messages ids name, read in tx, before
// the withdrawal's first row lock.
func (s *server) lockWithdrawalOwners(ctx context.Context, tx pgx.Tx, ids []string) error {
	ownerRows, err := tx.Query(ctx, withdrawalOwners, ids)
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
	return nil
}

// withdrawalOwnersHold is the hold of the issues the messages ids name, read on the pool as the
// withdrawal's transaction reads them before its first lock: a message never moves to another
// issue. A read that fails holds nothing, and the transaction takes the owners itself.
func (s *server) withdrawalOwnersHold(ctx context.Context, ids []string) store.HoldStep {
	pool, err := s.readyPool()
	if err != nil {
		return store.HoldOwners()
	}
	rows, err := pool.Query(ctx, withdrawalOwners, ids)
	if err != nil {
		return store.HoldOwners()
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return store.HoldOwners()
	}
	return holdIssueOwners(keys...)
}
