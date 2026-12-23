package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestInboxCarriesDocumentForDocumentAsks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[model.Issue](t, issueResponse)
	issueAsk := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Issue question", "actor": sessionActor(),
	})
	if issueAsk.Code != http.StatusCreated {
		t.Fatalf("create issue ask: status=%d body=%s", issueAsk.Code, issueAsk.Body.String())
	}
	artifact := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	documentAsk := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/asks", map[string]any{
		"question": "Document question", "actor": sessionActor(),
	})
	if documentAsk.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", documentAsk.Code, documentAsk.Body.String())
	}

	inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	asks := decodeBody[[]struct {
		Question string `json:"question"`
		Issue    *struct {
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"issue,omitempty"`
		Document *struct {
			Project string `json:"project"`
			Slug    string `json:"slug"`
			Name    string `json:"name"`
		} `json:"document,omitempty"`
	}](t, inbox)
	if len(asks) != 2 {
		t.Fatalf("inbox asks = %#v, want issue and document asks", asks)
	}
	var issueRow, documentRow *struct {
		Question string `json:"question"`
		Issue    *struct {
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"issue,omitempty"`
		Document *struct {
			Project string `json:"project"`
			Slug    string `json:"slug"`
			Name    string `json:"name"`
		} `json:"document,omitempty"`
	}
	for index := range asks {
		switch asks[index].Question {
		case "Issue question":
			issueRow = &asks[index]
		case "Document question":
			documentRow = &asks[index]
		}
	}
	if issueRow == nil || issueRow.Issue == nil || issueRow.Issue.Key != issue.Key || issueRow.Issue.Title != "Issue" || issueRow.Document != nil {
		t.Fatalf("issue inbox row = %#v", issueRow)
	}
	if documentRow == nil || documentRow.Document == nil || documentRow.Document.Project != "CORE" || documentRow.Document.Slug != "design-notes" || documentRow.Document.Name != "Design notes" || documentRow.Issue != nil {
		t.Fatalf("document inbox row = %#v", documentRow)
	}

	if filtered := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?project=OPS", nil, "alice"); filtered.Code != http.StatusOK || len(decodeBody[[]model.Ask](t, filtered)) != 0 {
		t.Fatalf("filter inbox to OPS: status=%d body=%s", filtered.Code, filtered.Body.String())
	}
	if filtered := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?project=CORE", nil, "alice"); filtered.Code != http.StatusOK || len(decodeBody[[]model.Ask](t, filtered)) != 2 {
		t.Fatalf("filter inbox to CORE: status=%d body=%s", filtered.Code, filtered.Body.String())
	}
}

func TestInboxHydratesTheSameThreadsAsAskReads(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Inbox threads", "A spec")
	edited := createEditableAsk(t, handler, issue.Key)
	replyToAskAs(t, handler, issue.Key, edited.ID, "session-replier", "The reply stays visible.")
	if response := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+edited.ID, map[string]any{
		"question": "Which transport is ready?",
		"actor":    sessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("edit ask: status=%d body=%s", response.Code, response.Body.String())
	}
	untouched := openAskAs(t, handler, issue.Key, "session-untouched", "Which release?")

	inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	type thread struct {
		Replies     []model.Comment     `json:"replies"`
		Edits       []model.AskEdit     `json:"edits"`
		Followers   []model.AskFollower `json:"followers"`
		Claimant    *string             `json:"claimant"`
		Route       *string             `json:"route"`
		RouteStatus *string             `json:"route_status"`
		RouteHolder *string             `json:"route_holder"`
	}
	rows := decodeBody[[]struct {
		ID     string `json:"id"`
		Thread thread `json:"thread"`
	}](t, inbox)
	threads := make(map[string]thread, len(rows))
	for _, row := range rows {
		threads[row.ID] = row.Thread
	}

	for _, askID := range []string{edited.ID, untouched} {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read ask %q: status=%d body=%s", askID, read.Code, read.Body.String())
		}
		var expected thread
		expected = decodeBody[thread](t, read)
		if actual, ok := threads[askID]; !ok || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("inbox thread for %q = %#v, want ask read %#v", askID, actual, expected)
		}
	}
}

