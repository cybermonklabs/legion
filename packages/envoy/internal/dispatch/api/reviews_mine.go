package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) listMyReviews(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	filters, err := ownhistory.Parse(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response, err := s.readMyReviews(r.Context(), caller, model.Viewer{All: true}, filters, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.shapeMyReviews(r, response.Rows)
	core.WriteJSON(w, http.StatusOK, response)
}

func (s *server) listMyReviewsV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[ownhistory.V2Query](r)
	filters, err := query.Filters()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listed, err := s.readMyReviews(r.Context(), caller, viewer, filters, query.Limit, query.Offset)
	if err == nil && len(listed.Rows) == 0 && query.Offset > 0 {
		var first core.MyReviewsRead
		first, err = s.readMyReviews(r.Context(), caller, viewer, filters, 1, 0)
		listed.Total = first.Total
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.shapeMyReviews(r, listed.Rows)
	core.WriteJSON(w, http.StatusOK, core.NewPage(listed.Rows, listed.Total, query.PageQuery))
}

func (s *server) shapeMyReviews(r *http.Request, rows []core.MyReviewRead) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		rows[index].Shape(reader)
	}
	reader.Resolve()
}

func (s *server) readMyReviews(ctx context.Context, caller model.Actor, viewer model.Viewer, filters ownhistory.Filters, limit, offset int) (core.MyReviewsRead, error) {
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	seen, under, everyRow := "", refs.IssuesUnder, access.SeesEveryRow(viewer)
	if !everyRow {
		args = append(args, access.VisibilityArgument(viewer))
		seen, under = " and "+access.DocumentClause("ar", "$4"), refs.IssuesUnderSeen("$4")
	}
	where := seen + filters.Where(&args, ownhistory.Columns{
		Project: "ar.project_key", Issue: "ar.issue_key",
		ActRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", TokenName: "review.actor->'act'->>'token_name'",
		At: "review.created_at",
	}, under)
	ownDocument := ""
	if filters.ByPlace() || !everyRow {
		ownDocument = "join artifacts ar on ar.id = review.artifact_id"
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
 with mine as materialized (
   select review.id, review.created_at
   from artifact_reviews review `+ownDocument+`
   where review.ask_id is null and review.kind = 'person'
     and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1 `+where+`
   union all
   select review.id, review.created_at
   from artifact_reviews review
   join artifacts ar on ar.id = review.artifact_id
   left join issues child on child.key = ar.issue_key
   left join projects p on p.key = ar.project_key
   where review.kind = 'parent_owner'
     and user_threads_login(coalesce(child.assignee, p.default_assignee)) = $1 `+where+`
 ), page as materialized (
   select min(created_at) as oldest, max(created_at) as newest
   from (select created_at from mine order by created_at desc limit $2 offset $3) cut
 )
 select review.id::text, review.artifact_id::text, review.version, review.state,
        review.kind, review.carries_version, review.actor, review.reason, review.ask_id::text, review.created_at,
        review.content_sha256, review.content_sha256_source, review.parent_issue_key,
        ar.project_key, ar.slug, ar.name, ar.issue_key,
        `+refs.TopIssueOf("ar.issue_key")+`, (select count(*) from mine)
 from mine
 join artifact_reviews review on review.id = mine.id
 join artifacts ar on ar.id = review.artifact_id
 left join lateral (
   select id from events where issue_key = ar.issue_key and seq = review.event_seq
   union all
   select id from events
   where ar.issue_key is null and artifact_id = ar.id and seq = review.event_seq
 ) e on true
 where mine.created_at between (select oldest from page) and (select newest from page)
 order by review.created_at desc, e.id desc nulls last, review.id desc
 limit $2 offset $3 - (select count(*) from mine where created_at > (select newest from page))`, args...)
	if err != nil {
		return core.MyReviewsRead{}, err
	}
	return collectMyReviews(rows, viewer, limit, offset)
}

func collectMyReviews(rows pgx.Rows, viewer model.Viewer, limit, offset int) (core.MyReviewsRead, error) {
	defer rows.Close()
	response := core.MyReviewsRead{Rows: []core.MyReviewRead{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var row core.MyReviewRead
		var actor []byte
		var issue, root *string
		if err := rows.Scan(&row.ID, &row.ArtifactID, &row.Version, &row.State, &row.Kind, &row.CarriesVersion,
			&actor, &row.Reason, &row.AskID, &row.CreatedAt, &row.ContentSHA256, &row.ContentSHA256Source, &row.ParentIssueKey,
			&row.Document.Project, &row.Document.Slug, &row.Document.Name, &issue, &root, &response.Total); err != nil {
			return response, fmt.Errorf("scan my review: %w", err)
		}
		if err := json.Unmarshal(actor, &row.Actor); err != nil {
			return response, fmt.Errorf("decode my review actor: %w", err)
		}
		row.Document.ID = row.ArtifactID
		if root != nil && access.ShowsIssueKey(viewer, *root) {
			row.Root = *root
		}
		if parent := row.ParentIssueKey; parent != nil && !access.ShowsIssueKey(viewer, *parent) {
			row.ParentIssueKey = nil
		}
		if issue != nil {
			row.Project = row.Document.Project
			row.Ref = "dispatch://" + *issue + "/artifact/" + url.PathEscape(row.Document.Slug)
		} else {
			row.Ref = "dispatch://" + row.Document.Project + "/artifact/" + url.PathEscape(row.Document.Slug)
		}
		row.Ref += "@v" + strconv.Itoa(row.Version)
		response.Rows = append(response.Rows, row)
	}
	return response, rows.Err()
}
