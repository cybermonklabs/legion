package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The whole state shows the merge window's receipts of the project's issues (dispatch://INFRA-6597)
// beside the daemon's own facts: one read of Dispatch, after the state's snapshot, bounded to
// mergeWaitsBound inside the route's own bound. These cases hold the read's answers, its bound,
// its release, and the views and routes that make no read.

// mergeWaitsAnswer is a Dispatch route's body for project ACME: one issue whose receipt is current,
// waiting on one predecessor and holding a rank another issue lent it, and one whose receipt is of
// a head the issue no longer has.
const mergeWaitsAnswer = `{"project": "ACME", "issues": [
	{"issue": "ACME-7", "state": "current", "repo": "acme/widgets", "head_sha": "4f2a9c1", "check_run_id": 991,
	 "receipt_seq": 12, "posted_at": "2026-11-30T04:12:09Z",
	 "waits": [{"predecessor": "ACME-3", "reason": "order_pending"}],
	 "inherited_rank": {"ranks": ["0|hzzzzz:"], "lent_by": ["ACME-2"]}},
	{"issue": "ACME-9", "state": "unknown", "unknown": "stale_head", "repo": "acme/widgets", "head_sha": "77be010",
	 "check_run_id": 980, "receipt_seq": 11, "posted_at": "2026-11-30T03:58:40Z", "waits": [], "inherited_rank": null}
]}`

// mergeWaitsShown is mergeWaitsAnswer as the state shows it.
const mergeWaitsShown = `[
	{"issue": "ACME-7", "state": "current", "repo": "acme/widgets", "headSha": "4f2a9c1", "checkRunId": 991,
	 "receiptSeq": 12, "postedAt": "2026-11-30T04:12:09Z",
	 "waits": [{"predecessor": "ACME-3", "reason": "order_pending"}],
	 "inheritedRank": {"ranks": ["0|hzzzzz:"], "lentBy": ["ACME-2"]}},
	{"issue": "ACME-9", "state": "unknown", "unknown": "stale_head", "repo": "acme/widgets", "headSha": "77be010",
	 "checkRunId": 980, "receiptSeq": 11, "postedAt": "2026-11-30T03:58:40Z", "waits": [], "inheritedRank": null}
]`

// mergeWaitsRead is the route the state reads, for project ACME.
const mergeWaitsRead = "/api/v1/projects/ACME/merge-window/issue-waits"

// mergeWaitsDispatch is a Dispatch whose every answer is answer's, and the count of the requests
// it was asked. A request for any route but the merge window's fails the test.
func mergeWaitsDispatch(t *testing.T, answer http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	asked := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Method != http.MethodGet || r.URL.EscapedPath() != mergeWaitsRead {
			t.Errorf("Dispatch was asked %s %s, want GET %s", r.Method, r.URL.EscapedPath(), mergeWaitsRead)
		}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	return server, asked
}

// answering is a Dispatch route that answers status and body.
func answering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// mergeWaitsOptions is a daemon of project ACME whose state source answers one state and whose
// Dispatch client is the real one, at dispatchURL; an empty dispatchURL is a daemon with no
// Dispatch client.
func mergeWaitsOptions(dispatchURL string) Options {
	state := State{Daemon: DaemonInfo{Project: "acme", SchemaVersion: 1, Boots: 2}, Admission: Admission{Cap: 3}}
	opts := Options{
		State:             fakeSource{state: state, observed: observedFixture()},
		StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		DispatchProject:   "ACME",
	}
	if dispatchURL != "" {
		opts.Dispatch = dispatch.New(dispatchURL, nil)
	}
	return opts
}

// mergeWaitsBody is the body of GET target on a server over opts, as its top-level keys, which
// must have answered 200.
func mergeWaitsBody(t *testing.T, opts Options, target string) map[string]json.RawMessage {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewServer("127.0.0.1", 8437, opts).Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", target, recorder.Code, recorder.Body)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode GET %s's body %s: %v", target, recorder.Body, err)
	}
	return body
}

// unreadBecause requires that body shows the merge waits unread and why, and no merge waits, beside
// the rest of the state, and answers why.
func unreadBecause(t *testing.T, body map[string]json.RawMessage) string {
	t.Helper()
	if shown, carried := body["mergeWaits"]; carried {
		t.Fatalf("the state shows mergeWaits %s from a read that did not answer, want no such key", shown)
	}
	var reason string
	if err := json.Unmarshal(body["mergeWaitsUnread"], &reason); err != nil || reason == "" {
		t.Fatalf("the state's mergeWaitsUnread is %s (%v), want why the read did not answer", body["mergeWaitsUnread"], err)
	}
	var daemon DaemonInfo
	if err := json.Unmarshal(body["daemon"], &daemon); err != nil || daemon.Project != "acme" {
		t.Fatalf("the state's daemon block is %s (%v), want the rest of the state served beside the unread waits", body["daemon"], err)
	}
	return reason
}

