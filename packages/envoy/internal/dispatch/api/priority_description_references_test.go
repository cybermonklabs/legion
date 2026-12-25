package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestThePrioritiesReadCarriesEachReferenceItsDescriptionCites(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	const blockTail = "The final words are outside the name excerpt."
	blockText := strings.Repeat("The block keeps its full text. ", 24) + "**" + blockTail + "**"
	cited := createInteractionIssue(t, handler, "CORE", "The issue the description cites", blockText+"\n")
	blockID := blockIDsByText(t, handler, cited.PrimaryArtifactID)[blockText]
	if blockID == "" {
		t.Fatal("the spec lists no block for its paragraph")
	}
	blockRef := "dispatch://" + cited.Key + "/spec#b-" + text.EncodeBlockID(blockID)
	named := createPriorityCitedIssue(t, handler, "The issue the description names by its key")
	ask := createIssueAsk(t, handler, cited.Key, "Which order do the priorities take?")
	comment := createThreadComment(t, handler, cited.Key, map[string]any{"body": "The brief holds the order."}, "alice")
	askRef := "dispatch://" + cited.Key + "/ask/" + ask
	commentRef := "dispatch://" + cited.Key + "/comment/" + comment.ID
	description := fmt.Sprintf("The method is the item (%[1]s), and the order follows %[2]s (%[3]s).\n\n"+
		"The order of the week is dispatch://%[4]s, and %[1]s again. `%[3]s` is code, "+
		"dispatch://person/alice@example.com is a person, and dispatch://CORE-99 names no issue. "+
		"The full block is %[5]s.",
		askRef, named, commentRef, cited.Key, blockRef)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": description}, http.StatusCreated)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "plain", "title": "Plain", "description": "No reference here."}, http.StatusCreated)

	want := []string{askRef, "dispatch://" + named, commentRef, "dispatch://" + cited.Key, "dispatch://CORE-99", blockRef}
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
		block := members[5]
		if block.Kind != "block" || block.Gone {
			t.Fatalf("%s: the block reads %+v, want the cited block", version, block)
		}
		if block.Name == "" || len(block.Name) >= len(blockText) || strings.Contains(block.Name, blockTail) {
			t.Fatalf("%s: the block's name is %q, want an excerpt without the final words", version, block.Name)
		}
		requireTreeOf(t, version+": the description's cited block", json.RawMessage(block.TextTree), blockText, pmdoc.DisplayLatest)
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
		requireNoTrees(t, "GET "+target, plain)
	}
}

func TestThePrioritiesReadResolvesItsDescriptionsReferencesInStatementsPerKind(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	// An unfinished fill can add a progress read independently of the references.
	fillPriorityMembers(t, database)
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

func TestThePrioritiesReadAnswersAPrivateProjectsReferencesGoneToAReaderOutsideIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document)
	const question, note = "Which quokka moves first?", "Quokka note."
	ask, comment := uuid.NewString(), uuid.NewString()
	seedExec(t, rig.database, "ask of the private project's issue",
		`insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`,
		ask, rig.private.issue, idPrefixAuthor, question)
	seedAskOpenedEvent(t, rig.database, rig.private.issue, ask)
	seedExec(t, rig.database, "comment of the private project's issue",
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
		comment, rig.private.issue, idPrefixAuthor, note)
	issue := "dispatch://" + rig.private.issue
	want := []string{issue, issue + "/ask/" + ask, issue + "/comment/" + comment}
	description := fmt.Sprintf("The ledger is %s. Its question is %s, and its note %s.", rig.private.issue, want[1], want[2])
	body := fmt.Sprintf(`{"id":"private-refs","title":"Private references","description":%q}`, description)
	requireTaken(t, "POST /api/v1/priorities, the owner", rig.answer(shortIDOwner, http.MethodPost, "/api/v1/priorities", body, ""), http.StatusCreated)

	withTrees := func(caller documentCaller) documentCaller {
		present := caller.present
		caller.present = func(r *http.Request) {
			present(r)
			r.Header.Set(displayTreesHeader, "1")
		}
		return caller
	}
	read := func(caller documentCaller, path string) []displaymodel.ReferenceTarget {
		t.Helper()
		response := rig.answer(withTrees(caller), http.MethodGet, path, "", "")
		requireTaken(t, "GET "+path+", "+caller.name, response, http.StatusOK)
		answer := decodeBody[struct {
			Priorities []displaymodel.PriorityRow `json:"priorities"`
			Items      []displaymodel.PriorityRow `json:"items"`
		}](t, response)
		members := priorityRowOf(t, append(answer.Priorities, answer.Items...), "private-refs").DescriptionReferences
		got := make([]string, len(members))
		for index, member := range members {
			got[index] = member.Ref
		}
		if !slices.Equal(got, want) {
			t.Fatalf("GET %s, %s: the description's references are %q, want %q", path, caller.name, got, want)
		}
		return members
	}
	var outside []documentCaller
	for _, caller := range rig.deniedCallers(t) {
		if !caller.anonymous {
			outside = append(outside, caller)
		}
	}
	members := []documentCaller{
		shortIDOwner,
		{name: "the person the access list names", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", listedPerson) }},
	}
	for _, path := range []string{"/api/v1/priorities", "/api/v2/priorities?limit=50"} {
		for _, caller := range outside {
			for index, member := range read(caller, path) {
				if carried := carriedBeyondGone(t, member); carried != "" {
					t.Errorf("GET %s, bob %s: %s is answered %s, want only its reference, its kind and gone", path, caller.name, want[index], carried)
				}
			}
		}
		for _, caller := range members {
			answered := read(caller, path)
			if named := answered[0]; named.Gone || named.Name != "The documents of "+privateTestProject || named.Status == "" {
				t.Errorf("GET %s, %s: the issue is answered %+v, want its title and its status", path, caller.name, named)
			}
			if asked := answered[1]; asked.Gone || asked.Name != question || asked.Author == nil {
				t.Errorf("GET %s, %s: the ask is answered %+v, want its question and its maker", path, caller.name, asked)
			}
			if commented := answered[2]; commented.Gone || commented.Author == nil || commented.Author.ID != brokerTestPerson {
				t.Errorf("GET %s, %s: the comment is answered %+v, want alice's comment", path, caller.name, commented)
			}
		}
	}
}

