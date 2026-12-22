package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A person's Agree on an answer is their word that the answer was right: the owner proxy of
// dispatch://INFRA-2897, which answers asks for the person through their personal token, reads
// the marks as agreement, and a changed answer as disagreement. A mark endorses one answer, the
// one its ask holds when the person marks it, named by the id of that answer's ask.answered event
// (answerEventsQuery's one event of the answer, which GET /api/v1/me/answers carries as event_id),
// and is a row of answer_agreements (store/migrations/20261206012053_answer_agreements.up.sql). A
// later answer to the ask carries no mark, so GET /api/v1/me/agreements answers the old mark on
// the old answer followed by the change.
//
// Each person reads and writes their own marks alone: the row is keyed on the caller's canonical
// login (model.CanonicalLogin), as user_ask_snooze is, so a second person's write on the same
// answer is a row of their own and reveals nothing of the first's. A mark is the person's own
// state, like a snooze, so its route needs the `person` scope and is classed as the caller's own
// write (scopeSession), and a personal token acting for the person reads and writes the person's
// marks.
//
// A mark records who made it, as an answer event's act records who gave the answer: the personal
// token the write presented and the session its act named (actingPerson's model.ActorAct), and
// neither for a mark the person made in the browser. Both reads name the agent of a mark a
// personal token or a signed-in session made (through_token), so the owner proxy, which writes
// through the person's token, cannot pass its own mark off as the person's agreement: only a mark
// with no through_token, made in the browser, is the person's own word. And the person's own
// word is never lost to an agent: an agent's mark or unmark over the person's browser mark changes
// nothing, while the person's browser mark over an agent's, and their unmark, take the agent's off.

// answerAgreementInput is the body of PUT /api/v1/asks/{id}/agreement: the answer, by the id of
// its ask.answered event, and whether the caller agrees with it.
type answerAgreementInput struct {
	// AnswerEventID is the event_id GET /api/v1/me/answers carries on the answer's row.
	AnswerEventID *int64 `json:"answer_event_id" required:"true"`
	// Agreed true marks the answer, and false takes the caller's mark off it.
	Agreed *bool `json:"agreed" required:"true"`
}

// answerAgreement is the caller's mark on one answer as PUT /api/v1/asks/{id}/agreement leaves
// it: agreed_at is when its maker first marked it, and null once the mark is off, and
// through_token names the personal token or signed-in session that made it, absent on a mark made
// in the browser and once the mark is off. An agent's write over the person's browser mark answers
// that mark, which it leaves as it was.
type answerAgreement struct {
	AskID         string                  `json:"ask_id"`
	AnswerEventID int64                   `json:"answer_event_id"`
	Agreed        bool                    `json:"agreed"`
	AgreedAt      *string                 `json:"agreed_at"`
	ThroughToken  *model.MyAgreementToken `json:"through_token,omitempty"`
}

// PUT /api/v1/asks/{id}/agreement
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

