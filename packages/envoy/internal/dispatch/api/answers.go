package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	myAnswersDefaultLimit = 50
	myAnswersMaxLimit     = 200
)

// parseMyAnswersPage reads the complete offset page that GET /api/v1/me/answers and
// GET /api/v1/people/{login}/nodes each always return.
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
	sees, err := s.heldSight(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	response, err := s.readMyAnswers(r, caller, sees, limit, offset, filters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

// readMyAnswers reads limit of the caller's answers and replies from offset, newest first, with
// the display trees of their texts where the request asks for them (Dispatch-Trees): the page GET
// /api/v1/me/answers answers and GET /api/v2/me/answers answers in the envelope. Total is the count
// of the whole list as the page's rows carry it, so a page past the end carries none. Where sees is
// not nil it reads only the rows on asks that viewer sees, and a root filter naming an issue it
// does not see holds no row, as a root no issue holds.
func (s *server) readMyAnswers(r *http.Request, caller model.Actor, sees *model.Viewer, limit, offset int, filters historyFilters) (displaymodel.MyAnswersResponse, error) {
	hidden, err := s.hiddenHistoryRoot(r, sees, filters)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	if hidden {
		return displaymodel.MyAnswersResponse{Rows: []displaymodel.MyAnswerRow{}, Limit: limit, Offset: offset}, nil
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	where := filters.where(&args, "coalesce(i.project_key, ar.project_key)", "coalesce(a.issue_key, ar.issue_key)", "m.act", "m.at")
	if sees != nil {
		args = append(args, access.VisibilityArgument(*sees))
		where += " and " + access.OwnedRowClause("coalesce(i.project_key, ar.project_key)", "ar.session_id", fmt.Sprintf("$%d", len(args)))
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		with answered as (
		`+answerEventsQuery(`e.created_at as at, 'answer' as kind, e.payload->>'id' as ask_id,
		       e.payload->'answer' as answer, null::uuid as reply_id, null::text as body, e.id as event_id,
		       null::timestamptz as reply_edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
		       e.payload->'answer'->'act' as act`, `events e`,
		// The canonical login on both halves: a row a build stored under a login before sign-in
		// lower-cased it is the same person's (user_threads_login, as the replies half reads).
		`user_threads_login(e.actor->>'id') = $1`)+`
		), mine as (
			select * from answered
			union all
			select c.created_at, 'reply', c.ask_id::text, null, c.id, c.body, null, c.edited_at, c.deleted_at, c.deleted_by, c.author->'act'
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user' and user_threads_login(c.author->>'id') = $1
		)
		select m.at, m.kind, m.ask_id, m.answer, m.reply_id, m.body, m.event_id, m.reply_edited_at, m.deleted_at, m.deleted_by, `+askItemRefExpression+` as ref,
		       a.question, a.kind, a.state, a.answer, `+asks.NodeAnswerColumn("a")+`, a.edited_at,
		       i.key, i.title, ar.project_key, ar.slug, ar.name, count(*) over () as total,
		       i.project_key, `+historyRoot("coalesce(a.issue_key, ar.issue_key)")+`
		from mine m
		join asks a on a.id = m.ask_id::uuid
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where true `+where+`
		order by m.at desc, m.event_id desc nulls last, m.reply_id desc nulls last
		limit $2 offset $3
	`, args...)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	defer rows.Close()

	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	response := displaymodel.MyAnswersResponse{Rows: []displaymodel.MyAnswerRow{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var row displaymodel.MyAnswerRow
		var answer, askAnswer, nodeAnswer []byte
		var askState string
		var replyID *string
		var body *string
		var eventID *int64
		var editedAt *time.Time
		var replyEditedAt, replyDeletedAt *time.Time
		var replyDeletedBy []byte
		var issueKey, issueTitle, project, slug, name *string
		var total int64
		var issueProject, root *string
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
			&total,
			&issueProject,
			&root,
		); err != nil {
			return displaymodel.MyAnswersResponse{}, fmt.Errorf("scan my answer: %w", err)
		}
		row.EditedAt = timestampPtr(editedAt)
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
		} else {
			// The reply's own marks, so a reply the caller edited reads as edited, and one the
			// caller deleted reads as deleted and not as an empty line.
			deletedAt, deletedBy, err := model.DeletedPostMark(replyDeletedAt, replyDeletedBy)
			if err != nil {
				return displaymodel.MyAnswersResponse{}, err
			}
			row.Reply = &displaymodel.MyAnswerReply{
				ID: *replyID, Body: *body, EditedAt: replyEditedAt, DeletedAt: deletedAt, DeletedBy: deletedBy,
			}
		}
		ask, err := asks.ReadAnswer(row.AskID, askState, askAnswer, nodeAnswer)
		if err != nil {
			return displaymodel.MyAnswersResponse{}, err
		}
		row.AskState = ask.State
		row.Current = row.Answer != nil && ask.State == asks.StateAnswered && ask.Answer != nil && ask.Answer.At.Equal(row.Answer.At)
		response.Total = int(total)
		response.Rows = append(response.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.MyAnswersResponse{}, fmt.Errorf("list my answers: %w", err)
	}
	if sees != nil {
		roots := make([]*string, len(response.Rows))
		for index := range response.Rows {
			roots[index] = &response.Rows[index].Root
		}
		if err := withoutHiddenRoots(r.Context(), s.deps.Store.Pool, *sees, roots); err != nil {
			return displaymodel.MyAnswersResponse{}, err
		}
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

// hiddenHistoryRoot reports whether filters' root names an issue that sees (nil for a caller that
// sees every row) does not see, whose tree a history read then answers no row of, as it answers
// none for a root no issue holds.
func (s *server) hiddenHistoryRoot(r *http.Request, sees *model.Viewer, filters historyFilters) (bool, error) {
	if sees == nil || filters.root == "" {
		return false, nil
	}
	hidden, err := hiddenIssueKeys(r.Context(), s.deps.Store.Pool, *sees, []string{filters.root})
	return hidden[filters.root], err
}

// withoutHiddenRoots leaves out each of roots, a history row's root issue, that names an issue
// viewer does not see (hiddenIssueKeys): a row the caller sees names no issue of a project it does
// not see, though its tree climbs into one.
func withoutHiddenRoots(ctx context.Context, q queryer, viewer model.Viewer, roots []*string) error {
	keys := make([]string, 0, len(roots))
	for _, root := range roots {
		if *root != "" {
			keys = append(keys, *root)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, viewer, keys)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if hidden[*root] {
			*root = ""
		}
	}
	return nil
}
