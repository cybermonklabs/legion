package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const historyOutsider = "outsider@example.com"

var hiddenIssueKey = regexp.MustCompile(`\b` + answersHiddenProject + `-\d+\b`)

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

// The v1 answers read names as an answer's root the top of the chain of issues its caller sees: a
// parent the caller may not see reads as no parent, as the /api/v2 issue list's roots=true reads
// it, so no root names an issue of a project the caller does not see, and root= descends through
// no such issue. A full member HUSH does not list answered under OPEN-1, whose parent is HUSH's
// root issue, and under an OPEN issue whose parent is a HUSH issue under OPEN's other root; the
// /api/v2 answers read and the agreements read name no HUSH issue for that member either. A member
// on HUSH's list (control) reads each chain's whole root and finds its row by it.
func TestTheAnswersReadNamesAsRootTheTopOfTheChainItsCallerSees(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issue := historyIssue(t, handler)
	hiddenRoot := issue(answersHiddenProject, "")
	openUnder := issue(answersOpenProject, hiddenRoot.Key)
	openLeaf := issue(answersOpenProject, openUnder.Key)
	openTop := issue(answersOpenProject, "")
	hiddenMiddle := issue(answersHiddenProject, openTop.Key)
	openBelow := issue(answersOpenProject, hiddenMiddle.Key)
	makeHiddenProjectPrivate(t, database, deps)
	seedMember(t, database, deps, historyOutsider, "full", "")
	seedMember(t, database, deps, answersKeeper, "full", answersHiddenProject)
	type asked struct{ leaf, below string }
	asks := map[string]asked{}
	for _, login := range []string{historyOutsider, answersKeeper} {
		mine := asked{
			leaf:  openAskAs(t, handler, openLeaf.Key, answersAskingSession, "Which way under OPEN's leaf, "+login+"?"),
			below: openAskAs(t, handler, openBelow.Key, answersAskingSession, "Which way under the hidden middle, "+login+"?"),
		}
		for _, ask := range []string{mine.leaf, mine.below} {
			browserAnswer(t, handler, ask, login, "Yes", nil)
			agreeWith(t, handler, login, ask, answerEventIDsOf(t, database, ask)[0], true)
		}
		asks[login] = mine
	}
	rootsOf := func(login, target string) (map[string]string, string) {
		rows, _, body := historyRowsOf(t, answersBrowser(handler, login), target)
		roots := map[string]string{}
		for _, row := range rows {
			roots[row.AskID] = row.Root
		}
		return roots, body
	}
	for _, reader := range []struct {
		login             string
		leafRoot, belowAt string
		found             map[string]int
	}{
		{historyOutsider, openUnder.Key, openBelow.Key,
			map[string]int{hiddenRoot.Key: 0, hiddenMiddle.Key: 0, openTop.Key: 0, openUnder.Key: 1, openBelow.Key: 1}},
		{answersKeeper, hiddenRoot.Key, openTop.Key,
			map[string]int{hiddenRoot.Key: 1, hiddenMiddle.Key: 1, openTop.Key: 1, openUnder.Key: 1, openBelow.Key: 1}},
	} {
		roots, body := rootsOf(reader.login, "/api/v1/me/answers?limit=200")
		mine := asks[reader.login]
		if roots[mine.leaf] != reader.leafRoot || roots[mine.below] != reader.belowAt {
			t.Errorf("%s's answer under %s has root %q and under %s %q, want %q and %q: %s", reader.login, openLeaf.Key,
				roots[mine.leaf], openBelow.Key, roots[mine.below], reader.leafRoot, reader.belowAt, body)
		}
		for root, want := range reader.found {
			if found, _ := rootsOf(reader.login, "/api/v1/me/answers?root="+root); len(found) != want {
				t.Errorf("%s's /api/v1/me/answers?root=%s holds %d rows, want %d", reader.login, root, len(found), want)
			}
		}
	}
	outsider := answersBrowser(handler, historyOutsider)
	for _, read := range answersAccessReads {
		items, total := answersAccessPage(t, outsider, read.path+"?limit=200", read.list)
		joined, _ := json.Marshal(items)
		if keys := hiddenIssueKey.FindAllString(string(joined), -1); len(keys) != 0 || len(items) != 2 || total != 2 {
			t.Errorf("the outsider's %s holds %d items with total %d naming HUSH issues %v, want its 2 and none: %s",
				read.path, len(items), total, keys, joined)
		}
	}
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

// GET /api/v1/me/reviews names as a review's root the top of the chain of issues its caller sees,
// as the answers read does, and names a parent approval's parent issue only where the caller sees
// it, as an issue read names its parent. A full member HUSH does not list reviewed the spec of
// OPEN-1, whose parent is HUSH's root issue, and the spec of an OPEN issue under a HUSH issue under
// OPEN's other root, and holds a parent approval by HUSH's root issue's architect on an OPEN issue
// assigned to it; it reads no HUSH issue, and root= descends through none. A member on HUSH's list
// (control) reads the whole chain's root and the parent issue.
func TestTheReviewsReadNamesNoRootOrParentItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issue := historyIssue(t, handler)
	hiddenRoot := issue(answersHiddenProject, "")
	openTop := issue(answersOpenProject, "")
	hiddenMiddle := issue(answersHiddenProject, openTop.Key)
	makeHiddenProjectPrivate(t, database, deps)
	seedMember(t, database, deps, historyOutsider, "full", "")
	seedMember(t, database, deps, answersKeeper, "full", answersHiddenProject)
	type reviewed struct {
		under, below, approved model.Issue
	}
	reviews := map[string]reviewed{}
	for _, login := range []string{historyOutsider, answersKeeper} {
		mine := reviewed{
			under:    issue(answersOpenProject, hiddenRoot.Key),
			below:    issue(answersOpenProject, hiddenMiddle.Key),
			approved: issue(answersOpenProject, hiddenRoot.Key),
		}
		reviewAs(t, handler, login, mine.under.PrimaryArtifactID)
		reviewAs(t, handler, login, mine.below.PrimaryArtifactID)
		seedExec(t, database, "assign "+mine.approved.Key+" to "+login, `update issues set assignee = $1 where key = $2`, login, mine.approved.Key)
		seedExec(t, database, "a parent approval of "+mine.approved.Key+" by "+hiddenRoot.Key+"'s architect",
			`insert into artifact_reviews (artifact_id, version, state, actor, kind, parent_issue_key)
			values ($1, 1, 'approved', '{"kind":"session","id":"session-parent-architect"}', 'parent_owner', $2)`,
			mine.approved.PrimaryArtifactID, hiddenRoot.Key)
		reviews[login] = mine
	}
	for _, reader := range []struct {
		login                      string
		underRoot, belowRoot, root string
		parent                     *string
		found                      map[string]int
	}{
		{historyOutsider, "", "", "", nil, map[string]int{hiddenRoot.Key: 0, hiddenMiddle.Key: 0, openTop.Key: 0}},
		{answersKeeper, hiddenRoot.Key, openTop.Key, hiddenRoot.Key, &hiddenRoot.Key,
			map[string]int{hiddenRoot.Key: 2, hiddenMiddle.Key: 1, openTop.Key: 1}},
	} {
		mine := reviews[reader.login]
		underRoot, belowRoot, root := reader.underRoot, reader.belowRoot, reader.root
		if reader.login == historyOutsider {
			underRoot, belowRoot, root = mine.under.Key, mine.below.Key, mine.approved.Key
		}
		read := answersBrowser(handler, reader.login)
		rows, total, body := historyRowsOf(t, read, "/api/v1/me/reviews?limit=200")
		if total != 3 || len(rows) != 3 {
			t.Fatalf("%s reads %d reviews with total %d, want its 3: %s", reader.login, len(rows), total, body)
		}
		byArtifact := map[string]historyRow{}
		for _, row := range rows {
			byArtifact[row.ArtifactID] = row
		}
		under, below, approved := byArtifact[mine.under.PrimaryArtifactID], byArtifact[mine.below.PrimaryArtifactID], byArtifact[mine.approved.PrimaryArtifactID]
		if under.Root != underRoot || below.Root != belowRoot || approved.Root != root {
			t.Errorf("%s's reviews have roots %q, %q and %q, want %q, %q and %q: %s", reader.login, under.Root, below.Root, approved.Root,
				underRoot, belowRoot, root, body)
		}
		if (approved.ParentIssueKey == nil) != (reader.parent == nil) || reader.parent != nil && *approved.ParentIssueKey != *reader.parent {
			t.Errorf("%s's parent approval names parent_issue_key %v, want %v: %s", reader.login, approved.ParentIssueKey, reader.parent, body)
		}
		if reader.login == historyOutsider {
			if keys := hiddenIssueKey.FindAllString(body, -1); len(keys) != 0 {
				t.Errorf("the outsider's reviews name HUSH issues %v: %s", keys, body)
			}
		}
		for key, want := range reader.found {
			if found, _, foundBody := historyRowsOf(t, read, "/api/v1/me/reviews?root="+key); len(found) != want {
				t.Errorf("%s's /api/v1/me/reviews?root=%s holds %d rows, want %d: %s", reader.login, key, len(found), want, foundBody)
			}
		}
	}
}

// A restricted member is refused the four history reads by the sight gate, which serves them to
// no restricted member: 403 RESTRICTED_MEMBER whose message names the route as served to none, the
// refusal every sightOpenOnly row gives. Only the message is new; a restricted member was refused
// these routes before (sightUntilPrivate). The test logs each body, so its run shows the bytes.
func TestTheHistoryReadsAreServedToNoRestrictedMember(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject)
	const restricted = "restricted@example.com"
	seedMember(t, database, deps, restricted, "restricted", answersOpenProject)
	for _, route := range []string{"/api/v1/me/answers", "/api/v2/me/answers", "/api/v1/me/agreements", "/api/v1/me/reviews"} {
		response := dispatchRequest(t, handler, http.MethodGet, route, nil, restricted)
		body := response.Body.String()
		t.Logf("GET %s as a restricted member: %d %s", route, response.Code, body)
		if response.Code != http.StatusForbidden || !strings.Contains(body, "RESTRICTED_MEMBER") ||
			!strings.Contains(body, "GET "+route+" is served to no restricted member") {
			t.Errorf("GET %s as a restricted member answered %d %s, want 403 RESTRICTED_MEMBER naming the route as served to no restricted member",
				route, response.Code, body)
		}
	}
}
