package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestMyReviewsFilters(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	root := createInteractionIssue(t, handler, "TEST", "Review root", "A spec")
	child := createAnswerListIssue(t, handler, "Review child")
	other := createInteractionIssue(t, handler, "OTHER", "Other review", "A spec")
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": root.Key}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("parent: %d %s", response.Code, response.Body)
	}
	standalone := createProjectDocument(t, handler, "OTHER", "Independent review", "# Review\n")
	token := mintPersonalToken(t, handler, "alice", "review-reader", []string{model.ScopePerson, model.ScopeApprove})
	var reviews []model.ArtifactReview
	for index, artifact := range []string{root.PrimaryArtifactID, child.PrimaryArtifactID, other.PrimaryArtifactID, standalone.ID} {
		body := map[string]any{"state": "changes_requested", "reason": "Keep the reason"}
		var response *httptest.ResponseRecorder
		if index == 1 {
			response = agentRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", body, token.Token)
		} else {
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", body, "alice")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("review: %d %s", response.Code, response.Body)
		}
		reviews = append(reviews, decodeBody[model.ArtifactReview](t, response))
	}
	// An approval made through an ask belongs to /me/answers, not to this list.
	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+other.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request: %d %s", requested.Code, requested.Body)
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+other.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("approve ask: %d %s", response.Code, response.Body)
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+standalone.ID+"/reviews", map[string]any{"state": "approved"}, "bob"); response.Code != http.StatusCreated {
		t.Fatalf("bob review: %d %s", response.Code, response.Body)
	}
	require := func(query string, indices ...int) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, response.Code, response.Body)
		}
		var page struct {
			Rows []struct {
				model.ArtifactReview
				Document           struct{ ID, Name, Project, Slug string }
				Project, Root, Ref string
			}
			Total, Limit, Offset int
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Rows) != len(indices) || page.Total != len(indices) {
			t.Fatalf("%s: %s; want %d rows", query, response.Body, len(indices))
		}
		for index, want := range indices {
			row := page.Rows[index]
			if row.ID != reviews[want].ID || row.Document.ID != row.ArtifactID || row.Document.Name == "" || row.Document.Project == "" || row.Document.Slug == "" || row.State != "changes_requested" || row.Version != 1 || row.Actor.ID != "alice" || row.Ref == "" || row.CreatedAt.IsZero() {
				t.Fatalf("%s row = %+v want %s", query, row, reviews[want].ID)
			}
			if want == 1 && (row.Actor.Act == nil || row.Actor.Act.TokenName != "review-reader" || row.Root != root.Key || row.Project != "TEST") {
				t.Fatalf("review provenance/tree = %+v", row)
			}
		}
	}
	require("", 3, 2, 1, 0)
	require("?root="+root.Key, 1, 0)
	require("?root="+child.Key, 1)
	require("?through_token=no", 3, 2, 0)
	require("?since="+url.QueryEscape(reviews[2].CreatedAt.Format(time.RFC3339Nano)), 3, 2)
	require("?until="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano)), 1, 0)
	require("?since="+url.QueryEscape(reviews[2].CreatedAt.Add(time.Nanosecond).Format(time.RFC3339Nano)), 3)
	require("?until="+url.QueryEscape(reviews[1].CreatedAt.Add(-time.Nanosecond).Format(time.RFC3339Nano)), 0)
	require("?project=TEST&project=OTHER", 3, 2, 1, 0)
	require("?through_token=yes", 1)
	require("?through_token=review-reader", 1)
	require("?project=OTHER", 3, 2)
	require("?root="+child.Key+"&through_token=yes", 1)
	require("?project=TEST&root="+root.Key+"&through_token=review-reader&since="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano))+"&until="+url.QueryEscape(reviews[1].CreatedAt.Format(time.RFC3339Nano)), 1)
	for _, query := range []string{"?project=NONE", "?root=TEST-999999", "?through_token=absent", "?since=2099-01-01T00:00:00Z"} {
		require(query)
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews?since=bad", nil, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("bad time: %d %s", response.Code, response.Body)
	}
	if response := sessionRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil); response.Code != http.StatusForbidden {
		t.Fatalf("shared credential: %d %s", response.Code, response.Body)
	}
}

