//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/inbox"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
	"github.com/cybermonklabs/legion/internal/contracts"
)

type meInboxAnswer struct {
	Items []struct {
		Kind         string          `json:"kind"`
		Type         string          `json:"type"`
		At           string          `json:"at"`
		Ask          json.RawMessage `json:"ask"`
		Thread       json.RawMessage `json:"thread"`
		PriorityRank json.RawMessage `json:"priority_rank"`
		Labels       *[]string       `json:"labels"`
	} `json:"items"`
	Counts inbox.MeInboxCountsForTest `json:"counts"`
	Total  *int                       `json:"total"`
}

func seedMeInbox(t *testing.T) http.Handler {
	t.Helper()
	handler, _, _, reply, _ := testserver.DirectConversationFrom(t, "alice")
	if replied := reply("The dashboard is under Reports."); replied.Code != http.StatusCreated {
		t.Fatalf("reply to the direct message: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": "CORE", "name": "Core"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := func(fields map[string]any) map[string]any {
		fields["project"] = "CORE"
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[map[string]any](t, response)
	}
	asks := issue(map[string]any{"title": "Asks"})
	key, _ := asks["key"].(string)
	var threaded string
	for _, askedOf := range []string{"alice", "alice", "bob"} {
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "Which way, " + askedOf + "?", "asked_of": askedOf, "actor": apitest.SessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
		}
		if threaded == "" {
			threaded = apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
		}
	}
	for _, login := range []string{"alice", "bob"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body": "A reply by " + login + ".", "ask_id": threaded,
		}, login); response.Code != http.StatusCreated {
			t.Fatalf("reply in the ask's thread: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	gated := issue(map[string]any{"title": "Gated", "spec": "The spec.\n", "assignee": "alice"})
	document, _ := gated["primary_artifact_id"].(string)
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}); response.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
	}
	threads := issue(map[string]any{"title": "Threads"})
	threadsKey, _ := threads["key"].(string)
	root := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+threadsKey+"/comments", map[string]any{"body": "Alice asks around."}, "alice")
	if root.Code != http.StatusCreated {
		t.Fatalf("root comment: status=%d body=%s", root.Code, root.Body.String())
	}
	rootID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, root).ID
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+threadsKey+"/comments", map[string]any{"body": "Bob answers.", "reply_to": rootID}, "bob"); response.Code != http.StatusCreated {
		t.Fatalf("reply: status=%d body=%s", response.Code, response.Body.String())
	}
	return handler
}

