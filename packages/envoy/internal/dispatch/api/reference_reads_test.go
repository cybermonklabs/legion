package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// referenceReadsOf is the path of one read of several records, under version, of reads in order.
func referenceReadsOf(version string, reads ...string) string {
	return "/api/" + version + "/reference-reads?" + url.Values{"read": reads}.Encode()
}

// compactJSON is body as one line of JSON, so two answers of the same value compare equal
// whatever whitespace their writers ended them with.
func compactJSON(t *testing.T, body []byte) string {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, body); err != nil {
		t.Fatalf("the body is no JSON: %v: %s", err, body)
	}
	return compacted.String()
}

// Each member of a read of several records is what the single read it names answers the same
// reader, status and body, as the dashboard reads it (Dispatch-Trees): an ask, a comment, an issue
// message, an issue's summary, a project document's summary, a block's graph read, an ask's
// question map and the names read of an address. So are the reads whose single read answers no
// text of their record: a comment and a message each posted with known text and then deleted,
// whose reads answer the deleted post with its body cleared, as the names read of the comment's
// address does, a deleted project document, whose summary answers 410 ARTIFACT_DELETED and whose
// names read answers the delete's mark, an ask id no ask holds and an issue key no issue holds,
// each the 404 its single read answers. The known text of the two deleted posts is nowhere in the
// answer. Both versions of the route answer the same members, and a read named twice is answered
// twice.
func TestAReadOfSeveralRecordsAnswersEachRecordAsItsSingleRead(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "First paragraph.\n\nSecond paragraph.\n")
	other := createReferenceAPIIssue(t, handler, "CORE")
	ids := blockIDsByText(t, handler, issue.PrimaryArtifactID)
	if ids["First paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want its first paragraph", ids)
	}
	block := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."])
	comment := createReferenceAPIComment(t, handler, other.Key, "A comment the document links.")
	ask := createIssueAsk(t, handler, other.Key, "An ask the document links?")
	message := createIssueMessage(t, handler, other.Key, map[string]any{"body": "A message the document links."}, "alice")
	document := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	const deletedCommentText = "A comment whose words its author withdrew."
	const deletedMessageText = "A message whose words its author withdrew."
	deletedComment := createReferenceAPIComment(t, handler, other.Key, deletedCommentText)
	asOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+deletedComment.ID, nil, "alice")
	deletedMessage := createIssueMessage(t, handler, other.Key, map[string]any{"body": deletedMessageText}, "alice")
	asOfWrite(t, handler, http.MethodDelete, "/api/v1/messages/"+deletedMessage.ID, nil, "alice")
	deletedDocument := createProjectDocument(t, handler, "CORE", "Old notes", "# Old notes\n")
	removedDocument(t, handler, deletedDocument.ID)
	namesRead := func(address string) string {
		return "/api/v1/reference-targets?" + url.Values{"ref": {address}}.Encode()
	}

	reads := []string{
		"/api/v1/asks/" + ask,
		"/api/v1/comments/" + comment.ID,
		"/api/v1/issues/" + other.Key + "/messages/" + message.ID,
		"/api/v1/issues/" + issue.Key + "/summary",
		"/api/v1/projects/CORE/artifacts/" + document.Slug + "/summary",
		"/api/v1/references?" + url.Values{"to": {block}}.Encode(),
		"/api/v1/references/questions?" + url.Values{"id": {ask}, "kind": {"ask"}}.Encode(),
		namesRead("dispatch://CORE/artifact/" + document.Slug),
		"/api/v1/comments/" + deletedComment.ID,
		"/api/v1/issues/" + other.Key + "/messages/" + deletedMessage.ID,
		namesRead("dispatch://" + other.Key + "/comment/" + deletedComment.ID),
		"/api/v1/projects/CORE/artifacts/" + deletedDocument.Slug + "/summary",
		namesRead("dispatch://CORE/artifact/" + deletedDocument.Slug),
		"/api/v1/asks/" + uuid.NewString(),
		"/api/v1/issues/CORE-999999/summary",
		"/api/v1/comments/" + comment.ID,
	}
	queryReads := []struct {
		name   string
		read   string
		status int
		code   string
	}{
		{
			name:   "repeated scalar",
			read:   "/api/v1/references/questions?" + url.Values{"id": {ask}, "kind": {"ask", "ask"}}.Encode(),
			status: http.StatusBadRequest,
			code:   "INVALID_QUERY",
		},
		{
			name:   "repeated session",
			read:   "/api/v1/comments/" + comment.ID + "?" + url.Values{"session": {"", ""}}.Encode(),
			status: http.StatusBadRequest,
			code:   "INVALID_QUERY",
		},
		{
			name:   "repeated undeclared key",
			read:   "/api/v1/comments/" + comment.ID + "?" + url.Values{"undeclared_probe": {"one", "two"}}.Encode(),
			status: http.StatusBadRequest,
			code:   "INVALID_QUERY",
		},
		{
			name: "repeated declared list",
			read: "/api/v1/reference-targets?" + url.Values{
				"ref": {"dispatch://CORE/artifact/" + document.Slug, "dispatch://" + other.Key + "/comment/" + comment.ID},
			}.Encode(),
			status: http.StatusOK,
		},
		{
			name:   "repeated historical as_of",
			read:   "/api/v1/comments/" + comment.ID + "?" + url.Values{"as_of": {"2020-01-01T00:00:00Z", "2020-01-01T00:00:00Z"}}.Encode(),
			status: http.StatusBadRequest,
			code:   "INVALID_AS_OF",
		},
		{
			name:   "no-history as_of",
			read:   "/api/v1/issues/" + issue.Key + "/summary?" + url.Values{"as_of": {"2020-01-01T00:00:00Z"}}.Encode(),
			status: http.StatusBadRequest,
			code:   "AS_OF_NOT_SERVED",
		},
	}
	queryStart := len(reads)
	for _, row := range queryReads {
		reads = append(reads, row.read)
	}
	for _, version := range []string{"v1", "v2"} {
		response := listRead(t, handler, referenceReadsOf(version, reads...), listReadOptions{trees: true})
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the read of several records answered status=%d body=%s", version, response.Code, response.Body.String())
		}
		for _, withdrawn := range []string{deletedCommentText, deletedMessageText} {
			if strings.Contains(response.Body.String(), withdrawn) {
				t.Errorf("%s: the answer holds %q, the text of a deleted post", version, withdrawn)
			}
		}
		answer := decodeBody[page[referenceRead]](t, response)
		if answer.Total != len(reads) || len(answer.Items) != len(reads) {
			t.Fatalf("%s: the answer holds %d of %d members, want one per read: %s", version, len(answer.Items), answer.Total, response.Body.String())
		}
		for index, read := range reads {
			member := answer.Items[index]
			single := listRead(t, handler, read, listReadOptions{trees: true})
			if member.Read != read {
				t.Errorf("%s: member %d names %q, want the read as it was written, %q", version, index, member.Read, read)
			}
			if member.Status != single.Code {
				t.Errorf("%s: %s answered status %d in the read of several, and %d alone", version, read, member.Status, single.Code)
			}
			if got, want := compactJSON(t, member.Body), compactJSON(t, single.Body.Bytes()); got != want {
				t.Errorf("%s: %s answered\n%s\nin the read of several, and alone\n%s", version, read, got, want)
			}
			if got, want := member.RetryAfter, single.Header().Get("Retry-After"); got != want {
				t.Errorf("%s: %s carried Retry-After %q in the read of several, and %q alone", version, read, got, want)
			}
			if index >= queryStart {
				row := queryReads[index-queryStart]
				if member.Status != row.status {
					t.Errorf("%s: %s answered status %d, want %d", version, row.name, member.Status, row.status)
				}
				if row.code != "" {
					var refusal errorBody
					if err := json.Unmarshal(member.Body, &refusal); err != nil || refusal.Code != row.code {
						t.Errorf("%s: %s answered %s, want refusal %s", version, row.name, member.Body, row.code)
					}
				}
			}
		}
		for _, row := range []struct {
			query url.Values
			code  string
		}{
			{query: url.Values{"as_of": {"2020-01-01T00:00:00Z"}}, code: "QUERY_KEY_UNKNOWN"},
			{query: url.Values{"as_of": {"2020-01-01T00:00:00Z", "2020-01-01T00:00:00Z"}}, code: "INVALID_QUERY"},
		} {
			outer := listRead(t, handler, referenceReadsOf(version, reads[0])+"&"+row.query.Encode(), listReadOptions{trees: true})
			if outer.Code != http.StatusBadRequest || decodeBody[errorBody](t, outer).Code != row.code {
				t.Errorf("%s: outer query %s answered status=%d body=%s, want 400 %s",
					version, row.query.Encode(), outer.Code, outer.Body.String(), row.code)
			}
		}
	}
}