// The whole state shows every issue Dispatch answered, each field as Dispatch read it, in the
// state's own key case, with no reason it is unread; it asked Dispatch once.
func TestTheWholeStateShowsTheMergeWindowsIssueWaits(t *testing.T) {
	server, asked := mergeWaitsDispatch(t, answering(http.StatusOK, mergeWaitsAnswer))

	body := mergeWaitsBody(t, mergeWaitsOptions(server.URL), "/legion/v1/state")
	if !sameJSON(t, body["mergeWaits"], json.RawMessage(mergeWaitsShown)) {
		t.Fatalf("the state's mergeWaits = %s, want %s", body["mergeWaits"], mergeWaitsShown)
	}
	if reason, carried := body["mergeWaitsUnread"]; carried {
		t.Fatalf("the state shows mergeWaitsUnread %s beside a read that answered, want no such key", reason)
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the whole state asked Dispatch %d times, want once", n)
	}
}

// A project with no issue for the merge window to list shows an empty list: a read that answered,
// which a reader tells from one that did not by the key itself.
func TestTheWholeStateOfAProjectWithNoMergeWaitsShowsAnEmptyList(t *testing.T) {
	server, _ := mergeWaitsDispatch(t, answering(http.StatusOK, `{"project": "ACME", "issues": []}`))

	body := mergeWaitsBody(t, mergeWaitsOptions(server.URL), "/legion/v1/state")
	if !sameJSON(t, body["mergeWaits"], json.RawMessage(`[]`)) {
		t.Fatalf("the state's mergeWaits = %s, want []", body["mergeWaits"])
	}
	if reason, carried := body["mergeWaitsUnread"]; carried {
		t.Fatalf("the state shows mergeWaitsUnread %s beside a read that answered, want no such key", reason)
	}
}

// A Dispatch that does not answer in mergeWaitsBound leaves the waits unread, and the rest of the
// state is served at that bound rather than at the client's own ten seconds.
func TestAMergeWaitsReadThatOutrunsItsBoundIsUnreadAndTheStateIsServed(t *testing.T) {
	released := make(chan struct{})
	server, asked := mergeWaitsDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-released:
		}
	})
	t.Cleanup(func() { close(released) })

	started := time.Now()
	body := mergeWaitsBody(t, mergeWaitsOptions(server.URL), "/legion/v1/state")
	took := time.Since(started)
	reason := unreadBecause(t, body)
	if !strings.Contains(reason, mergeWaitsBound.String()) {
		t.Fatalf("mergeWaitsUnread = %q, want it to name the bound %s", reason, mergeWaitsBound)
	}
	if took < mergeWaitsBound-100*time.Millisecond || took > mergeWaitsBound+1500*time.Millisecond {
		t.Fatalf("the state was served %s after the request, want about %s, the read's bound", took, mergeWaitsBound)
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the whole state asked Dispatch %d times, want once", n)
	}
}

// The read's bound is inside the route's own: a route whose bound ends before mergeWaitsBound ends
// the read with it.
func TestTheStateRoutesOwnBoundEndsTheMergeWaitsRead(t *testing.T) {
	released := make(chan struct{})
	server, _ := mergeWaitsDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-released:
		}
	})
	t.Cleanup(func() { close(released) })
	opts := mergeWaitsOptions(server.URL)
	opts.StateReadBound = 300 * time.Millisecond

	started := time.Now()
	body := mergeWaitsBody(t, opts, "/legion/v1/state")
	took := time.Since(started)
	unreadBecause(t, body)
	if took > time.Second {
		t.Fatalf("the state was served %s after the request, want within the route's bound of %s", took, opts.StateReadBound)
	}
}

// A Dispatch that cannot be reached, refuses the read, or answers a body that is not the route's
// leaves the waits unread with why, and the rest of the state is served.
func TestAMergeWaitsReadThatFailsLeavesTheWaitsUnread(t *testing.T) {
	stopped := httptest.NewServer(http.NotFoundHandler())
	stoppedURL := stopped.URL
	stopped.Close()
	for _, tc := range []struct {
		name string
		url  func(t *testing.T) string
		// names is a part of the reason the read's failure gives.
		names string
	}{
		{name: "a stopped Dispatch", url: func(*testing.T) string { return stoppedURL }, names: "from Dispatch failed"},
		{name: "a Dispatch without the route", url: func(t *testing.T) string {
			server, _ := mergeWaitsDispatch(t, answering(http.StatusNotFound, `{"code": "NOT_FOUND", "error": "no route for GET `+mergeWaitsRead+`"}`))
			return server.URL
		}, names: "NOT_FOUND"},
		{name: "a failing Dispatch", url: func(t *testing.T) string {
			server, _ := mergeWaitsDispatch(t, answering(http.StatusInternalServerError, `{"code": "INTERNAL", "error": "the read failed"}`))
			return server.URL
		}, names: "the read failed"},
		{name: "a body that is not the route's", url: func(t *testing.T) string {
			server, _ := mergeWaitsDispatch(t, answering(http.StatusOK, `{"project": "ACME"}`))
			return server.URL
		}, names: "issues"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason := unreadBecause(t, mergeWaitsBody(t, mergeWaitsOptions(tc.url(t)), "/legion/v1/state"))
			if !strings.Contains(reason, tc.names) {
				t.Fatalf("mergeWaitsUnread = %q, want it to name %q", reason, tc.names)
			}
		})
	}
}

