package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	myAnswersDefaultLimit = 50
	myAnswersMaxLimit     = 200
)

// parseMyAnswersPage reads the complete offset page that GET /api/v1/me/answers,
// GET /api/v1/me/agreements and GET /api/v1/people/{login}/nodes each always return.
func parseMyAnswersPage(r *http.Request) (limit, offset int, err error) {
	query := r.URL.Query()
	limit = myAnswersDefaultLimit
	if value, present, valid := parseQueryInt(query, "limit", 1, myAnswersMaxLimit); present {
		if !valid {
			return 0, 0, errorf(apicode.InvalidQuery, "limit must be one integer from 1 to %d", myAnswersMaxLimit)
		}
		limit = value
	}
	if value, present, valid := parseQueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			return 0, 0, errorf(apicode.InvalidQuery, "offset must be one non-negative integer")
		}
		offset = value
	}
	return limit, offset, nil
}

// listMyAnswers returns the caller's real answer transitions (answerEventsQuery) and their replies
// on asks, newest first. Each row's ask state, and whether its answer is the one the ask holds now
// (current), are the ask's node's (asks.ReadAnswer), as every read of an answer reads them (R3): an
// answer is current while the ask is answered and its answer was given at that answer's time. A
// reply the caller edited carries the time of the edit (edited_at), and one the caller deleted
// carries its mark (deleted_at, deleted_by) and the empty body the delete left, so the page says
// that the post is edited or deleted.
func (s *server) listMyAnswers(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := parseMyAnswersPage(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	filters, err := parseHistoryFilters(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response, err := s.readMyAnswers(r, caller, limit, offset, filters, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

// myAnswerScopeColumns are the two scopes readMyAnswers' statement selects last, for the reader
// bound at $4: the document its row's ask's texts resolve against (askReaderScopeColumn), and on a
// reply the document its own body resolves against (refs.ScopeColumn). They are built once, not
// per read.
var myAnswerScopeColumns = askReaderScopeColumn(4) + `,
		       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`

// readMyAnswers reads limit of the caller's answers and replies from offset, newest first, with
// the display trees of their texts where the request asks for them (Dispatch-Trees): the page GET
// /api/v1/me/answers answers and GET /api/v2/me/answers answers in the envelope. Total is the count
// of the whole list as the page's rows carry it, so a page past the end carries none. Each row
// names, for the caller, the document its ask's texts resolve against, and a reply the document
// its own body resolves against, read by the page's statement (refs.ScopeColumn).
//
// An answer row carries the id of the ask.answered event it reads (event_id), which an agree mark
// names the answer by, and, where that event's act names a personal token, the token it was made
// through (through_token, myAnswerTokens). Every row carries the person its ask waits on now
// (waiting_on_person), by the rule every read of that person shares (inboxsql.AskedOfPersonExpression).
// History filters apply before the total and page are computed.
func (s *server) readMyAnswers(r *http.Request, caller model.Actor, limit, offset int, filters historyFilters, issueMarks bool) (displaymodel.MyAnswersResponse, error) {
	// The reader is bound at $4 (myAnswerScopeColumns), before the filters bind theirs from $5.
	args := []any{model.CanonicalLogin(caller.ID), limit, offset, refs.VisibilityArg(caller)}
	where := filters.where(&args, "coalesce(i.project_key, ar.project_key)", "coalesce(a.issue_key, ar.issue_key)", "m.act", "m.at")
	history := `
		with recursive answered as (
		` + answerEventsQuery(`e.created_at as at, 'answer' as kind, e.payload->>'id' as ask_id,
		       e.payload->'answer' as answer, null::uuid as reply_id, null::text as body, e.id as event_id,
		       null::timestamptz as reply_edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
		       coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') as act`, `events e`,
		// The canonical login on both halves: a row a build stored under a login before sign-in
		// lower-cased it is the same person's (user_threads_login, as the replies half reads).
		`user_threads_login(e.actor->>'id') = $1`) + `
		), mine as (
			select * from answered
			union all
			select c.created_at, 'reply', c.ask_id::text, null, c.id, c.body, null, c.edited_at, c.deleted_at, c.deleted_by, c.author->'act'
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user' and user_threads_login(c.author->>'id') = $1
		)`
	columns := `
		select m.at, m.kind, m.ask_id, m.answer, m.reply_id, m.body, m.event_id, m.reply_edited_at, m.deleted_at, m.deleted_by, m.act,
		       ` + inboxsql.AskItemRefExpression + ` as ref,
		       a.question, a.kind, a.state, a.answer, ` + asks.NodeAnswerColumn("a") + `, a.edited_at,
		       i.key as issue_key, i.title, ar.project_key, ar.slug, ar.name, ` + inboxsql.AskedOfPersonExpression + ` as waiting_on_person,
		       count(*) over () as total, i.project_key, ` + historyRoot("coalesce(a.issue_key, ar.issue_key)") + `,
		       ` + myAnswerScopeColumns
	page := `
		from mine m
		join asks a on a.id = m.ask_id::uuid` + inboxsql.AskedOfPersonJoins + `
		where true ` + where + `
		order by m.at desc, m.event_id desc nulls last, m.reply_id desc nulls last
		limit $2 offset $3
	`
	var statement string
	if issueMarks {
		// Resolve inherited priority once per issue on the returned page, not for the history
		// being counted or for the v2 read, which does not carry these marks.
		statement = history + `, page as (` + columns + `, i.status::text, i.priority` + page + `
		), subjects as (
			select distinct issue_key as key from page where issue_key is not null
		), ` + refs.IssuePriorityTerms + `
		select page.*, ` + refs.IssuePriorityColumns + `
		from page
		` + refs.IssuePriorityJoinOn("page.issue_key") + `
		order by page.at desc, page.event_id desc nulls last, page.reply_id desc nulls last`
	} else {
		statement = history + columns + page
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), statement, args...)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	defer rows.Close()

	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	response := displaymodel.MyAnswersResponse{Rows: []displaymodel.MyAnswerRow{}, Limit: limit, Offset: offset}
	// unscoped is, by row, the personal token of each answer whose act recorded no scopes, whose
	// scopes are then the token's own (myAnswerTokens).
	unscoped := map[int]string{}
	for rows.Next() {
		var row displaymodel.MyAnswerRow
		var answer, askAnswer, nodeAnswer, act []byte
		var askState string
		var replyID *string
		var body *string
		var eventID *int64
		var editedAt *time.Time
		var replyEditedAt, replyDeletedAt *time.Time
		var replyDeletedBy []byte
		var issueKey, issueTitle, project, slug, name, waitingOnPerson *string
		var total int64
		var issueProject, root *string
		var askScope, replyScope *string
		dest := []any{
			&row.At,
			&row.Kind,
			&row.AskID,
			&answer,
			&replyID,
			&body,
			&eventID,
			&replyEditedAt,
			&replyDeletedAt,
			&replyDeletedBy,
			&act,
			&row.Ref,
			&row.Question,
			&row.AskKind,
			&askState,
			&askAnswer,
			&nodeAnswer,
			&editedAt,
			&issueKey,
			&issueTitle,
			&project,
			&slug,
			&name,
			&waitingOnPerson,
			&total,
			&issueProject,
			&root,
			&askScope,
			&replyScope,
			&row.IssueStatus,
			&row.Priority,
			&row.ResolvedPriority,
			&row.PriorityFrom,
		}
		if !issueMarks {
			dest = dest[:len(dest)-4] // v2 does not select the four issue marks
		}
		if err := rows.Scan(dest...); err != nil {
			return displaymodel.MyAnswersResponse{}, fmt.Errorf("scan my answer: %w", err)
		}
		row.EditedAt = timestampPtr(editedAt)
		if waitingOnPerson != nil {
			row.WaitingOnPerson = *waitingOnPerson
		}
		if issueKey != nil {
			row.Owner.Issue = &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}
			if issueProject != nil {
				row.Project = *issueProject
			}
		} else {
			row.Owner.Document = &model.OpenAskDocument{Project: *project, Slug: *slug, Name: *name}
		}
		if root != nil {
			row.Root = *root
		}
		if row.Kind == "answer" {
			if err := json.Unmarshal(answer, &row.Answer); err != nil {
				return displaymodel.MyAnswersResponse{}, fmt.Errorf("decode my answer: %w", err)
			}
			row.EventID = eventID
			token, err := answerToken(act)
			if err != nil {
				return displaymodel.MyAnswersResponse{}, fmt.Errorf("decode the act of answer event %d: %w", *eventID, err)
			}
			row.ThroughToken = token.answer
			if token.answer != nil && len(token.answer.Scopes) == 0 {
				unscoped[len(response.Rows)] = token.id
			}
		} else {
			// The reply's own marks, so a reply the caller edited reads as edited, and one the
			// caller deleted reads as deleted and not as an empty line.
			deletedAt, deletedBy, err := model.DeletedPostMark(replyDeletedAt, replyDeletedBy)
			if err != nil {
				return displaymodel.MyAnswersResponse{}, err
			}
			row.Reply = &displaymodel.MyAnswerReply{
				ID: *replyID, Body: *body, EditedAt: replyEditedAt, DeletedAt: deletedAt, DeletedBy: deletedBy,
				NamedDocument: model.NamedDocumentOf(model.ScopeNamed(replyScope)),
			}
		}
		row.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(askScope))
		ask, err := asks.ReadAnswer(row.AskID, askState, askAnswer, nodeAnswer)
		if err != nil {
			return displaymodel.MyAnswersResponse{}, err
		}
		row.AskState = ask.State
		row.Current = row.Answer != nil && answerIsCurrent(row.Answer.At, ask)
		response.Total = int(total)
		response.Rows = append(response.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.MyAnswersResponse{}, fmt.Errorf("list my answers: %w", err)
	}
	if err := s.myAnswerTokens(r.Context(), response.Rows, unscoped); err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	// Each row's texts are registered once the page is whole: the question the answer was given
	// to, the text written with it and each label it chose, and the body of a reply, all of them
	// stored texts the table holds the trees of. The reply is a comment, so its body is read in
	// the body mode its write stored (displayTreeReader.body); the rest are an ask's, read in the
	// latest one. A row of a slice still being appended to is a row the reader must not hold the
	// address of.
	for index := range response.Rows {
		row := &response.Rows[index]
		reader.text(&row.QuestionTree, row.Question)
		if row.Answer != nil {
			reader.textOf(&row.Answer.TextTree, row.Answer.Text)
			registerChosenLabels(reader, row.Answer)
		}
		if row.Reply != nil {
			reader.body(&row.Reply.BodyTree, row.Reply.Body)
		}
	}
	reader.resolve()
	return response, nil
}

// answerIsCurrent reports whether the answer given at answeredAt is the one ask holds now, the
// rule every read of a person's answers decides `current` by (R3), and every agree mark too: the
// ask is answered and its answer was given at that time. ask is the ask's state and answer as its
// node holds them (asks.ReadAnswer).
func answerIsCurrent(answeredAt time.Time, ask model.Ask) bool {
	return ask.State == asks.StateAnswered && ask.Answer != nil && ask.Answer.At.Equal(answeredAt)
}

// recordedToken is the personal token an answer's act names: the row's through_token, nil for an
// act that names no personal token, and the token's id, which the row does not carry.
type recordedToken struct {
	answer *model.MyAnswerToken
	id     string
}

// answerToken reads the personal token an answer was made through out of act, the act its
// ask.answered event's actor records (model.ActorAct): its session, the token's name and the
// scopes the act recorded. A browser's answer records no act, and a broker-issued token's act
// names no personal token, so neither names one.
func answerToken(act []byte) (recordedToken, error) {
	if len(act) == 0 {
		return recordedToken{}, nil
	}
	var recorded model.ActorAct
	if err := json.Unmarshal(act, &recorded); err != nil {
		return recordedToken{}, err
	}
	if recorded.TokenID == "" {
		return recordedToken{}, nil
	}
	return recordedToken{
		answer: &model.MyAnswerToken{Session: recorded.Session, TokenName: recorded.TokenName, Scopes: recorded.Scopes},
		id:     recorded.TokenID,
	}, nil
}

// myAnswerTokens gives each row of unscoped, the answers whose act recorded no scopes, the scopes
// its personal token holds now, read from agent_tokens by the token's id, and none where no row
// holds that token: the scopes an act records are a snapshot taken at the act (model.ActorAct),
// and an act recorded before acts carried them has nothing else to read. A token id that is no
// uuid names no token.
func (s *server) myAnswerTokens(ctx context.Context, rows []displaymodel.MyAnswerRow, unscoped map[int]string) error {
	if len(unscoped) == 0 {
		return nil
	}
	ids := make([]string, 0, len(unscoped))
	for _, id := range unscoped {
		if parsed, err := uuid.Parse(id); err == nil {
			ids = append(ids, parsed.String())
		}
	}
	held := map[string][]string{}
	if len(ids) > 0 {
		tokens, err := s.deps.Store.Pool.Query(ctx, `select id::text, scopes from agent_tokens where id = any($1::uuid[])`, ids)
		if err != nil {
			return fmt.Errorf("read the scopes of the tokens my answers were made through: %w", err)
		}
		defer tokens.Close()
		for tokens.Next() {
			var id string
			var scopes []string
			if err := tokens.Scan(&id, &scopes); err != nil {
				return fmt.Errorf("scan a token's scopes: %w", err)
			}
			held[id] = scopes
		}
		if err := tokens.Err(); err != nil {
			return fmt.Errorf("read the scopes of the tokens my answers were made through: %w", err)
		}
	}
	for index, id := range unscoped {
		scopes := []string{}
		if parsed, err := uuid.Parse(id); err == nil && held[parsed.String()] != nil {
			scopes = held[parsed.String()]
		}
		rows[index].ThroughToken.Scopes = scopes
	}
	return nil
}
