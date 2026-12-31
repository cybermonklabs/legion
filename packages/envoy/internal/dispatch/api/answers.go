package api

import (
	"context"
	"encoding/json"
	"fmt"

	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if _, atCut := asof.CutFrom(r.Context()); !atCut && len(response.Rows) == 0 {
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

func (s *server) readMyAnswers(r *http.Request, caller model.Actor, limit, offset int, filters historyFilters) (displaymodel.MyAnswersResponse, error) {
	args := []any{model.CanonicalLogin(caller.ID), limit, offset, refs.VisibilityArg(caller)}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		return s.readMyAnswersAtCut(r, args, limit, offset, filters, cut)
	}
	mine := `
			from person_answers mine
			where mine.login = $1` + filters.where(&args, historyColumns{
		project: "mine.project_key", issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		actRecorded: "mine.act_recorded", tokenName: "mine.token_name", at: "mine.at",
	})
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		with counted as (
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
			       case when m.event_id is null then c.author->'act'
			            else coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') end as act,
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

func (s *server) readMyAnswersAtCut(r *http.Request, args []any, limit, offset int, filters historyFilters, cut asof.Cut) (displaymodel.MyAnswersResponse, error) {
	args = append(args, cut.Time())
	where := filters.where(&args, historyColumns{
		project: inboxsql.AskOwnerProject, issue: "coalesce(a.issue_key, ar.issue_key)",
		actRecorded: "mine.act is not null", tokenName: "mine.act->>'token_name'", at: "mine.at",
	})
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		with answered as (
			`+core.AnswerEventsQuery(`e.created_at as at, `+store.CastableUUID(`e.payload->>'id'`)+` as ask_id,
			       e.id as event_id, e.payload->'answer' as answer,
			       coalesce(nullif(e.actor->'act', 'null'::jsonb), nullif(e.payload->'answer'->'act', 'null'::jsonb)) as act`,
		`events e`, `user_threads_login(e.actor->>'id') = $1`)+`
		), mine as (
			select at, ask_id, event_id, null::uuid as reply_id, answer, act from answered
			union all
			select c.created_at, c.ask_id, null, c.id, null, nullif(c.author->'act', 'null'::jsonb)
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user'
			  and user_threads_login(c.author->>'id') = $1 and c.created_at <= $5
		), eligible as materialized (
			select mine.* from mine join asks a on a.id = mine.ask_id`+inboxsql.AskedOfPersonJoins+`
			where (i.key is not null or ar.id is not null)`+where+`
		), counted as (
			select count(*) as total from eligible
		), page as (
			select * from eligible
			order by at desc, event_id desc nulls last, reply_id desc nulls last
			limit $2 offset $3
		)
		select counted.total, item.*
		from counted left join lateral (
			select m.at, case when m.event_id is null then 'reply' else 'answer' end as kind, a.id::text as ask_id,
			       m.answer, m.reply_id::text, c.body, m.event_id, c.edited_at as reply_edited_at,
			       c.deleted_at, c.deleted_by, m.act, `+myAnswerItemColumns+`
			from page m left join comments c on c.id = m.reply_id
			join asks a on a.id = m.ask_id`+inboxsql.AskedOfPersonJoins+`
		) item on true
		order by item.at desc, item.event_id desc nulls last, item.reply_id desc nulls last`, args...)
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
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.myAnswerFieldsAtCut(r.Context(), response.Rows, unscoped, core.WantsDisplayTrees(r), cut); err != nil {
			return displaymodel.MyAnswersResponse{}, err
		}
	} else if err := s.myAnswerTokens(r.Context(), response.Rows, unscoped); err != nil {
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

func (s *server) myAnswerFieldsAtCut(ctx context.Context, rows []displaymodel.MyAnswerRow, unscoped map[int]string, trees bool, cut asof.Cut) error {
	if len(rows) == 0 {
		return nil
	}
	at := core.ElementsOf("/rows")
	askIDs := make([]string, len(rows))
	var emptyReplies []string
	for index, row := range rows {
		askIDs[index] = row.AskID
		place := at(index)
		if row.WaitingOnPerson == "" {
			core.LeaveOut(ctx, place+"/waiting_on_person")
		}
		if _, unknown := unscoped[index]; unknown {
			core.LeaveOut(ctx, place+"/through_token/scopes")
		}
		if row.Reply != nil {
			if core.DeletedSinceTheCut(row.Reply.DeletedAt, cut) {
				core.LeaveOut(ctx, place+"/reply/deleted_at", place+"/reply/deleted_by")
			} else if row.Reply.DeletedAt == nil && row.Reply.Body == "" {
				emptyReplies = append(emptyReplies, row.Reply.ID)
			}
		}
	}
	wording, err := s.IdsReadAtTheCut(ctx, asof.AsksWordingUnknownStatement, askIDs, cut)
	if err != nil {
		return err
	}
	var bodies map[string]bool
	if len(emptyReplies) > 0 {
		bodies, err = s.IdsReadAtTheCut(ctx, asof.CommentBodiesNotGivenStatement, emptyReplies, cut)
		if err != nil {
			return err
		}
	}
	for index, row := range rows {
		place := at(index)
		if wording[row.AskID] {
			core.LeaveOut(ctx, place+"/question")
			if trees {
				core.LeaveOut(ctx, place+"/question_tree")
			}
		}
		if row.Reply != nil && (bodies[row.Reply.ID] || core.DeletedSinceTheCut(row.Reply.DeletedAt, cut)) {
			core.LeaveOut(ctx, place+"/reply/body")
			if trees {
				core.LeaveOut(ctx, place+"/reply/body_tree")
			}
		}
	}
	return nil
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
