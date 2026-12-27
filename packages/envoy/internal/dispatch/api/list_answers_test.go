package api

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type listReadOptions struct {
	login   string
	trees   bool
	gzip    bool
	etag    string
	counted bool
	timed   bool
}

func listRead(t *testing.T, handler http.Handler, target string, options listReadOptions) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	if options.counted {
		ctx = context.WithValue(ctx, countedRead{}, true)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", cmp.Or(options.login, "alice"))
	if options.trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	if options.gzip {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	if options.etag != "" {
		request.Header.Set("If-None-Match", options.etag)
	}
	if options.timed {
		request.Header.Set(contracts.DispatchTimingHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func listETagOf(t *testing.T, response *httptest.ResponseRecorder, what string) string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	if response.Body.Len() == 0 {
		t.Fatalf("%s carries no body", what)
	}
	etag := response.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("%s carries no ETag", what)
	}
	return etag
}

func requireNotModified(t *testing.T, response *httptest.ResponseRecorder, etag, what string) {
	t.Helper()
	if response.Code != http.StatusNotModified {
		t.Fatalf("%s: status=%d body=%s, want 304", what, response.Code, response.Body.String())
	}
	if got := response.Header().Get("ETag"); got != etag {
		t.Errorf("%s: ETag = %q, want the %s it was asked with", what, got, etag)
	}
	if response.Body.Len() != 0 {
		t.Errorf("%s carries %d bytes of body, want none", what, response.Body.Len())
	}
}

func requireListVary(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	named := map[string]bool{}
	for _, line := range response.Header().Values("Vary") {
		for _, field := range strings.Split(line, ",") {
			named[http.CanonicalHeaderKey(strings.TrimSpace(field))] = true
		}
	}
	for _, want := range []string{displayTreesHeader, "Accept-Encoding"} {
		if !named[http.CanonicalHeaderKey(want)] {
			t.Errorf("%s: Vary = %q, want %s named in it", what, response.Header().Values("Vary"), want)
		}
	}
}

func listTargets(t *testing.T, handler http.Handler, project string, comments int) (key, commentList, activityFeed string) {
	t.Helper()
	key = issueWithComments(t, handler, project, comments)
	return key, "/api/v1/issues/" + key + "/comments", "/api/v1/issues/" + key + "/events"
}

func issueLastSeq(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(),
		`select last_seq from issues where key = $1`, key).Scan(&lastSeq); err != nil {
		t.Fatalf("read %s's event sequence: %v", key, err)
	}
	return lastSeq
}

// An unchanged list answers a reader holding its own ETag a 304 with no body, and a reader holding
// a stale one the whole answer again, under the ETag it had all along. Both lists, both readings.
func TestAnUnchangedListAnswersNotModifiedToItsOwnETag(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, comments, feed := listTargets(t, handler, "ETAG", 3)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		for _, read := range []struct {
			name  string
			trees bool
		}{
			{"with trees", true},
			{"without trees", false},
		} {
			t.Run(list.name+" "+read.name, func(t *testing.T) {
				what := "GET " + list.target + " " + read.name
				first := listRead(t, handler, list.target, listReadOptions{trees: read.trees})
				etag := listETagOf(t, first, what)

				again := listRead(t, handler, list.target, listReadOptions{trees: read.trees, etag: etag})
				requireNotModified(t, again, etag, what+" holding its own ETag")

				stale := listRead(t, handler, list.target, listReadOptions{trees: read.trees, etag: `"a validator of another answer"`})
				if got := listETagOf(t, stale, what+" holding a stale ETag"); got != etag {
					t.Errorf("%s holding a stale ETag answers %s, want the %s the list stands at", what, got, etag)
				}
				if !bytes.Equal(stale.Body.Bytes(), first.Body.Bytes()) {
					t.Errorf("%s holding a stale ETag answers %d bytes, want the %d the whole answer carries",
						what, stale.Body.Len(), first.Body.Len())
				}
			})
		}
	}
}