// A read that names no single read this route answers - another route, a path outside /api/v1,
// a path the mux would clean, a URL with a host - is that member's 400 INVALID_QUERY, and every
// other member of the request is still answered. A request that names no read is refused 400
// INVALID_QUERY, and one past referenceTargetsMax reads 400 CAP_EXCEEDED, naming the bound.
func TestAReadOfSeveralRecordsRefusesWhatIsNoSingleRead(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	summary := "/api/v1/issues/" + issue.Key + "/summary"
	refused := []string{
		"/api/v1/issues/" + issue.Key,
		"/api/v2/issues/" + issue.Key + "/summary",
		"/api/v1/issues/../issues/" + issue.Key + "/summary",
		"https://dispatch.internal.example" + summary,
	}
	response := listRead(t, handler, referenceReadsOf("v1", append([]string{summary}, refused...)...), listReadOptions{})
	if response.Code != http.StatusOK {
		t.Fatalf("the read answered status=%d body=%s", response.Code, response.Body.String())
	}
	answer := decodeBody[page[referenceRead]](t, response)
	if len(answer.Items) != len(refused)+1 {
		t.Fatalf("the answer holds %d members, want %d: %s", len(answer.Items), len(refused)+1, response.Body.String())
	}
	if answer.Items[0].Status != http.StatusOK {
		t.Errorf("the summary beside the refused reads answered %d %s, want 200", answer.Items[0].Status, answer.Items[0].Body)
	}
	for index, read := range refused {
		member := answer.Items[index+1]
		var body errorBody
		if err := json.Unmarshal(member.Body, &body); err != nil {
			t.Fatalf("%q answered no error body: %s", read, member.Body)
		}
		if member.Status != http.StatusBadRequest || body.Code != "INVALID_QUERY" {
			t.Errorf("%q answered %d %s, want 400 INVALID_QUERY", read, member.Status, member.Body)
		}
	}

	if none := listRead(t, handler, "/api/v1/reference-reads", listReadOptions{}); none.Code != http.StatusBadRequest ||
		decodeBody[errorBody](t, none).Code != "INVALID_QUERY" {
		t.Errorf("a read of no record answered status=%d body=%s, want 400 INVALID_QUERY", none.Code, none.Body.String())
	}
	past := make([]string, referenceTargetsMax+1)
	for index := range past {
		past[index] = summary
	}
	if over := listRead(t, handler, referenceReadsOf("v1", past...), listReadOptions{}); over.Code != http.StatusBadRequest ||
		decodeBody[errorBody](t, over).Code != "CAP_EXCEEDED" {
		t.Errorf("%d reads answered status=%d body=%s, want 400 CAP_EXCEEDED", len(past), over.Code, over.Body.String())
	}
}

