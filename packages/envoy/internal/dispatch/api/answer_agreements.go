package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input answerAgreementInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.AnswerEventID == nil || *input.AnswerEventID <= 0 {
		writeError(w, r, apicode.InvalidBody,
			"answer_event_id is required: the event_id GET /api/v1/me/answers carries on the answer's row")
		return
	}
	if input.Agreed == nil {
		writeError(w, r, apicode.InvalidBody, "agreed is required: true marks the answer, and false takes the mark off")
		return
	}
	agreement, err := s.writeAnswerAgreement(r.Context(), model.CanonicalLogin(caller.ID), caller.Act, askID, *input.AnswerEventID, *input.Agreed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, agreement)
}

const agreementSameValue = `
	e.payload->'previous_answer'->>'at' is not null
	and coalesce(nullif(e.payload#>'{answer,selected}', 'null'::jsonb), '[]'::jsonb)
	    @> coalesce(nullif(e.payload#>'{previous_answer,selected}', 'null'::jsonb), '[]'::jsonb)
	and coalesce(nullif(e.payload#>'{previous_answer,selected}', 'null'::jsonb), '[]'::jsonb)
	    @> coalesce(nullif(e.payload#>'{answer,selected}', 'null'::jsonb), '[]'::jsonb)
	and nullif(regexp_replace(e.payload#>>'{answer,text}', '^[[:space:]]*$', ''), '')
	    is not distinct from
	    nullif(regexp_replace(e.payload#>>'{previous_answer,text}', '^[[:space:]]*$', ''), '')`

func agreementAnswerHistory(filter string) string {
	return answerEventsQuery(`e.id as event_id, (e.payload#>>'{answer,at}')::timestamptz as at,
		e.actor, e.payload#>>'{answer,user}' as login,
		(e.payload#>>'{previous_answer,at}')::timestamptz as previous_at,
		e.payload#>>'{previous_answer,user}' as previous_login,
		(`+agreementSameValue+`) as same_value`, `events e`, filter)
}

var agreementLineage = `
	with recursive history as materialized (
		` + agreementAnswerHistory(`e.payload->>'id' = $1`) + `
	), equivalent as (
		select * from history where at = $2 and login = $3
		union all
		select prior.* from equivalent newer join history prior
		    on prior.at = newer.previous_at and prior.login = newer.previous_login
		where newer.same_value and prior.at < newer.at
	)
	select array_agg(event_id order by at, event_id), min(at) from equivalent`