func TestInboxCarriesAnchorDocumentForIssueAsk(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Anchored inbox", "A quoted passage.")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": "spec", "quote": "quoted passage"},
		"question": "What does this mean?",
		"actor":    sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create anchored issue ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[model.Ask](t, created)

	inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	type inboxAnchorAsk struct {
		ID             string `json:"id"`
		AnchorArtifact *struct {
			Project string `json:"project"`
			Slug    string `json:"slug"`
			Name    string `json:"name"`
			Primary bool   `json:"primary"`
		} `json:"anchor_artifact,omitempty"`
	}
	rows := decodeBody[[]inboxAnchorAsk](t, inbox)
	var row *inboxAnchorAsk
	for index := range rows {
		if rows[index].ID == ask.ID {
			row = &rows[index]
			break
		}
	}
	if row == nil || row.AnchorArtifact == nil || row.AnchorArtifact.Project != "TEST" ||
		row.AnchorArtifact.Slug != "spec" || row.AnchorArtifact.Name != "spec.md" ||
		!row.AnchorArtifact.Primary {
		t.Fatalf("inbox anchor document = %#v, want TEST/spec spec.md primary", row)
	}
}

// The inbox partitions by the person each question reaches, three steps resolved as the
// question is read (askedOfPersonExpression): the explicit recipient, its issue's
// assignee, then its project's default assignee. ?assignee=me is every question that reaches
// the caller - named questions and those without a recipient on their own issues, on an issue nobody holds or on a
// project document in a project that defaults to them - and no filter is everything. Every
// project names a default, so ?assignee=unassigned, the questions nobody waits on, answers
// nothing. A named person is lowercased before it is checked against the people who have
// signed in.
func TestInboxFiltersByAssignee(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssueWithAsk := func(title string, body map[string]any, login string) string {
		t.Helper()
		body["project"] = "CORE"
		body["title"] = title
		var response *httptest.ResponseRecorder
		if login != "" {
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, login)
		} else {
			body["actor"] = sessionActor()
			response = agentRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "agent-token")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		issue := decodeBody[model.Issue](t, response)
		ask := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": title + " question", "actor": sessionActor(),
		})
		if ask.Code != http.StatusCreated {
			t.Fatalf("create ask on %s: status=%d body=%s", title, ask.Code, ask.Body.String())
		}
		return issue.Key
	}
	aliceKey := createIssueWithAsk("Alice's", map[string]any{}, "alice")
	bobKey := createIssueWithAsk("Bob's", map[string]any{}, "bob")
	nobodyKey := createIssueWithAsk("Nobody's", map[string]any{}, "")
	artifact := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	if documentAsk := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/asks", map[string]any{
		"question": "Document question", "actor": sessionActor(),
	}); documentAsk.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", documentAsk.Code, documentAsk.Body.String())
	}

	type inboxRow struct {
		Question string `json:"question"`
		Issue    *struct {
			Key      string  `json:"key"`
			Assignee *string `json:"assignee"`
		} `json:"issue,omitempty"`
	}
	readInbox := func(query, login string) []inboxRow {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("read inbox %q: status=%d body=%s", query, response.Code, response.Body.String())
		}
		return decodeBody[[]inboxRow](t, response)
	}
	questions := func(rows []inboxRow) map[string]inboxRow {
		byQuestion := map[string]inboxRow{}
		for _, row := range rows {
			byQuestion[row.Question] = row
		}
		return byQuestion
	}

	// CORE was created by alice, so it defaults to her: her list holds the question on her own
	// issue, the one on the issue the shared token created, which has no explicit recipient, and the one
	// on the project document, which has no issue at all.
	mine := questions(readInbox("?assignee=me", "Alice"))
	if len(mine) != 3 || mine["Alice's question"].Issue == nil || mine["Alice's question"].Issue.Key != aliceKey {
		t.Fatalf("alice's ?assignee=me = %#v, want the three questions that reach her", mine)
	}
	if got := mine["Alice's question"].Issue.Assignee; got == nil || *got != "alice" {
		t.Fatalf("inbox row assignee = %v, want alice", got)
	}
	if row := mine["Nobody's question"]; row.Issue == nil || row.Issue.Key != nobodyKey {
		t.Fatalf("the question on the shared token's issue = %#v, want %s's, which CORE defaults to alice",
			row, nobodyKey)
	}
	if row, listed := mine["Document question"]; !listed || row.Issue != nil {
		t.Fatalf("the project document's question = %#v (listed=%t), want it in alice's list and owned by no issue",
			row, listed)
	}
	byLogin := questions(readInbox("?assignee=Bob", "alice"))
	if len(byLogin) != 1 || byLogin["Bob's question"].Issue == nil || byLogin["Bob's question"].Issue.Key != bobKey {
		t.Fatalf("?assignee=Bob = %#v, want only bob's issue's ask", byLogin)
	}
	if unassigned := readInbox("?assignee=unassigned", "alice"); len(unassigned) != 0 {
		t.Fatalf("?assignee=unassigned = %#v, want nothing: every question reaches a person", unassigned)
	}
	if everything := readInbox("", "alice"); len(everything) != 4 {
		t.Fatalf("unfiltered inbox has %d rows, want 4: %#v", len(everything), everything)
	}
	if combined := readInbox("?assignee=me&project=OPS", "alice"); len(combined) != 0 {
		t.Fatalf("?assignee=me&project=OPS = %#v, want nothing", combined)
	}
	refused := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee=mallory", nil, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("?assignee=mallory: status=%d body=%s", refused.Code, refused.Body.String())
	}
}

