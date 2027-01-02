package conversations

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
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

type PressTime struct {
	done chan struct{}
	at   time.Time
	err  error
}

func (s *Server) ReadPressTime(ctx context.Context, deadline time.Time) (*PressTime, bool) {
	press := &PressTime{done: make(chan struct{})}
	clock := s.Clock()
	read, cancel := clock.WithDeadline(poolguard.ForConcurrentWorker(core.DetachedFrom(ctx)), deadline)
	if !s.GoReadWorker(ctx, func() {
		defer close(press.done)
		defer cancel()
		press.err = s.Deps.Store.Pool.QueryRow(read, stopPressTimeQuery).Scan(&press.at)
	}) {
		cancel()
		press.err = core.ErrShuttingDown
		close(press.done)
		return press, false
	}
	return press, true
}

func (p *PressTime) wait(ctx context.Context) (time.Time, error) {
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

func (s *Server) replayAgentInterrupt(w http.ResponseWriter, r *http.Request, point core.InterruptRecovery, _ []byte) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	conversationkit.PartialWriteRecipients(r.Context())
	press := &PressTime{done: make(chan struct{}), at: point.PressedAt}
	close(press.done)
	ctx := core.OutlivingTheClient(r)
	write, cancelWrite := s.Clock().WithTimeout(store.WithoutTurnRequest(ctx), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
	defer cancelWrite()
	_, _ = s.answerWithdrawals(write, w, r, point, press, true, agentInterruptResponse{TurnID: point.TurnID, Outcome: agentstream.Stopped})
}

var errUnseenByRepeat = errors.New("the caller of a repeated stop no longer sees its session")

func (s *Server) answerWithdrawals(
	ctx context.Context, w http.ResponseWriter, r *http.Request, stop core.InterruptRecovery, press *PressTime, replayed bool,
	response agentInterruptResponse,
) (withdrawalCounts, error) {
	if len(stop.Withdrawn) == 0 {
		response.Withdrawn = &[]string{}
		s.answerStop(ctx, w, r, stop.SessionID, func() { routing.WriteJSON(w, http.StatusOK, response) })
		return withdrawalCounts{}, nil
	}
	before, err := s.agentBeforeWithdrawals(ctx, w, stop.SessionID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return withdrawalCounts{}, err
	}
	var refuse func(http.ResponseWriter)
	withdrawn, counts, err := s.recordWithdrawals(ctx, stop, press, replayed,
		func(ctx context.Context, tx pgx.Tx, withdrawn []string, appended []model.Event) (err error) {
			if refuse, err = s.stopRefusalIn(ctx, tx, r, stop.SessionID, before); err != nil {
				return err
			}
			if refuse != nil {
				if replayed {
					return errUnseenByRepeat
				}
				if err := (core.InterruptPoint{}).Drop(ctx, tx); err != nil {
					return err
				}
				return core.HandOverWritten(w, r, tx, refuse)
			}
			response.Withdrawn = &withdrawn
			return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: response, Events: appended})
		})
	switch {
	case err != nil && !errors.Is(err, errUnseenByRepeat):
		s.WriteHandlerError(w, r, err)
	case refuse != nil:
		refuse(w)
	default:
		response.Withdrawn = &withdrawn
		routing.WriteJSON(w, http.StatusOK, response)
	}
	return counts, err
}

func (s *Server) keepWithdrawals(ctx context.Context, recovery core.RecoveryHandle[core.InterruptRecovery], stop core.InterruptRecovery, press *PressTime) error {
	if _, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); !keyed || len(stop.Withdrawn) == 0 {
		return nil
	}
	var err error
	if stop.PressedAt, err = press.wait(ctx); err != nil {
		return err
	}
	return core.InterruptPoint{RecoveryHandle: recovery}.Keep(ctx, s.Server, stop)
}

