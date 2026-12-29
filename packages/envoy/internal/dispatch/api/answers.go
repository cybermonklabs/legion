package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"context"
	"encoding/json"
	"fmt"

	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) listMyAnswers(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := core.ParseMyAnswersPage(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	filters, err := parseHistoryFilters(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response, err := s.readMyAnswers(r, caller, limit, offset, filters)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, response)
}

var myAnswerScopeColumns = core.AskReaderScopeColumn(4) + `,
		       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`

func (s *server) readMyAnswers(r *http.Request, caller model.Actor, limit, offset int, filters historyFilters) (displaymodel.MyAnswersResponse, error) {
	args := []any{model.CanonicalLogin(caller.ID), limit, offset, refs.VisibilityArg(caller)}
	where := filters.where(&args, "coalesce(i.project_key, ar.project_key)", "coalesce(a.issue_key, ar.issue_key)", "m.act", "m.at")
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		with answered as (
		`+core.AnswerEventsQuery(`e.created_at as at, 'answer' as kind, e.payload->>'id' as ask_id,
		       e.payload->'answer' as answer, null::uuid as reply_id, null::text as body, e.id as event_id,
		       null::timestamptz as reply_edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
		       coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') as act`, `events e`,
		`user_threads_login(e.actor->>'id') = $1`)+`
		), mine as (
			select * from answered
			union all
			select c.created_at, 'reply', c.ask_id::text, null, c.id, c.body, null, c.edited_at, c.deleted_at, c.deleted_by, c.author->'act'
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user' and user_threads_login(c.author->>'id') = $1
		)
		select m.at, m.kind, m.ask_id, m.answer, m.reply_id, m.body, m.event_id, m.reply_edited_at, m.deleted_at, m.deleted_by, m.act,
		       `+inboxsql.AskItemRefExpression+` as ref,
		       a.question, a.kind, a.state, a.answer, `+asks.NodeAnswerColumn("a")+`, a.edited_at,
		       i.key, i.title, ar.project_key, ar.slug, ar.name, `+inboxsql.AskedOfPersonExpression+` as waiting_on_person,
		       count(*) over () as total, i.project_key, `+historyRoot("coalesce(a.issue_key, ar.issue_key)")+`,
		       `+myAnswerScopeColumns+`
		from mine m
		join asks a on a.id = m.ask_id::uuid`+inboxsql.AskedOfPersonJoins+`
		where true `+where+`
		order by m.at desc, m.event_id desc nulls last, m.reply_id desc nulls last
		limit $2 offset $3
	`, args...)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	defer rows.Close()

	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	response := displaymodel.MyAnswersResponse{Rows: []displaymodel.MyAnswerRow{}, Limit: limit, Offset: offset}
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
		if err := rows.Scan(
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
		); err != nil {
			return displaymodel.MyAnswersResponse{}, fmt.Errorf("scan my answer: %w", err)
		}
		row.EditedAt = core.TimestampPtr(editedAt)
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
		row.Current = row.Answer != nil && core.AnswerIsCurrent(row.Answer.At, ask)
		response.Total = int(total)
		response.Rows = append(response.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.MyAnswersResponse{}, fmt.Errorf("list my answers: %w", err)
	}
	if err := s.myAnswerTokens(r.Context(), response.Rows, unscoped); err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	for index := range response.Rows {
		row := &response.Rows[index]
		reader.Text(&row.QuestionTree, row.Question)
		if row.Answer != nil {
			reader.TextOf(&row.Answer.TextTree, row.Answer.Text)
			core.RegisterChosenLabels(reader, row.Answer)
		}
		if row.Reply != nil {
			reader.Body(&row.Reply.BodyTree, row.Reply.Body)
		}
	}
	reader.Resolve()
	return response, nil
}

type recordedToken struct {
	answer *model.MyAnswerToken
	id     string
}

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
		tokens, err := s.Deps.Store.Pool.Query(ctx, `select id::text, scopes from agent_tokens where id = any($1::uuid[])`, ids)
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
