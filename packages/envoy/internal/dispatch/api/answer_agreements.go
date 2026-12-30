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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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

// These are the WhiteSpace and LineTerminator code points used by String.trim
// in Inbox and the feedback readers.
const agreementBlankChars = `U&'\0009\000A\000B\000C\000D\0020\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000\FEFF'`

const agreementSameValue = `
	e.payload->'previous_answer'->>'at' is not null
	and coalesce(nullif(e.payload#>'{answer,selected}', 'null'::jsonb), '[]'::jsonb)
	    @> coalesce(nullif(e.payload#>'{previous_answer,selected}', 'null'::jsonb), '[]'::jsonb)
	and coalesce(nullif(e.payload#>'{previous_answer,selected}', 'null'::jsonb), '[]'::jsonb)
	    @> coalesce(nullif(e.payload#>'{answer,selected}', 'null'::jsonb), '[]'::jsonb)
	and (case when btrim(e.payload#>>'{answer,text}', ` + agreementBlankChars + `) <> ''
	          then e.payload#>>'{answer,text}' end)
	    is not distinct from
	    (case when btrim(e.payload#>>'{previous_answer,text}', ` + agreementBlankChars + `) <> ''
	          then e.payload#>>'{previous_answer,text}' end)`

func agreementAnswerLineage(filter string) string {
	history := core.AnswerEventsQuery(`e.payload->>'id' as ask_id, e.id as event_id,
		(e.payload#>>'{answer,at}')::timestamptz as at, e.actor, e.payload#>>'{answer,user}' as login,
		(e.payload#>>'{previous_answer,at}')::timestamptz as previous_at,
		e.payload#>>'{previous_answer,user}' as previous_login,
		(`+agreementSameValue+`) as same_value`, `events e`, filter)
	return `
		with ordered as (
			select history.*, row_number() over chronology as step,
			       not same_value or previous_at is distinct from (lag(at) over chronology)
			           or previous_login is distinct from (lag(login) over chronology) as starts_answer
			from (` + history + `) history
			window chronology as (partition by ask_id order by at, event_id)
		), lineage as (
			select ordered.*,
			       max(step) filter (where starts_answer) over
			           (partition by ask_id order by step rows unbounded preceding) as original_step,
			       min(step) filter (where starts_answer) over
			           (partition by ask_id order by step rows between 1 following and unbounded following) as change_step
			from ordered
		)
		select l.ask_id, l.event_id, l.at, l.login, original.event_id as original_event_id, original.at as original_at,
		       change.event_id as change_id, change.at as change_at, change.actor as change_actor
		from lineage l
		join ordered original on original.ask_id = l.ask_id and original.step = l.original_step
		left join ordered change on change.ask_id = l.ask_id and change.step = l.change_step`
}

