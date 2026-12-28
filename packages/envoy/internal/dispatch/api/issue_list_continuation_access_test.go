package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestALaterPageNeedsEveryProjectItsFirstPagesReaderSaw reads continued lists of AccessTree as one
// person signed in, who sees both projects, and then sends their links with a token of the same
// person that does not see the private one. On both routes the list is read with no filter and with
// a filter that names an issue of the private project (parent=, ancestor=), reaches its issues
// through one (advances=), or turns on whether the reader sees an issue's parent (roots=true).
// parent= is also read beside route_status=, whose keys a statement of its own keeps. Where the
// token's own list of the same query is another, the kept one would tell it of the private
// project's issues.
//
// Every later page the token asks for, of every one of these lists, answers one and the same 410
// that names no project, wherever its place lies and whatever its filters: at the next place, at the
// list's last, at its end, past its end, and with a filter changed. So no answer tells a list from
// another, nor its length. The person signed in then reads that same list to its end, and goes on
// with each list that the token began, since it sees all that the token saw.
func TestALaterPageNeedsEveryProjectItsFirstPagesReaderSaw(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update issues set route = $1, closed_at = null, status = case when closed_at is null then status else 'todo' end
	`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route and open each issue, since route_status= lists the open ones: %v", err)
	}
	roster.set("ses_continuation_live", continuationLiveRole)
	handler := newContinuationRig(t, database, listenerURL).handler
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "a reader of the public project", "scopes": []string{model.ScopePerson}, "projects": []string{corpus.PublicProject},
	}, corpus.Member)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's token for %s: status=%d body=%s", corpus.Member, corpus.PublicProject, minted.Code, minted.Body.String())
	}
	signedIn := signedInAs(handler, corpus.Member)
	narrower := bearing(handler, decodeBody[agentTokenResponse](t, minted).Token, "192.0.2.30:40000", "continuation-test/narrower-token")

	readPage := func(t *testing.T, send pageSender, target string) (*httptest.ResponseRecorder, v2IssueListTestPage) {
		t.Helper()
		resp := send(t, target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		return resp, decodeV2IssueListPage(t, resp)
	}
	publicPath := "/api/v2/projects/" + corpus.PublicProject + "/issues"
	var answer string
	for _, route := range []string{"/api/v2/issues", publicPath} {
		for _, query := range []string{
			"limit=250",
			"parent=" + corpus.HiddenMiddle + "&limit=1",
			"parent=" + corpus.HiddenMiddle + "&route_status=" + model.RouteLive + "&limit=1",
			"ancestor=" + corpus.HiddenMiddle + "&limit=20",
			"advances=access-03&limit=20",
			"roots=true&limit=1",
		} {
			t.Run(route+"?"+query, func(t *testing.T) {
				first := route + "?" + query + "&continuation=true"
				resp, page := readPage(t, signedIn, first)
				total := *page.Total
				ownIsAnother := route != publicPath || query != "limit=250"
				ownResp, own := readPage(t, narrower, first)
				if (*own.Total != total) != ownIsAnother {
					t.Fatalf("control: the narrower token's own list holds %d issues and the kept one %d, want them to differ: %t", *own.Total, total, ownIsAnother)
				}
				if len(own.Items) < *own.Total {
					ownNext, _ := nextTargetOf(t, ownResp)
					readPage(t, signedIn, ownNext)
				}
				next, token := nextTargetOf(t, resp)
				at := func(place int) string {
					return withToken(t, next, token, continuation.Token{ID: token.ID, Place: uint32(place), Expires: token.Expires})
				}

				for _, page := range []struct{ what, target string }{
					{"the next page", next},
					{"the last page", at(total - 1)},
					{"a page at the list's end", at(total)},
					{"a page past the list's end", at(total + 1000)},
					{"the next page with a filter changed", targetWith(t, next, "status", "done")},
				} {
					later := narrower(t, page.target)
					requireListRefusal(t, page.what+" as the narrower token", later, http.StatusGone, apicode.PageTokenExpired)
					if answer == "" {
						answer = later.Body.String()
					}
					if later.Body.String() != answer || strings.Contains(answer, corpus.PrivateProject) {
						t.Errorf("%s answers %s, want what every refused page answers, %s, without %s", page.what, later.Body.String(), answer, corpus.PrivateProject)
					}
				}

				read := pageKeys(page)
				for hasNextLink(resp) {
					target, _ := nextTargetOf(t, resp)
					resp, page = readPage(t, signedIn, target)
					read = append(read, pageKeys(page)...)
				}
				if kept := readStoredContinuation(t, database, token.ID).keptKeys(); !slices.Equal(read, kept) {
					t.Errorf("the person signed in reads %v of the list the token was refused, want the whole kept list %v", read, kept)
				}
			})
		}
	}
}