// A member carries the one header of its single read's answer a client acts on: the Retry-After
// a refusal for a busy moment writes, as the route wrote it, so a page that reads the member again
// waits as long as it would for the single read. It carries no other header, and a member whose
// route wrote no Retry-After carries none. The single read here is a stand-in route on the mux the
// members run through, since no store can be held busy on demand.
func TestAMemberCarriesTheRetryAfterItsSingleReadWrote(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Not-Carried", "kept back")
		if r.PathValue("id") == "busy" {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"DATABASE_BUSY","error":"the database is busy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"comment":{"id":"fine"}}`))
	})
	s := &server{}
	s.referenceReads = mux
	request := httptest.NewRequest(http.MethodGet, "/api/v2/reference-reads", nil)

	busy := s.referenceRead(context.Background(), httptest.NewRecorder(), request, "/api/v1/comments/busy")
	if busy.Status != http.StatusServiceUnavailable || busy.RetryAfter != "7" {
		t.Fatalf("a busy member answered status=%d retry_after=%q, want 503 and 7", busy.Status, busy.RetryAfter)
	}
	written, err := json.Marshal(busy)
	if err != nil {
		t.Fatalf("write the busy member: %v", err)
	}
	if !strings.Contains(string(written), `"retry_after":"7"`) || strings.Contains(string(written), "kept back") {
		t.Errorf("the busy member is written %s, want its retry_after and no other header", written)
	}

	fine := s.referenceRead(context.Background(), httptest.NewRecorder(), request, "/api/v1/comments/fine")
	written, err = json.Marshal(fine)
	if err != nil {
		t.Fatalf("write the answered member: %v", err)
	}
	if fine.Status != http.StatusOK || strings.Contains(string(written), "retry_after") {
		t.Errorf("an answered member is written %s with status %d, want 200 and no retry_after", written, fine.Status)
	}
}