func TestTimedCommentListGetsAFreshIDWhenNotModified(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, _, _ := newTestServer(t, testServerOptions{logger: logger})
	_, comments, _ := listTargets(t, handler, "TIMED", 1)
	before := len(accessLines(t, logged))

	first := listRead(t, handler, comments, listReadOptions{timed: true})
	etag := listETagOf(t, first, comments)
	again := listRead(t, handler, comments, listReadOptions{timed: true, etag: etag})
	requireNotModified(t, again, etag, comments)

	lines := accessLines(t, logged)[before:]
	if len(lines) != 2 {
		t.Fatalf("two requests wrote %d access-log lines: %v", len(lines), lines)
	}
	ids := [2]string{}
	for i, response := range []*httptest.ResponseRecorder{first, again} {
		result := response.Result()
		values := result.Header.Values(contracts.DispatchTimingIDHeader)
		defer result.Body.Close()
		if len(values) != 1 {
			t.Fatalf("status %d timing headers = %q, want one", response.Code, values)
		}
		id, err := uuid.Parse(values[0])
		if err != nil || id.Version() != 4 || id.String() != values[0] {
			t.Fatalf("status %d timing ID %q is not a canonical v4 UUID", response.Code, values[0])
		}
		ids[i] = values[0]
		fields := strings.Fields(lines[i])
		if !slices.Contains(fields, fmt.Sprintf("status=%d", response.Code)) ||
			!slices.Contains(fields, "request_id="+ids[i]) {
			t.Errorf("status %d timing ID %q does not match access-log line: %s", response.Code, ids[i], lines[i])
		}
	}
	if ids[0] == ids[1] {
		t.Errorf("304 reused the 200 timing ID %q", ids[0])
	}
}

// Both lists tell every cache between a browser and Dispatch that the trees header and the
// accepted encoding each choose their bytes, on the answer and on the 304 that revalidates it: a
// 304 that named neither would let a cache hand a caller the answer written for the other.
func TestBothListsVaryOnTheTreesHeaderAndTheAcceptedEncoding(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, comments, feed := listTargets(t, handler, "VARY", 2)
	for _, target := range []string{comments, feed} {
		answered := listRead(t, handler, target, listReadOptions{trees: true})
		etag := listETagOf(t, answered, "GET "+target)
		requireListVary(t, answered, "the 200 of GET "+target)

		notModified := listRead(t, handler, target, listReadOptions{trees: true, etag: etag})
		requireNotModified(t, notModified, etag, "GET "+target+" holding its own ETag")
		requireListVary(t, notModified, "the 304 of GET "+target)
	}
}

// An edited comment moves the comment list's ETag and the answer carries the new wording: the
// negative control of a warm read that is served from what was kept.
func TestAnEditedCommentChangesTheCommentListsETag(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "EDITL", "An edited comment", "A spec")
	comment := createReferenceAPIComment(t, handler, issue.Key, "The **first** wording of this comment.")
	target := "/api/v1/issues/" + issue.Key + "/comments"

	first := listRead(t, handler, target, listReadOptions{trees: true})
	etag := listETagOf(t, first, "GET "+target)

	const edited = "The **second** wording, which the list has to answer."
	requireEdit(t, "edit the comment", editCommentAs(t, handler, comment.ID, edited, nil, nil))

	again := listRead(t, handler, target, listReadOptions{trees: true, etag: etag})
	what := "GET " + target + " after the edit, holding the ETag from before it"
	if got := listETagOf(t, again, what); got == etag {
		t.Fatalf("%s answers the same ETag %s, so a reader of the edited comment would be told nothing changed", what, etag)
	}
	requireAnsweredTree(t, again, "0.body_tree", edited)
}

