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

// If this test fails because it is brittle, delete it.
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
	_, comments, feed := listTargets(t, handler, "WARML", 5)
	for _, list := range []struct{ name, target, forbidden string }{
		{"the comment list", comments, "from comments"},
		{"the activity feed", feed, "from events"},
	} {
		t.Run(list.name, func(t *testing.T) {
			first := listRead(t, handler, list.target, listReadOptions{trees: true})
			etag := listETagOf(t, first, "the first read of "+list.target)

			answered := served.listAnswers.answered()
			counter.take()
			second := listRead(t, handler, list.target, listReadOptions{trees: true, counted: true})
			counted := counter.take()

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
			if list.forbidden == "" {
				return
			}
			for _, statement := range counted {
				if strings.Contains(statement, list.forbidden) {
					t.Errorf("the second read of %s ran %q, want an answer written without reading the page:\n%s",
						list.target, statement, strings.Join(roundTripLines(counted), "\n"))
				}
			}
		})
	}
}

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