var agreementLineage = `
	with lineage as materialized (
		` + agreementAnswerLineage(`e.payload->>'id' = $1`) + `
	)
	select array_agg(l.event_id order by l.at, l.event_id), min(l.at)
	from lineage l join lineage current_answer using (original_event_id)
	where current_answer.at = $2 and current_answer.login = $3 and l.at <= current_answer.at`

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
	var askAnswer, nodeAnswer []byte
	var found *int64
	err = store.LockOwnerAndRead(ctx, tx, *owner, `
		select x.event_id, a.state, a.answer, `+asks.NodeAnswerColumn("a")+`
		from asks a
		left join (
			`+core.AnswerEventsQuery(`e.id as event_id`, `events e`, `e.payload->>'id' = $2`)+`
		) x on x.event_id = $3
		where a.id = $1
	`, []any{askID, askID, eventID}, &found, &askState, &askAnswer, &nodeAnswer)
	if errors.Is(err, pgx.ErrNoRows) {
		return answerAgreement{}, core.Errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil {
		return answerAgreement{}, err
	}
	if found == nil {
		return answerAgreement{}, core.Errorf(apicode.AnswerNotFound,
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
		return answerAgreement{}, core.Errorf(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", eventID, askID)
	}
	eventID = equivalent[0]
	result := answerAgreement{AskID: askID, AnswerEventID: eventID, Agreed: agreed}
	tokenID, session, sessionProven := agreementMaker(act)
	if agreed {
		if len(equivalent) > 1 {
			if err := foldAgreementAliases(ctx, tx, login, askID, equivalent, *originalAt); err != nil {
				return answerAgreement{}, fmt.Errorf("move the mark to original answer event %d: %w", eventID, err)
			}
		}
		var agreedAt time.Time
		var storedToken, storedSession, tokenName *string
		var storedProof bool
		if err := tx.QueryRow(ctx, `
			with marked as (
				insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session, proved_maker)
				values ($1, $2, $3, $4::timestamptz, $5::text, $6::text,
				        case when $7::boolean then array[$5::text, $6::text] end)
				on conflict (login, answer_event_id) do update
					set token_id = excluded.token_id,
					    session = excluded.session,
					    proved_maker = excluded.proved_maker,
					    agreed_at = case when excluded.token_id is null and excluded.session is null
					                     then excluded.agreed_at else g.agreed_at end
					where (g.token_id is not null or g.session is not null)
					  and (g.token_id, g.session, g.proved_maker)
					      is distinct from (excluded.token_id, excluded.session, excluded.proved_maker)
				returning g.agreed_at, g.token_id, g.session, g.proved_maker
			), mark as (
				select agreed_at, token_id, session, proved_maker from marked
				union all
				select agreed_at, token_id, session, proved_maker from answer_agreements where login = $1 and answer_event_id = $3
				limit 1
			)
			select m.agreed_at, m.token_id, m.session, t.name, m.proved_maker is not null
			from mark m
			left join agent_tokens t on t.id::text = m.token_id
		`, login, askID, eventID, *originalAt, tokenID, session, sessionProven).
			Scan(&agreedAt, &storedToken, &storedSession, &tokenName, &storedProof); err != nil {
			return answerAgreement{}, fmt.Errorf("mark the answer event %d records: %w", eventID, err)
		}
		result.AgreedAt = new(core.TimestampValue(agreedAt))
		result.ThroughToken = core.AgreementToken(storedToken, storedSession, tokenName, storedProof)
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
			result.Agreed, result.AgreedAt = true, new(core.TimestampValue(kept))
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
			returning token_id, session, agreed_at, proved_maker
		)
		insert into answer_agreements as g (login, ask_id, answer_event_id, answer_at, token_id, session, agreed_at, proved_maker)
		select $1, $2, $4, $5, token_id, session, agreed_at, proved_maker from aliases
		order by (token_id is not null or session is not null), agreed_at
		limit 1
		on conflict (login, answer_event_id) do update
		set token_id = excluded.token_id, session = excluded.session, agreed_at = excluded.agreed_at, proved_maker = excluded.proved_maker
		where ((excluded.token_id is not null or excluded.session is not null), excluded.agreed_at)
		    < ((g.token_id is not null or g.session is not null), g.agreed_at)
	`, login, askID, equivalent, equivalent[0], originalAt)
	return err
}

func agreementMaker(act *model.ActorAct) (tokenID, session *string, sessionProven bool) {
	if act == nil {
		return nil, nil, false
	}
	if act.TokenID != "" {
		tokenID = &act.TokenID
	}
	if act.Session != "" {
		session = &act.Session
	}
	return tokenID, session, session != nil && act.SessionProven
}

const myAgreementsMaxAsks = core.MyAnswersMaxLimit

func parseMyAgreementsAsks(r *http.Request) ([]string, error) {
	values, named := r.URL.Query()["ask"]
	if !named {
		return nil, nil
	}
	if len(values) != 1 {
		return nil, core.Errorf(apicode.InvalidQuery, "ask is one comma list of ask ids")
	}
	items := strings.Split(values[0], ",")
	if len(items) > myAgreementsMaxAsks {
		return nil, core.Errorf(apicode.InvalidQuery, "ask names %d asks, and a read names at most %d", len(items), myAgreementsMaxAsks)
	}
	askIDs := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		parsed, err := uuid.Parse(strings.TrimSpace(item))
		if err != nil {
			return nil, core.Errorf(apicode.InvalidQuery, "ask names %q, which is no ask id", item)
		}
		if id := parsed.String(); !seen[id] {
			seen[id] = true
			askIDs = append(askIDs, id)
		}
	}
	return askIDs, nil
}

func (s *server) listMyAgreements(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := core.ParseMyAnswersPage(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	askIDs, err := parseMyAgreementsAsks(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response, err := s.readMyAgreements(r, model.CanonicalLogin(caller.ID), askIDs, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, response)
}

func (s *server) readMyAgreements(r *http.Request, login string, askIDs []string, limit, offset int) (model.MyAgreementsResponse, error) {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return model.MyAgreementsResponse{}, err
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), answerHistoryVisibilitySQL("$5")+`,
		marks as materialized (
			select g.* from answer_agreements g
			join asks a on a.id = g.ask_id`+inboxsql.AskedOfPersonJoins+`
			where g.login = $1 and ($2::uuid[] is null or g.ask_id = any($2::uuid[]))
			  and `+answerHistoryAskVisible+`
		), lineage as (
			`+agreementAnswerLineage(`e.payload->>'id' in (select ask_id::text from marks)`)+`
		), canonical as (
			select distinct on (m.ask_id, coalesce(l.original_event_id, m.answer_event_id))
			       m.ask_id, coalesce(l.original_event_id, m.answer_event_id) as answer_event_id,
			       coalesce(l.original_at, m.answer_at) as answer_at, m.agreed_at, m.token_id, m.session, m.proved_maker,
			       l.change_id, l.change_at, l.change_actor
			from marks m
			left join lineage l on l.ask_id = m.ask_id::text and l.event_id = m.answer_event_id
			order by m.ask_id, coalesce(l.original_event_id, m.answer_event_id),
			         (m.token_id is not null or m.session is not null), m.agreed_at, m.answer_event_id
		), page as (
			select *, count(*) over () as total from canonical
			order by agreed_at desc, answer_event_id desc
			limit $3 offset $4
		)
		select g.ask_id::text, g.answer_event_id, g.answer_at, g.agreed_at, marked.payload->'answer',
		       a.state, a.answer, `+asks.NodeAnswerColumn("a")+`,
		       g.change_id, g.change_at, g.change_actor, g.token_id, g.session, token.name, g.proved_maker is not null, g.total
		from page g
		join asks a on a.id = g.ask_id
		left join events marked on marked.id = g.answer_event_id
		left join agent_tokens token on token.id::text = g.token_id
		order by g.agreed_at desc, g.answer_event_id desc
	`, login, askIDs, limit, offset, string(credential))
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
		var sessionProven bool
		var total int64
		if err := rows.Scan(&row.AskID, &row.AnswerEventID, &row.AnswerAt, &row.AgreedAt, &markedAnswer,
			&askState, &askAnswer, &nodeAnswer, &changeID, &changeAt, &changedBy, &tokenID, &session, &tokenName, &sessionProven, &total); err != nil {
			return model.MyAgreementsResponse{}, fmt.Errorf("scan my agreement: %w", err)
		}
		row.ThroughToken = core.AgreementToken(tokenID, session, tokenName, sessionProven)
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
		row.Current = core.AnswerIsCurrent(markedAt, ask)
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
