package graphkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

const SideQuestionClaimBound = 2 * dispatchenvoy.CallWindow

const SideQuestionClaimable = `(question_owed or
	(side_question_claimed_at is not null and side_question_claimed_at + $3::interval <= now()))`

var sideQuestionWaits = [...]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}

// SideQuestionClaim is one worker's hold of a side question, for one try. Its time is zero where the worker
// got none, and waits then says that the question still has to go out: another worker holds it.
type SideQuestionClaim struct {
	id, writer, question, project string
	private, waits                bool
	at                            time.Time
	protected                     access.ProtectedProjects
}

func sideQuestionFrame(claim SideQuestionClaim) systemFrame {
	return systemFrame{
		id: claim.id, body: claim.question, writer: claim.writer, key: "definition:" + claim.id, mode: "btw",
		project: claim.project, private: claim.private, protected: claim.protected, expects: contracts.ExpectsReplyRequired,
	}
}

func (s *Server) ClaimSideQuestion(ctx context.Context, id string) (SideQuestionClaim, error) {
	claim := SideQuestionClaim{id: id}
	var at *time.Time
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		with `+access.HiddenProjectsCTE+`, `+access.LimitedPeopleCTE+`, claimed as (
			update definitions set question_owed = false, side_question_claimed_at = clock_timestamp()
			where id = $1::uuid and agent_answer is null and created_at + $2::interval > now()
			  and `+SideQuestionClaimable+`
			returning side_question_claimed_at as at
		)
		select coalesce(d.writer, ''), coalesce(d.agent_question, ''), coalesce(d.project, ''), `+access.PrivateProjectSQL("d.project")+`,
			claimed.at, d.agent_answer is null and (d.question_owed or d.side_question_claimed_at is not null),
			`+access.ProtectedProjectsSQL("d.subject_project", "d.owner", "d.target_project_keys", "d.copied_project_keys")+`,
			`+access.LoginProjectsSQL("array[public.user_threads_login(d.person)]", "d.subject_project")+`
		from definitions d left join claimed on true
		where d.id = $1::uuid`,
		id, conversationkit.IntervalOf(core.SideQuestionWait), conversationkit.IntervalOf(SideQuestionClaimBound)).
		Scan(&claim.writer, &claim.question, &claim.project, &claim.private, &at, &claim.waits,
			&claim.protected.Keys, &claim.protected.Undecided, &claim.protected.Login)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, nil
	}
	if err != nil {
		return SideQuestionClaim{}, fmt.Errorf("claim definition %s's side question: %w", id, err)
	}
	if at != nil {
		claim.at = *at
	}
	return claim, nil
}

const SettleUnsentSideQuestionSet = `question_owed = false, side_question_claimed_at = null,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end`

const settleSentSideQuestionSQL = `update definitions set side_question_claimed_at = null
	where id = $1::uuid and side_question_claimed_at = $2`

const giveBackSideQuestionSQL = `update definitions set side_question_claimed_at = null, question_owed = true
	where id = $1::uuid and side_question_claimed_at = $2`

func (s *Server) SettleSideQuestion(claim SideQuestionClaim, sent bool) error {
	if sent {
		return s.settleClaim(claim, settleSentSideQuestionSQL)
	}
	return s.settleClaim(claim, `update definitions set `+SettleUnsentSideQuestionSet+`
		where id = $1::uuid and side_question_claimed_at = $2`)
}

func (s *Server) settleClaim(claim SideQuestionClaim, statement string) error {
	ctx, cancel := context.WithTimeout(conversationkit.Of(s.Server).PostContext(), dispatchenvoy.CallWindow)
	defer cancel()
	if _, err := s.Deps.Store.Pool.Exec(ctx, statement, claim.id, claim.at); err != nil {
		return core.OwnTime(fmt.Errorf("settle definition %s's side question: %w", claim.id, err))
	}
	return nil
}

const (
	sideQuestionRefused   = "refused"
	SideQuestionWaitEnded = "its wait ended"
)

// LogUnsentSideQuestion tells the end of a side question that went to nobody. first is zero where this
// process does not know the first try.
func (s *Server) LogUnsentSideQuestion(id, session string, first time.Time, reason string, cause error) {
	known := any("not known")
	if !first.IsZero() {
		known = first
	}
	fields := []any{"definition", id, "session", session, "first_try", known, "end", s.Clock().Now(), "reason", reason}
	if cause != nil {
		fields = append(fields, apirefusal.LogFields(cause)...)
	}
	s.Log().Warn("dispatch: a definition's side question was never sent", fields...)
}

// SendSideQuestion makes the first try to send id's side question, and leaves the later ones to a worker, so
// that an outage holds the definition back for no longer than one try.
func (s *Server) SendSideQuestion(ctx context.Context, id string) error {
	first := s.Clock().Now()
	try, err := s.trySideQuestion(ctx, ctx, id, first)
	if try.again {
		s.Detached.Go(func() { s.sendSideQuestionAgain(id, first, try.cause) })
	}
	return err
}

func (s *Server) sendSideQuestionAgain(id string, first time.Time, cause error) {
	lifetime := conversationkit.Of(s.Server).PostContext()
	ctx, cancel := s.Clock().WithDeadline(lifetime, first.Add(core.SideQuestionWait))
	defer cancel()
	for at := 0; ; at++ {
		wait := sideQuestionWaits[min(at, len(sideQuestionWaits)-1)]
		if s.Clock().Sleep(ctx, wait) != nil || ctx.Err() != nil {
			break
		}
		try, _ := s.trySideQuestion(ctx, ctx, id, first)
		if !try.again {
			return
		}
		cause = cmp.Or(try.cause, cause)
	}
	if lifetime.Err() != nil {
		return
	}
	var session string
	err := s.Deps.Store.Pool.QueryRow(lifetime, `
		with ended as (
			select id as ended_id, coalesce(writer, '') as asked from definitions
			where id = $1::uuid and question_owed and agent_answer is null for update
		)
		update definitions set `+SettleUnsentSideQuestionSet+` from ended where id = ended_id returning asked`, id).Scan(&session)
	switch {
	case err == nil:
		s.LogUnsentSideQuestion(id, session, first, SideQuestionWaitEnded, cause)
	case !errors.Is(err, pgx.ErrNoRows):
		s.Log().Warn("dispatch: end a definition's side question", append([]any{"definition", id}, apirefusal.LogFields(err)...)...)
	}
}

// KeepAgentAnswer keeps the writer's answer to the side question of definition id, and returns the answer that it holds: the first.
func KeepAgentAnswer(ctx context.Context, tx pgx.Tx, id, answer, writer string) (kept string, err error) {
	err = tx.QueryRow(ctx, `
		update definitions set agent_answer = $2, agent_answered_at = now(), question_owed = false, side_question_claimed_at = null
		where id = $1::uuid and agent_answer is null and writer = $3 and agent_question is not null
		returning agent_answer`, id, answer, writer).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select coalesce(agent_answer, '') from definitions where id = $1::uuid`, id).Scan(&kept)
	}
	return kept, err
}