// A read of several records its client closes while a member reads is no server fault, as a single
// read its client closed is not: no member writes the ERROR line a failure writes, and the request's
// line reads 499. Each member runs on a goroutine of its own, so a member only reads the close from
// the request (accesslog.Part) and the request's handler marks the line once the members are done.
// The first member's stand-in read closes the request and fails with the cancel it met; the second
// meets the closed request too.
func TestAReadOfSeveralRecordsItsClientClosedWritesNoErrorLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	logged := captureDebugLog(t)
	ctx, closeRequest := context.WithCancel(context.Background())
	defer closeRequest()
	s := &server{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		closeRequest()
		s.writeHandlerError(w, r, fmt.Errorf("read comment %s: %w", r.PathValue("id"), r.Context().Err()))
	})
	s.referenceReads = mux
	// The route's query as register's decoder reads it, which the handler reads (v2Query).
	row := madeUpRow()
	row.Query, row.List = referenceReadsQuery{}, listBounds{Default: referenceTargetsMax, Max: referenceTargetsMax}
	route := madeUpV2Route(row)
	handler := accesslog.HandlerFunc("/api/v2/reference-reads", func(w http.ResponseWriter, r *http.Request) {
		decoded, err := decodeV2Request(r, route)
		if err != nil {
			t.Errorf("decode the read of several records: %v", err)
			return
		}
		s.listReferenceReads(w, decoded)
	})
	caller := context.WithValue(ctx, resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Credential: scopelessCredential}})
	request := httptest.NewRequest(http.MethodGet, referenceReadsOf("v2", "/api/v1/comments/first", "/api/v1/comments/second"), nil).WithContext(caller)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if lines := accessLines(t, logged); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)) {
		t.Errorf("request lines %q, want one with status=%d", lines, accesslog.StatusClientClosed)
	}
	if closed, failures := handlerErrorLines(logged); len(failures) != 0 || len(closed) == 0 {
		t.Errorf("logged %q and %q, want no ERROR line and a debug line for a request its client closed", failures, closed)
	}
	answer := decodeBody[page[referenceRead]](t, response)
	if len(answer.Items) != 2 {
		t.Fatalf("answered %s, want both members", response.Body.String())
	}
	for _, member := range answer.Items {
		if member.Status != http.StatusInternalServerError {
			t.Errorf("member %s answered %d, want the 500 its single read answers a cancel with", member.Read, member.Status)
		}
	}
}

