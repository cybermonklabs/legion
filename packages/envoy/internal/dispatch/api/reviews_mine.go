package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) listMyReviews(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := core.ParseMyAnswersPage(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response, err := s.readMyReviews(r, caller, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	for index := range response.Rows {
		row := &response.Rows[index]
		row.Shape(reader)
		if _, atCut := asof.CutFrom(r.Context()); atCut && row.ContentSHA256Source != nil && *row.ContentSHA256Source == "backfill" {
			place := core.ElementsOf("/rows")(index)
			core.LeaveOut(r.Context(), place+"/content_sha256", place+"/content_sha256_source")
		}
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, response)
}

func (s *server) readMyReviews(r *http.Request, caller model.Actor, limit, offset int) (core.MyReviewsRead, error) {
	response := core.MyReviewsRead{Rows: []core.MyReviewRead{}, Limit: limit, Offset: offset}
	filters, err := parseHistoryFilters(r)
	if err != nil {
		return response, err
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	where := filters.where(&args, historyColumns{
		project: "ar.project_key", issue: "ar.issue_key",
		actRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", tokenName: "review.actor->'act'->>'token_name'",
		at: "coalesce(e.created_at, review.created_at)",
	})
	statement := myReviewsPresent(where)
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		statement = myReviewsAtCut(where)
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), statement, args...)
	if err != nil {
		return response, err
	}
	defer rows.Close()
	for rows.Next() {
		var incomplete bool
		if rows.RawValues()[2] == nil {
			dest := make([]any, len(rows.RawValues()))
			dest[0], dest[1] = &response.Total, &incomplete
			if err := rows.Scan(dest...); err != nil {
				return response, err
			}
			if incomplete {
				return response, core.Errorf(apicode.AsOfNotServed, "the historical records do not determine the reviews in this window or their assignment")
			}
			continue
		}
		var row core.MyReviewRead
		var actor []byte
		var issue, root *string
		if err := rows.Scan(&response.Total, &incomplete, &row.ID, &row.ArtifactID, &row.Version, &row.State, &row.Kind, &row.CarriesVersion,
			&actor, &row.Reason, &row.AskID, &row.CreatedAt, &row.ContentSHA256, &row.ContentSHA256Source, &row.ParentIssueKey,
			&row.Document.Project, &row.Document.Slug, &row.Document.Name, &issue, &root); err != nil {
			return response, fmt.Errorf("scan my review: %w", err)
		}
		if incomplete {
			return response, core.Errorf(apicode.AsOfNotServed, "the historical records do not determine the reviews in this window or their assignment")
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

const myDirectReview = `(review.ask_id is null and review.kind = 'person'
	and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1)`
const myParentReview = `user_threads_login(coalesce(child.assignee, p.default_assignee)) = $1`
const myReviewAt = `coalesce(e.created_at, review.created_at)`

const myReviewsFrom = `
 from artifact_reviews review
 join artifacts ar on ar.id = review.artifact_id
 left join issues child on child.key = ar.issue_key
 left join projects p on p.key = ar.project_key
 left join lateral (
   select id, created_at from events where issue_key = ar.issue_key and seq = review.event_seq
   union all
   select id, created_at from events
   where ar.issue_key is null and artifact_id = ar.id and seq = review.event_seq
 ) e on true`

func myReviewsPresent(where string) string {
	return `select count(*) over (), false,
        review.id::text, review.artifact_id::text, review.version, review.state,
        review.kind, review.carries_version, review.actor, review.reason, review.ask_id::text, ` + myReviewAt + `,
        review.content_sha256, review.content_sha256_source, review.parent_issue_key,
        ar.project_key, ar.slug, ar.name, ar.issue_key, ` + historyRoot("ar.issue_key") +
		myReviewsFrom + ` where (` + myDirectReview + ` or (review.kind = 'parent_owner' and ` + myParentReview + `)) ` + where + `
 order by ` + myReviewAt + ` desc, e.id desc nulls last, review.id desc
 limit $2 offset $3`
}

func myReviewsAtCut(where string) string {
	return `with eligible as materialized (
   select review.*, ar.project_key, ar.slug, ar.name, ar.issue_key,
          ` + myReviewAt + ` as at, e.id as event_id,
          case when review.event_seq is not null and e.id is null then null
               when review.kind = 'parent_owner' then (` + myParentReview + `)
               else true end as mine` +
		myReviewsFrom + `
   where (` + myDirectReview + ` or review.kind = 'parent_owner') ` + where + `
 ), counted as (
   select count(*) filter (where mine) as total, coalesce(bool_or(mine is null), false) as incomplete
   from eligible
 ), page as (
   select * from eligible where mine
   order by at desc, event_id desc nulls last, id desc limit $2 offset $3
 )
 select counted.total, counted.incomplete, page.id::text, page.artifact_id::text, page.version, page.state,
        page.kind, page.carries_version, page.actor, page.reason, page.ask_id::text, page.at,
        page.content_sha256, page.content_sha256_source, page.parent_issue_key,
        page.project_key, page.slug, page.name, page.issue_key, ` + historyRoot("page.issue_key") + `
 from counted left join page on true
 order by page.at desc, page.event_id desc nulls last, page.id desc`
}
