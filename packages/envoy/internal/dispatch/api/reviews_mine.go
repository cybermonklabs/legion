package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	response, err := s.readMyReviews(r, caller, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	_, atCut := asof.CutFrom(r.Context())
	for index := range response.Rows {
		row := &response.Rows[index]
		row.Shape(reader)
		if atCut && row.ContentSHA256Source != nil && *row.ContentSHA256Source == "backfill" {
			place := asof.ElementsOf("/rows")(index)
			asof.LeaveOut(r.Context(), place+"/content_sha256", place+"/content_sha256_source")
		}
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, response)
}

func (s *server) readMyReviews(r *http.Request, caller model.Actor, limit, offset int) (core.MyReviewsRead, error) {
	filters, err := ownhistory.Parse(r)
	if err != nil {
		return core.MyReviewsRead{}, err
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	_, atCut := asof.CutFrom(r.Context())
	at := "review.created_at"
	if atCut {
		at = myReviewAtCut
	}
	where := filters.Where(&args, ownhistory.Columns{
		Project: "ar.project_key", Issue: "ar.issue_key",
		ActRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", TokenName: "review.actor->'act'->>'token_name'",
		At: at,
	}, refs.IssuesUnder)
	if atCut {
		rows, err := s.Deps.Store.Pool.Query(r.Context(), myReviewsAtCut(where), args...)
		if err != nil {
			return core.MyReviewsRead{}, err
		}
		return collectMyReviews(rows, limit, offset, true)
	}
	ownDocument := ""
	if filters.ByPlace() {
		ownDocument = "join artifacts ar on ar.id = review.artifact_id"
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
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
	return collectMyReviews(rows, limit, offset, false)
}

const myReviewAtCut = `coalesce(e.created_at, review.created_at)`

func myReviewsAtCut(where string) string {
	const direct = `(review.ask_id is null and review.kind = 'person'
		and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1)`
	return `with eligible as materialized (
   select review.*, ar.project_key, ar.slug, ar.name, ar.issue_key,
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
        page.project_key, page.slug, page.name, page.issue_key, ` + refs.TopIssueOf("page.issue_key") + `,
        counted.total, counted.incomplete
 from counted left join page on true
 order by page.at desc, page.event_id desc nulls last, page.id desc`
}

func collectMyReviews(rows pgx.Rows, limit, offset int, atCut bool) (core.MyReviewsRead, error) {
	defer rows.Close()
	response := core.MyReviewsRead{Rows: []core.MyReviewRead{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var row core.MyReviewRead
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
