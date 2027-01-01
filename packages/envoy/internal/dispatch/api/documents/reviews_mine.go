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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	core.WriteJSON(w, http.StatusOK, response)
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
	err = legionkit.Of(s.Server).InReadSnapshot(ctx, func(tx pgx.Tx) error {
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
	core.WriteJSON(w, http.StatusOK, core.NewPage(reviews.Rows, reviews.Total, query.PageQuery))
}

func (s *Server) shapeMyReviews(ctx context.Context, r *http.Request, rows []MyReviewRead) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	_, atCut := asof.CutFrom(ctx)
	for index := range rows {
		row := &rows[index]
		row.Actor = core.VisibleActor(ctx, row.Document.Project, row.Actor)
		row.ParentIssueKey = core.ShownIssueKey(ctx, row.ParentIssueKey)
		row.Shape(reader)
		if atCut && row.ContentSHA256Source != nil && *row.ContentSHA256Source == "backfill" {
			place := asof.ElementsOf("/rows")(index)
			asof.LeaveOut(ctx, place+"/content_sha256", place+"/content_sha256_source")
		}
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
	_, atCut := asof.CutFrom(ctx)
	at := "review.created_at"
	if atCut {
		at = myReviewAtCut
	}
	where := seen + filters.Where(&args, ownhistory.Columns{
		Project: "ar.project_key", Issue: "ar.issue_key",
		ActRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", TokenName: "review.actor->'act'->>'token_name'",
		At: at,
	}, under)
	if atCut {
		rows, err := q.Query(ctx, myReviewsAtCut(where, topIssue("page.issue_key")), args...)
		if err != nil {
			return MyReviewsRead{}, err
		}
		return collectMyReviews(rows, limit, offset, true)
	}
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
 select review.id::text, review.artifact_id::text, review.version, review.state,
        review.kind, review.carries_version, review.actor, review.reason, review.ask_id::text, review.created_at,
        review.content_sha256, review.content_sha256_source, review.parent_issue_key,
        ar.project_key, ar.slug, ar.name, ar.issue_key,
        `+topIssue("ar.issue_key")+`, (select count(*) from mine)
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
		return MyReviewsRead{}, err
	}
	return collectMyReviews(rows, limit, offset, false)
}

const myReviewAtCut = `coalesce(e.created_at, review.created_at)`

func myReviewsAtCut(where, root string) string {
	const direct = `(review.ask_id is null and review.kind = 'person'
		and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1)`
	return `with eligible as materialized (
   select review.id, review.artifact_id, review.version, review.state, review.kind,
          review.carries_version, review.actor, review.reason, review.ask_id,
          review.content_sha256, review.content_sha256_source, review.parent_issue_key,
          ar.project_key, ar.slug, ar.name, ar.issue_key,
          ` + myReviewAtCut + ` as at, e.id as event_id,
          case when review.kind = 'parent_owner'
               then user_threads_login(coalesce(child.assignee, p.default_assignee)) = $1
               else true end as mine
   from artifact_reviews review
   join artifacts ar on ar.id = review.artifact_id
   left join issues child on child.key = ar.issue_key
   left join projects p on p.key = ar.project_key
   left join lateral (
     select id, created_at from events where issue_key = ar.issue_key and seq = review.event_seq
     union all
     select id, created_at from events
     where ar.issue_key is null and artifact_id = ar.id and seq = review.event_seq
   ) e on true
   where (` + direct + ` or review.kind = 'parent_owner')
     and (review.event_seq is null or e.id is not null) ` + where + `
 ), counted as (
   select count(*) filter (where mine) as total, coalesce(bool_or(mine is null), false) as incomplete
   from eligible
 ), page as (
   select * from eligible where mine
   order by at desc, event_id desc nulls last, id desc limit $2 offset $3
 )
 select page.id::text, page.artifact_id::text, page.version, page.state,
        page.kind, page.carries_version, page.actor, page.reason, page.ask_id::text, page.at,
        page.content_sha256, page.content_sha256_source, page.parent_issue_key,
        page.project_key, page.slug, page.name, page.issue_key, ` + root + `,
        counted.total, counted.incomplete
 from counted left join page on true
 order by page.at desc, page.event_id desc nulls last, page.id desc`
}

func collectMyReviews(rows pgx.Rows, limit, offset int, atCut bool) (MyReviewsRead, error) {
	defer rows.Close()
	response := MyReviewsRead{Rows: []MyReviewRead{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var row MyReviewRead
		var actor []byte
		var issue, root *string
		dest := []any{&row.ID, &row.ArtifactID, &row.Version, &row.State, &row.Kind, &row.CarriesVersion,
			&actor, &row.Reason, &row.AskID, &row.CreatedAt, &row.ContentSHA256, &row.ContentSHA256Source, &row.ParentIssueKey,
			&row.Document.Project, &row.Document.Slug, &row.Document.Name, &issue, &root, &response.Total}
		var incomplete bool
		countOnly := atCut && rows.RawValues()[0] == nil
		if countOnly {
			clear(dest[:len(dest)-1])
		}
		if atCut {
			dest = append(dest, &incomplete)
		}
		if err := rows.Scan(dest...); err != nil {
			return response, fmt.Errorf("scan my review: %w", err)
		}
		if incomplete {
			return response, core.Errorf(apicode.AsOfNotServed, "the historical records do not determine the reviews in this window or their assignment")
		}
		if countOnly {
			continue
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
