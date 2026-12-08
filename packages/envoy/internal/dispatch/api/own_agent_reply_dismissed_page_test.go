package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// An unanswered one-off is not an Agent Inbox row. A dismissal mark on it would take
// a place in the latest page's cut and then disappear when the page loads its replies.
func TestAnOwnReplyUnderAnUnansweredAgentMessageKeepsTheDismissedPageWhole(t *testing.T) {
	t.Parallel()
	f := newOwnDismissFixture(t)
	const replies, agents = myRepliesDismissedPage + 10, myRepliesDismissedPage + 5
	shape := &dismissedScaleShape{handler: f.handler, database: f.database, issue: f.issue}
	dismissedScaleCommentPairs(t, shape, dismissedScalePileLabel, replies, dismissedScalePileAge)
	markDismissedScaleThreads(t, shape, replies)
	dismissedScaleMessagePairs(t, shape, dismissedScaleAgentPileLabel, agents, dismissedScaleAgentAge)
	markDismissedScaleAgentThreads(t, shape, agents)

	// Read the expected order before either write so a stray mark cannot enter it.
	const ordered = `
		select id::text from (
			select thread_id as id, dismissed_at, 'reply' as kind from user_threads
			where login = $1 and dismissed_at is not null
			union all
			select message_id, dismissed_at, 'agent' from user_agent_thread_dismissed where login = $1
		) marks where kind = any($2::text[])
		order by dismissed_at desc, id desc`
	walks := []struct {
		label string
		kind  string
		want  []string
		count int
	}{
		{"default Reply rows", "", dismissedScaleStrings(t, shape, ordered, dismissedScaleLogin, []string{"reply"}), replies},
		{"Agent rows", "agent", dismissedScaleStrings(t, shape, ordered, dismissedScaleLogin, []string{"agent"}), agents},
		{"Reply and Agent rows", "reply,agent", dismissedScaleStrings(t, shape, ordered, dismissedScaleLogin, []string{"reply", "agent"}), replies + agents},
	}
	response := postAgentMessage(t, f.handler, "s1", map[string]any{"body": "Is the canary green?", "delivery": "btw"}, dismissedScaleLogin)
	requireOwnWriteStatus(t, response, http.StatusCreated)
	root := decodeBody[model.Message](t, response)
	ownDismissAgentReplyAt(t, f.handler, "/api/v1/agents/s1/messages", root.ID, "Where is its dashboard?", "")
	requireNoOwnDismissal(t, f, ownWrite{person: dismissedScaleLogin, rootID: root.ID, agent: true})

	for _, walk := range walks {
		t.Run(walk.label, func(t *testing.T) {
			if len(walk.want) != walk.count {
				t.Fatalf("the seed marked %d threads, want %d", len(walk.want), walk.count)
			}
			query := url.Values{"state": {myRepliesStateDismissed}}
			if walk.kind != "" {
				query.Set("kind", walk.kind)
			}
			for offset := 0; offset < len(walk.want); offset += myRepliesDismissedPage {
				page := getMyReplies(t, f.handler, dismissedScaleLogin, "?"+query.Encode())
				end := min(offset+myRepliesDismissedPage, len(walk.want))
				got := make([]string, 0, len(page.Rows))
				for _, row := range page.Rows {
					got = append(got, row.ThreadID)
				}
				if ids := walk.want[offset:end]; !slices.Equal(got, ids) {
					t.Fatalf("page at offset %d lists %d threads, want %d in the SQL order\ngot: %v\nwant: %v", offset, len(got), len(ids), got, ids)
				}
				if (page.NextCursor != "") != (end < len(walk.want)) {
					t.Fatalf("page at offset %d returned cursor %q after %d of %d threads", offset, page.NextCursor, end, len(walk.want))
				}
				query.Set("cursor", page.NextCursor)
			}
		})
	}
}
