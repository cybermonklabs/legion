package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenReviews) }

func seedHiddenReviews(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	for _, login := range []string{sightOutsider, sightControl} {
		reviewed := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+f.hidden.document+"/reviews",
			map[string]any{"state": "changes_requested", "reason": "Keep HIDDEN's notes, " + login}, login)
		wantStatus(t, login+" reviews HIDDEN's document", reviewed, http.StatusCreated)
		f.walkMarkers = append(f.walkMarkers, decodeBody[model.ArtifactReview](t, reviewed).ID)
	}
}

func historyIssue(t *testing.T, handler http.Handler) func(project, parent string) model.Issue {
	return func(project, parent string) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": project + " work under " + parent, "spec": "A spec", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"))
	}
}

func makeHiddenProjectPrivate(t *testing.T, database *store.Store, deps Deps) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make HUSH private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, answersHiddenProject, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, answersHiddenProject, model.ProjectPrivate, by)
		return err
	})
}

type historyRow struct {
	AskID          string  `json:"ask_id"`
	ArtifactID     string  `json:"artifact_id"`
	Kind           string  `json:"kind"`
	Root           string  `json:"root"`
	ParentIssueKey *string `json:"parent_issue_key"`
}

func historyRowsOf(t *testing.T, read answersReader, target string) ([]historyRow, int, string) {
	t.Helper()
	response := read(t, target)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var page struct {
		Rows  []historyRow `json:"rows"`
		Total int          `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v (%s)", target, err, response.Body.String())
	}
	return page.Rows, page.Total, response.Body.String()
}

func reviewAs(t *testing.T, handler http.Handler, login, artifact string) string {
	t.Helper()
	reviewed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Keep the notes"}, login)
	wantStatus(t, login+" reviews "+artifact, reviewed, http.StatusCreated)
	return decodeBody[model.ArtifactReview](t, reviewed).ID
}

// GET /api/v1/me/reviews lists and counts a review only while the caller's credential sees its
// document's project. A full member who reviewed two documents of HUSH and one of OPEN while on
// HUSH's list and was then taken off it reads the OPEN review alone, with total 1, on every page;
// a person token that does not list HUSH reads none of the keeper's HUSH reviews; the keeper at a
// browser and through a token listing HUSH (control) reads both.
func TestTheReviewsReadHoldsEachRowToTheProjectsItsCallerSees(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issue := historyIssue(t, handler)
	openIssue, hiddenIssue := issue(answersOpenProject, ""), issue(answersHiddenProject, "")
	hiddenDocument := createProjectDocument(t, handler, answersHiddenProject, "hush-review.md", "# Notes\n")
	makeHiddenProjectPrivate(t, database, deps)
	seedMember(t, database, deps, answersLeaver, "full", answersHiddenProject)
	seedMember(t, database, deps, answersKeeper, "full", answersHiddenProject)
	hidden := []string{answersHiddenProject, hiddenIssue.PrimaryArtifactID, hiddenDocument.ID, hiddenDocument.Slug}
	leaverOpen := reviewAs(t, handler, answersLeaver, openIssue.PrimaryArtifactID)
	hidden = append(hidden, reviewAs(t, handler, answersLeaver, hiddenIssue.PrimaryArtifactID), reviewAs(t, handler, answersLeaver, hiddenDocument.ID))
	keeperOpen := reviewAs(t, handler, answersKeeper, openIssue.PrimaryArtifactID)
	keeperHidden := reviewAs(t, handler, answersKeeper, hiddenIssue.PrimaryArtifactID)
	hidden = append(hidden, keeperHidden)
	mint := func(name string, projects ...string) string {
		minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": name, "scopes": []string{model.ScopePerson}, "projects": projects,
		}, answersKeeper)
		wantStatus(t, "mint the keeper's "+name+" token", minted, http.StatusCreated)
		return decodeBody[agentTokenResponse](t, minted).Token
	}
	openOnly, both := mint("keeper-open-only", answersOpenProject), mint("keeper-open-and-private", answersOpenProject, answersHiddenProject)
	held := func(body string) []string {
		var found []string
		for _, marker := range hidden {
			if regexp.MustCompile(regexp.QuoteMeta(marker)).MatchString(body) {
				found = append(found, marker)
			}
		}
		return found
	}
	leaver := answersBrowser(handler, answersLeaver)
	if rows, _, body := historyRowsOf(t, leaver, "/api/v1/me/reviews?limit=200"); len(rows) != 3 || len(held(body)) == 0 {
		t.Fatalf("UNKNOWN: while on HUSH's list the leaver reads %d reviews and nothing of HUSH: %s", len(rows), body)
	}
	if removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/"+answersHiddenProject+"/access/persons/"+answersLeaver,
		nil, "alice"); removed.Code != http.StatusOK {
		t.Fatalf("take the leaver off HUSH's list: status=%d body=%s", removed.Code, removed.Body.String())
	}
	for _, reader := range []struct {
		name string
		read answersReader
		want []string
	}{
		{"the leaver", leaver, []string{leaverOpen}},
		{"the keeper's token listing OPEN alone", answersToken(handler, openOnly), []string{keeperOpen}},
	} {
		rows, total, body := historyRowsOf(t, reader.read, "/api/v1/me/reviews?limit=200")
		if found := held(body); len(found) != 0 || total != len(reader.want) || len(rows) != len(reader.want) {
			t.Errorf("%s reads %d reviews with total %d holding %v of HUSH, want only %v: %s", reader.name, len(rows), total, found, reader.want, body)
		}
		for offset := 0; offset <= len(reader.want); offset++ {
			page, pageTotal, pageBody := historyRowsOf(t, reader.read, "/api/v1/me/reviews?limit=1&offset="+strconv.Itoa(offset))
			wantTotal := len(reader.want)
			if offset == len(reader.want) {
				wantTotal = 0
			}
			if len(held(pageBody)) != 0 || pageTotal != wantTotal || len(page) != min(1, len(reader.want)-offset) {
				t.Errorf("%s's reviews at offset %d = %s, want %d rows with total %d and nothing of HUSH", reader.name, offset, pageBody,
					min(1, len(reader.want)-offset), wantTotal)
			}
		}
		if rows, total, body := historyRowsOf(t, reader.read, "/api/v1/me/reviews?project="+answersHiddenProject); len(rows) != 0 || total != 0 {
			t.Errorf("%s's /api/v1/me/reviews?project=HUSH = %s, want none", reader.name, body)
		}
	}
	for name, read := range map[string]answersReader{
		"browser":                     answersBrowser(handler, answersKeeper),
		"token listing OPEN and HUSH": answersToken(handler, both),
	} {
		if rows, total, body := historyRowsOf(t, read, "/api/v1/me/reviews?limit=200"); len(rows) != 2 || total != 2 || len(held(body)) == 0 {
			t.Errorf("the keeper's %s reads %d reviews with total %d, want both, the HUSH one among them: %s", name, len(rows), total, body)
		}
	}
}
