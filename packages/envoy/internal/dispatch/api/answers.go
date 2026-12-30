package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	response, err := s.readMyAnswers(r, caller, limit, offset, filters, "")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(response.Rows) == 0 {
		response.Total = 0
	}
	core.WriteJSON(w, http.StatusOK, response)
}

var myAnswerItemColumns = inboxsql.AskItemRefExpression + ` as ref,
		       a.question, a.kind, a.state, a.answer, ` + asks.NodeAnswerColumn("a") + `, a.edited_at,
		       i.key, i.title, ar.project_key, ar.slug, ar.name, ` + inboxsql.AskedOfPersonExpression + ` as waiting_on_person,
		       i.project_key, ` + historyRoot("coalesce(a.issue_key, ar.issue_key)") + `,
		       ` + core.AskReaderScopeColumn(4) + `,
		       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`

const answerHistoryViewer = `(select arg from history_viewer)`

func answerHistoryVisibilitySQL(credential string) string {
	return `with history_viewer as materialized (select ` + access.ResolveArgumentSQL(credential) + ` as arg)`
}

var answerHistoryAskVisible = inboxsql.InboxAskVisible(answerHistoryViewer)

const answerEventAct = `coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act')`

func answerHistoryAct(row string) string {
	return `case when ` + row + `.event_id is null then c.author->'act' else ` + answerEventAct + ` end`
}

func (s *server) readMyAnswers(r *http.Request, caller model.Actor, limit, offset int, filters historyFilters, askID string) (displaymodel.MyAnswersResponse, error) {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset, refs.VisibilityArg(caller), string(credential)}
	mine := `
			from person_answers mine
			join asks a on a.id = mine.ask_id` + inboxsql.AskedOfPersonJoins
	if filters.session != nil || filters.tokenID != nil {
		mine += `
			left join events e on e.id = mine.event_id
			left join comments c on c.id = mine.reply_id`
	}
	mine += `
			where mine.login = $1 and ` + answerHistoryAskVisible + filters.where(&args, historyColumns{
		project: "mine.project_key", issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		actRecorded: "mine.act_recorded", tokenName: "mine.token_name", at: "mine.at",
		act: "(" + answerHistoryAct("mine") + ")",
	})
	if askID != "" {
		args = append(args, askID)
		mine += fmt.Sprintf(" and mine.ask_id = $%d::uuid", len(args))
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), answerHistoryVisibilitySQL("$5")+`,
		counted as (
			select count(*) as total`+mine+`
		), page as materialized (
			select mine.at, mine.event_id, mine.reply_id`+mine+`
			order by mine.at desc, mine.event_id desc nulls last, mine.reply_id desc nulls last
			limit $2 offset $3
		)
		select counted.total, item.*
		from counted
		left join (
			select m.at, case when m.event_id is null then 'reply' else 'answer' end as kind, a.id::text as ask_id,
			       e.payload->'answer' as answer, m.reply_id, c.body, m.event_id, c.edited_at as reply_edited_at,
			       c.deleted_at, c.deleted_by,
			       `+answerHistoryAct("m")+` as act,
			       `+myAnswerItemColumns+`
			from page m
			left join events e on e.id = m.event_id
			left join comments c on c.id = m.reply_id
			join asks a on a.id = coalesce(c.ask_id, (e.payload->>'id')::uuid)`+inboxsql.AskedOfPersonJoins+`
			limit $2
		) item on true
		order by item.at desc, item.event_id desc nulls last, item.reply_id desc nulls last
	`, args...)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	return s.collectMyAnswers(r, rows, limit, offset)
}

func (s *server) collectMyAnswers(r *http.Request, rows pgx.Rows, limit, offset int) (displaymodel.MyAnswersResponse, error) {
	defer rows.Close()

	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	response := displaymodel.MyAnswersResponse{Rows: []displaymodel.MyAnswerRow{}, Limit: limit, Offset: offset}
	unscoped := map[int]string{}
	for rows.Next() {
		if countAlone := rows.RawValues()[1] == nil; countAlone {
			dest := make([]any, len(rows.RawValues()))
			dest[0] = &response.Total
			if err := rows.Scan(dest...); err != nil {
				return displaymodel.MyAnswersResponse{}, fmt.Errorf("scan my answers' total: %w", err)
			}
			continue
		}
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
		var issueProject, root *string
		var askScope, replyScope *string
		if err := rows.Scan(
			&response.Total,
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
			row.Answer.Act = token.act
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
	act    *model.ActorAct
	answer *model.MyAnswerToken
	id     string
}

func answerToken(act []byte) (recordedToken, error) {
	if len(act) == 0 {
		return recordedToken{}, nil
	}
	var recorded *model.ActorAct
	if err := json.Unmarshal(act, &recorded); err != nil {
		return recordedToken{}, err
	}
	if recorded == nil || recorded.TokenID == "" {
		return recordedToken{act: recorded}, nil
	}
	return recordedToken{
		act:    recorded,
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
