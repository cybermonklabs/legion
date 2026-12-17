package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// The priorities read carries, beside each description, each reference the description cites,
// as the batched read of references answers it (readPriorityReferences), for the dashboard, which
// sends `Dispatch-Trees: 1`: the page draws each reference's title from it in the first frame
// that draws the description, as the description's editor will draw it, and reads none of them
// itself. Each distinct reference is one member, in the order the description first cites it: an
// ask's and a comment's address as written, an issue key written bare as `dispatch://<KEY>`, and
// a key no issue holds answered gone. A reference written in code and a party are left out. A
// description that cites nothing carries no member, and a caller that sent no such header is
// given none. Both versions of the listing answer it.
func TestThePrioritiesReadCarriesEachReferenceItsDescriptionCites(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	cited := createInteractionIssue(t, handler, "CORE", "The issue the description cites", "A spec.\n")
	named := createPriorityCitedIssue(t, handler, "The issue the description names by its key")
	ask := createIssueAsk(t, handler, cited.Key, "Which order do the priorities take?")
	comment := createThreadComment(t, handler, cited.Key, map[string]any{"body": "The brief holds the order."}, "alice")
	askRef := "dispatch://" + cited.Key + "/ask/" + ask
	commentRef := "dispatch://" + cited.Key + "/comment/" + comment.ID
	description := fmt.Sprintf("The method is the item (%[1]s), and the order follows %[2]s (%[3]s).\n\n"+
		"The order of the week is dispatch://%[4]s, and %[1]s again. `%[3]s` is code, "+
		"dispatch://person/alice@example.com is a person, and dispatch://CORE-99 names no issue.",
		askRef, named, commentRef, cited.Key)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": description}, http.StatusCreated)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "plain", "title": "Plain", "description": "No reference here."}, http.StatusCreated)

	want := []string{askRef, "dispatch://" + named, commentRef, "dispatch://" + cited.Key, "dispatch://CORE-99"}
	check := func(t *testing.T, version string, rows []displaymodel.PriorityRow) {
		t.Helper()
		row := priorityRowOf(t, rows, "cites")
		got := make([]string, len(row.DescriptionReferences))
		for index, member := range row.DescriptionReferences {
			got[index] = member.Ref
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: the description's references are %q, want %q", version, got, want)
		}
		members := row.DescriptionReferences
		if member := members[0]; member.Kind != "ask" || member.Gone || member.Name != "Which order do the priorities take?" || member.Author == nil {
			t.Errorf("%s: the ask reads %+v, want the ask named by its question, with its maker", version, member)
		}
		if member := members[1]; member.Kind != "issue" || member.Gone || member.Name != "The issue the description names by its key" || member.Status == "" {
			t.Errorf("%s: the key written bare reads %+v, want the issue with its title and status", version, member)
		}
		if member := members[2]; member.Kind != "comment" || member.Gone || member.Author == nil || member.Author.ID != "alice" {
			t.Errorf("%s: the comment reads %+v, want alice's comment", version, member)
		}
		if member := members[3]; member.Kind != "issue" || member.Gone || member.Name != "The issue the description cites" {
			t.Errorf("%s: the issue's address reads %+v, want the issue with its title", version, member)
		}
		if member := members[4]; member.Kind != "issue" || !member.Gone {
			t.Errorf("%s: the key no issue holds reads %+v, want it gone", version, member)
		}
		if plain := priorityRowOf(t, rows, "plain"); plain.DescriptionReferences != nil {
			t.Errorf("%s: a description that cites nothing carries %+v, want no member", version, plain.DescriptionReferences)
		}
	}
	check(t, "GET /api/v1/priorities", decodeBody[displaymodel.Priorities](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)).Priorities)
	check(t, "GET /api/v2/priorities", decodeBody[page[displaymodel.PriorityRow]](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v2/priorities?limit=50", nil, http.StatusOK)).Items)

	for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?limit=50"} {
		plain := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if plain.Code != http.StatusOK {
			t.Fatalf("GET %s with no Dispatch-Trees: status=%d body=%.500s", target, plain.Code, plain.Body.String())
		}
		if strings.Contains(plain.Body.String(), `"description_references"`) {
			t.Errorf("GET %s with no Dispatch-Trees carries description_references: %.500s", target, plain.Body.String())
		}
	}
}

// The references of every description the listing holds are resolved together, in one call of
// the batched read's resolver (readPriorityReferences), which costs a statement per kind of
// target: a description that cites three times as many asks, comments and issues costs the
// listing no statement more. The listing is read once before each count, so a description's
// display tree, which the first read of a new description stores, is no statement of the count.
// That the count sees the resolver at all is held by the same listing read with no
// `Dispatch-Trees` header, which resolves no reference and costs fewer statements.
func TestThePrioritiesReadResolvesItsDescriptionsReferencesInStatementsPerKind(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, _ := tracedIssueReadOptions(t, counter)
	handler, _, _, _ := newRegisteredTestServer(t, options)
	cited := createInteractionIssue(t, handler, "CORE", "The cited issue", "A spec.\n")
	var asks, comments, issues []string
	cite := func() {
		asks = append(asks, "dispatch://"+cited.Key+"/ask/"+createIssueAsk(t, handler, cited.Key, fmt.Sprintf("Question %d?", len(asks)+1)))
		comments = append(comments, "dispatch://"+cited.Key+"/comment/"+
			createThreadComment(t, handler, cited.Key, map[string]any{"body": fmt.Sprintf("Comment %d.", len(comments)+1)}, "alice").ID)
		issues = append(issues, "dispatch://"+createPriorityCitedIssue(t, handler, fmt.Sprintf("Issue %d", len(issues)+1)))
	}
	describe := func() string {
		return "Cites " + strings.Join(slices.Concat(asks, comments, issues), ", ") + "."
	}
	statements := func(trees bool) int {
		t.Helper()
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)
		counter.takeBatched()
		ctx := context.WithValue(context.Background(), countedRead{}, true)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/priorities", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if trees {
			request.Header.Set(displayTreesHeader, "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		trips, batched := counter.takeBatched()
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/priorities: status=%d body=%.500s", response.Code, response.Body.String())
		}
		count := len(batched)
		for _, trip := range trips {
			if !strings.HasPrefix(trip, "batch of ") {
				count++
			}
		}
		return count
	}

	cite()
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": describe()}, http.StatusCreated)
	one := statements(true)
	if none := statements(false); none >= one {
		t.Fatalf("the listing with its references costs %d statements and without them %d: the count does not see the references' read", one, none)
	}
	cite()
	cite()
	priorityTreesRequest(t, handler, http.MethodPatch, "/api/v1/priorities/cites",
		map[string]any{"description": describe()}, http.StatusOK)
	if three := statements(true); three != one {
		t.Errorf("a description citing three asks, three comments and three issues costs the listing %d statements, and one of each %d: want the same", three, one)
	}
}

// createPriorityCitedIssue files an issue in CORE, which createInteractionIssue made, and returns
// its key.
func createPriorityCitedIssue(t *testing.T, handler http.Handler, title string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": title,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

// priorityRowOf is the row of rows whose priority is id, failing where none is.
func priorityRowOf(t *testing.T, rows []displaymodel.PriorityRow, id string) displaymodel.PriorityRow {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("the listing holds no priority %q", id)
	return displaymodel.PriorityRow{}
}
