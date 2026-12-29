package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	var markedAt *string
	var markedAnswer, askAnswer, nodeAnswer []byte
	err = store.LockOwnerAndRead(ctx, tx, *owner, `
		select x.answer, x.answer->>'at', a.state, a.answer, `+asks.NodeAnswerColumn("a")+`
		from asks a
		left join (
			`+answerEventsQuery(`e.id as event_id, e.payload->'answer' as answer`, `events e`, `e.payload->>'id' = $2`)+`
		) x on x.event_id = $3
		where a.id = $1
	`, []any{askID, askID, eventID}, &markedAnswer, &markedAt, &askState, &askAnswer, &nodeAnswer)
	if errors.Is(err, pgx.ErrNoRows) {
		return answerAgreement{}, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil {
		return answerAgreement{}, err
	}
	if markedAnswer == nil || markedAt == nil {
		return answerAgreement{}, errorf(apicode.AnswerNotFound,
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
	if !answerIsCurrent(marked.At, ask) {
		return answerAgreement{}, errorf(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", eventID, askID)
	}
	result := answerAgreement{AskID: askID, AnswerEventID: eventID, Agreed: agreed}
	tokenID, tokenName, session := agreementMaker(act)
	if agreed {
		var agreedAt time.Time
		var storedToken, storedSession *string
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
			select agreed_at, token_id, session from mark
		`, login, askID, eventID, *markedAt, tokenID, session).Scan(&agreedAt, &storedToken, &storedSession); err != nil {
			return answerAgreement{}, fmt.Errorf("mark the answer event %d records: %w", eventID, err)
		}
		result.AgreedAt = new(timestampValue(agreedAt))
		result.ThroughToken = agreementToken(storedToken, storedSession, tokenName)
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
			result.Agreed, result.AgreedAt = true, new(timestampValue(kept))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return answerAgreement{}, err
	}
	return result, nil
}

func agreementMaker(act *model.ActorAct) (tokenID, tokenName, session *string) {
	if act == nil {
		return nil, nil, nil
	}
	if act.TokenID != "" {
		tokenID, tokenName = &act.TokenID, &act.TokenName
	}
	if act.Session != "" {
		session = &act.Session
	}
	return tokenID, tokenName, session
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
		       change.event_id, change.at, change.actor, g.token_id, g.session, g.total
		from page g
		join asks a on a.id = g.ask_id
		left join events marked on marked.id = g.answer_event_id
		left join lateral (
			select x.event_id, x.at, x.actor
			from (
				`+answerEventsQuery(`e.id as event_id, (e.payload->'answer'->>'at')::timestamptz as at, e.actor as actor`,
		`events e`, `e.payload->>'id' = g.ask_id::text`)+`
			) x
			where x.at > g.answer_at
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
	made := map[int]string{}
	for rows.Next() {
		var row model.MyAgreementRow
		var markedAnswer, askAnswer, nodeAnswer, changedBy []byte
		var askState string
		var changeID *int64
		var changeAt *time.Time
		var tokenID, session *string
		var total int64
		if err := rows.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &markedAnswer,
			&askState, &askAnswer, &nodeAnswer, &changeID, &changeAt, &changedBy, &tokenID, &session, &total); err != nil {
			return model.MyAgreementsResponse{}, fmt.Errorf("scan my agreement: %w", err)
		}
		row.ThroughToken = agreementToken(tokenID, session, nil)
		if tokenID != nil {
			made[len(response.Rows)] = *tokenID
		}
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
	if err := s.nameAgreementTokens(ctx, login, response.Rows, made); err != nil {
		return model.MyAgreementsResponse{}, err
	}
	return response, nil
}

func (s *server) nameAgreementTokens(ctx context.Context, login string, rows []model.MyAgreementRow, made map[int]string) error {
	if len(made) == 0 {
		return nil
	}
	names := map[string]string{}
	if err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerReadsOwnAgreementTokenNames, func(q store.Queryer) error {
		tokens, err := q.Query(ctx, `
			select id::text, name from agent_tokens
			where id::text = any($1::text[]) and user_threads_login(owner) = $2
		`, slices.Collect(maps.Values(made)), login)
		if err != nil {
			return err
		}
		var id, name string
		_, err = pgx.ForEachRow(tokens, []any{&id, &name}, func() error {
			names[id] = name
			return nil
		})
		return err
	}); err != nil {
		return fmt.Errorf("read the names of the tokens my agreements were made through: %w", err)
	}
	for index, id := range made {
		rows[index].ThroughToken.TokenName = names[id]
	}
	return nil
}