// A daemon with no Dispatch client reads nothing and says so.
func TestADaemonWithNoDispatchClientLeavesTheMergeWaitsUnread(t *testing.T) {
	reason := unreadBecause(t, mergeWaitsBody(t, mergeWaitsOptions(""), "/legion/v1/state"))
	if reason != mergeWaitsNoClient {
		t.Fatalf("mergeWaitsUnread = %q, want %q", reason, mergeWaitsNoClient)
	}
}

// The observed view, which Dispatch itself reads, and the issue record make no read of the merge
// window and carry neither key; the whole state of the same daemon makes its one read, which is
// what shows the count can move.
func TestOnlyTheWholeStateReadsTheMergeWaits(t *testing.T) {
	server, asked := mergeWaitsDispatch(t, answering(http.StatusOK, mergeWaitsAnswer))
	opts := mergeWaitsOptions(server.URL)
	opts.State = fakeSource{state: observedFixture(), observed: observedFixture()}

	observed := mergeWaitsBody(t, opts, "/legion/v1/state?view=observed")
	for _, key := range []string{"mergeWaits", "mergeWaitsUnread"} {
		if value, carried := observed[key]; carried {
			t.Fatalf("the observed view carries %s %s, want no such key", key, value)
		}
	}
	mergeWaitsBody(t, opts, "/legion/v1/issues/LEGION-1/record")
	if n := asked.Load(); n != 0 {
		t.Fatalf("the observed view and the issue record asked Dispatch %d times, want none", n)
	}

	whole := mergeWaitsBody(t, opts, "/legion/v1/state")
	if _, carried := whole["mergeWaits"]; !carried {
		t.Fatalf("the whole state of the same daemon carries no mergeWaits: %v", whole)
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the whole state asked Dispatch %d times, want once", n)
	}
}

// A caller below the entry that added the merge waits is served the state without them
// (withoutMergeWindowWaits), so the route makes no read of Dispatch for it: a slow Dispatch would
// hold that caller's answer for a read it never sees. A caller at the entry gets its one read.
func TestACallerBelowTheMergeWaitsEntryMakesNoReadOfThem(t *testing.T) {
	server, asked := mergeWaitsDispatch(t, answering(http.StatusOK, mergeWaitsAnswer))
	handler := NewServer("127.0.0.1", 8437, mergeWaitsOptions(server.URL)).Handler
	stateAt := func(contract int) map[string]json.RawMessage {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
		request.Header.Set(pluginContractHeader, strconv.Itoa(contract))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /legion/v1/state at contract %d = %d %s, want 200", contract, recorder.Code, recorder.Body)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode the state at contract %d: %v", contract, err)
		}
		return body
	}

	below := stateAt(entryNumber(mergeWindowWaitsContract) - 1)
	for _, key := range []string{"mergeWaits", "mergeWaitsUnread"} {
		if value, carried := below[key]; carried {
			t.Fatalf("the state below the entry carries %s %s, want no such key", key, value)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the state of a caller below the entry asked Dispatch %d times, want none", n)
	}

	at := stateAt(entryNumber(mergeWindowWaitsContract))
	if _, carried := at["mergeWaits"]; !carried {
		t.Fatalf("the state at the entry carries no mergeWaits: %v", at)
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the state at the entry asked Dispatch %d times in all, want once", n)
	}
}

// A request its caller gave up on releases the read at once: Dispatch sees the read end well
// before mergeWaitsBound, and the route returns.
func TestACancelledStateRequestReleasesTheMergeWaitsRead(t *testing.T) {
	arrived, ended := make(chan struct{}), make(chan time.Time, 1)
	server, _ := mergeWaitsDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
		ended <- time.Now()
	})
	handler := NewServer("127.0.0.1", 8437, mergeWaitsOptions(server.URL)).Handler
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan struct{})
	go func() {
		defer close(served)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/legion/v1/state", nil))
	}()

	select {
	case <-arrived:
	case <-time.After(mergeWaitsBound):
		t.Fatal("the whole state did not ask Dispatch for the merge waits")
	}
	cancelled := time.Now()
	cancel()
	select {
	case at := <-ended:
		if after := at.Sub(cancelled); after > mergeWaitsBound/2 {
			t.Fatalf("Dispatch saw the read end %s after the request was cancelled, want at once", after)
		}
	case <-time.After(mergeWaitsBound / 2):
		t.Fatalf("Dispatch did not see the read end within %s of the request's cancel", mergeWaitsBound/2)
	}
	select {
	case <-served:
	case <-time.After(mergeWaitsBound / 2):
		t.Fatal("the route did not return after its request was cancelled")
	}
}
