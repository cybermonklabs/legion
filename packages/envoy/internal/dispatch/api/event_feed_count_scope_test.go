package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestKeptIssueEventPagesDoNotShareAuthorOnlyAskCounts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
	})
	const alice, bob = "alice@d.example", "bob@d.example"
	seedPeople(t, database, alice, bob)
	cookies := map[string]*http.Cookie{}
	for _, login := range []string{alice, bob} {
		generation, err := sessions.EnsureSession(t.Context(), login)
		if err != nil {
			t.Fatalf("establish %s's session: %v", login, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
		if err != nil {
			t.Fatalf("parse %s's session cookie: %v", login, err)
		}
		cookies[login] = cookie
	}
	request := func(t *testing.T, login, method, target string, body any, etag string) *httptest.ResponseRecorder {
		t.Helper()
		req := newDispatchRequest(t, method, target, body, "")
		req.AddCookie(cookies[login])
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	post := func(target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := request(t, alice, http.MethodPost, target, body, "")
		requireTaken(t, "POST "+target, response, http.StatusCreated)
		return response
	}
	const project = "FDSCOPE"
	post("/api/v1/projects", map[string]any{"key": project, "name": "Event feed scope"})
	issue := func(title string) string {
		t.Helper()
		return decodeBody[model.Issue](t, post("/api/v1/issues", map[string]any{
			"project": project, "title": title, "force": true,
		})).Key
	}
	open := func(issue, question string) string {
		t.Helper()
		return decodeBody[writtenRecord](t, post("/api/v1/issues/"+issue+"/asks", map[string]any{"question": question})).ID
	}
	publicIssue, scopedIssue := issue("Choose a public port"), issue("Choose a port with a reserved citation")
	publicAsk := open(publicIssue, "Which public port should we choose?")
	scopedAsk := open(scopedIssue, "Which other port should we choose?")
	citingIssue := issue("Record the reasons for both port choices")
	post("/api/v1/issues/"+citingIssue+"/comments", map[string]any{
		"body": "The first choice depends on dispatch://" + publicIssue + "/ask/" + publicAsk +
			". The second choice depends on dispatch://" + scopedIssue + "/ask/" + scopedAsk + ".",
	})

	// The comment writer refuses author visibility. Seed the same reserved comment and mention
	// as TestAV2AskWriteCountsItsBacklinksAsItsCaller does; the requests and count worker below
	// are real. replies_to and a lens's part_of are both excluded from the ask card's count.
	author := model.Actor{Kind: "user", ID: alice, Proven: true}
	comment := seedAuthorOnlyComment(t, database, citingIssue, author, "A note Alice keeps to herself.")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('comment', $1, 'mentions', 'ask', $2)
	`, comment, scopedAsk); err != nil {
		t.Fatalf("write the author-only comment's mention: %v", err)
	}
	awaitSettledDocuments(t, database)
	if askCountFill == nil {
		t.Fatal("the mounted test binary does not include the kept count worker fixture")
	}
	askCountFill(t, database)
	for _, fixture := range []struct {
		ask    string
		deltas []int64
	}{{publicAsk, nil}, {scopedAsk, []int64{1}}} {
		var count int64
		var deltas []int64
		if err := database.Pool.QueryRow(t.Context(), `
			select count, deltas from backlink_counts where target_kind = 'ask' and target_id = $1
		`, fixture.ask).Scan(&count, &deltas); err != nil {
			t.Fatalf("read the worker's stored count for ask %s: %v", fixture.ask, err)
		}
		if count != 1 || !slices.Equal(deltas, fixture.deltas) {
			t.Fatalf("ask %s stored count=%d deltas=%v, want count=1 deltas=%v", fixture.ask, count, deltas, fixture.deltas)
		}
	}
	// An ask read does not use the event-page cache. Establish the two readers' answers before
	// either reader requests either feed. A missing difference is a fixture failure, not the red.
	for _, reader := range []struct {
		login string
		count int
	}{{alice, 2}, {bob, 1}} {
		for _, fixture := range []struct {
			ask  string
			want int
		}{{publicAsk, 1}, {scopedAsk, reader.count}} {
			response := request(t, reader.login, http.MethodGet, "/api/v1/asks/"+fixture.ask, nil, "")
			requireTaken(t, "direct ask GET as "+reader.login, response, http.StatusOK)
			count := askReadCount(t, response.Body.Bytes())
			if count == nil || *count != fixture.want {
				t.Fatalf("direct ask GET %s as %s: body=%s, want count %d", fixture.ask, reader.login, response.Body.String(), fixture.want)
			}
			t.Logf("direct ask GET %s as %s: count=%d", fixture.ask, reader.login, *count)
		}
	}

	aliceTags := map[string]string{}
	var lastSeq int
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, scopedIssue).Scan(&lastSeq); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			feed := func(issue string) string { return "/api/" + version + "/issues/" + issue + "/events" }
			get := func(t *testing.T, login, path, etag string) *httptest.ResponseRecorder {
				t.Helper()
				return request(t, login, http.MethodGet, path, nil, etag)
			}
			if !t.Run("public", func(t *testing.T) {
				path := feed(publicIssue)
				first := get(t, alice, path, "")
				etag := requireAskEventPageCount(t, version, path, publicAsk, first, 1)
				hits := served.listAnswers.answered()
				plain := get(t, bob, path, "")
				bobETag := requireAskEventPageCount(t, version, path, publicAsk, plain, 1)
				if bobETag != etag || !bytes.Equal(plain.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("public page differed by reader: Alice ETag=%s Bob ETag=%s", etag, bobETag)
				}
				if got := served.listAnswers.answered() - hits; got != 1 {
					t.Fatalf("public page cross-reader cache hits=%d, want 1", got)
				}
				conditional := get(t, bob, path, etag)
				if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 || conditional.Header().Get("ETag") != etag {
					t.Fatalf("public page with Alice's ETag as Bob: status=%d ETag=%s body=%s, want 304 with the shared ETag and no body",
						conditional.Code, conditional.Header().Get("ETag"), conditional.Body.String())
				}
				t.Log("public control: both counts=1, one cross-reader cache hit, shared ETag returns 304")
			}) {
				return
			}
			path := feed(scopedIssue)
			first := get(t, alice, path, "")
			etag := requireAskEventPageCount(t, version, path, scopedAsk, first, 2)
			aliceTags[version] = etag
			if !t.Run("same-reader", func(t *testing.T) {
				hits := served.listAnswers.answered()
				plain := get(t, alice, path, "")
				if got := requireAskEventPageCount(t, version, path, scopedAsk, plain, 2); got != etag {
					t.Fatalf("Alice's unchanged plain read reused no validator: got %s, want %s", got, etag)
				}
				if got := served.listAnswers.answered() - hits; got != 1 {
					t.Fatalf("Alice's unchanged page cache hits=%d, want 1", got)
				}
				conditional := get(t, alice, path, etag)
				if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 || conditional.Header().Get("ETag") != etag {
					t.Fatalf("Alice's own ETag: status=%d ETag=%s body=%s, want 304 with her ETag and no body",
						conditional.Code, conditional.Header().Get("ETag"), conditional.Body.String())
				}
				t.Logf("same-reader control: Alice counts 2, her ETag returns 304, cache hits=%d", served.listAnswers.answered()-hits)
			}) {
				return
			}
			t.Run("cross-reader-plain", func(t *testing.T) {
				hits := served.listAnswers.answered()
				plain := get(t, bob, path, "")
				t.Logf("Bob's plain GET after Alice primed: status=%d Alice ETag=%s Bob ETag=%s cache hits=%d",
					plain.Code, etag, plain.Header().Get("ETag"), served.listAnswers.answered()-hits)
				if got := requireAskEventPageCount(t, version, path, scopedAsk, plain, 1); got == etag {
					t.Fatalf("Bob's different page reused Alice's ETag %s", etag)
				}
			})
			t.Run("cross-reader-validator", func(t *testing.T) {
				conditional := get(t, bob, path, etag)
				if conditional.Code != http.StatusOK {
					t.Fatalf("Bob's GET with Alice's ETag: status=%d ETag=%s body=%s, want 200 with his own count 1",
						conditional.Code, conditional.Header().Get("ETag"), conditional.Body.String())
				}
				if got := requireAskEventPageCount(t, version, path, scopedAsk, conditional, 1); got == etag {
					t.Fatalf("Bob's different page reused Alice's ETag %s", etag)
				}
			})
			t.Run("bob-primes", func(t *testing.T) {
				// The limit gives this read its own cache key while still including the ask.
				path := path + "?limit=199"
				bobTag := requireAskEventPageCount(t, version, path, scopedAsk, get(t, bob, path, ""), 1)
				if got := requireAskEventPageCount(t, version, path, scopedAsk, get(t, alice, path, bobTag), 2); got == bobTag {
					t.Fatalf("Alice's different page reused Bob's ETag %s", bobTag)
				}
			})
		})
	}

	// Drop the counted mention without appending to the target's event feed or filling the
	// marked count. Even Alice's own prior tag must not validate the old kept count.
	removed, err := database.Pool.Exec(t.Context(), `
		delete from refs where from_kind = 'comment' and from_id = $1 and kind = 'mentions' and to_kind = 'ask' and to_id = $2
	`, comment, scopedAsk)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("remove the author-only mention: %v (%d rows)", err, removed.RowsAffected())
	}
	var afterSeq int
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, scopedIssue).Scan(&afterSeq); err != nil || afterSeq != lastSeq {
		t.Fatalf("target issue's last_seq after the citing write=%d, want %d: %v", afterSeq, lastSeq, err)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version+"-marked-count", func(t *testing.T) {
			path := "/api/" + version + "/issues/" + scopedIssue + "/events"
			hits := served.listAnswers.answered()
			plain := request(t, alice, http.MethodGet, path, nil, "")
			etag := requireAskEventPageCount(t, version, path, scopedAsk, plain, 1)
			conditional := request(t, alice, http.MethodGet, path, nil, aliceTags[version])
			if got := requireAskEventPageCount(t, version, path, scopedAsk, conditional, 1); got != etag || got == aliceTags[version] {
				t.Fatalf("Alice's validator after the citing write: conditional=%s plain=%s old=%s", got, etag, aliceTags[version])
			}
			if got := served.listAnswers.answered() - hits; got != 0 {
				t.Fatalf("page cache hits while the count is marked=%d, want 0", got)
			}
		})
	}
}

func requireAskEventPageCount(t *testing.T, version, path, ask string, response *httptest.ResponseRecorder, want int) string {
	t.Helper()
	etag := listETagOf(t, response, "GET "+path)
	type event struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	var events []event
	if version == "v1" {
		events = decodeBody[[]event](t, response)
	} else {
		events = decodeBody[page[event]](t, response).Items
	}
	for _, event := range events {
		if event.Type != "ask.opened" {
			continue
		}
		var payload askBacklinkCount
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("GET %s: decode the ask.opened payload: %v", path, err)
		}
		if payload.ID != ask {
			continue
		}
		if payload.ReferencedByCount == nil {
			t.Fatalf("GET %s: ask.opened %s has no referenced_by_count: %s", path, ask, event.Payload)
		}
		if got := *payload.ReferencedByCount; got != want {
			t.Fatalf("GET %s: ask.opened %s referenced_by_count=%d, want %d", path, ask, got, want)
		}
		return etag
	}
	t.Fatalf("GET %s: no ask.opened event for %s: %s", path, ask, response.Body.String())
	return ""
}