// ResumeSideQuestion makes one try to send a side question that a process left owed.
func (s *Server) ResumeSideQuestion(ctx, sending context.Context, id string) error {
	_, err := s.trySideQuestion(ctx, sending, id, time.Time{})
	return err
}

type sideQuestionTry struct {
	again bool
	cause error
}

func (s *Server) trySideQuestion(ctx, sending context.Context, id string, first time.Time) (sideQuestionTry, error) {
	send, cancel := context.WithTimeout(sending, dispatchenvoy.CallWindow)
	defer cancel()
	deadline, _ := send.Deadline()
	claiming, stopClaiming := context.WithDeadline(ctx, deadline)
	defer stopClaiming()
	claim, err := s.ClaimSideQuestion(claiming, id)
	if err == nil && !claim.at.IsZero() && core.SweepStopped(ctx) {
		err = cmp.Or(ctx.Err(), core.ErrSweepCutoff)
	}
	if err != nil {
		return sideQuestionTry{again: true, cause: err}, err
	}
	if claim.at.IsZero() {
		return sideQuestionTry{again: claim.waits}, nil
	}
	failed := s.sendSystemFrame(send, sideQuestionFrame(claim))
	again := errors.Is(failed, dispatchenvoy.ErrUnreachable)
	if again {
		err = s.settleClaim(claim, giveBackSideQuestionSQL)
	} else {
		err = s.SettleSideQuestion(claim, failed == nil)
	}
	if err != nil {
		return sideQuestionTry{again: true, cause: cmp.Or(failed, err)}, err
	}
	if failed != nil && !again {
		reason := sideQuestionRefused
		if errors.Is(failed, dispatchenvoy.ErrOutsideProjects) {
			reason = listenerwire.DispatchOutcomeOutsideProjects
		}
		s.LogUnsentSideQuestion(id, claim.writer, first, reason, failed)
	}
	return sideQuestionTry{again: again, cause: failed}, nil
}