func (s *Server) createAgentInterrupt(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.InterruptRecovery]) {
	clock := s.Clock()
	started := clock.Now()
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	ctx := core.OutlivingTheClient(r)
	sessionID, problem := core.AgentStreamSessionID(r.PathValue("session_id"))
	if problem == "" && len(sessionID) != 36 {
		problem = "session_id must be a session uuid"
	}
	if problem != "" {
		core.WriteError(w, r, apicode.SessionIDInput, problem)
		return
	}
	input := core.V2Body[agentInterruptInput](r)
	if !agentstream.ValidTurnID(input.TurnID) {
		core.WriteError(w, r, apicode.InterruptInput, fmt.Sprintf("turn_id must contain 1 to %d characters", contracts.AgentStreamTurnIDChars))
		return
	}
	apiform.WarnLoneCR(r.Context(), "turn_id", input.TurnID)
	if s.Deps.AgentStream == nil {
		core.WriteError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}
	_, seen, err := s.SeesAgent(r.Context(), w, sessionID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !seen {
		writeAgentInterruptNoAnswer(w, r, noStopResponder, "no_responder")
		return
	}

	logged, admitted := s.Detached.Reserve()
	if !admitted {
		s.WriteHandlerError(w, r, core.ErrShuttingDown)
		return
	}
	defer logged.Release()
	if err := s.BeforeOutsideWrite(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	deadline := clock.Now().Add(stopAnswerWait)
	press, admitted := s.ReadPressTime(ctx, deadline)
	if !admitted {
		s.WriteHandlerError(w, r, core.ErrShuttingDown)
		return
	}
	frame, err := s.WaitForAgentStop(ctx, actor, sessionID, input.TurnID, started, deadline, press)
	if errors.Is(err, core.ErrShuttingDown) {
		s.WriteHandlerError(w, r, err)
		return
	}
	elapsed := clock.Now().Sub(started)

	outcome, cause := "no_answer", ""
	var counts withdrawalCounts
	var recordError bool
	defer func() {
		logCtx := core.DetachedFrom(ctx)
		core.GoReserved(ctx, logged, func() {
			s.logAgentStop(logCtx, "dispatch: agent stop", actor, sessionID, input.TurnID, outcome, cause, elapsed, counts, recordError)
		})
	}()
	switch {
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		s.answerStop(ctx, w, r, sessionID, func() { writeAgentInterruptNoAnswer(w, r, noStopResponder, cause) })
		return
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		core.OutsideWriteMayStand(ctx)
		s.answerStop(ctx, w, r, sessionID, func() {
			writeAgentInterruptNoAnswer(w, r, "the session did not answer the stop request in time. The turn may still stop.", cause)
		})
		return
	case err != nil:
		cause = "transport"
		s.answerStop(ctx, w, r, sessionID, func() {
			core.WriteError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request a stop")
		})
		return
	}
	answer, valid := agentstream.ParseInterruptAnswer(frame)
	if !valid {
		cause = "unreadable"
		core.OutsideWriteMayStand(ctx)
		s.answerStop(ctx, w, r, sessionID, func() {
			writeAgentInterruptNoAnswer(w, r, "the session returned an invalid stop answer", cause)
		})
		return
	}
	conversationkit.PartialWriteRecipients(r.Context())
	outcome = string(answer.Outcome)
	response := agentInterruptResponse{TurnID: input.TurnID, Outcome: answer.Outcome, Reason: answer.Reason}
	if answer.Outcome != agentstream.Stopped {
		s.answerStop(ctx, w, r, sessionID, func() { routing.WriteJSON(w, http.StatusOK, response) })
		return
	}
	core.OutsideWriteMayStand(ctx)
	stop := core.InterruptRecovery{Actor: actor, SessionID: sessionID, TurnID: input.TurnID, Withdrawn: validWithdrawalIDs(answer.Withdrawn)}
	write, cancelWrite := clock.WithTimeout(store.WithoutTurnRequest(ctx), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
	defer cancelWrite()
	if err := s.keepWithdrawals(write, recovery, stop, press); err != nil {
		s.Log().Warn("dispatch: a stop's withdrawals were not kept for a retry", "session", sessionID, "error", docs.LoggedFault(err))
	}
	counts, err = s.answerWithdrawals(write, w, r, stop, press, false, response)
	if err != nil {
		recordError = true
		return
	}
	counts.skipped += len(answer.Withdrawn) - len(stop.Withdrawn)
}

func (s *Server) answerStop(ctx context.Context, w http.ResponseWriter, r *http.Request, sessionID string, answer func()) {
	if refuse := s.stopRefusal(ctx, w, r, sessionID); refuse != nil {
		refuse(w)
		return
	}
	answer()
}

func (s *Server) stopRefusal(ctx context.Context, w http.ResponseWriter, r *http.Request, sessionID string) func(http.ResponseWriter) {
	ctx, _, err := s.ViewerAfterWait(ctx)
	var seen bool
	if err == nil {
		_, seen, err = s.SeesAgent(ctx, w, sessionID)
	}
	switch {
	case err != nil:
		return func(w http.ResponseWriter) { s.WriteHandlerError(w, r, err) }
	case !seen:
		return refuseUnseenStop(r)
	}
	return nil
}

func (s *Server) agentBeforeWithdrawals(ctx context.Context, w http.ResponseWriter, sessionID string) (core.RosterVisibility, error) {
	if again, _, err := s.ViewerAfterWait(ctx); err == nil {
		ctx = again
	}
	_, before, err := s.AgentRosterVisibility(ctx, w, []string{sessionID}, nil)
	return before, err
}

func (s *Server) stopRefusalIn(
	ctx context.Context, tx pgx.Tx, r *http.Request, sessionID string, before core.RosterVisibility,
) (func(http.ResponseWriter), error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		failed := core.ViewerReadRefusal(err)
		return func(w http.ResponseWriter) { s.WriteHandlerError(w, r, failed) }, nil
	}
	if err := core.HeldMemberRefusal(ctx, viewer); err != nil {
		return func(w http.ResponseWriter) { s.WriteHandlerError(w, r, err) }, nil
	}
	seen, err := s.SeesAgentIn(ctx, tx, sessionID, before)
	if err != nil {
		return func(w http.ResponseWriter) { s.WriteHandlerError(w, r, err) }, nil
	}
	if seen {
		return nil, nil
	}
	return refuseUnseenStop(r), nil
}

func refuseUnseenStop(r *http.Request) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { writeAgentInterruptNoAnswer(w, r, noStopResponder, "no_responder") }
}

const noStopResponder = "no session is listening for the stop request"

func writeAgentInterruptNoAnswer(w http.ResponseWriter, r *http.Request, message, cause string) {
	core.WriteBody(w, r, apicode.AgentNoAnswer, 0, func(name string) any {
		return agentInterruptNoAnswerResponse{Code: name, Error: message, Cause: cause}
	})
}

func agentWriter(actor model.Actor) string {
	if actor.Act != nil {
		return "agent:" + actor.Act.Session
	}
	return "person:" + actor.ID
}

func (s *Server) WaitForAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, started, deadline time.Time, press *PressTime) (agentstream.Frame, error) {
	collecting, admitted := s.Detached.Reserve()
	if !admitted {
		return nil, core.ErrShuttingDown
	}
	interrupting, admitted := s.AgentInterrupts.Reserve()
	if !admitted {
		collecting.Release()
		return nil, core.ErrShuttingDown
	}
	clock := s.Clock()
	wait, cancelWait := clock.WithDeadline(ctx, deadline)
	defer cancelWait()

	detachedCtx := core.DetachedFrom(ctx)
	cutoff := deadline.Add(lateStopAnswerWindow)
	reply, cancelReply := clock.WithDeadline(detachedCtx, cutoff)
	type result struct {
		frame agentstream.Frame
		err   error
	}
	transport := make(chan result, 1)
	answers := make(chan result)
	core.GoReserved(ctx, collecting, func() {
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
			case <-s.Lifetime.Done():
				return
			}
		}
		if answer.err != nil || reply.Err() != nil {
			return
		}

		late, cancelLate := context.WithCancel(detachedCtx)
		defer cancelLate()
		stopCancelLate := core.OnContextEnd(s.Lifetime, cancelLate)
		defer stopCancelLate()
		if s.Lifetime.Err() == nil {
			s.recordLateAgentStop(late, actor, sessionID, turnID, answer.frame, press, started, cutoff)
		}
	})
	interrupting.Go(func() {
		frame, err := s.Deps.AgentStream.Interrupt(wait, reply, sessionID, turnID, agentWriter(actor))
		transport <- result{frame, err}
	})
	select {
	case answer := <-answers:
		return answer.frame, answer.err
	case <-wait.Done():
		return nil, wait.Err()
	}
}