// A read of several records answers a read-only token that carries a cut as each single read it
// names answers that token (TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends): a comment, an
// ask and an issue message, whose single routes answer as of the token's cut, each as it stood at
// the cut, and an issue's summary, whose single route holds no past answer, the 403
// AS_OF_TOKEN_NOT_SERVED it answers alone. The world is the as_of harness's (seedAsOfWorld),
// written again after the cut, so a member answered as of the present differs from its single
// read; the test holds that at least one of the reads changed after the cut. Both versions of the
// route are read.
func TestAReadOfSeveralRecordsAnswersACutTokenAsItsSingleReadsDo(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	world := seedAsOfWorld(t, rig.handler, rig.database)
	rig.settle(t)
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	world.writeAfterTheCut(t, rig.handler)
	rig.settle(t)
	fillTextVersionsPast(t, rig.database, cut)
	callers := rig.callers(t)
	token := rig.cutCaller(t, cut)
	held := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.person && caller.login == token.login })
	if held < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.login)
	}
	present := callers[held]

	rows := map[string]asOfRow{}
	for _, row := range asOfEqualityRows {
		rows[row.route] = row
	}
	var reads []string
	changed := 0
	for _, route := range []string{"GET /api/v1/comments/{id}", "GET /api/v1/asks/{id}", "GET /api/v1/issues/{key}/messages/{id}"} {
		row, found := rows[route]
		if !found {
			t.Fatalf("the as_of harness holds no read of %s", route)
		}
		for _, read := range row.reads(world) {
			single := rig.read(t, token, read.target, false)
			if single.status != http.StatusOK || single.header.Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Fatalf("%s alone answered the cut token %d %s with %s %q, want 200 naming the cut %s",
					read.target, single.status, abbreviateAnswer(single.body), contracts.DispatchAsOfHeader,
					single.header.Get(contracts.DispatchAsOfHeader), cut)
			}
			if now := rig.read(t, present, read.target, false); compactJSON(t, now.body) != compactJSON(t, single.body) {
				changed++
			}
			reads = append(reads, read.target)
		}
	}
	if changed == 0 {
		t.Fatalf("none of %v answers otherwise now than at the cut, so a member answered as of the present would pass", reads)
	}
	summary := "/api/v1/issues/" + world.parent + "/summary"
	if single := rig.read(t, token, summary, false); single.status != http.StatusForbidden ||
		!strings.Contains(string(single.body), contracts.DispatchAsOfTokenNotServed) {
		t.Fatalf("%s alone answered the cut token %d %s, want 403 %s", summary, single.status, abbreviateAnswer(single.body),
			contracts.DispatchAsOfTokenNotServed)
	}
	reads = append(reads, summary)

	for _, version := range []string{"v1", "v2"} {
		got := rig.read(t, token, referenceReadsOf(version, reads...), false)
		if got.status != http.StatusOK {
			t.Errorf("%s: the read of several records answered the cut token %d %s, want 200 with each member as its single read answers",
				version, got.status, abbreviateAnswer(got.body))
			continue
		}
		var answer page[referenceRead]
		if err := json.Unmarshal(got.body, &answer); err != nil || len(answer.Items) != len(reads) {
			t.Fatalf("%s: the answer %s holds no member per read (%v)", version, abbreviateAnswer(got.body), err)
		}
		for index, read := range reads {
			member := answer.Items[index]
			single := rig.read(t, token, read, false)
			if member.Status != single.status {
				t.Errorf("%s: %s answered the cut token status %d in the read of several, and %d alone", version, read, member.Status, single.status)
			}
			if got, want := compactJSON(t, member.Body), compactJSON(t, single.body); got != want {
				t.Errorf("%s: %s answered the cut token\n%s\nin the read of several, and alone\n%s", version, read, got, want)
			}
		}
	}
}