func TestThePrioritiesReadResolvesOneBatchOfReferencesAtMost(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createInteractionIssue(t, handler, "CORE", "The issue the description cites first", "A spec.\n")
	keys := make([]string, referenceTargetsMax+1)
	want := make([]string, referenceTargetsMax)
	for index := range keys {
		keys[index] = fmt.Sprintf("CORE-%d", index+1)
		if index < referenceTargetsMax {
			want[index] = "dispatch://" + keys[index]
		}
	}
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "many", "title": "Many", "description": "Cites " + strings.Join(keys, ", ") + "."}, http.StatusCreated)
	check := func(version string, rows []displaymodel.PriorityRow) {
		t.Helper()
		members := priorityRowOf(t, rows, "many").DescriptionReferences
		got := make([]string, len(members))
		for index, member := range members {
			got[index] = member.Ref
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: a description citing %d keys carries the members %q, want the first %d in order",
				version, len(keys), got, referenceTargetsMax)
		}
	}
	check("GET /api/v1/priorities", decodeBody[displaymodel.Priorities](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)).Priorities)
	check("GET /api/v2/priorities", decodeBody[page[displaymodel.PriorityRow]](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v2/priorities?limit=50", nil, http.StatusOK)).Items)
}

type failedCommentRead struct{}

type failingCommentReads struct{ failed atomic.Int32 }

func (f *failingCommentReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(failedCommentRead{}) == nil || !strings.Contains(data.SQL, "from comments c") {
		return ctx
	}
	f.failed.Add(1)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*failingCommentReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestThePrioritiesReadLeavesOutTheReferencesItFailsToResolve(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tracer := &failingCommentReads{}
	handler, _, _ := newTestServer(t, testServerOptions{
		store:    &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)},
		identity: headerIdentity(database),
	})
	cited := createInteractionIssue(t, handler, "CORE", "The issue the description cites", "A spec.\n")
	comment := createThreadComment(t, handler, cited.Key, map[string]any{"body": "The brief holds the order."}, "alice")
	description := fmt.Sprintf("The order is dispatch://%s, as dispatch://%s/comment/%s says.", cited.Key, cited.Key, comment.ID)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": description}, http.StatusCreated)
	for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?limit=50"} {
		for _, trees := range []bool{true, false} {
			before := tracer.failed.Load()
			request := httptest.NewRequestWithContext(context.WithValue(context.Background(), failedCommentRead{}, true), http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			if trees {
				request.Header.Set(displayTreesHeader, "1")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s (trees %t) with the cited comment's read failing: status=%d body=%.500s", target, trees, response.Code, response.Body.String())
			}
			failed := tracer.failed.Load() - before
			switch {
			case trees && failed == 0:
				t.Fatalf("GET %s: no read of the cited comment failed, so the fault never reached the resolver", target)
			case !trees && failed != 0:
				t.Fatalf("GET %s with no Dispatch-Trees: %d reads of comments failed, want none, since it resolves no reference", target, failed)
			}
			if strings.Contains(response.Body.String(), `"description_references"`) {
				t.Errorf("GET %s (trees %t): the failed resolver's answer carries description_references: %.500s", target, trees, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), comment.ID) {
				t.Errorf("GET %s (trees %t): the answer lost the description: %.500s", target, trees, response.Body.String())
			}
		}
	}
}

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