// comments.reply_to carries no acyclicity constraint - the outbox keeps a self-referential
// comment in its own fixtures - and the two reads that walk it down a thread, the ask card's
// reply chain and the Inbox card's, are both seeded from the ask's own replies. A cycle among
// those rows has to be a visited row, not a request that never returns.
func TestAskThreadReadsTerminateOnACyclicReplyChain(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "Cyclic ask thread", "A spec")
	askID := openAskAs(t, handler, issue.Key, "session-asker", "Which approach?")
	replyID := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "The second approach.", "ask_id": askID,
		"actor": map[string]any{"kind": "session", "id": "session-replier"},
	}, "").ID
	// A legacy reply_to-chained descendant, so the walk has work to do below the cycle: with
	// nothing to join against, the recursion short-circuits and reports a false clean bill.
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, reply_to)
		values ($1, '{"kind":"user","id":"alice"}', 'And the deadline?', $2)
	`, issue.Key, replyID); err != nil {
		t.Fatalf("seed a legacy reply below the ask reply: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update comments set reply_to = $1 where id = $1`, replyID); err != nil {
		t.Fatalf("make the ask reply self-referential: %v", err)
	}

	// The read runs on a context that ends once the test has its answer or has given up waiting
	// for it (testwait.Receive, bounded by the test binary's deadline), so a walk that does spin
	// fails the test by name and is cancelled in Postgres rather than left burning a backend for
	// the rest of the package.
	for _, read := range []struct {
		name string
		path string
	}{
		{"ask card", "/api/v1/asks/" + askID},
		{"inbox", "/api/v1/inbox"},
	} {
		response := func() *httptest.ResponseRecorder {
			bounded, cancel := context.WithCancel(ctx)
			defer cancel()
			request := httptest.NewRequestWithContext(bounded, http.MethodGet, read.path, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			return testwait.Receive(t, "the answer of the "+read.name+" read over a cyclic thread", answered)
		}()
		if response.Code != http.StatusOK {
			t.Fatalf("%s read over a cyclic thread: status=%d body=%s", read.name, response.Code, response.Body.String())
		}
		// The seed row proves the read returned; the descendant proves the recursion still
		// walked past the cycle rather than stopping at the rows it was seeded with.
		for _, body := range []string{"The second approach.", "And the deadline?"} {
			if !strings.Contains(response.Body.String(), body) {
				t.Fatalf("%s read over a cyclic thread lost %q: %s", read.name, body, response.Body.String())
			}
		}
	}
}

// askThreadReads records, for each statement a traced server sends alone (Query, not in a batch)
// for a counted request (countedRead) with an argument that lists asks, every one of them among
// asks, how many asks it lists, and the most asks such statements of one transaction list in all:
// the reads of the Inbox's asks' threads (readInboxAskThreadParts) are such statements. A statement
// that starts on an idle connection begins a transaction, its own implicit one or the one its begin
// opens.
type askThreadReads struct {
	mu     sync.Mutex
	asks   map[string]bool
	named  []int
	open   map[*pgx.Conn]map[string]bool
	widest int
}

