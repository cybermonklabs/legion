package api

import (
	"net/http"
	"testing"
)

// A marks request that asks to dismiss and dismisses no thread names inbox_dismissed=0 on its
// line, as a dismiss that dismisses none does: R5 says "A dismiss or marks request that dismissed
// none names inbox_dismissed=0". PATCH /api/v2/me/marks naming the Agent row the person had
// already dismissed, and the single-item route that dismisses that row again, each answer 200 and
// change nothing, and each line names inbox_dismissed=0, not no field.
func TestAMarksRequestThatAsksToDismissAndDismissesNoneNamesZero(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	agentRow := inboxDismissAgentPrefix + seed.agent
	if dismissed := dismissRows(t, handler, database, "alice", agentRow); dismissed != 1 {
		t.Fatalf("alice's dismissal of her Agent row changed %d threads, want 1", dismissed)
	}
	again := map[string]any{"dismissed": true, "newest_reply": seed.agentReply, "unread_replies": []string{}}
	const marksRoute = "/api/v2/me/marks"
	logged := captureLog(t)
	for _, row := range []struct {
		name, path, route string
		body              map[string]any
	}{
		{name: "items that dismiss the Agent row already dismissed", path: marksRoute, route: marksRoute,
			body: map[string]any{"items": []map[string]any{
				{"kind": "message", "id": seed.agent, "dismissed": true, "newest_reply": seed.agentReply, "unread_replies": []string{}},
			}}},
		{name: "the Agent row's own route that dismisses it again", path: marksRoute + "/message/" + seed.agent,
			route: marksRoute + "/{kind}/{id}", body: again},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(accessLines(t, logged))
			response := dispatchRequest(t, handler, http.MethodPatch, row.path, row.body, "alice")
			line := requestLineSince(t, logged, before, http.MethodPatch, row.route)
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH %s: status=%d body=%s, want 200", row.path, response.Code, response.Body.String())
			}
			if at := agentThreadDismissal(t, database, "alice", seed.agent); at == nil {
				t.Fatalf("alice's Agent row %s is back in her Inbox after the request, want it still dismissed", seed.agent)
			}
			requireDismissedFieldAlone(t, database, line, "inbox_dismissed=0")
		})
	}
}
