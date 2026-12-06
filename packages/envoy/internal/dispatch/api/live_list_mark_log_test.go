package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func listMarkEventIDs(t *testing.T, handler http.Handler, reader, kind string) []string {
	t.Helper()
	query := url.Values{"reader": {reader}, "kind": {kind}}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/live/_test/list-settings?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the mark log for %s's %s: status=%d body=%s", reader, kind, response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Events []string `json:"events"`
	}](t, response)
	if body.Events == nil {
		t.Fatal("the mark log answered null events, want an array, empty when no mark was handed on")
	}
	return body.Events
}

// The hook records the actual handoff to each logical view, before matching its row sets. Shared
// tabs add no copy, another kind has its own log, and repeated IDs stay visible for the duplicate
// delivery control. DELETE clears both processes, not only the process serving that request.
func TestTheListMarkLogRecordsActualViewHandoffsAndResetsEveryProcess(t *testing.T) {
	t.Parallel()
	firstHandler, database, _, first := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	secondHandler, _, _, second := newRegisteredTestServer(t, testServerOptions{testHooks: true, store: storetest.SecondProcess(t, database)})
	if _, err := second.testHooks.awaitOwnLock(testwait.Context(t)); err != nil {
		t.Fatalf("the second process's test-hook listener to take its lock: %v", err)
	}
	actors := []model.Actor{aliceCookie, {Kind: "user", ID: "bob", Credential: personCredential, Proven: true}}
	for _, served := range []*server{first, second} {
		kind := newTestListKind(rows(testListRow{ID: "a", Title: "unchanged"}))
		marked := kind.kind()
		marked.marks = func(*listView, listMark) bool { return false }
		hub := newDirectListHub(t, served, hubClockOf{clock.Real()}, map[string]listKind{
			inboxLiveView: marked, testListView: marked, otherTestListView: kind.kind(),
		}, nil)
		for _, actor := range actors {
			for range 2 {
				conn := newFakeLiveConn()
				if !hub.Subscribe(t.Context(), conn, actor, liveSubscribe("inbox", testListLiveView(inboxLiveView), "")) {
					t.Fatal("subscribe an inbox view: refused")
				}
				conn.listFrame(t, "the inbox view's initial snapshot")
			}
		}
		for _, name := range []string{testListView, otherTestListView} {
			conn := newFakeLiveConn()
			if !hub.Subscribe(t.Context(), conn, aliceCookie, liveSubscribe(name, testListLiveView(name), "")) {
				t.Fatalf("subscribe %s: refused", name)
			}
			conn.listFrame(t, "the other kind's initial snapshot")
		}
		marks := make(chan listMark, 3)
		for _, id := range []int64{17, 5, 17} {
			marks <- listMark{ID: id, Type: "test.unmatched"}
		}
		close(marks)
		if !hub.applyMarks(t.Context(), marks) {
			t.Fatal("the intake ended before the three test marks were handed to the views")
		}
	}

	for _, handler := range []http.Handler{firstHandler, secondHandler} {
		for _, reader := range []string{"person:alice", "person:bob"} {
			if got := listMarkEventIDs(t, handler, reader, inboxLiveView); !slices.Equal(got, []string{"17", "5", "17"}) {
				t.Errorf("%s's inbox handoffs = %v, want [17 5 17], once per view, not per tab", reader, got)
			}
		}
		if got := listMarkEventIDs(t, handler, "person:alice", testListView); !slices.Equal(got, []string{"17", "5", "17"}) {
			t.Errorf("the other marked kind's handoffs = %v, want [17 5 17]", got)
		}
		for _, query := range [][2]string{{"person:alice", otherTestListView}, {"person:bob", testListView}, {"person:nobody", inboxLiveView}} {
			if got := listMarkEventIDs(t, handler, query[0], query[1]); len(got) != 0 {
				t.Errorf("%s's %s handoffs = %v, want none", query[0], query[1], got)
			}
		}
	}
	response := dispatchRequest(t, firstHandler, http.MethodDelete, "/api/v1/live/_test/list-settings", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("reset the logs on every process: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, handler := range []http.Handler{firstHandler, secondHandler} {
		for _, reader := range []string{"person:alice", "person:bob"} {
			if got := listMarkEventIDs(t, handler, reader, inboxLiveView); len(got) != 0 {
				t.Errorf("after DELETE, %s's inbox handoffs = %v, want none on either process", reader, got)
			}
		}
	}
}