// A delivery attempt opened on a mentioned comment moves the comment list's ETag although it
// appends no event and leaves the issue's last_seq where it was. This is the case the strong
// validator exists for: an ETag over that column would answer 304 to a reader whose list now
// shows an attempt it has never seen.
func TestANewDeliveryAttemptChangesTheCommentListsETagWithNoEventAppended(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "DLVRL", "A delivery attempt", "A spec")
	comment := createReferenceAPIComment(t, handler, issue.Key, "A comment a session is to be told about.")
	target := "/api/v1/issues/" + issue.Key + "/comments"

	first := listRead(t, handler, target, listReadOptions{trees: true})
	etag := listETagOf(t, first, "GET "+target)
	before := issueLastSeq(t, database, issue.Key)

	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending', now())
	`, comment.ID); err != nil {
		t.Fatalf("open the delivery attempt: %v", err)
	}
	if after := issueLastSeq(t, database, issue.Key); after != before {
		t.Fatalf("the issue's last_seq moved from %d to %d; this case needs a write that appends no event", before, after)
	}

	again := listRead(t, handler, target, listReadOptions{trees: true, etag: etag})
	what := "GET " + target + " after the attempt was opened, holding the ETag from before it"
	if got := listETagOf(t, again, what); got == etag {
		t.Fatalf("%s answers the same ETag %s though the list now carries a delivery attempt", what, etag)
	}
	if _, held := valueAt(t, again, "0.deliveries.0"); !held {
		t.Errorf("the answer carries no delivery attempt:\n\t%s", again.Body.String())
	}
}

// A deploy that reads markdown differently moves both validators, however the answers themselves
// come out: the display parser version is hashed into each, so no ETag the build before it gave is
// matched by this one.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest).
func TestADeployOfANewDisplayParserVersionChangesBothListETags(t *testing.T) {
	handler := newTestHandler(t)
	_, comments, feed := listTargets(t, handler, "PRSRL", 2)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			before := listETagOf(t, listRead(t, handler, list.target, listReadOptions{trees: true}), "GET "+list.target)

			restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
			defer restore()
			answered := listRead(t, handler, list.target, listReadOptions{trees: true, etag: before})
			what := fmt.Sprintf("GET %s at display parser version %d", list.target, pmdoc.DisplayTreeVersionNow())
			if got := listETagOf(t, answered, what); got == before {
				t.Errorf("%s answers the ETag %s the version before it gave", what, before)
			}
		})
	}
}

// The feed's validator covers the query that chooses its page: two pages of one issue never share
// an ETag, and a reader holding one page's validator is answered the whole of another.
func TestTheActivityFeedsETagChangesWithItsPagingQuery(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, _, feed := listTargets(t, handler, "PAGEL", 3)
	etags := map[string]string{}
	for _, query := range []string{"", "?limit=1", "?limit=2", "?order=desc", "?after=1", "?ids=1"} {
		what := "GET " + feed + query
		etag := listETagOf(t, listRead(t, handler, feed+query, listReadOptions{trees: true}), what)
		for earlier, held := range etags {
			if held == etag {
				t.Errorf("%s answers the ETag of GET %s (%s): its paging query is not in the validator",
					what, feed+earlier, etag)
			}
		}
		etags[query] = etag
	}
	crossed := listRead(t, handler, feed+"?limit=1", listReadOptions{trees: true, etag: etags[""]})
	if crossed.Code != http.StatusOK {
		t.Errorf("GET %s?limit=1 holding the whole feed's ETag: status=%d, want 200", feed, crossed.Code)
	}
}

// A caller that asks for the display trees and one that sends no header never share a validator,
// for either list: the reading is hashed into the ETag, so neither can be answered 304 against the
// other's.
func TestATreesRequestAndOneWithoutNeverShareAListETag(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, comments, feed := listTargets(t, handler, "TREEL", 2)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			with := listETagOf(t, listRead(t, handler, list.target, listReadOptions{trees: true}), "GET "+list.target+" with trees")
			without := listETagOf(t, listRead(t, handler, list.target, listReadOptions{}), "GET "+list.target+" without trees")
			if with == without {
				t.Fatalf("%s answers one ETag %s for both readings", list.name, with)
			}
			crossed := listRead(t, handler, list.target, listReadOptions{etag: with})
			if crossed.Code != http.StatusOK {
				t.Errorf("GET %s without trees, holding the trees reading's ETag: status=%d, want 200",
					list.target, crossed.Code)
			}
		})
	}
}

// An issue with no comments answers the same bytes to both readings, and still answers an ETag of
// its own to each: this is the list a validator over the bytes alone would hand to the wrong
// caller, which is why the reading is hashed in beside them.
func TestAnEmptyCommentListAnswersOneETagPerReading(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "EMPTYL", "No comments at all", "A spec")
	target := "/api/v1/issues/" + issue.Key + "/comments"

	with := listRead(t, handler, target, listReadOptions{trees: true})
	without := listRead(t, handler, target, listReadOptions{})
	withETag := listETagOf(t, with, "GET "+target+" with trees")
	withoutETag := listETagOf(t, without, "GET "+target+" without trees")
	if !bytes.Equal(with.Body.Bytes(), without.Body.Bytes()) {
		t.Fatalf("an empty comment list answers %q with trees and %q without; this case needs the one answer",
			with.Body.String(), without.Body.String())
	}
	if withETag == withoutETag {
		t.Errorf("both readings of the empty comment list answer the ETag %s", withETag)
	}
}

// A second read of an unchanged list is written from what the first read kept. Each is answered
// before its rows are read at all - the feed from the issue's event sequence, the comment list
// from its watermark (answerCommentList) - so no statement of either touches the table its answer
// is built from, and both are written without encoding or compressing anything again. The sight
// gate's resolve of what the caller sees, which every request of the route sends before its
// handler, is left out of the count (withoutViewerResolve).
// If this test fails because it is brittle, delete it.
func TestASecondReadOfEachListIsAnsweredFromTheKeptBytes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    traced,
		identity: headerIdentity(database),
		settle:   time.Hour,
	})
	key, comments, feed := listTargets(t, handler, "WARML", 5)
	for _, list := range []struct {
		name, target string
		basis        func(ctx context.Context) error
	}{
		{"the comment list", comments, func(ctx context.Context) error {
			_, err := served.readCommentListBasis(ctx, issueOwner(key))
			return err
		}},
		{"the activity feed", feed, func(ctx context.Context) error {
			options, err := parseEventListOptions(httptest.NewRequest(http.MethodGet, feed, nil))
			if err != nil {
				return err
			}
			page, arguments, err := eventPage(ctx, issueOwner(key), options)
			if err != nil {
				return err
			}
			_, err = served.issueEventBasis(ctx, page, arguments)
			return err
		}},
	} {
		t.Run(list.name, func(t *testing.T) {
			first := listRead(t, handler, list.target, listReadOptions{trees: true})
			etag := listETagOf(t, first, "the first read of "+list.target)

			counter.take()
			if err := list.basis(context.WithValue(context.Background(), countedRead{}, true)); err != nil {
				t.Fatalf("read the basis of %s: %v", list.target, err)
			}
			basis := counter.take()
			if len(basis) != 1 {
				t.Fatalf("the basis of %s ran %d statements, want one:\n%s", list.target, len(basis), strings.Join(roundTripLines(basis), "\n"))
			}

			answered := served.listAnswers.answered()
			second := listRead(t, handler, list.target, listReadOptions{trees: true, counted: true})
			counted := withoutViewerResolve(t, counter.take())

			if got := listETagOf(t, second, "the second read of "+list.target); got != etag {
				t.Fatalf("the second read of %s answers %s, want the %s the first gave", list.target, got, etag)
			}
			if !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("the second read of %s answers %d bytes, want the %d the first answered",
					list.target, second.Body.Len(), first.Body.Len())
			}
			if written := served.listAnswers.answered() - answered; written != 1 {
				t.Errorf("the cache wrote %d answers over the second read of %s, want the one it kept:\n%s",
					written, list.target, strings.Join(roundTripLines(counted), "\n"))
			}
			if len(counted) != 1 || counted[0] != basis[0] {
				t.Errorf("the second read of %s ran %d statements besides the sight gate's resolve, want the one statement of its basis alone:\n%s\nits basis:\n%s",
					list.target, len(counted), strings.Join(roundTripLines(counted), "\n"), strings.Join(roundTripLines(basis), "\n"))
			}
		})
	}
}

// A warm read that takes gzip is written the kept compressed bytes: one gzip stream, not two, and
// what it decodes to is the JSON the same read is answered without the header. Serving the
// compressed form is why these answers set their own Content-Encoding, which is what keeps the
// compression layer from compressing them a second time (list_answers.go).
func TestAWarmGzipReadOfAListIsCompressedOnce(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{})
	_, comments, feed := listTargets(t, handler, "GZWARM", 6)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			plain := listRead(t, handler, list.target, listReadOptions{trees: true})
			listETagOf(t, plain, "GET "+list.target+" taking no encoding")
			if plain.Body.Len() <= compressibleMinimum {
				t.Fatalf("%s answers %d bytes, which is under the %d this case has to be above",
					list.name, plain.Body.Len(), compressibleMinimum)
			}

			first := listRead(t, handler, list.target, listReadOptions{trees: true, gzip: true})
			etag := listETagOf(t, first, "GET "+list.target+" taking gzip")
			if got := first.Header().Get("Content-Encoding"); got != compressedEncoding {
				t.Fatalf("GET %s taking gzip: Content-Encoding = %q, want %q", list.target, got, compressedEncoding)
			}

			second := listRead(t, handler, list.target, listReadOptions{trees: true, gzip: true, etag: `"a validator of another answer"`})
			if got := listETagOf(t, second, "the second gzip read of "+list.target); got != etag {
				t.Fatalf("the second gzip read of %s answers %s, want the %s the first gave", list.target, got, etag)
			}
			if got := second.Header().Get("Content-Encoding"); got != compressedEncoding {
				t.Errorf("the second gzip read of %s: Content-Encoding = %q, want %q", list.target, got, compressedEncoding)
			}
			if !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("the second gzip read of %s answers %d bytes, want the %d the first answered",
					list.target, second.Body.Len(), first.Body.Len())
			}
			if decoded := gunzip(t, second.Body.Bytes()); !bytes.Equal(decoded, plain.Body.Bytes()) {
				t.Errorf("the kept gzip answer of %s decodes to %d bytes, want the %d the same read answers without the header",
					list.target, len(decoded), plain.Body.Len())
			}
		})
	}
}

func emptyIssuesAsAScenarioResetDoes(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`truncate table issues cascade`,
		`update projects set next_number = 1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("empty the issues (%s): %v", statement, err)
		}
	}
}