func TestMyReviewsOrderMatchesAnswersAcrossOwners(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	busy := createInteractionIssue(t, handler, "TEST", "Owner with older activity", "A spec")
	quiet := createAnswerListIssue(t, handler, "Owner with newer review")
	for range 5 {
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+busy.Key+"/comments", map[string]any{"body": "Older activity"}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("activity: %d %s", written.Code, written.Body)
		}
	}
	review := func(artifact string) model.ArtifactReview {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("review: %d %s", response.Code, response.Body)
		}
		return decodeBody[model.ArtifactReview](t, response)
	}
	old, newer := review(busy.PrimaryArtifactID), review(quiet.PrimaryArtifactID)
	var oldSeq, newSeq, oldEvent, newEvent int64
	for _, entry := range []struct {
		review     model.ArtifactReview
		owner      string
		seq, event *int64
	}{
		{old, busy.Key, &oldSeq, &oldEvent}, {newer, quiet.Key, &newSeq, &newEvent},
	} {
		if err := database.Pool.QueryRow(t.Context(), `select r.event_seq, e.id
			from artifact_reviews r join events e on e.issue_key=$2 and e.seq=r.event_seq where r.id=$1`,
			entry.review.ID, entry.owner).Scan(entry.seq, entry.event); err != nil {
			t.Fatal(err)
		}
	}
	if oldSeq <= newSeq || oldEvent >= newEvent {
		t.Fatalf("fixture cannot detect owner-local ordering: old=(%d,%d) newer=(%d,%d)", oldSeq, oldEvent, newSeq, newEvent)
	}
	want := []string{newer.ID, old.ID}
	requireOrder := func() {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("history: %d %s", response.Code, response.Body)
		}
		page := decodeBody[struct {
			Rows []model.ArtifactReview `json:"rows"`
		}](t, response)
		got := make([]string, len(page.Rows))
		for index, row := range page.Rows {
			got[index] = row.ID
		}
		if !slices.Equal(got, want) {
			t.Fatalf("review order=%v want newer owner first %v", got, want)
		}
	}
	requireOrder()
	// Equal recorded times use the same global event-id tie break as /me/answers.
	// Reverse UUID order so random review ids cannot make a broken query pass.
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for index, entry := range []struct {
		review, id string
		event      int64
	}{
		{old.ID, "ffffffff-ffff-4fff-8fff-fffffffffff0", oldEvent},
		{newer.ID, "00000000-0000-4000-8000-000000000010", newEvent},
	} {
		if _, err := database.Pool.Exec(t.Context(), `update artifact_reviews set id=$2, created_at=$3 where id=$1`, entry.review, entry.id, at); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update events set created_at=$2 where id=$1`, entry.event, at); err != nil {
			t.Fatal(err)
		}
		want[1-index] = entry.id
	}
	requireOrder()
}

// A review Dispatch carried forward is listed with carries_version, the version of the approval it
// carries, as the document's own review list (GET /api/v1/artifacts/{id}/reviews) serves it, and a
// review that is no carry is listed with carries_version null, the key present. The carry is made
// by the steps of TestARewordOfAnAnsweredBlockDoesNotCarryAndTheDecidedWordingWrittenBackDoes:
// alice approves version 2 from the header with no approval request open, her answers to the ask
// blocks write later versions, and Dispatch carries her approval to version 4 with no ask. Both
// reviews are hers and answer no ask, so both are rows of her /me/reviews. The committed /api/v1
// document declares the key on every row and requires it.
func TestMyReviewsAnswersACarriedReviewsCarriesVersion(t *testing.T) {
	t.Parallel()
	handler, _, documents := settlingCarryDocuments(t, pastTheRun)
	issue := createInteractionIssue(t, handler, "TEST", "Reword under the answer", "Context\n\n"+regionAsk)
	asks := settledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
	answerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)
	insertDecisionMarkdown(t, handler, issue.PrimaryArtifactID, waveAsk, 2)
	for id, ask := range settledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"}) {
		asks[id] = ask
	}
	approveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)
	answerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	reviseDocument(t, handler, issue.PrimaryArtifactID, "Which region goes first?", "Which region goes last?", 3)
	settledVersion(t, handler, documents, issue.PrimaryArtifactID, 4)
	carried := requireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 4, 2, attributeRemovalSentence(2), nil)
	served := documentReviews(t, handler, issue.PrimaryArtifactID)
	if len(served) != 2 || served[0].ID != carried.ID || served[1].Version != 2 || served[1].CarriesVersion != nil {
		t.Fatalf("document reviews = %+v, want the carry of version 4 over alice's approval of version 2, which carries nothing", served)
	}
	approval := served[1]

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("/me/reviews: %d %s", listed.Code, listed.Body)
	}
	page := decodeBody[struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}](t, listed)
	rows := make(map[string]map[string]json.RawMessage, len(page.Rows))
	for _, row := range page.Rows {
		rows[string(row["id"])] = row
	}
	carriedRow, approvalRow := rows[strconv.Quote(carried.ID)], rows[strconv.Quote(approval.ID)]
	if len(page.Rows) != 2 || carriedRow == nil || approvalRow == nil {
		t.Fatalf("/me/reviews = %s, want alice's approval %s of version 2 and its carry %s to version 4", listed.Body, approval.ID, carried.ID)
	}
	if got, want := carriesVersionOf(t, "/me/reviews's carried review of version 4", carriedRow), strconv.Itoa(*carried.CarriesVersion); got != want {
		t.Errorf("/me/reviews answers carries_version %s on the carried review of version 4, want %s, which GET /api/v1/artifacts/{id}/reviews serves for it", got, want)
	}
	if got := carriesVersionOf(t, "/me/reviews's approval of version 2", approvalRow); got != "null" {
		t.Errorf("/me/reviews answers carries_version %s on alice's approval of version 2, which is no carry, want null", got)
	}

	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(committedOpenAPI(t), &document); err != nil {
		t.Fatalf("decode the committed document: %v", err)
	}
	row := document.Components.Schemas["MyReviewRow"]
	if _, declared := row.Properties["carries_version"]; !declared || !slices.Contains(row.Required, "carries_version") {
		t.Errorf("the committed /api/v1 document's MyReviewRow declares carries_version: %t, and requires %v, want carries_version declared and required", declared, row.Required)
	}
}