// writeAnswerAgreement marks, or with agreed false unmarks, login's agreement with the answer of
// the ask askID that the event eventID records, in one transaction, and answers the mark as the
// write leaves it. act is the act of the request that writes it (actingPerson), whose personal
// token and session the mark records as its maker (agreementMaker). An agent's mark or unmark
// (act names a personal token or a session) over login's own browser mark writes nothing, and
// answers that mark. An ask that does not exist, or that the request's caller does not read
// (hidesID), is 404 NOT_FOUND; an event that records none of the ask's answers
// (answerEventsQuery) is 409 ANSWER_NOT_FOUND; an answer the ask no longer holds
// (answerIsCurrent, the rule GET /api/v1/me/answers decides `current` by) is 409
// ANSWER_NOT_CURRENT. Each writes nothing.
//
// The ask's answer is read under the ask's owner lock, the lock every writer of an ask takes
// before it reads the ask (transitionAskTx), so no change of the answer commits between the read
// that finds it current and the write that marks it: a change that comes first is read, and one
// that comes after waits for this transaction. The transaction holds that lock before it begins
// (beginAnswerAgreement), so its own take of the lock is granted at once.
func (s *server) writeAnswerAgreement(ctx context.Context, login string, act *model.ActorAct, askID string, eventID int64, agreed bool) (answerAgreement, error) {
	if hidesID(ctx, askID) {
		return answerAgreement{}, errorf(apicode.NotFound, "no ask %s", askID)
	}
	tx, owner, err := s.beginAnswerAgreement(ctx, askID)
	if err != nil {
		return answerAgreement{}, err
	}
	defer tx.Rollback(ctx)
	// The answer the event records, if it is one of the ask's (its `at` as text, which the mark
	// stores and the read compares as timestamptz), and the ask's state and answer as its node
	// holds them.
	var askState string
	var markedAt *string
	var markedAnswer, askAnswer, nodeAnswer []byte
	err = store.LockOwnerAndRead(ctx, tx, owner, `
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
	tokenID, session := agreementMaker(act)
	if agreed {
		// The person's own mark, made in the browser (a row with no maker), is never lost to an
		// agent's: an agent's mark over it writes nothing, and the statement answers the person's
		// mark. Any other row takes its newest maker: the person's mark over an agent's is a new
		// mark, so it takes the new moment too, and an agent's mark over another agent's keeps the
		// first moment. A mark whose maker is the row's already writes nothing. Where the insert
		// writes nothing, the statement reads the row it found, which the insert's own snapshot
		// holds.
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
		result.AgreedAt = new(timestampValue(agreedAt))
		result.ThroughToken = agreementToken(storedToken, storedSession, tokenName)
	} else {
		// The person's unmark in the browser takes any mark off. An agent's takes off only an
		// agent's mark: the person's own browser mark stands, and the route answers it. The read
		// keeps only a browser mark, which an agent's delete never touches, so the statement's
		// snapshot, taken before the delete, holds it as the delete leaves it.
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

// answerAgreementHoldAttempts is how many times beginAnswerAgreement reads the ask's owner and
// holds it before it answers an owner that moved each time.
const answerAgreementHoldAttempts = 3

// beginAnswerAgreement begins the transaction of a mark on the answer of the ask askID
// (writeAnswerAgreement), holding the ask's owner lock, which that transaction takes first, before
// it begins: the lock is waited for in tries with no transaction open (beginHolding), so a writer
// of the ask that holds it keeps no mark's transaction open. The owner is read on the pool, as the
// ask's row names it, and read again on the held connection once the lock is held; an owner that
// moved in between answers store.ErrHoldStale, and is read and held again, at most
// answerAgreementHoldAttempts times in all. It answers the owner it holds. An ask that does not
// exist is 404 NOT_FOUND, and one that names no single owner is OWNER_INVALID, before anything
// begins.
func (s *server) beginAnswerAgreement(ctx context.Context, askID string) (pgx.Tx, store.Owner, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, store.Owner{}, err
	}
	for attempt := 1; ; attempt++ {
		owner, err := agreementAskOwner(ctx, pool, askID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, store.Owner{}, errorf(apicode.NotFound, "no ask %s", askID)
		case err != nil:
			return nil, store.Owner{}, err
		case owner == nil:
			return nil, store.Owner{}, ownerInvalid()
		}
		tx, err := s.beginHolding(ctx, store.HoldOwners(*owner).Then(func(ctx context.Context, q store.Queryer) error {
			held, err := agreementAskOwner(ctx, q, askID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if held == nil || *held != *owner {
				return fmt.Errorf("%w: the owner of ask %s is %v, and was %v", store.ErrHoldStale, askID, held, *owner)
			}
			return nil
		}))
		if err == nil {
			return tx, *owner, nil
		}
		if attempt == answerAgreementHoldAttempts || !errors.Is(err, store.ErrHoldStale) {
			return nil, store.Owner{}, err
		}
	}
}

// agreementAskOwner reads on q the owner of the ask askID names: nil for an ask that names no
// single owner, and pgx.ErrNoRows where no ask has the id.
func agreementAskOwner(ctx context.Context, q store.Queryer, askID string) (*store.Owner, error) {
	var issueKey, artifactID *string
	if err := q.QueryRow(ctx, `select `+askOwnerColumns+` `+askOwnerByID, askID).Scan(&issueKey, &artifactID); err != nil {
		return nil, err
	}
	return store.OwnerOf(issueKey, artifactID), nil
}

// agreementMaker is the maker a mark's row records of act, the act of the request that writes it
// (actingPerson): the personal token it presented and the session it named, each nil where it has
// none, and both nil for the person in the browser, whose request carries no act.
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

// agreementToken is the through_token of a mark whose row records tokenID and session, with
// tokenName the name the token's row of agent_tokens holds, nil where no row holds it. A mark
// that records either was made by an agent acting for the person - through a personal token, or
// through a session the person signed in (`dispatch login`), which records a session and no token
// - and carries one; only a mark that records neither, made by the person in the browser, is the
// person's own agreement and carries none.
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

// myAgreementsMaxAsks is how many asks GET /api/v1/me/agreements's ?ask= names at most: a page of
// GET /api/v1/me/answers, whose rows the list is read beside.
const myAgreementsMaxAsks = myAnswersMaxLimit

// parseMyAgreementsAsks reads GET /api/v1/me/agreements's ?ask=, one comma list of ask ids, each
// once and in its canonical spelling, and nil where the request names none. A list given twice,
// past myAgreementsMaxAsks ids, or holding an item that is no ask id is 400 INVALID_QUERY.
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

// GET /api/v1/me/agreements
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

// readMyAgreements reads limit of login's marks from offset, newest mark first, on the asks
// askIDs names (every ask where it is nil). Each row says whether its answer is still its ask's
// current one (answerIsCurrent), carries the first answer the ask took after it: of the ask's
// answers (answerEventsQuery), the earliest whose `at` is after the marked one's, and names the
// personal token or signed-in session that made the mark (agreementToken), with the name the
// token's row of agent_tokens holds. Total counts every mark the filter keeps, which the page is
// cut from before each row's ask is read.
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
		// The marked answer's own `at`, as its event records it, where the event is read; the
		// stored copy of it otherwise.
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
	return response, nil
}