// A key a new issue takes from an old one is never answered either of the old issue's lists.
// Both validators stand on counters a new issue of the key can reach again: the feed's on
// issues.last_seq, a counter of the issue row that starts again with it, and the comment list's
// on that and on the list's watermark, which a new issue with no comment keeps at the old count
// and a database restored under a running server starts again. So two issues of one key, each
// with one comment over a watermark that started again, stand at one sequence and one count and
// would otherwise be given one ETag: the second issue's reader would be answered 304, or
// written the bytes this server kept for the first. The issue's created_at is hashed in beside
// the counters so neither can happen, which is what the browser harness needs of it - it empties
// `issues` and restarts each project's numbering between scenarios, under a server process that
// keeps running - and what a database restored under a running server needs of it. The /api/v2
// lists that answer for the two are held to the same, so a client that moves off /api/v1 keeps it.
func TestANewIssueUnderARecycledKeyIsNeverAnsweredTheOldIssuesLists(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	first := createInteractionIssue(t, handler, "RECYCL", "The first issue of this key", "")
	createReferenceAPIComment(t, handler, first.Key, "A comment on the first issue")
	lists := []struct{ name, target, was, is string }{
		{"comment list", commentListOf(first.Key), "A comment on the first issue", "A comment on the second issue"},
		{"activity feed", "/api/v1/issues/" + first.Key + "/events", "The first issue of this key", "The second issue of this key"},
		{"/api/v2 comment list", "/api/v2/issues/" + first.Key + "/comments", "A comment on the first issue", "A comment on the second issue"},
		{"/api/v2 activity feed", "/api/v2/issues/" + first.Key + "/events", "The first issue of this key", "The second issue of this key"},
	}
	beforeETags := make([]string, len(lists))
	for i, list := range lists {
		before := listRead(t, handler, list.target, listReadOptions{trees: true})
		beforeETags[i] = listETagOf(t, before, "the first issue's "+list.name)
		if !strings.Contains(before.Body.String(), list.was) {
			t.Fatalf("the first issue's %s answers %s, want %q in it", list.name, before.Body.String(), list.was)
		}
	}
	beforeSeq := issueLastSeq(t, database, first.Key)
	beforeCount := commentWatermark(t, database, first.Key)

	emptyIssuesAsAScenarioResetDoes(t, database)
	if _, err := database.Pool.Exec(context.Background(), `truncate table comment_watermarks, comment_list_marks`); err != nil {
		t.Fatalf("empty the comment lists' counters and marks: %v", err)
	}

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "RECYCL", "title": "The second issue of this key", "spec": "",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", created.Code, created.Body.String())
	}
	second := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if second.Key != first.Key {
		t.Fatalf("the second issue is %s, want the %s the first had: this case needs the key back", second.Key, first.Key)
	}
	createReferenceAPIComment(t, handler, second.Key, "A comment on the second issue")
	if seq := issueLastSeq(t, database, second.Key); seq != beforeSeq {
		t.Fatalf("the two issues of %s stand at sequences %d and %d: this case needs the one sequence",
			first.Key, beforeSeq, seq)
	}
	if count := commentWatermark(t, database, second.Key); count != beforeCount {
		t.Fatalf("the two comment lists of %s stand at counts %d and %d: this case needs the one count",
			first.Key, beforeCount, count)
	}

	for i, list := range lists {
		t.Run(list.name, func(t *testing.T) {
			after := listRead(t, handler, list.target, listReadOptions{trees: true})
			afterETag := listETagOf(t, after, "the second issue's "+list.name)
			if afterETag == beforeETags[i] {
				t.Errorf("both issues of %s answer the %s ETag %s", first.Key, list.name, afterETag)
			}
			if body := after.Body.String(); !strings.Contains(body, list.is) || strings.Contains(body, list.was) {
				t.Errorf("the %s of %s answers %s, want the one of the issue that holds the key now: %q in it and %q not",
					list.name, first.Key, body, list.is, list.was)
			}

			holding := listRead(t, handler, list.target, listReadOptions{trees: true, etag: beforeETags[i]})
			if got := listETagOf(t, holding, "the "+list.name+" read holding the first issue's ETag"); got != afterETag {
				t.Fatalf("a reader holding the first issue's validator is answered %s, want the %s the %s stands at",
					got, afterETag, list.name)
			}
			if !bytes.Equal(holding.Body.Bytes(), after.Body.Bytes()) {
				t.Errorf("a reader holding the first issue's validator is answered %d bytes, want the %d the %s carries",
					holding.Body.Len(), after.Body.Len(), list.name)
			}
		})
	}
}

