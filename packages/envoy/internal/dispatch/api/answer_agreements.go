package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type answerAgreementInput struct {
	AnswerEventID *int64 `json:"answer_event_id" required:"true"`
	Agreed        *bool  `json:"agreed" required:"true"`
}

type answerAgreement struct {
	AskID         string                  `json:"ask_id"`
	AnswerEventID int64                   `json:"answer_event_id"`
	Agreed        bool                    `json:"agreed"`
	AgreedAt      *string                 `json:"agreed_at"`
	ThroughToken  *model.MyAgreementToken `json:"through_token,omitempty"`
}

func (s *server) putAnswerAgreement(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	askID, err := core.ParseAskID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var input answerAgreementInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.AnswerEventID == nil || *input.AnswerEventID <= 0 {
		core.WriteError(w, r, apicode.InvalidBody,
			"answer_event_id is required: the event_id GET /api/v1/me/answers carries on the answer's row")
		return
	}
	if input.Agreed == nil {
		core.WriteError(w, r, apicode.InvalidBody, "agreed is required: true marks the answer, and false takes the mark off")
		return
	}
	agreement, err := s.writeAnswerAgreement(r.Context(), model.CanonicalLogin(caller.ID), caller.Act, askID, *input.AnswerEventID, *input.Agreed)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, agreement)
}

func (s *server) writeAnswerAgreement(ctx context.Context, login string, act *model.ActorAct, askID string, eventID int64, agreed bool) (answerAgreement, error) {
	if core.HidesID(ctx, askID) {
		return answerAgreement{}, core.Errorf(apicode.NotFound, "no ask %s", askID)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return answerAgreement{}, err
	}
	defer tx.Rollback(ctx)
	var issueKey, artifactID *string
	if err := tx.QueryRow(ctx, `select issue_key, artifact_id::text from asks where id = $1`, askID).Scan(&issueKey, &artifactID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return answerAgreement{}, core.Errorf(apicode.NotFound, "no ask %s", askID)
		}
		return answerAgreement{}, err
	}
	owner := store.OwnerOf(issueKey, artifactID)
	if owner == nil {
		return answerAgreement{}, core.OwnerInvalid()
	}
	var askState string
	var markedAt *string
	var markedAnswer, askAnswer, nodeAnswer []byte
	err = store.LockOwnerAndRead(ctx, tx, *owner, `
		select x.answer, x.answer->>'at', a.state, a.answer, `+asks.NodeAnswerColumn("a")+`
		from asks a
		left join (
			`+core.AnswerEventsQuery(`e.id as event_id, e.payload->'answer' as answer`, `events e`, `e.payload->>'id' = $2`)+`
		) x on x.event_id = $3
		where a.id = $1
	`, []any{askID, askID, eventID}, &markedAnswer, &markedAt, &askState, &askAnswer, &nodeAnswer)
	if errors.Is(err, pgx.ErrNoRows) {
		return answerAgreement{}, core.Errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil {
		return answerAgreement{}, err
	}
	if markedAnswer == nil || markedAt == nil {
		return answerAgreement{}, core.Errorf(apicode.AnswerNotFound,
			"event %d records no answer of ask %s: name the event_id GET /api/v1/me/answers carries on the answer's row", eventID, askID)
	}
	var marked model.AskAnswer
	if err := json.Unmarshal(markedAnswer, &marked); err != nil {
		return answerAgreement{}, fmt.Errorf("decode the answer event %d records: %w", eventID, err)
	}
	ask, err := asks.ReadAnswer(askID, askState, askAnswer, nodeAnswer)
	if err != nil {
		return answerAgreement{}, err
	}
	if !core.AnswerIsCurrent(marked.At, ask) {
		return answerAgreement{}, core.Errorf(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", eventID, askID)
	}
	result := answerAgreement{AskID: askID, AnswerEventID: eventID, Agreed: agreed}
	tokenID, session := agreementMaker(act)
	if agreed {
		var agreedAt time.Time
		var storedToken, storedSession, tokenName *string
		if err := tx.QueryRow(ctx, `
			with marked as (
				insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session)
				values ($1, $2, $3, $4::timestamptz, $5::text, $6::text)
				on conflict (login, answer_event_id) do update
					set token_id = excluded.token_id,
					    session = excluded.session,
					    agreed_at = case when excluded.token_id is null and excluded.session is null
					                     then excluded.agreed_at else g.agreed_at end
					where (g.token_id is not null or g.session is not null)
					  and (g.token_id, g.session) is distinct from (excluded.token_id, excluded.session)
				returning g.agreed_at, g.token_id, g.session
			), mark as (
				select agreed_at, token_id, session from marked
				union all
				select agreed_at, token_id, session from answer_agreements where login = $1 and answer_event_id = $3
				limit 1
			)
			select m.agreed_at, m.token_id, m.session, t.name
			from mark m
			left join agent_tokens t on t.id::text = m.token_id
		`, login, askID, eventID, *markedAt, tokenID, session).Scan(&agreedAt, &storedToken, &storedSession, &tokenName); err != nil {
			return answerAgreement{}, fmt.Errorf("mark the answer event %d records: %w", eventID, err)
		}
		result.AgreedAt = new(core.TimestampValue(agreedAt))
		result.ThroughToken = core.AgreementToken(storedToken, storedSession, tokenName)
	} else {
		var kept time.Time
		err := tx.QueryRow(ctx, `
			with removed as (
				delete from answer_agreements
				where login = $1 and answer_event_id = $2 and ask_id = $3
				  and ($4::boolean or token_id is not null or session is not null)
			)
			select agreed_at from answer_agreements
			where login = $1 and answer_event_id = $2 and ask_id = $3
			  and not $4::boolean and token_id is null and session is null
		`, login, eventID, askID, tokenID == nil && session == nil).Scan(&kept)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return answerAgreement{}, fmt.Errorf("take the mark off the answer event %d records: %w", eventID, err)
		default:
			result.Agreed, result.AgreedAt = true, new(core.TimestampValue(kept))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return answerAgreement{}, err
	}
	return result, nil
}

func agreementMaker(act *model.ActorAct) (tokenID, session *string) {
	if act == nil {
		return nil, nil
	}
	if act.TokenID != "" {
		tokenID = &act.TokenID
	}
	if act.Session != "" {
		session = &act.Session
	}
	return tokenID, session
}