func (s *server) writeAnswerAgreement(ctx context.Context, login string, act *model.ActorAct, askID string, eventID int64, agreed bool) (answerAgreement, error) {
	if hidesID(ctx, askID) {
		return answerAgreement{}, errorf(apicode.NotFound, "no ask %s", askID)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return answerAgreement{}, err
	}
	defer tx.Rollback(ctx)
	var issueKey, artifactID *string
	if err := tx.QueryRow(ctx, `select issue_key, artifact_id::text from asks where id = $1`, askID).Scan(&issueKey, &artifactID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return answerAgreement{}, errorf(apicode.NotFound, "no ask %s", askID)
		}
		return answerAgreement{}, err
	}
	owner := store.OwnerOf(issueKey, artifactID)
	if owner == nil {
		return answerAgreement{}, ownerInvalid()
	}
	var askState string
	var askAnswer, nodeAnswer []byte
	var found *int64
	err = store.LockOwnerAndRead(ctx, tx, *owner, `
		select x.event_id, a.state, a.answer, `+asks.NodeAnswerColumn("a")+`
		from asks a
		left join (
			`+answerEventsQuery(`e.id as event_id`, `events e`, `e.payload->>'id' = $2`)+`
		) x on x.event_id = $3
		where a.id = $1
	`, []any{askID, askID, eventID}, &found, &askState, &askAnswer, &nodeAnswer)
	if errors.Is(err, pgx.ErrNoRows) {
		return answerAgreement{}, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil {
		return answerAgreement{}, err
	}
	if found == nil {
		return answerAgreement{}, errorf(apicode.AnswerNotFound,
			"event %d records no answer of ask %s: name the event_id GET /api/v1/me/answers carries on the answer's row", eventID, askID)
	}
	ask, err := asks.ReadAnswer(askID, askState, askAnswer, nodeAnswer)
	if err != nil {
		return answerAgreement{}, err
	}
	var equivalent []int64
	var originalAt *time.Time
	if ask.State == asks.StateAnswered && ask.Answer != nil {
		if err := tx.QueryRow(ctx, agreementLineage, askID, ask.Answer.At, ask.Answer.User).Scan(&equivalent, &originalAt); err != nil {
			return answerAgreement{}, fmt.Errorf("read the answer lineage of ask %s: %w", askID, err)
		}
	}
	if originalAt == nil || !slices.Contains(equivalent, eventID) {
		return answerAgreement{}, errorf(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", eventID, askID)
	}
	eventID = equivalent[0]
	result := answerAgreement{AskID: askID, AnswerEventID: eventID, Agreed: agreed}
	tokenID, session := agreementMaker(act)
	if agreed {
		if len(equivalent) > 1 {
			if err := foldAgreementAliases(ctx, tx, login, askID, equivalent, *originalAt); err != nil {
				return answerAgreement{}, fmt.Errorf("move the mark to original answer event %d: %w", eventID, err)
			}
		}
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
		`, login, askID, eventID, *originalAt, tokenID, session).Scan(&agreedAt, &storedToken, &storedSession, &tokenName); err != nil {
			return answerAgreement{}, fmt.Errorf("mark the answer event %d records: %w", eventID, err)
		}
		result.AgreedAt = new(timestampValue(agreedAt))
		result.ThroughToken = agreementToken(storedToken, storedSession, tokenName)
	} else {
		var kept time.Time
		err := tx.QueryRow(ctx, `
			with removed as (
				delete from answer_agreements
				where login = $1 and answer_event_id = any($2::bigint[]) and ask_id = $3
				  and ($4::boolean or token_id is not null or session is not null)
			)
			select agreed_at from answer_agreements
			where login = $1 and answer_event_id = any($2::bigint[]) and ask_id = $3
			  and not $4::boolean and token_id is null and session is null
			order by agreed_at
			limit 1
		`, login, equivalent, askID, tokenID == nil && session == nil).Scan(&kept)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return answerAgreement{}, fmt.Errorf("take the mark off the answer event %d records: %w", eventID, err)
		default:
			result.Agreed, result.AgreedAt = true, new(timestampValue(kept))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return answerAgreement{}, err
	}
	return result, nil
}

// Earlier servers could write a mark on a same-value continuation.
func foldAgreementAliases(ctx context.Context, tx pgx.Tx, login, askID string, equivalent []int64, originalAt time.Time) error {
	_, err := tx.Exec(ctx, `
		with aliases as (
			delete from answer_agreements
			where login = $1 and ask_id = $2 and answer_event_id = any($3::bigint[]) and answer_event_id <> $4
			returning token_id, session, agreed_at
		)
		insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session, agreed_at)
		select $1, $2, $4, $5, token_id, session, agreed_at from aliases
		order by (token_id is not null or session is not null), agreed_at
		limit 1
		on conflict (login, answer_event_id) do update
		set token_id = excluded.token_id, session = excluded.session, agreed_at = excluded.agreed_at
		where ((excluded.token_id is not null or excluded.session is not null), excluded.agreed_at)
		    < ((g.token_id is not null or g.session is not null), g.agreed_at)
	`, login, askID, equivalent, equivalent[0], originalAt)
	return err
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

func agreementToken(tokenID, session, tokenName *string) *model.MyAgreementToken {
	if tokenID == nil && session == nil {
		return nil
	}
	token := &model.MyAgreementToken{}
	if session != nil {
		token.Session = *session
	}
	if tokenName != nil {
		token.TokenName = *tokenName
	}
	return token
}

const myAgreementsMaxAsks = myAnswersMaxLimit

func parseMyAgreementsAsks(r *http.Request) ([]string, error) {
	values, named := r.URL.Query()["ask"]
	if !named {
		return nil, nil
	}
	if len(values) != 1 {
		return nil, errorf(apicode.InvalidQuery, "ask is one comma list of ask ids")
	}
	items := strings.Split(values[0], ",")
	if len(items) > myAgreementsMaxAsks {
		return nil, errorf(apicode.InvalidQuery, "ask names %d asks, and a read names at most %d", len(items), myAgreementsMaxAsks)
	}
	askIDs := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		parsed, err := uuid.Parse(strings.TrimSpace(item))
		if err != nil {
			return nil, errorf(apicode.InvalidQuery, "ask names %q, which is no ask id", item)
		}
		if id := parsed.String(); !seen[id] {
			seen[id] = true
			askIDs = append(askIDs, id)
		}
	}
	return askIDs, nil
}

func (s *server) listMyAgreements(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := parseMyAnswersPage(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	askIDs, err := parseMyAgreementsAsks(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response, err := s.readMyAgreements(r.Context(), model.CanonicalLogin(caller.ID), askIDs, limit, offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

func (s *server) readMyAgreements(ctx context.Context, login string, askIDs []string, limit, offset int) (model.MyAgreementsResponse, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with page as (
			select g.ask_id, g.answer_event_id, g.answer_at, g.agreed_at, g.token_id, g.session, count(*) over () as total
			from answer_agreements g
			where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))
			order by g.agreed_at desc, g.answer_event_id desc
			limit $3 offset $4
		)
		select g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, marked.payload->'answer',
		       a.state, a.answer, `+asks.NodeAnswerColumn("a")+`,
		       change.event_id, change.at, change.actor, g.token_id, g.session, token.name, g.total
		from page g
		join asks a on a.id = g.ask_id
		left join events marked on marked.id = g.answer_event_id
		left join agent_tokens token on token.id::text = g.token_id
		left join lateral (
			select x.event_id, x.at, x.actor
			from (
				select history.*, lag(at) over ordered as prior_at, lag(login) over ordered as prior_login
				from (`+agreementAnswerHistory(`e.payload->>'id' = g.ask_id::text`)+`) history
				window ordered as (order by at, event_id)
			) x
			where x.at > g.answer_at and (
				not x.same_value or x.previous_at is distinct from x.prior_at
				or x.previous_login is distinct from x.prior_login
			)
			order by x.at, x.event_id
			limit 1
		) change on true
		order by g.agreed_at desc, g.answer_event_id desc
	`, login, askIDs, limit, offset)
	if err != nil {
		return model.MyAgreementsResponse{}, fmt.Errorf("list my agreements: %w", err)
	}
	defer rows.Close()
	response := model.MyAgreementsResponse{Rows: []model.MyAgreementRow{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var row model.MyAgreementRow
		var markedAnswer, askAnswer, nodeAnswer, changedBy []byte
		var askState string
		var changeID *int64
		var changeAt *time.Time
		var tokenID, session, tokenName *string
		var total int64
		if err := rows.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &markedAnswer,
			&askState, &askAnswer, &nodeAnswer, &changeID, &changeAt, &changedBy, &tokenID, &session, &tokenName, &total); err != nil {
			return model.MyAgreementsResponse{}, fmt.Errorf("scan my agreement: %w", err)
		}
		row.ThroughToken = agreementToken(tokenID, session, tokenName)
		markedAt := row.AnswerAt
		if markedAnswer != nil {
			var marked model.AskAnswer
			if err := json.Unmarshal(markedAnswer, &marked); err != nil {
				return model.MyAgreementsResponse{}, fmt.Errorf("decode the answer event %d records: %w", row.AnswerEventID, err)
			}
			markedAt = marked.At
		}
		ask, err := asks.ReadAnswer(row.AskID, askState, askAnswer, nodeAnswer)
		if err != nil {
			return model.MyAgreementsResponse{}, err
		}
		row.Current = answerIsCurrent(markedAt, ask)
		if !row.Current && markedAnswer != nil && ask.State == asks.StateAnswered && ask.Answer != nil {
			row.Current = ask.Answer.At.After(markedAt) && (changeAt == nil || changeAt.After(ask.Answer.At))
		}
		if changeID != nil {
			change := &model.MyAgreementChange{AnswerEventID: *changeID, At: *changeAt}
			if err := json.Unmarshal(changedBy, &change.By); err != nil {
				return model.MyAgreementsResponse{}, fmt.Errorf("decode the actor of answer event %d: %w", *changeID, err)
			}
			row.Change = change
		}
		response.Total = int(total)
		response.Rows = append(response.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return model.MyAgreementsResponse{}, fmt.Errorf("list my agreements: %w", err)
	}
	return response, nil
}
