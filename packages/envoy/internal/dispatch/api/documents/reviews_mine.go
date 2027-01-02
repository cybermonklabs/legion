package documents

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewbasis"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) listMyReviews(w http.ResponseWriter, r *http.Request) {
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
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response, err := readMyReviews(r.Context(), s.Deps.Store.Pool, caller, viewer, filters, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.shapeMyReviews(r.Context(), r, response.Rows)
	routing.WriteJSON(w, http.StatusOK, response)
}

func (s *Server) listMyReviewsV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[ownhistory.V2Query](r)
	filters, err := query.Filters()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var reviews MyReviewsRead
	ctx := r.Context()
	err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var viewer model.Viewer
		if ctx, viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
			return err
		}
		reviews, err = readMyReviews(ctx, tx, caller, viewer, filters, query.Limit, query.Offset)
		if err == nil && len(reviews.Rows) == 0 && query.Offset > 0 {
			var first MyReviewsRead
			first, err = readMyReviews(ctx, tx, caller, viewer, filters, 1, 0)
			reviews.Total = first.Total
		}
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.shapeMyReviews(ctx, r, reviews.Rows)
	routing.WriteJSON(w, http.StatusOK, core.NewPage(reviews.Rows, reviews.Total, query.PageQuery))
}

func (s *Server) shapeMyReviews(ctx context.Context, r *http.Request, rows []MyReviewRead) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		row := &rows[index]
		row.Actor = core.VisibleActor(ctx, row.Document.Project, row.Actor)
		row.ParentIssueKey = core.ShownIssueKey(ctx, row.ParentIssueKey)
		row.Shape(reader)
	}
	reader.Resolve()
}

func readMyReviews(ctx context.Context, q core.Queryer, caller model.Actor, viewer model.Viewer, filters ownhistory.Filters, limit, offset int) (MyReviewsRead, error) {
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	seen := ""
	topIssue, under := refs.IssueWalks(viewer, "$4")
	everyRow := access.SeesEveryRow(viewer)
	if !everyRow {
		args = append(args, access.VisibilityArgument(viewer))
		seen = " and " + access.DocumentClause("ar", "$4")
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
	rows, err := q.Query(ctx, `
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
 select artifact_reviews.id::text, artifact_reviews.artifact_id::text, artifact_reviews.version, artifact_reviews.state,
        artifact_reviews.kind, artifact_reviews.carries_version, artifact_reviews.actor, artifact_reviews.reason,
        artifact_reviews.ask_id::text, artifact_reviews.created_at, artifact_reviews.content_sha256,
        artifact_reviews.content_sha256_source, artifact_reviews.parent_issue_key,
        ar.project_key, ar.slug, ar.name, ar.issue_key,
        `+topIssue("ar.issue_key")+`, (select count(*) from mine), `+reviewbasis.ReviewWithdrawnAtSQL+`
 from mine
 join artifact_reviews on artifact_reviews.id = mine.id
 join artifacts ar on ar.id = artifact_reviews.artifact_id
 left join lateral (
   select id from events where issue_key = ar.issue_key and seq = artifact_reviews.event_seq
   union all
   select id from events
   where ar.issue_key is null and artifact_id = ar.id and seq = artifact_reviews.event_seq
 ) e on true
 where mine.created_at between (select oldest from page) and (select newest from page)
 order by artifact_reviews.created_at desc, e.id desc nulls last, artifact_reviews.id desc
 limit $2 offset $3 - (select count(*) from mine where created_at > (select newest from page))`, args...)
	if err != nil {
		return MyReviewsRead{}, err
	}
	return collectMyReviews(rows, limit, offset)
}

func collectMyReviews(rows pgx.Rows, limit, offset int) (MyReviewsRead, error) {
	defer rows.Close()
	response := MyReviewsRead{Rows: []MyReviewRead{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var row MyReviewRead
		var actor []byte
		var issue, root *string
		if err := rows.Scan(&row.ID, &row.ArtifactID, &row.Version, &row.State, &row.Kind, &row.CarriesVersion,
			&actor, &row.Reason, &row.AskID, &row.CreatedAt, &row.ContentSHA256, &row.ContentSHA256Source, &row.ParentIssueKey,
			&row.Document.Project, &row.Document.Slug, &row.Document.Name, &issue, &root, &response.Total,
			&row.WithdrawnAt); err != nil {
			return response, fmt.Errorf("scan my review: %w", err)
		}
		if err := json.Unmarshal(actor, &row.Actor); err != nil {
			return response, fmt.Errorf("decode my review actor: %w", err)
		}
		row.Document.ID = row.ArtifactID
		if root != nil {
			row.Root = *root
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

type MyReviewRead struct {
	documentkit.ArtifactReviewRead `dispatch:"private"`
	Document                       model.MyReviewDocument `json:"document"`
	Ref                            string                 `json:"ref"`
	Project                        string                 `json:"project,omitempty"`
	Root                           string                 `json:"root,omitempty"`
}

type MyReviewsRead struct {
	Rows   []MyReviewRead `json:"rows"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}