// A member whose single read panics ends only the request it is a member of, as net/http ends a
// single read whose handler panics, and not the process: the members run on worker goroutines,
// where nothing recovers a panic, so the handler raises the member's panic again on the request's
// own goroutine once every member settled. There net/http recovers it, and the access log marks the
// request aborted. The other member is still read. A panic with http.ErrAbortHandler itself is
// raised as itself, which net/http aborts without a log line; an error that wraps it is not that
// sentinel to net/http, so it is raised as any other panic is. The panic names the read by its path
// alone: the query its client wrote, which the access log leaves out, stays out of the line net/http
// logs too. A panic net/http logs is raised over an abort another member raised first: the last row
// fills every worker slot with an exact abort before its panicking member, which errgroup starts
// only once a slot is free, so after an abort was held. The single reads are stand-in routes, some
// of which panic on purpose.
func TestAMemberWhoseSingleReadPanicsEndsOnlyItsRequest(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	wrapped := fmt.Errorf("the member's read gave up: %w", http.ErrAbortHandler)
	for _, c := range []struct {
		panicked any
		aborts   int
	}{
		{panicked: "the member's read broke"},
		{panicked: http.ErrAbortHandler},
		{panicked: wrapped},
		{panicked: "the member's read broke", aborts: referenceReadsAtOnce},
	} {
		panicked := c.panicked
		logged := captureDebugLog(t)
		s := &server{}
		var calmRead atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if strings.HasPrefix(id, "aborts-") {
				panic(http.ErrAbortHandler)
			}
			if id == "panics" {
				panic(panicked)
			}
			calmRead.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"comment":{"id":"calm"}}`))
		})
		s.referenceReads = mux
		row := madeUpRow()
		row.Query, row.List = referenceReadsQuery{}, listBounds{Default: referenceTargetsMax, Max: referenceTargetsMax}
		route := madeUpV2Route(row)
		handler := accesslog.HandlerFunc("/api/v2/reference-reads", func(w http.ResponseWriter, r *http.Request) {
			decoded, err := decodeV2Request(r, route)
			if err != nil {
				t.Errorf("decode the read of several records: %v", err)
				return
			}
			s.listReferenceReads(w, decoded)
		})
		caller := context.WithValue(context.Background(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Credential: scopelessCredential}})
		reads := make([]string, 0, c.aborts+2)
		for index := range c.aborts {
			reads = append(reads, fmt.Sprintf("/api/v1/comments/aborts-%d", index))
		}
		reads = append(reads, "/api/v1/comments/panics?as_of=query-marker", "/api/v1/comments/calm")
		request := httptest.NewRequest(http.MethodGet, referenceReadsOf("v2", reads...), nil).WithContext(caller)
		response := httptest.NewRecorder()
		recovered := func() (value any) {
			defer func() { value = recover() }()
			handler.ServeHTTP(response, request)
			return nil
		}()

		if panicked == http.ErrAbortHandler {
			if recovered != http.ErrAbortHandler {
				t.Errorf("a member that aborted raised %v on the request's goroutine, want http.ErrAbortHandler", recovered)
			}
		} else {
			member, ok := recovered.(*memberPanic)
			if !ok || member.path != "/api/v1/comments/panics" || member.value != panicked {
				t.Fatalf("after %d aborts, the request's goroutine recovered %#v, want the panic of /api/v1/comments/panics", c.aborts, recovered)
			}
			message := member.Error()
			if !strings.Contains(message, fmt.Sprint(panicked)) || !strings.Contains(message, "reference_reads_test.go") {
				t.Errorf("the raised panic reads %q, want the member's value and the stack it panicked on", message)
			}
			if strings.Contains(message, "query-marker") {
				t.Errorf("the raised panic reads %q, which carries the member's query", message)
			}
		}
		if !calmRead.Load() {
			t.Errorf("%v: the other member was not read", panicked)
		}
		if response.Body.Len() != 0 {
			t.Errorf("%v: answered %q, want no answer for a request a member's panic ended", panicked, response.Body.String())
		}
		if lines := accessLines(t, logged); len(lines) != 1 || !strings.Contains(lines[0], "aborted=true") || !strings.Contains(lines[0], " status=500 ") || strings.Contains(lines[0], "query-marker") {
			t.Errorf("%v: request lines %q, want one marked aborted=true with status=500 and no member query", panicked, lines)
		}
	}
}

// When several members panic, the request raises the first panic held, except that a panic net/http
// logs replaces a held http.ErrAbortHandler, which net/http aborts without a log line and so would
// hide the other member's fault. A request sets only the order in which an abort is held first
// (TestAMemberWhoseSingleReadPanicsEndsOnlyItsRequest): this holds the panics in each order itself.
func TestAMemberPanicNetHTTPLogsIsRaisedOverAHeldAbort(t *testing.T) {
	t.Parallel()
	abort := &memberPanic{path: "/api/v1/comments/aborts", value: http.ErrAbortHandler}
	secondAbort := &memberPanic{path: "/api/v1/comments/aborts-too", value: http.ErrAbortHandler}
	broke := &memberPanic{path: "/api/v1/comments/broke", value: "the member's read broke"}
	alsoBroke := &memberPanic{path: "/api/v1/comments/also-broke", value: "another member's read broke"}
	wrapped := &memberPanic{path: "/api/v1/comments/gave-up", value: fmt.Errorf("the member's read gave up: %w", http.ErrAbortHandler)}
	for _, c := range []struct {
		name  string
		order []*memberPanic
		want  *memberPanic
	}{
		{"an abort, then a panic", []*memberPanic{abort, broke}, broke},
		{"an abort, then an error that wraps the abort", []*memberPanic{abort, wrapped}, wrapped},
		{"a panic, then an abort", []*memberPanic{broke, abort}, broke},
		{"two panics", []*memberPanic{broke, alsoBroke}, broke},
		{"two aborts", []*memberPanic{abort, secondAbort}, abort},
	} {
		var held atomic.Pointer[memberPanic]
		for _, p := range c.order {
			p.holdIn(&held)
		}
		if got := held.Load(); got != c.want {
			t.Errorf("%s: held the panic of %s, want that of %s", c.name, got.path, c.want.path)
		}
	}
}

// A member whose single read answers a server fault shows in the access log as that single read
// does when sent alone: a line of its own, with the read's route and its status, beside the
// request's own line, which reads 200, so monitoring that reads the log's statuses still sees it.
// A member answered below 500 writes no line. The single reads are stand-in routes on the mux the
// members run through, one of which answers 503.
func TestAMemberWhoseSingleReadFailsWritesItsOwnAccessLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	logged := captureDebugLog(t)
	s := &server{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.PathValue("id") == "busy" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"DATABASE_BUSY","error":"the database is busy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"comment":{"id":"fine"}}`))
	})
	s.referenceReads = mux
	row := madeUpRow()
	row.Query, row.List = referenceReadsQuery{}, listBounds{Default: referenceTargetsMax, Max: referenceTargetsMax}
	route := madeUpV2Route(row)
	handler := accesslog.HandlerFunc("/api/v2/reference-reads", func(w http.ResponseWriter, r *http.Request) {
		decoded, err := decodeV2Request(r, route)
		if err != nil {
			t.Errorf("decode the read of several records: %v", err)
			return
		}
		s.listReferenceReads(w, decoded)
	})
	caller := context.WithValue(context.Background(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Credential: scopelessCredential}})
	request := httptest.NewRequest(http.MethodGet, referenceReadsOf("v2", "/api/v1/comments/busy?view=full", "/api/v1/comments/fine"), nil).WithContext(caller)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("answered %d %s, want 200 with both members", response.Code, response.Body.String())
	}
	lines := accessLines(t, logged)
	var members, requests []string
	for _, line := range lines {
		if strings.Contains(line, " member_of=") {
			members = append(members, line)
		} else {
			requests = append(requests, line)
		}
	}
	if len(requests) != 1 || !strings.Contains(requests[0], " route=/api/v2/reference-reads ") || !strings.Contains(requests[0], " status=200 ") {
		t.Errorf("request lines %q, want the read of several's one line with status=200", requests)
	}
	if len(members) != 1 {
		t.Fatalf("member lines %q, want one, for the member that answered 503", members)
	}
	for _, want := range []string{
		" method=GET ",
		" route=/api/v1/comments/{id} ",
		" path=/api/v1/comments/busy ",
		" status=503 ",
		" elapsed_ms=",
		" member_of=/api/v2/reference-reads",
	} {
		if !strings.Contains(members[0], want) {
			t.Errorf("member line %q does not carry %q", members[0], want)
		}
	}
	if strings.Contains(members[0], "view=full") || strings.Contains(members[0], " db_ms=") {
		t.Errorf("member line %q carries the read's query or a store time, which stays on the request's line", members[0])
	}
}