// Two builds never share a list validator, however alike the data under them. A deploy can
// change what these lists carry without moving the display parser version - a new field, a
// shaper that fills one it filled wrongly - and the browser revalidates with the body it holds,
// so an ETag that named only the data would answer every open tab 304 against the build before
// this one, and the two builds of a rolling deploy would give one validator for two answers.
//
// The two builds are two servers, each handed the commit it was built from (Deps.BuildCommit),
// on the one database: the rows they answer are the same rows, so the only thing that can part
// their validators is the build.
func TestTwoBuildsNeverShareAListValidator(t *testing.T) {
	t.Parallel()
	before, database, _, _ := newRegisteredTestServer(t, testServerOptions{buildCommit: strings.Repeat("a", 40)})
	_, comments, feed := listTargets(t, before, "BUILDL", 2)
	after, _, _ := newTestServer(t, testServerOptions{store: database, buildCommit: strings.Repeat("b", 40)})
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			first := listRead(t, before, list.target, listReadOptions{trees: true})
			given := listETagOf(t, first, "GET "+list.target)

			answered := listRead(t, after, list.target, listReadOptions{trees: true, etag: given})
			what := "GET " + list.target + " from the build after it"
			if got := listETagOf(t, answered, what); got == given {
				t.Errorf("%s answers the ETag %s the build before it gave", what, given)
			}
			if !bytes.Equal(answered.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s answers %d bytes, want the %d of the same data the build before it answered",
					what, answered.Body.Len(), first.Body.Len())
			}
		})
	}
}

