package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// myReviewRead is a direct or parent review. It keeps the same review shape as the other
// readers (artifactReviewRead), beside the reviewed document and its address.
type myReviewRead struct {
	artifactReviewRead
	Document model.MyReviewDocument `json:"document"`
	Ref      string                 `json:"ref"`
	Project  string                 `json:"project,omitempty"`
	Root     string                 `json:"root,omitempty"`
}

// myReviewsRead is one offset page of direct document reviews.
type myReviewsRead struct {
	Rows   []myReviewRead `json:"rows"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// listMyReviews lists direct reviews and parent reviews of work assigned to the caller.
// Person reviews that answered an ask already appear in /me/answers.
func (s *server) listMyReviews(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := parseMyAnswersPage(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response, err := s.readMyReviews(r, caller, limit, offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	for index := range response.Rows {
		response.Rows[index].shape(reader)
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, response)
}

// readMyReviews orders across owners like readMyAnswers: recorded time, then the
// global event id. Owner-local review sequences cannot order another owner's
// reviews. A legacy review with no event keeps its stored time and UUID tie break.
// Each row carries every JSON member of model.ArtifactReview. The select names the
// review's columns itself, not docs.ReviewColumns: those unqualified names (id, kind,
// created_at) are ambiguous beside the joined artifacts and events, created_at here
// is the time of the review's event where it has one, and docs.ScanReview scans no
// joined column.
func (s *server) readMyReviews(r *http.Request, caller model.Actor, limit, offset int) (myReviewsRead, error) {
	response := myReviewsRead{Rows: []myReviewRead{}, Limit: limit, Offset: offset}
	filters, err := parseHistoryFilters(r)
	if err != nil {
		return response, err
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	where := filters.where(&args, "ar.project_key", "ar.issue_key", "review.actor->'act'", "coalesce(e.created_at, review.created_at)")
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
 select review.id::text, review.artifact_id::text, review.version, review.state,
        review.kind, review.carries_version, review.actor, review.reason, review.ask_id::text, coalesce(e.created_at, review.created_at),
        review.content_sha256, review.content_sha256_source, review.parent_issue_key,
        ar.project_key, ar.slug, ar.name, ar.issue_key,
        `+historyRoot("ar.issue_key")+`, count(*) over ()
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
 where (
   (review.ask_id is null and review.kind = 'person'
     and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1)
   or (review.kind = 'parent_owner' and user_threads_login(coalesce(child.assignee, p.default_assignee)) = $1)
 ) `+where+`
 order by coalesce(e.created_at, review.created_at) desc, e.id desc nulls last, review.id desc
 limit $2 offset $3`, args...)
	if err != nil {
		return response, err
	}
	defer rows.Close()
	for rows.Next() {
		var row myReviewRead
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
