package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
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
		withdrawn, counts, err = s.recordWithdrawals(write, actor, sessionID, input.TurnID, answer, press)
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
		_, counts, err = s.recordWithdrawals(write, actor, sessionID, turnID, answer, press)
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
// message rows by ID. The attempt to withdraw is read after those locks are held, and is locked as
// it is read. That row lock is the one a session's reply holds while it decides
// (answerMessageDelivery), so the first of the two to commit is the Send's answer: an attempt the
// session already answered with a reply or a command outcome reached it, and is neither withdrawn
// nor named in the result. It waits for the press time only once the answer names a message it
// could withdraw, and a press-time read that failed or ran out its deadline fails the record.
//
// An answer that names each withdrawal's attempt (agentstream.InterruptAnswer.WithdrawnAttempts)
// withdraws exactly that attempt of each message, where it is an attempt to this session made at
// or before the press; a named attempt of another session, or one the message does not have, is
// skipped. So a session that withdrew a restored older attempt leaves the message's newer attempt
// as it is. In that form a withdrawal is the pair of a message and an attempt, so one answer may
// withdraw two attempts of one message (a restored attempt 1 and a handed attempt 2), and a
// repeated pair is read once. An answer that names no attempt, from a plugin built before the
// field, withdraws the newest attempt to the session at the press, and a repeated message is read
// once; so does an entry the answer names as null (0 in WithdrawnAttempts), an attempt the session
// does not know, for that entry alone, while every other entry keeps the attempt it names. Where
// that newest attempt is one another entry names too, it is withdrawn once. The result names each
// message once, at its first place in the answer, however many of its attempts were withdrawn: the
// live view reads it as a list of messages.
func (s *server) recordWithdrawals(ctx context.Context, actor model.Actor, sessionID, turnID string, answer agentstream.InterruptAnswer, press *pressTime) ([]string, withdrawalCounts, error) {
	ids, named := answer.Withdrawn, answer.WithdrawnAttempts
	withdrawn := make([]string, 0, len(ids))
	counts := withdrawalCounts{skipped: len(ids)}
	if len(ids) == 0 {
		return withdrawn, counts, nil
	}
	// A withdrawal is a message and the attempt the answer names of it, 0 where it names none (no
	// list, or a null entry), and each distinct pair is read once, which for an answer that names no
	// attempt is each distinct message. wanted is parallel to valid: the named attempt, or nil where
	// the answer names none, for which the newest attempt at the press is chosen.
	type withdrawal struct {
		id      uuid.UUID
		attempt int32
	}
	valid := make([]string, 0, len(ids))
	wanted := make([]*int32, 0, len(ids))
	seen := make(map[withdrawal]struct{}, len(ids))
	for i, id := range ids {
		if len(id) != 36 {
			continue
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		key := withdrawal{id: parsed}
		var attempt *int32
		if named != nil && named[i] != 0 {
			key.attempt, attempt = named[i], &named[i]
		}
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		valid = append(valid, parsed.String())
		wanted = append(wanted, attempt)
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
	// The attempt is chosen from every attempt to the session at the press, answered or not: the
	// one the answer names, or the newest where it names none. Only then is its row locked and read
	// again: the locked row is the newest version, which a reply that committed while this waited
	// for the lock has written. The choice itself cannot move, since an attempt is opened only
	// under its message's lock, which this transaction holds.
	rows, err := tx.Query(ctx, `
		select m.id::text, m.issue_key, coalesce(m.target, ''), d.attempt, d.withdrawn_at is not null,
			d.reply_id is not null or d.command_outcome is not null
		from unnest($1::uuid[], $4::int[]) with ordinality as wanted(id, attempt, position)
		join messages m on m.id = wanted.id
		cross join lateral (
			select md.attempt from message_deliveries md
			where md.message_id = m.id and md.session_id = $2
				and md.created_at <= $3
				and (wanted.attempt is null or md.attempt = wanted.attempt)
			order by md.attempt desc limit 1
		) chosen
		join message_deliveries d on d.message_id = m.id and d.attempt = chosen.attempt
		order by wanted.position
		for no key update of d
	`, valid, sessionID, pressedAt, wanted)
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
		var alreadyWithdrawn, answered bool
		if err := rows.Scan(&message.ID, &message.IssueKey, &target, &attempt, &alreadyWithdrawn, &answered); err != nil {
			rows.Close()
			return nil, withdrawalCounts{}, fmt.Errorf("read attempt to stop session: %w", err)
		}
		if answered {
			// The session's reply or command outcome committed first, so the Send reached the
			// session: the Stop skips the attempt, as it skips a row an older build left with a
			// reply beside a withdrawal.
			continue
		}
		// Once per message, though two of its attempts may be withdrawn (the doc comment above).
		if !slices.Contains(withdrawn, message.ID) {
			withdrawn = append(withdrawn, message.ID)
		}
		// A null entry's newest attempt can be one another entry names too (the doc comment
		// above): its row comes once for each, and it is one withdrawal.
		repeated := false
		for j, id := range changeIDs {
			if id == message.ID && attempts[j] == attempt {
				repeated = true
				break
			}
		}
		if !alreadyWithdrawn && !repeated {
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
		update message_deliveries d set withdrawn_at = now(), write_receipt_due_at = null,
			held_reason = null, held_at = null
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