// A kept answer is charged what the entry really holds: the whole buffer handed over, the bytes
// of the key's own strings and a fixed cost for the entry. The owner in that key is the path the
// caller spelled, which it chooses and can make as long as it likes, so an answer of a few bytes
// under a key of a megabyte costs the megabyte and a bounded number of them evicts. Charged the
// answer's length alone, 64 MiB of bound would hold 22 million such entries and the keys alone
// would fill the pod.
func TestAKeptListAnswerIsChargedTheKeyAndTheBufferItHolds(t *testing.T) {
	t.Parallel()
	cache := newListAnswerCache(listAnswerCacheBytes)
	const ownerBytes = 1 << 20
	body := make(listAnswerBytes, 3, 4096)
	key := listAnswerKey{route: eventFeedRoute, owner: strings.Repeat("k", ownerBytes), etag: `"a validator"`}

	cache.keep(key, body)
	want := int64(cap(body)+ownerBytes+len(key.route)+len(key.etag)) + listAnswerEntryBytes
	if held := cache.Held(); held != want {
		t.Fatalf("a %d-byte answer under a %d-byte key is charged %d bytes, want the %d the entry holds",
			len(body), ownerBytes, held, want)
	}

	for i := range int(listAnswerCacheBytes/want) + 1 {
		next := key
		next.owner = fmt.Sprintf("%s-%d", key.owner, i)
		cache.keep(next, body)
		if held := cache.Held(); held > listAnswerCacheBytes {
			t.Fatalf("after %d answers under keys of %d bytes the cache is charged %d, over its %d bound",
				i+2, ownerBytes, held, int64(listAnswerCacheBytes))
		}
	}
	if _, held := cache.Get(key); held {
		t.Error("the first answer was kept though the keys that followed it passed the cache's whole bound")
	}
}

// A list of an owner no row holds is answered the empty list, as both routes have always
// answered one, and nothing of it is kept. The key would be the owner exactly as the request
// spelled it, so a signed-in caller asking for one made-up key after another - each as long as a
// URL may be - would otherwise fill this cache with empty lists under keys of its own choosing.
func TestAListOfAnOwnerNoRowHoldsKeepsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	missing := "NOSUCH-" + strings.Repeat("k", 4096)
	for _, list := range []struct{ name, target string }{
		{"the comment list", "/api/v1/issues/" + missing + "/comments"},
		{"the activity feed", "/api/v1/issues/" + missing + "/events"},
	} {
		t.Run(list.name, func(t *testing.T) {
			before := served.listAnswers.Held()
			answered := listRead(t, handler, list.target, listReadOptions{trees: true})
			listETagOf(t, answered, "GET "+list.target)
			if body := strings.TrimSpace(answered.Body.String()); body != "[]" {
				t.Fatalf("GET %s answers %q, want the empty list this case is about", list.target, body)
			}
			if held := served.listAnswers.Held(); held != before {
				t.Errorf("GET %s left the cache charged %d bytes, want the %d it held before: nothing of an owner with no row is kept",
					list.target, held, before)
			}
		})
	}
}