func getMeInbox(t *testing.T, handler http.Handler, target string, trees bool) (meInboxAnswer, *httptest.ResponseRecorder) {
	t.Helper()
	response := readAs(t, handler, "/api/v2/me/inbox"+target, trees, "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/me/inbox%s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[meInboxAnswer](t, response), response
}

func readAs(t *testing.T, handler http.Handler, target string, trees bool, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	if ifNoneMatch != "" {
		request.Header.Set("If-None-Match", ifNoneMatch)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func idOfItem(t *testing.T, item []byte, field string) string {
	t.Helper()
	var keyed map[string]any
	if err := json.Unmarshal(item, &keyed); err != nil {
		t.Fatal(err)
	}
	id, _ := keyed[field].(string)
	return id
}

// TestMeInboxAskEntriesEqualTheInboxRead: each ask entry's item equals the item GET
// /api/v1/inbox?assignee=me answers for that ask, field for field, its thread included, with and
// without display trees, and the two reads name the same asks.
func TestMeInboxAskEntriesEqualTheInboxRead(t *testing.T) {
	t.Parallel()
	handler := seedMeInbox(t)
	for _, trees := range []bool{false, true} {
		old := readAs(t, handler, "/api/v1/inbox?assignee=me", trees, "")
		if old.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/inbox?assignee=me: status=%d body=%s", old.Code, old.Body.String())
		}
		want := map[string]json.RawMessage{}
		for _, item := range apitest.DecodeBody[[]json.RawMessage](t, old) {
			want[idOfItem(t, item, "id")] = item
		}
		answer, _ := getMeInbox(t, handler, "", trees)
		got := map[string]json.RawMessage{}
		for _, item := range answer.Items {
			if item.Kind == "ask" {
				got[idOfItem(t, item.Ask, "id")] = item.Ask
			}
		}
		if len(want) != 3 || !slices.Equal(sortedKeys(want), sortedKeys(got)) {
			t.Fatalf("trees %t: the one read's asks %v, the Inbox read's %v; want the same three", trees, sortedKeys(got), sortedKeys(want))
		}
		for id, item := range want {
			if !apitest.SameJSON(t, item, got[id]) {
				t.Fatalf("trees %t: ask %s\n  one read:   %s\n  Inbox read: %s", trees, id, got[id], item)
			}
		}
	}
}

// TestMeInboxThreadEntriesEqualTheThreadsRead: each thread entry's item equals the item GET
// /api/v2/me/threads?kind=reply,agent answers for that thread, under state inbox and unread, with
// and without display trees, and the two reads name the same threads.
func withoutLabels(t *testing.T, item json.RawMessage) json.RawMessage {
	t.Helper()
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(item, &fields); err != nil {
		t.Fatalf("decode a thread of the threads read: %v", err)
	}
	var labels []string
	if err := json.Unmarshal(fields["labels"], &labels); err != nil || labels == nil {
		t.Fatalf("a thread of the threads read carries no list of labels (%v): %s", err, item)
	}
	delete(fields, "labels")
	kept, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode a thread of the threads read: %v", err)
	}
	return kept
}

func TestMeInboxThreadEntriesEqualTheThreadsRead(t *testing.T) {
	t.Parallel()
	handler := seedMeInbox(t)
	for _, state := range []string{"inbox", "unread"} {
		for _, trees := range []bool{false, true} {
			want := map[string]json.RawMessage{}
			for offset := 0; ; offset += 200 {
				old := readAs(t, handler, "/api/v2/me/threads?kind=reply,agent&limit=200&state="+state+"&offset="+strconv.Itoa(offset), trees, "")
				if old.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/me/threads: status=%d body=%s", old.Code, old.Body.String())
				}
				page := apitest.DecodeBody[struct {
					Items []json.RawMessage `json:"items"`
				}](t, old)
				for _, item := range page.Items {
					want[idOfItem(t, item, "thread_id")] = withoutLabels(t, item)
				}
				if len(page.Items) < 200 {
					break
				}
			}
			answer, _ := getMeInbox(t, handler, "?state="+state, trees)
			got := map[string]json.RawMessage{}
			for _, item := range answer.Items {
				if item.Kind == "thread" {
					got[idOfItem(t, item.Thread, "thread_id")] = item.Thread
				}
			}
			if len(want) < 2 || !slices.Equal(sortedKeys(want), sortedKeys(got)) {
				t.Fatalf("state %s, trees %t: the one read's threads %v, the threads read's %v", state, trees, sortedKeys(got), sortedKeys(want))
			}
			for id, item := range want {
				if !apitest.SameJSON(t, item, got[id]) {
					t.Fatalf("state %s, trees %t: thread %s\n  one read:     %s\n  threads read: %s", state, trees, id, got[id], item)
				}
			}
		}
	}
}

// TestMeInboxCarriesTheApprovalGate: the approval request's entry carries its issue's gate, and
// the counts and order are the read's.
func TestMeInboxCarriesTheApprovalGate(t *testing.T) {
	t.Parallel()
	handler := seedMeInbox(t)
	answer, _ := getMeInbox(t, handler, "", false)
	approvals := 0
	for _, item := range answer.Items {
		if item.Kind != "ask" || item.Type != "approval" {
			continue
		}
		approvals++
		var ask struct {
			ApprovalGate []json.RawMessage `json:"approval_gate"`
		}
		if err := json.Unmarshal(item.Ask, &ask); err != nil {
			t.Fatal(err)
		}
		if len(ask.ApprovalGate) == 0 {
			t.Fatalf("the approval request carries no gate: %s", item.Ask)
		}
	}
	if approvals != 1 {
		t.Fatalf("%d approval entries, want 1", approvals)
	}
	if answer.Counts.AsksWaiting != 2 || answer.Counts.NeedsYou != answer.Counts.AsksWaiting+answer.Counts.ThreadsUnread || answer.Total == nil || *answer.Total != len(answer.Items) {
		t.Fatalf("counts %+v, total %v of %d items", answer.Counts, answer.Total, len(answer.Items))
	}
	for index := 1; index < len(answer.Items); index++ {
		if answer.Items[index].At > answer.Items[index-1].At {
			t.Fatalf("entry %d is newer than the one before it", index)
		}
	}
	counts, _ := getMeInbox(t, handler, "?shape=counts", false)
	if len(counts.Items) != 0 || !reflect.DeepEqual(counts.Counts, answer.Counts) || counts.Total != nil {
		t.Fatalf("shape=counts: %d items, counts %+v, total %v; want none, %+v and no total", len(counts.Items), counts.Counts, counts.Total, answer.Counts)
	}
}

