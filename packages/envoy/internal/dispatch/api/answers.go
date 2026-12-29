package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	response, err := readMyAnswers(r.Context(), s.deps.Store.Pool, caller, limit, offset, filters, reader, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(response.Rows) == 0 {
		response.Total = 0
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, response)
}

func myAnswerItemColumns(root string) string {
	return inboxsql.AskItemRefExpression + ` as ref,
		       a.question, a.kind, a.state, a.answer, ` + asks.NodeAnswerColumn("a") + `, a.edited_at,
		       i.key, i.title, ar.project_key, ar.slug, ar.name, ` + inboxsql.AskedOfPersonExpression + ` as waiting_on_person,
		       i.project_key, ` + root + `,
		       ` + askReaderScopeColumn(4) + `,
		       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`
}

var (
	myAnswersVisibility = `ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$5") + ` as arg),`
	myAnswersAskVisible = ` and exists (
		select from asks owner_ask where owner_ask.id = mine.ask_id
		and ` + access.ItemClause("owner_ask", inboxViewer) + `)`
)

type myAnswersReadAccess struct {
	credential []byte
}

func visibleMyAnswerRoot(issue string) string {
	return `(with recursive ancestors as (
  select seen_issue.key, seen_issue.parent_key from issues seen_issue
   where seen_issue.key = ` + issue + ` and ` + access.ProjectClause("seen_issue.project_key", inboxViewer) + `
  union select parent.key, parent.parent_key from issues parent join ancestors child on parent.key = child.parent_key
   where ` + access.ProjectClause("parent.project_key", inboxViewer) + `
 ) select key from ancestors where parent_key is null or parent_key not in (select key from ancestors))`
}

func readMyAnswers(ctx context.Context, q queryer, caller model.Actor, limit, offset int, filters historyFilters, reader *displayTreeReader, visibility *myAnswersReadAccess) (displaymodel.MyAnswersResponse, error) {
	const issue = "coalesce(a.issue_key, ar.issue_key)"
	args := []any{model.CanonicalLogin(caller.ID), limit, offset, refs.VisibilityArg(caller)}
	visibilityCTE, visible := "", ""
	rootColumn := historyRoot(issue)
	if visibility != nil {
		args = append(args, visibility.credential)
		visibilityCTE, visible = myAnswersVisibility, myAnswersAskVisible
		rootColumn = visibleMyAnswerRoot(issue)
	}
	mine := `
			from person_answers mine
			where mine.login = $1` + visible + filters.where(&args, historyColumns{
		project: "mine.project_key", issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		actRecorded: "mine.act_recorded", tokenName: "mine.token_name", at: "mine.at",
	})
	rows, err := q.Query(ctx, `
		with `+visibilityCTE+` counted as (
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
			       `+myAnswerItemColumns(rootColumn)+`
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
	return collectMyAnswers(ctx, q, rows, limit, offset, reader)
}

func collectMyAnswers(ctx context.Context, q queryer, rows pgx.Rows, limit, offset int, reader *displayTreeReader) (displaymodel.MyAnswersResponse, error) {
	defer rows.Close()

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
		response.Rows = append(response.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.MyAnswersResponse{}, fmt.Errorf("list my answers: %w", err)
	}
	if err := myAnswerTokens(ctx, q, response.Rows, unscoped); err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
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
	return response, nil
}

func answerIsCurrent(answeredAt time.Time, ask model.Ask) bool {
	return ask.State == asks.StateAnswered && ask.Answer != nil && ask.Answer.At.Equal(answeredAt)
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

func myAnswerTokens(ctx context.Context, q queryer, rows []displaymodel.MyAnswerRow, unscoped map[int]string) error {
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
		tokens, err := q.Query(ctx, `select id::text, scopes from agent_tokens where id = any($1::uuid[])`, ids)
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