func requireEventAskBacklinkCount(t *testing.T, response *httptest.ResponseRecorder, askID string, want int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read event ask count: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	type event struct {
		Type    string           `json:"type"`
		Payload askBacklinkCount `json:"payload"`
	}
	var events []event
	if bytes.HasPrefix(bytes.TrimSpace(response.Body.Bytes()), []byte("{")) {
		events = decodeBody[struct {
			Items []event `json:"items"`
		}](t, response).Items
	} else {
		events = decodeBody[[]event](t, response)
	}
	found := false
	for _, event := range events {
		if event.Payload.ID != askID || !strings.HasPrefix(event.Type, "ask.") {
			continue
		}
		found = true
		if count := event.Payload.ReferencedByCount; count == nil || *count != want {
			t.Fatalf("%s for ask %s counts %v, want %d: %s", event.Type, askID, count, want, response.Body.String())
		}
	}
	if !found {
		t.Fatalf("no ask event for %s: %s", askID, response.Body.String())
	}
}

func TestKeptIssueEventPagesDoNotShareAuthorOnlyAskCounts(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "EVCOUNT", "Reader-specific event counts", "A public spec.")
	ask := createReferenceAPIAsk(t, handler, issue.Key, "Which release should ship?")
	createReferenceAPIComment(t, handler, issue.Key, "A public reference to dispatch://"+issue.Key+"/ask/"+ask.ID+".")
	comment := seedAuthorOnlyComment(t, database, issue.Key, model.Actor{Kind: "user", ID: "alice"}, "A reference reserved for its author.")
	seedExec(t, database, "the author-only comment's ask reference", `
		insert into refs (from_kind, from_id, kind, to_kind, to_id)
		values ('comment', $1, 'mentions', 'ask', $2)
	`, comment, ask.ID)
	alice, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("alice"))
	if err != nil {
		t.Fatal(err)
	}
	bob, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if !alice.Open || !bob.Open || alice.Restricted || bob.Restricted || alice.AnyPrivate || bob.AnyPrivate || !slices.Equal(alice.Sees, bob.Sees) {
		t.Fatalf("need two full members of the same all-public project set, got alice=%+v bob=%+v", alice, bob)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + issue.Key + "/events"
			first := listRead(t, handler, path, listReadOptions{login: "alice"})
			aliceTag := listETagOf(t, first, "alice's event page")
			requireEventAskBacklinkCount(t, first, ask.ID, 2)
			before := served.listAnswers.answered()
			warm := listRead(t, handler, path, listReadOptions{login: "alice"})
			requireEventAskBacklinkCount(t, warm, ask.ID, 2)
			if served.listAnswers.answered() != before+1 {
				t.Fatal("alice's second event page did not exercise the kept answer")
			}
			other := listRead(t, handler, path, listReadOptions{login: "bob"})
			bobTag := listETagOf(t, other, "bob's event page")
			requireEventAskBacklinkCount(t, other, ask.ID, 1)
			if aliceTag == bobTag {
				t.Fatalf("different author-only counts share ETag %s", aliceTag)
			}
			requireEventAskBacklinkCount(t, listRead(t, handler, path, listReadOptions{login: "bob", etag: aliceTag}), ask.ID, 1)
			requireEventAskBacklinkCount(t, listRead(t, handler, path, listReadOptions{login: "alice", etag: bobTag}), ask.ID, 2)
			requireNotModified(t, listRead(t, handler, path, listReadOptions{login: "alice", etag: aliceTag}), aliceTag, "alice's own validator")
			requireNotModified(t, listRead(t, handler, path, listReadOptions{login: "bob", etag: bobTag}), bobTag, "bob's own validator")
		})
	}
}

func TestAnEventPagesAskCountsLeaveOutAHiddenProjectsReferences(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	target := rig.issue(t, brokerTestProject, "A public ask", nil)
	source := rig.issue(t, privateTestProject, "A private reference", nil)
	ask := createReferenceAPIAsk(t, rig.handler, target, "Which deployment should ship?")
	for _, key := range []string{target, source} {
		createReferenceAPIComment(t, rig.handler, key, "A reference to dispatch://"+target+"/ask/"+ask.ID+".")
	}
	paths := []string{"/api/v1/issues/" + target + "/events", "/api/v2/issues/" + target + "/events"}
	tags := make([]string, len(paths))
	for index, path := range paths {
		alice := listRead(t, rig.handler, path, listReadOptions{login: "alice"})
		bob := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		requireEventAskBacklinkCount(t, alice, ask.ID, 2)
		requireEventAskBacklinkCount(t, bob, ask.ID, 2)
		if !bytes.Equal(alice.Body.Bytes(), bob.Body.Bytes()) {
			t.Fatalf("all-public event output differs between full members: alice=%s bob=%s", alice.Body, bob.Body)
		}
		tags[index] = listETagOf(t, bob, "bob's all-public event page")
	}
	rig.makePrivate(t)
	for index, path := range paths {
		t.Run(path, func(t *testing.T) {
			alice := listRead(t, rig.handler, path, listReadOptions{login: "alice"})
			requireEventAskBacklinkCount(t, alice, ask.ID, 2)
			bob := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[index]})
			requireEventAskBacklinkCount(t, bob, ask.ID, 1)
			if tag := listETagOf(t, bob, "bob's filtered event page"); tag == tags[index] || tag == alice.Header().Get("ETag") {
				t.Fatalf("filtered event count reuses a validator for a different answer: %s", tag)
			}
			requireEventAskBacklinkCount(t, listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: alice.Header().Get("ETag")}), ask.ID, 1)
		})
	}
}