// TestMeInboxEntriesNameTheirIssuesLabels: each entry names the labels of its own issue, the asks and
// the threads of one issue alike, under state inbox and unread; an issue with no label, and a
// conversation with an agent, which has no issue, name an empty list.
func TestMeInboxEntriesNameTheirIssuesLabels(t *testing.T) {
	t.Parallel()
	handler := seedMeInbox(t)
	issueOf := func(item []byte) (key, title string) {
		var owner struct {
			Issue *struct {
				Key   string `json:"key"`
				Title string `json:"title"`
			} `json:"issue"`
		}
		if len(item) == 0 {
			return "", ""
		}
		if err := json.Unmarshal(item, &owner); err != nil {
			t.Fatal(err)
		}
		if owner.Issue == nil {
			return "", ""
		}
		return owner.Issue.Key, owner.Issue.Title
	}
	keys := map[string]string{}
	before, _ := getMeInbox(t, handler, "", false)
	for _, item := range before.Items {
		for _, part := range []json.RawMessage{item.Ask, item.Thread} {
			if key, title := issueOf(part); key != "" {
				keys[title] = key
			}
		}
	}
	carried := map[string][]string{"Asks": {"Frontend", "ops"}, "Threads": {"Backend"}}
	for title, labels := range carried {
		if keys[title] == "" {
			t.Fatalf("no entry names issue %q: %v", title, keys)
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[title], map[string]any{"labels": labels}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("label %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
	}
	for _, state := range []string{"inbox", "unread"} {
		answer, _ := getMeInbox(t, handler, "?state="+state, false)
		seen := map[string]int{}
		for _, item := range answer.Items {
			part := item.Ask
			if item.Kind == "thread" {
				part = item.Thread
			}
			_, title := issueOf(part)
			want := carried[title]
			if want == nil {
				want = []string{}
			}
			if item.Labels == nil || !slices.Equal(*item.Labels, want) {
				t.Fatalf("state %s: a %s entry of issue %q names labels %v, want %v: %s", state, item.Kind, title, item.Labels, want, part)
			}
			seen[item.Kind+" "+title]++
		}
		for _, entry := range []string{"ask Asks", "ask Gated", "thread Threads", "thread "} {
			if seen[entry] == 0 {
				t.Fatalf("state %s: no %q entry among %v; the check above covers none", state, entry, seen)
			}
		}
	}
}

// TestMeInboxIsAConditionalRead: a re-read naming the answer's ETag is 304 and carries
// Dispatch-As-Of; after a write it is 200.
func TestMeInboxIsAConditionalRead(t *testing.T) {
	t.Parallel()
	handler := seedMeInbox(t)
	_, first := getMeInbox(t, handler, "", false)
	tag := first.Header().Get("ETag")
	if tag == "" || first.Header().Get(contracts.DispatchAsOfHeader) == "" {
		t.Fatalf("headers %v, want an ETag and Dispatch-As-Of", first.Header())
	}
	again := readAs(t, handler, "/api/v2/me/inbox", false, tag)
	if again.Code != http.StatusNotModified || again.Header().Get(contracts.DispatchAsOfHeader) == "" {
		t.Fatalf("a re-read naming %s: status=%d headers %v, want 304 with Dispatch-As-Of", tag, again.Code, again.Header())
	}
	issue := apitest.CreateIssueAsk(t, handler, "CORE-1", "Something new?")
	if issue == "" {
		t.Fatal("no ask was created")
	}
	if changed := readAs(t, handler, "/api/v2/me/inbox", false, tag); changed.Code != http.StatusOK {
		t.Fatalf("a re-read after a write: status=%d, want 200", changed.Code)
	}
}

// TestMeInboxRefusesUnknownKeys: a key the route does not read, and two owners, are refused.
func TestMeInboxRefusesUnknownKeys(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for target, code := range map[string]string{
		"/api/v2/me/inbox?assignee=me": "QUERY_KEY_UNKNOWN",
		"/api/v2/me/inbox?cursor=x":    "QUERY_KEY_UNKNOWN",
		"/api/v2/me/inbox?limit=10":    "QUERY_KEY_UNKNOWN",
		"/api/v2/me/inbox?project=A":   "QUERY_KEY_UNKNOWN",
		"/api/v2/me/inbox?issue=A-1&artifact=00000000-0000-0000-0000-000000000000": "INVALID_QUERY",
		"/api/v2/me/inbox?waiting_on=nobody@example.com":                           "ASSIGNEE_NOT_ALLOWED",
		"/api/v2/me/inbox?artifact=x":                                              "INVALID_QUERY",
		"/api/v2/me/inbox?waiting_on=unassigned":                                   "INVALID_QUERY",
		"/api/v2/me/inbox?waiting_on=%20%20":                                       "INVALID_QUERY",
	} {
		response := readAs(t, handler, target, false, "")
		if got, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || got != code {
			t.Fatalf("GET %s: status=%d code=%q body=%s, want 400 %s", target, response.Code, got, response.Body.String(), code)
		}
	}
}

// TestMeInboxWritesWhatWriteJSONWrites holds writeMeInbox to WriteJSON's bytes for an answer of
// several chunks whose texts need escaping, to a 304 for a re-read naming its tag, and to another
// tag once one byte of one chunk changes.
func TestMeInboxWritesWhatWriteJSONWrites(t *testing.T) {
	t.Parallel()
	total := 3*inbox.MeInboxChunkEntriesForTest + 5
	body := inbox.MeInboxForTest{Counts: inbox.MeInboxCountsForTest{AsksWaiting: 1, ThreadsUnread: 2, NeedsYou: 3, ByType: map[string]int{"thread": 2, "question": 1}}, Total: &total}
	for index := range total {
		body.Items = append(body.Items, inbox.MeInboxEntryForTest{
			Kind: "thread", Type: "thread", At: "2026-12-18T00:00:00Z",
			Thread:       &displaymodel.MyReplyRow{ThreadID: strconv.Itoa(index), Subject: "a <b> & \"c\" \u2028 " + strconv.Itoa(index)},
			PriorityRank: map[bool]*inbox.MeInboxPriorityRankForTest{true: {ID: "p", Name: "P", Rank: "a0"}}[index%3 == 0],
		})
	}
	write := func(body inbox.MeInboxForTest, ifNoneMatch string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/me/inbox", nil)
		if ifNoneMatch != "" {
			request.Header.Set("If-None-Match", ifNoneMatch)
		}
		response := httptest.NewRecorder()
		api.WithAPIVersionForTest(core.ApiV2ForTest, func(w http.ResponseWriter, r *http.Request) {
			api.ServerWriteMeInboxForTest((&api.ServerForTest{Server: &core.Server{}}), w, r, body)
		})(response, request)
		return response
	}
	want := httptest.NewRecorder()
	core.WriteJSON(want, http.StatusOK, body)
	first := write(body, "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || first.Body.String() != want.Body.String() || !apitest.StrongETag(tag) {
		t.Fatalf("writeMeInbox answered %d with ETag %q and %d bytes, want 200, a strong tag and WriteJSON's %d bytes:\n%s\nwant\n%s",
			first.Code, tag, first.Body.Len(), want.Body.Len(), first.Body.String(), want.Body.String())
	}
	if again := write(body, tag); again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != tag {
		t.Fatalf("a re-read naming %s answered %d with %d bytes and ETag %q, want 304, no body and the same tag", tag, again.Code, again.Body.Len(), again.Header().Get("ETag"))
	}
	changed := body
	changed.Items = slices.Clone(body.Items)
	thread := *changed.Items[2*inbox.MeInboxChunkEntriesForTest+1].Thread
	thread.Subject += "!"
	changed.Items[2*inbox.MeInboxChunkEntriesForTest+1].Thread = &thread
	if moved := write(changed, tag); moved.Code != http.StatusOK || moved.Header().Get("ETag") == tag {
		t.Fatalf("an answer with one byte more, read naming the tag before it, answered %d with ETag %q, want 200 and another tag", moved.Code, moved.Header().Get("ETag"))
	}
}

func sortedKeys(items map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
