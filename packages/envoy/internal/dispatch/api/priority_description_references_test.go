package api

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// A description's references are resolved for the listing's own reader, so a reference to an
// issue, an ask or a comment of a project the reader does not read is answered exactly as a
// reference to a target no row holds: gone, carrying nothing but its reference and its kind - no
// title, status, author or project (referenceTargets, unreadProjectTargets). The private
// project is alice's (newPrivateDocumentRig); bob, at a browser and by his personal token, reads
// the description that cites its issue by its bare key, an ask and a comment of it. The control is
// alice and the person the project's access list names, who are given the issue's title and
// status, the ask's question and the comment's author. Both versions of the listing answer it.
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

// The listing resolves at most one batch of the batched read (referenceTargetsMax) of distinct
// references, the first its descriptions cite, and leaves every reference past it out of the
// answer, which the page then reads as it reads a reference the listing does not name
// (readPriorityReferences): a description citing one key more than the batch carries the batch's
// members, in the order it cites them, and none for the last key.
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

// failedCommentRead marks the request whose reads of comments failingCommentReads fails.
type failedCommentRead struct{}

// failingCommentReads is a query tracer that fails every read of comments' nodes (the resolver's
// comment loader, `from comments c`) on a request context that carries failedCommentRead, by
// handing pgx a cancelled context for it, and counts them. The resolver sends each kind's loader
// in one batch (refs' resolveNodesWith), so the read fails as the batch that carries the comment
// loader, which the store hands a batch tracer whole (TraceBatchStart); a statement sent alone
// fails the same way (TraceQueryStart).
type failingCommentReads struct{ failed atomic.Int32 }

func (f *failingCommentReads) failing(ctx context.Context, sql ...string) context.Context {
	if ctx.Value(failedCommentRead{}) == nil || !slices.ContainsFunc(sql, func(sql string) bool { return strings.Contains(sql, "from comments c") }) {
		return ctx
	}
	f.failed.Add(1)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (f *failingCommentReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return f.failing(ctx, data.SQL)
}

func (*failingCommentReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *failingCommentReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	sql := make([]string, len(data.Batch.QueuedQueries))
	for index, queued := range data.Batch.QueuedQueries {
		sql[index] = queued.SQL
	}
	return f.failing(ctx, sql...)
}

func (*failingCommentReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*failingCommentReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A resolver that fails costs the listing its references and nothing else: the listing answers
// 200 with every description and no description_references, and the page reads each reference
// itself as it did before the listing named any (readPriorityReferences). The fault is a failed
// read of the cited comment (failingCommentReads), which the test holds reached the resolver; the
// control is the same read with no `Dispatch-Trees` header, which resolves nothing and is answered
// whole under the same fault. Both versions of the listing answer it.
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