func TestCommentValidatorsFollowOnePersonsMembershipWithTheSameProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory(), settle: time.Hour})
	issue := rig.issue(t, brokerTestProject, "Same reader membership change", nil)
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Same reader comment list", "# Shared\n")
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "carol", "full", "")
	file := uploadConversationFile(t, rig, "carol", "membership-source.txt", "Carol's personal source.")
	source := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments",
		map[string]any{"body": "Carol's personal quote."}, "carol"))
	for _, target := range []string{"/api/v1/issues/" + issue + "/comments", "/api/v1/artifacts/" + document.ID + "/comments"} {
		requireTaken(t, "write the visible comment", dispatchRequest(t, rig.handler, http.MethodPost, target,
			map[string]any{"body": "Visible to the same reader."}, "bob"), http.StatusCreated)
	}
	quotedIssue, quotedDocument := uuid.NewString(), uuid.NewString()
	seedExec(t, rig.database, "a project issue comment retaining personal source protection", `
		insert into comments (id, issue_key, author, body, answers, replies_to_quote)
		values ($1::uuid, $2, '{"kind":"user","id":"bob"}', 'Copied personal issue words.', $3::uuid, 'Carol personal quote')`,
		quotedIssue, issue, source)
	seedExec(t, rig.database, "a project document comment retaining personal source protection", `
		insert into comments (id, artifact_id, author, body, answers, replies_to_quote)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"bob"}', 'Copied personal document words.', $3::uuid, 'Carol personal quote')`,
		quotedDocument, document.ID, source)
	rig.makePrivate(t)
	full, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range full.Sees {
		seedMember(t, rig.database, rig.deps, "bob", "full", project)
	}
	full, err = access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"/api/v1/issues/" + issue + "/comments",
		"/api/v2/issues/" + issue + "/comments",
		"/api/v1/artifacts/" + document.ID + "/comments",
		"/api/v2/artifacts/" + document.ID + "/comments",
	}
	tags := map[string]string{}
	assert := func(path string, response *httptest.ResponseRecorder, copied bool) {
		t.Helper()
		requireTaken(t, "read membership-specific comments", response, http.StatusOK)
		secret := "Copied personal issue words."
		if strings.Contains(path, "/artifacts/") {
			secret = "Copied personal document words."
		}
		if strings.Contains(response.Body.String(), secret) != copied || !strings.Contains(response.Body.String(), "Visible to the same reader.") {
			t.Fatalf("same-person comment projection copied=%t at %s: %s", copied, path, response.Body)
		}
	}
	for _, path := range paths {
		response := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		assert(path, response, true)
		tags[path] = listETagOf(t, response, "full member's comment page")
		assert(path, listRead(t, rig.handler, path, listReadOptions{login: "bob"}), true)
		requireNotModified(t, listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[path]}), tags[path], "unchanged full membership")
	}
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	limited, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if !full.Open || full.Restricted || limited.Open || !limited.Restricted || !slices.Equal(full.Sees, limited.Sees) {
		t.Fatalf("need one person with changed membership and unchanged projects: full=%+v limited=%+v", full, limited)
	}
	limitedTags := map[string]string{}
	for _, path := range paths {
		answered := rig.served.listAnswers.answered()
		response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[path]})
		assert(path, response, false)
		limitedTags[path] = listETagOf(t, response, "limited member's comment page")
		if limitedTags[path] == tags[path] || rig.served.listAnswers.answered() != answered {
			t.Fatal("changed membership reused the full member's validator or kept bytes")
		}
		assert(path, listRead(t, rig.handler, path, listReadOptions{login: "bob"}), false)
		requireNotModified(t, listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: limitedTags[path]}), limitedTags[path], "unchanged limited membership")
	}
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, path := range paths {
		assert(path, listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: limitedTags[path]}), true)
	}
}
