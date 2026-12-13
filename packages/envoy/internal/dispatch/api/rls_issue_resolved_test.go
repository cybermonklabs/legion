package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAListingForAViewerOfAPrivateProjectAnswersAsTheWalkBeforeAndAfterTheResolvedFill checks
// that a listing that names an `advances` key reads issue_resolved, and the stored membership,
// only for a reader that sees every row (listingSource, readsPriorityMembers), and answers every
// other viewer as the walk answers it under that viewer, before and after the fill of
// issue_resolved records itself done. issue_resolved (class FP) passes the request role no row
// while a project is private, since the priority walk climbs into any project, so a visible child's
// stored row holds the priority, and the issue it comes from, of a parent in a project the viewer
// does not see, which the walk under that viewer leaves out.
//
// PRIV-1, of PRIV, has priority 1 and advances X. PUB-1, of PUB, advances X. PUB-2, of PUB, is
// PRIV-1's child with no priority and no relation of its own, and holds a repository; PUB-3, of
// PUB, is PUB-2's child and advances X; PUB-4, of PUB, stands alone. The three fills of
// priority_members are done (fillPriorityMembers): its membership, its fields and its order. bob
// asks /api/v1/issues unpaged and paged, and /api/v2/issues, for advances=X, none and any, of four
// servers, each built fresh so it reads the fill's record anew:
//   - every project public, issue_resolved's fill not done: bob reads every row, gets the stored
//     text, and its answer is the walking text's under his viewer. The /api/v1 requests for X
//     alone and the paged /api/v2 request use the indexed single-priority statements read from
//     the stored values (priorityPageSource, priorityPageQuery); each answer is held to its
//     version's walking text under his viewer, bound to the arguments the listing sends for
//     the same request (priorityPageListingArguments);
//   - every project public, the fill done: bob gets the resolved texts, the page's among them, with
//     the same answer;
//   - PRIV private (alice its owner), the fill done: bob, who sees PUB and not PRIV, gets the
//     walking text, which answers PUB-1 and PUB-3 for X and any and PUB-2 and PUB-4 for none, and
//     no row names PRIV-1 as the issue its priority comes from, nor as PUB-2's parent, which reads
//     null for him as a parent that does not exist reads, while alice's
//     listing gives PUB-2 the parent PRIV-1;
//   - PRIV private, the fill's record set back to not done: the same.
//
// Negative control: listingSource gated on the fill of priority_members alone
// (priorityMembersFilled), as the merge base gates it, sends bob the resolved text once PRIV is
// private, and the resolved page of one priority's issues, whose source is listingSource's, which
// read no row of issue_resolved or of priority_members for him, so no issue holds a stored
// membership and PUB-2 and PUB-3 lose the repository the walk gives them (acme/pub), and the stored
// texts before the fill, which read no row of priority_members for him; it fails this test on the
// statement sent and on the answer.
func TestAListingForAViewerOfAPrivateProjectAnswersAsTheWalkBeforeAndAfterTheResolvedFill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	trace := &speedTrace{}
	build := func() (http.Handler, Deps, *server) {
		t.Helper()
		handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
		return handler, deps, served
	}
	handler, _, _ := build()
	post := func(target string, body map[string]any) *model.Issue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s, want 201", target, response.Code, response.Body.String())
		}
		if !strings.HasSuffix(target, "/issues") {
			return nil
		}
		issue := decodeBody[model.Issue](t, response)
		return &issue
	}
	for _, project := range []string{"PUB", "PRIV"} {
		post("/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"})
	}
	const priority = "prio-rls-resolved"
	createTestPriority(t, handler, map[string]any{"id": priority, "title": "Priority for the resolved listing"}, "alice")
	file := func(project, title string, fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		return post("/api/v1/issues", body).Key
	}
	priv1 := file("PRIV", "Private parent at priority 1", map[string]any{"priority": 1})
	pub1 := file("PUB", "Public issue advancing X", nil)
	pub2 := file("PUB", "Public child of the private parent", map[string]any{"parent": priv1, "repo": "acme/pub"})
	pub3 := file("PUB", "Public grandchild advancing X", map[string]any{"parent": pub2})
	pub4 := file("PUB", "Public issue on its own", nil)
	if got := []string{priv1, pub1, pub2, pub3, pub4}; !slices.Equal(got, []string{"PRIV-1", "PUB-1", "PUB-2", "PUB-3", "PUB-4"}) {
		t.Fatalf("seeded keys = %v, want PRIV-1, PUB-1 to PUB-4", got)
	}
	for _, key := range []string{priv1, pub1, pub3} {
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"advances": []string{priority}}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("PATCH %s advances %s: status=%d body=%s", key, priority, response.Code, response.Body.String())
		}
	}
	var stored string
	if err := database.Pool.QueryRow(ctx, `select coalesce(priority::text, '-') || ' ' || coalesce(priority_source, '-') from issue_resolved where issue_key = $1`, pub2).Scan(&stored); err != nil || stored != "1 "+priv1 {
		t.Fatalf("issue_resolved's row of %s reads %q (%v), want priority 1 from %s, the row a reader of it would pass through", pub2, stored, err, priv1)
	}
	fillPriorityMembers(t, database)
	walker := &server{deps: Deps{Store: storetest.Request(t, database)}}

	// phase asks every request of one server as bob, and holds each answer to the walking text's
	// under his viewer, on the arguments the server sent. source is the text the server must send,
	// filled whether the fill of issue_resolved reads done, and private whether PRIV is private, so
	// bob reads by the rules: each form's answer is then the keys want names, and no row names
	// PRIV-1 as the issue its priority comes from.
	phase := func(name string, source issueListingSource, filled, private bool) {
		t.Helper()
		handler, _, served := build()
		requirePriorityMembersRead(t, served, true, true, name)
		if got := served.issueResolvedFilled(ctx); got != filled {
			t.Fatalf("%s: the server reads the fill of issue_resolved done = %t, want %t", name, got, filled)
		}
		viewer := personViewer(t, database, "bob")
		switch {
		case !private && !viewer.ReadsEveryRow():
			t.Fatalf("%s: bob's viewer does not read every row while every project is public", name)
		case private && (viewer.ReadsEveryRow() || !viewer.SeesProject("PUB") || viewer.SeesProject("PRIV")):
			t.Fatalf("%s: bob's viewer reads every row = %t, sees PUB = %t and PRIV = %t, want a viewer off the fast path who sees PUB alone",
				name, viewer.ReadsEveryRow(), viewer.SeesProject("PUB"), viewer.SeesProject("PRIV"))
		}
		asBob := store.WithViewer(ctx, viewer)
		for _, form := range []struct {
			query string
			want  []string
			// onePriority is a form whose requests use the indexed single-priority statements
			// (priorityPageRequest): one advances id and no other key but the page.
			onePriority bool
		}{
			{"advances=" + priority, []string{pub1, pub3}, true},
			{"advances=none", []string{pub2, pub4}, false},
			{"advances=any", []string{pub1, pub3}, false},
		} {
			for _, request := range []struct {
				target, walking string
				paged, v2       bool
			}{
				{"/api/v1/issues?" + form.query, listingTextsV1.walk.unpaged, false, false},
				{"/api/v1/issues?" + form.query + "&limit=50", listingTextsV1.walk.paged, true, false},
				{"/api/v2/issues?" + form.query, listingTextsV2.walk.paged, true, true},
			} {
				want := listingTextsV1.selectTextFor(asBob, false, request.paged, source)
				switch {
				case form.onePriority && source != listingWalk:
					want = priorityPageTexts.of(source).unpaged
					if request.paged {
						want = priorityPageTexts.of(source).atOffset
					}
				case request.v2:
					want = listingTextsV2.selectTextFor(asBob, false, true, source)
				}
				response, sent := listingRequestAs(t, handler, trace, "bob", request.target)
				if sent.sql != want {
					t.Errorf("%s: %s sent another text than the %s one", name, request.target, map[issueListingSource]string{listingWalk: "walking", listingStored: "stored", listingResolved: "resolved"}[source])
				}
				// A single-priority listing binds the priority and open, then the limit and
				// offset when paged (priorityPageStatement); the walking text takes the
				// listing's arguments of the same request.
				arguments := sent.arguments
				if isPriorityListingText(sent.sql) {
					arguments = priorityPageListingArguments(t, sent.arguments)
					if request.v2 {
						// v2 takes a project array, updated_to and resolved ref keys.
						arguments[0] = []string{}
						arguments = slices.Insert(arguments, 17, any(nil), any([]string(nil)))
					}
				}
				walked := viewedListingAnswer(t, asBob, walker, request.target, request.walking, arguments)
				if listed := slices.Sorted(slices.Values(walked.keys)); private && !slices.Equal(listed, form.want) {
					t.Errorf("%s: %s answers %v in the walking text under bob's viewer, want %v", name, request.target, listed, form.want)
				}
				if walked.total == 0 {
					t.Errorf("%s: %s answers no issue in the walking text, so its comparison proves nothing", name, request.target)
				}
				holdToAnswer(t, request.target, name+": the server's answer", "the walking text's", servedListingAnswer(t, request.target, response.Body.Bytes()), walked)
				if !private {
					continue
				}
				for _, row := range listedSummaries(t, request.target, response.Body.Bytes()) {
					if row.PriorityFrom != nil && *row.PriorityFrom == priv1 {
						t.Errorf("%s: %s answers %s's priority as coming from %s, an issue of a project bob does not see", name, request.target, row.Key, priv1)
					}
					if row.Key == pub2 && row.Parent != nil {
						t.Errorf("%s: %s answers %s's parent as %s, want null for bob, who does not see it", name, request.target, row.Key, *row.Parent)
					}
				}
			}
		}
		if !private {
			return
		}
		// alice sees PRIV, so PUB-2 advances PRIV-1's priority for her and no ?advances=none
		// listing holds it: her whole listing does, with its parent.
		response, _ := listingRequestAs(t, handler, trace, "alice", "/api/v1/issues")
		listed, parentOfPub2 := false, ""
		for _, row := range listedSummaries(t, "/api/v1/issues", response.Body.Bytes()) {
			if row.Key == pub2 {
				listed = true
				if row.Parent != nil {
					parentOfPub2 = *row.Parent
				}
			}
		}
		if !listed || parentOfPub2 != priv1 {
			t.Errorf("%s: alice's /api/v1/issues lists %s %v, with the parent %q, want it listed with the parent %s", name, pub2, listed, parentOfPub2, priv1)
		}
	}

	phase("every project public, the fill not done", listingStored, false, false)
	fillIssueResolved(t, database)
	phase("every project public, the fill done", listingResolved, true, false)
	_, deps, _ := build()
	makeRLSPrivate(t, database, deps.Events, "PRIV")
	phase("PRIV private, the fill done", listingWalk, true, true)
	if _, err := database.Pool.Exec(ctx, `update issue_resolved_fill set done = false, completed_at = null`); err != nil {
		t.Fatalf("set the fill of issue_resolved back to not done: %v", err)
	}
	phase("PRIV private, the fill not done", listingWalk, false, true)
}

// listedSummaries are the rows of the listing target answered as body: an /api/v2 page's items, or
// /api/v1's rows, paged where target names a limit.
func listedSummaries(t *testing.T, target string, body []byte) []model.IssueSummary {
	t.Helper()
	switch {
	case strings.HasPrefix(target, "/api/v2/"):
		var served page[model.IssueSummary]
		if err := json.Unmarshal(body, &served); err != nil {
			t.Fatalf("decode the page %s answered: %v", target, err)
		}
		return served.Items
	case strings.Contains(target, "limit="):
		var served model.IssueSummaryPage
		if err := json.Unmarshal(body, &served); err != nil {
			t.Fatalf("decode the page %s answered: %v", target, err)
		}
		return served.Issues
	}
	var served []model.IssueSummary
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the listing %s answered: %v", target, err)
	}
	return served
}