func (r *askThreadReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) == nil {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if conn.PgConn().TxStatus() == 'I' {
		delete(r.open, conn)
	}
	for _, arg := range data.Args {
		ids, ok := arg.([]string)
		if !ok || len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return !r.asks[id] }) {
			continue
		}
		r.named = append(r.named, len(ids))
		listed := r.open[conn]
		if listed == nil {
			listed = map[string]bool{}
			r.open[conn] = listed
		}
		for _, id := range ids {
			listed[id] = true
		}
		r.widest = max(r.widest, len(listed))
	}
	return ctx
}

func (r *askThreadReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers how many asks each statement recorded since the last take listed, and the most
// asks the statements of one transaction listed.
func (r *askThreadReads) take() (named []int, widest int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	named, widest = r.named, r.widest
	r.named, r.widest = nil, 0
	clear(r.open)
	return named, widest
}

// TestTheInboxReadsItsAskThreadsInSlicesAsOneReadDoes: the Inbox reads its asks' threads (the asks
// the caller may see, the replies, the rewordings, the followers and the reach,
// readInboxAskThreadParts) in slices of at most askThreadSlice asks, each slice a transaction of its
// own once the list's has committed, and every ask carries the thread one slice over all of them
// gives. Seven asks, three of them with a reply, are read once with one slice over all seven and
// once with slices of three, which divide seven unevenly: each statement of the second read lists
// at most three of the asks, and so do the statements of each of its transactions, five reads of
// three slices, and each ask's thread is the one the first read gave it.
func TestTheInboxReadsItsAskThreadsInSlicesAsOneReadDoes(t *testing.T) {
	// Not parallel: it writes the package variable askThreadSlice.
	reads := &askThreadReads{asks: map[string]bool{}, open: map[*pgx.Conn]map[string]bool{}}
	database := storetest.Open(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, reads)})
	issue := createInteractionIssue(t, handler, "SLICE", "Asks whose threads are read in slices", "spec")
	asks := make([]string, 7)
	for index := range asks {
		asks[index] = openTurnAsk(t, handler, issue.Key, fmt.Sprintf("Which slice reads ask %d?", index))
		if index%3 == 0 {
			createThreadComment(t, handler, issue.Key, map[string]any{"body": fmt.Sprintf("A reply to ask %d.", index), "ask_id": asks[index]}, "alice")
		}
	}
	awaitBackgroundWrites(t, served)
	reads.mu.Lock()
	for _, id := range asks {
		reads.asks[id] = true
	}
	reads.mu.Unlock()
	reads.take()
	// read serves GET /api/v1/inbox as alice with askThreadSlice at slice, on a counted request, and
	// answers each ask's thread and how many asks each statement listing them listed. No
	// transaction may list more than one slice of them.
	read := func(slice int) (map[string]any, []int) {
		t.Helper()
		bound := askThreadSlice
		askThreadSlice = slice
		defer func() { askThreadSlice = bound }()
		response := countedGet(t, handler, "/api/v1/inbox")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/inbox in slices of %d: status=%d body=%s", slice, response.Code, response.Body.String())
		}
		threads := map[string]any{}
		for _, row := range decodeBody[[]map[string]any](t, response) {
			threads[fmt.Sprint(row["id"])] = row["thread"]
		}
		named, widest := reads.take()
		if widest > slice {
			t.Fatalf("GET /api/v1/inbox in slices of %d read the threads of %d asks in one transaction, want at most %d: each slice a transaction of its own, so none grows with the Inbox", slice, widest, slice)
		}
		return threads, named
	}
	whole, wholeNamed := read(len(asks))
	if len(whole) != len(asks) {
		t.Fatalf("the inbox lists %d asks, want the %d open", len(whole), len(asks))
	}
	if !slices.Contains(wholeNamed, len(asks)) {
		t.Fatalf("read in one slice, the inbox's statements listed %v of the asks each, want one listing all %d: the tracer saw no read of their threads", wholeNamed, len(asks))
	}
	sliced, slicedNamed := read(3)
	for _, named := range slicedNamed {
		if named > 3 {
			t.Errorf("read in slices of three, a statement of the inbox listed %d of the asks, want at most three", named)
		}
	}
	if len(slicedNamed) < 15 {
		t.Errorf("read in slices of three, %d statements of the inbox listed the asks, want at least fifteen: five reads of three slices", len(slicedNamed))
	}
	for _, id := range asks {
		if !reflect.DeepEqual(sliced[id], whole[id]) {
			t.Errorf("ask %s's thread read in slices of three is %v, want %v, the thread one slice gave it", id, sliced[id], whole[id])
		}
	}
}