func (s *Server) recordLateAgentStop(ctx context.Context, actor model.Actor, sessionID, turnID string, frame agentstream.Frame, press *PressTime, started, cutoff time.Time) {
	answer, valid := agentstream.ParseInterruptAnswer(frame)
	clock := s.Clock()
	now := clock.Now()
	if !valid || !now.Before(cutoff) {
		return
	}
	var counts withdrawalCounts
	var err error
	if answer.Outcome == agentstream.Stopped {
		write, cancelWrite := clock.WithTimeout(poolguard.ForConcurrentWorker(store.AsideFromRequest(ctx)), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
		ids := validWithdrawalIDs(answer.Withdrawn)
		_, counts, err = s.recordWithdrawals(write, core.InterruptRecovery{Actor: actor, SessionID: sessionID, TurnID: turnID, Withdrawn: ids}, press, false, nil)
		if err == nil {
			counts.skipped += len(answer.Withdrawn) - len(ids)
		}
		cancelWrite()
	}
	s.logAgentStop(ctx, "dispatch: late agent stop answer", actor, sessionID, turnID, string(answer.Outcome), "", now.Sub(started), counts, err != nil)
}

type withdrawalCounts struct{ recorded, skipped int }

func (s *Server) logAgentStop(ctx context.Context, message string, actor model.Actor, sessionID, turnID, outcome, cause string, elapsed time.Duration, counts withdrawalCounts, recordError bool) {
	callerKind, actingSession := "person", ""
	if actor.Act != nil {
		callerKind, actingSession = "agent", actor.Act.Session
	}
	plugin, version, pluginError := "", "", "listener not configured"
	if s.Deps.Envoy != nil {
		var err error
		plugin, version, err = s.Deps.Envoy.SessionPlugin(ctx, sessionID)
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
	s.Log().LogAttrs(ctx, slog.LevelInfo, message, attrs...)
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

type afterWithdrawals func(ctx context.Context, tx pgx.Tx, withdrawn []string, appended []model.Event) error

func (s *Server) recordWithdrawals(
	ctx context.Context, stop core.InterruptRecovery, press *PressTime, replayed bool, last afterWithdrawals,
) (withdrawn []string, counts withdrawalCounts, err error) {
	if len(stop.Withdrawn) == 0 {
		return []string{}, counts, nil
	}
	if stop.PressedAt, err = press.wait(ctx); err != nil {
		return nil, withdrawalCounts{}, err
	}
	var recorded int
	if err := s.RepeatAfterConflict(ctx, (&apiaccess.Server{Server: s.Server}).KeyedRunLimit(), func(ctx context.Context) (err error) {
		withdrawn, recorded, err = s.writeWithdrawals(ctx, stop, replayed, last)
		return err
	}); err != nil {
		return nil, withdrawalCounts{}, err
	}
	return withdrawn, withdrawalCounts{recorded: recorded, skipped: len(stop.Withdrawn) - recorded}, nil
}

func (s *Server) writeWithdrawals(
	ctx context.Context, stop core.InterruptRecovery, replayed bool, last afterWithdrawals,
) ([]string, int, error) {
	ids, actor := stop.Withdrawn, stop.Actor
	withdrawn := make([]string, 0, len(ids))
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ownerRows, err := tx.Query(ctx, `
			select distinct issue_key, artifact_id::text from comments
			where id = any($1::uuid[]) and (issue_key is not null or artifact_id is not null)`, ids)
		if err != nil {
			return fmt.Errorf("read withdrawal owners: %w", err)
		}
		owners, err := pgx.CollectRows(ownerRows, func(row pgx.CollectableRow) (model.Event, error) {
			var event model.Event
			err := row.Scan(&event.IssueKey, &event.ArtifactID)
			return event, err
		})
		if err != nil {
			return fmt.Errorf("read withdrawal owners: %w", err)
		}
		if err := s.Deps.Events.LockOwners(ctx, tx, owners...); err != nil {
			return fmt.Errorf("lock withdrawal owners: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockWithdrawnPosts(ctx, tx, ids); err != nil {
		return nil, 0, fmt.Errorf("lock withdrawn posts: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select c.id::text, c.issue_key, c.artifact_id::text, c.direct_session_id, d.target, d.attempt, d.withdrawn_at is not null,
			(select max(e.id) from events e
				where $4::boolean and d.withdrawn_at is not null and e.type = 'comment.withdrawn' and e.payload->>'comment_id' = c.id::text
					and e.payload->>'target' = d.target and e.payload->>'attempt' = d.attempt::text
					and e.payload->>'session_id' = $2 and e.payload->>'turn_id' = $5 and e.actor->>'id' = $6)
		from unnest($1::uuid[]) with ordinality as wanted(id, position)
		join comments c on c.id = wanted.id
		cross join lateral (
			select target, attempt, withdrawn_at from comment_deliveries
			where comment_id = c.id and session_id = $2
				and created_at <= $3
			order by ($4::boolean and coalesce(withdrawn_at >= $3, false)) desc, created_at desc, attempt desc limit 1
		) d
		order by wanted.position
	`, ids, stop.SessionID, stop.PressedAt, replayed, stop.TurnID, actor.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("read attempts to stop session: %w", err)
	}
	var changes []model.Event
	var changeIDs, targets []string
	var attempts []int32
	var earlier []int64
	for rows.Next() {
		var comment model.Comment
		var target string
		var attempt int32
		var alreadyWithdrawn bool
		var event *int64
		if err := rows.Scan(&comment.ID, &comment.IssueKey, &comment.ArtifactID, &comment.DirectSessionID, &target, &attempt, &alreadyWithdrawn, &event); err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("read attempt to stop session: %w", err)
		}
		withdrawn = append(withdrawn, comment.ID)
		if event != nil {
			earlier = append(earlier, *event)
		}
		if !alreadyWithdrawn {
			changes = append(changes, model.CommentWithdrawn.New(core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, model.CommentWithdrawnEventPayload{
				CommentID: comment.ID, Attempt: int(attempt), SessionID: stop.SessionID, Target: target, TurnID: stop.TurnID,
				DirectSessionID: core.Deref(comment.DirectSessionID),
			}))
			changeIDs, targets, attempts = append(changeIDs, comment.ID), append(targets, target), append(attempts, attempt)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read attempts to stop session: %w", err)
	}
	if len(changes) != 0 {
		if err := s.withdrawAttempts(ctx, tx, changes, changeIDs, targets, attempts); err != nil {
			return nil, 0, err
		}
	}
	if last != nil {
		if err := last(ctx, tx, withdrawn, changes); err != nil {
			return nil, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("commit comment withdrawals: %w", err)
	}
	for _, id := range earlier {
		events.ObserveCommittedID(ctx, id)
	}
	s.Publish(ctx, changes...)
	return withdrawn, len(changes), nil
}

func (s *Server) withdrawAttempts(ctx context.Context, tx pgx.Tx, changes []model.Event, ids, targets []string, attempts []int32) error {
	if err := lockWithdrawnAttempts(ctx, tx, ids, targets, attempts); err != nil {
		return fmt.Errorf("lock withdrawn attempts: %w", err)
	}
	updated, err := tx.Exec(ctx, `
		update comment_deliveries d set withdrawn_at = now()
		from unnest($1::uuid[], $2::text[], $3::int[]) as wanted(id, target, attempt)
		where d.comment_id = wanted.id and d.target = wanted.target and d.attempt = wanted.attempt and d.withdrawn_at is null
	`, ids, targets, attempts)
	if err != nil {
		return fmt.Errorf("record comment withdrawals: %w", err)
	}
	if updated.RowsAffected() != int64(len(changes)) {
		return fmt.Errorf("recorded %d withdrawals of %d locked attempts", updated.RowsAffected(), len(changes))
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range changes {
			if err := s.Deps.Events.QueueAppend(batch, event, func(written model.Event) { changes[i] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("append comment withdrawals: %w", err)
	}
	return nil
}

func lockWithdrawnPosts(ctx context.Context, tx pgx.Tx, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select id from comments where id = any($1::uuid[]) order by reply_to is null, id for no key update`, ids)
}

func lockWithdrawnAttempts(ctx context.Context, tx pgx.Tx, ids, targets []string, attempts []int32) error {
	return store.ExecLockWait(ctx, tx, `
		select 1 from comment_deliveries d
		join unnest($1::uuid[], $2::text[], $3::int[]) as wanted(id, target, attempt)
		  on d.comment_id = wanted.id and d.target = wanted.target and d.attempt = wanted.attempt
		order by d.comment_id, d.target, d.attempt for update of d`, ids, targets, attempts)
}
