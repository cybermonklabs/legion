package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// The Inbox's mark-all and the filter forms of its dismissal (POST /api/v1/me/inbox/read,
// .../read-by-type, .../dismiss and .../dismiss-by-type, and PATCH /api/v2/me/marks with
// read_through, dismissed_through or dismissed false): the sight gate reads the caller's viewer at
// admission (holdUntilPrivate), and the read of the threads each one marks, made under the caller's
// marks lock (lockPersonMarks), computes the caller's visibility again in its own snapshot
// (access.ResolveArgumentSQL in inboxReplyMatchQuery) and decides, so a thread whose project
// turned private while the write waited for that lock is left as it was, and the thread the caller
// still sees is marked.
func TestAnInboxFilterLeavesAThreadWhoseProjectTurnsPrivateBetweenItsTwoReadsUnmarked(t *testing.T) {
	t.Parallel()
	const seenProject, hiddenProject = "SEEN", "HIDE"
	read := func(state threadState) bool { return !state.unread }
	dismissed := func(state threadState) bool { return state.dismissedAt != nil }
	restored := func(state threadState) bool { return state.dismissedAt == nil }
	updated := func(t *testing.T, answer *httptest.ResponseRecorder) int {
		t.Helper()
		return decodeBody[markUpdatesV2](t, answer).Updated
	}
	for _, form := range []struct {
		name, method, path string
		body               func(through string) map[string]any
		dismissedFirst     bool
		moved              func(threadState) bool
		verb               string
		changed            func(*testing.T, *httptest.ResponseRecorder) int
	}{
		{
			name: "read", method: http.MethodPost, path: "/api/v1/me/inbox/read",
			body:  func(through string) map[string]any { return map[string]any{"read_through": through} },
			moved: read, verb: "marked read", changed: markedBy,
		},
		{
			name: "read-by-type", method: http.MethodPost, path: "/api/v1/me/inbox/read-by-type",
			body: func(through string) map[string]any {
				return map[string]any{"type": []string{"comment"}, "read_through": through}
			},
			moved: read, verb: "marked read", changed: markedBy,
		},
		{
			name: "dismiss", method: http.MethodPost, path: "/api/v1/me/inbox/dismiss",
			body:  func(through string) map[string]any { return map[string]any{"dismiss_through": through} },
			moved: dismissed, verb: "dismissed", changed: dismissedBy,
		},
		{
			name: "dismiss-by-type", method: http.MethodPost, path: "/api/v1/me/inbox/dismiss-by-type",
			body: func(through string) map[string]any {
				return map[string]any{"type": []string{"comment"}, "dismiss_through": through}
			},
			moved: dismissed, verb: "dismissed", changed: dismissedBy,
		},
		{
			name: "marks read_through", method: http.MethodPatch, path: "/api/v2/me/marks",
			body: func(through string) map[string]any {
				return map[string]any{"set": map[string]any{"read_through": through}}
			},
			moved: read, verb: "marked read", changed: updated,
		},
		{
			name: "marks dismissed_through", method: http.MethodPatch, path: "/api/v2/me/marks",
			body: func(through string) map[string]any {
				return map[string]any{"set": map[string]any{"dismissed_through": through}}
			},
			moved: dismissed, verb: "dismissed", changed: updated,
		},
		{
			name: "marks dismissed false", method: http.MethodPatch, path: "/api/v2/me/marks",
			body:           func(string) map[string]any { return map[string]any{"set": map[string]any{"dismissed": false}} },
			dismissedFirst: true, moved: restored, verb: "put back", changed: updated,
		},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{})
			createTestProject(t, handler, seenProject, hiddenProject)
			threadIn := func(project string) string {
				t.Helper()
				issue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": project, "title": "Release checklist"}, "bob"))
				root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Is the checklist ready?"}, "bob")
				createThreadComment(t, handler, issue.Key, map[string]any{"body": "Yes.", "reply_to": root.ID}, "alice")
				return root.ID
			}
			seen, hidden := threadIn(seenProject), threadIn(hiddenProject)
			through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
			if form.dismissedFirst {
				if first := postInboxDismiss(t, handler, "bob", map[string]any{"dismiss_through": through}); first.Code != http.StatusOK || dismissedBy(t, first) != 2 {
					t.Fatalf("bob's dismissal of both threads: status=%d body=%s, want 200 and both dismissed", first.Code, first.Body.String())
				}
			}
			threads := []string{seen, hidden}
			if before := threadStates(t, database, "bob", threads); form.moved(before[seen]) || form.moved(before[hidden]) {
				t.Fatalf("before the write, bob's threads already read as %s: %+v", form.verb, before)
			}

			statement, args := advisorystore.LockPersonMarks("bob", advisorystore.Exclusive).SQL()
			hold := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "bob's marks lock"}, statement, args...)
			served, backend := heldDismissalHandler(t, deps)
			answered := serveRequest(t, served, form.method, form.path, form.body(through), "bob")
			requireQueuedBehind(t, hold, backend, answered, form.method+" "+form.path)
			makePrivate(t, hold.Tx, hiddenProject)
			answer := awaitAnswer(t, answered, form.method+" "+form.path)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s %s: status=%d body=%s, want 200", form.method, form.path, answer.Code, answer.Body.String())
			}

			after := threadStates(t, database, "bob", threads)
			if form.moved(after[hidden]) {
				t.Errorf("the write %s bob's thread of %s, whose project turned private while it waited for bob's marks lock",
					form.verb, hiddenProject)
			}
			if !form.moved(after[seen]) {
				t.Errorf("the write left bob's thread of %s, which he still sees, not %s", seenProject, form.verb)
			}
			if changed := form.changed(t, answer); changed != 1 {
				t.Errorf("the write answered that it changed %d threads, want 1: the thread of %s", changed, seenProject)
			}
		})
	}
}
