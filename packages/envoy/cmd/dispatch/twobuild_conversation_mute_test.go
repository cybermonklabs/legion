//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const conversationsKeepMuteVersion = 20270102091505

var replyClearsDismissal = regexp.MustCompile(`(?s)create or replace function user_agent_comment_thread_dismissed_clear\(\).*?\n\$\$;`)

func startMuteBuilds(t *testing.T) *conversationsOfAda {
	t.Helper()
	builds := unmigratedPair(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	c := &conversationsOfAda{builds: builds, listener: startIntentListener(t), requireNoDeadlocks: watchDeadlocks(t, builds.database)}
	c.older = builds.startPrevious(t, c.listener.env())
	if !migrateRead[bool](t, builds.database, `select exists (select from schema_migrations where version = $1)`, lastMigrationOfComments) {
		t.Skipf("the %s lacks the migration %d, so its conversations with agents are no comments yet", builds.previousName(), lastMigrationOfComments)
	}
	c.startNewer(t)
	return c
}

func (c *conversationsOfAda) tryMute(p *dispatchProcess, seen conversationRow, muted bool) error {
	body := map[string]any{"muted": muted}
	if muted {
		body["newest_reply"], body["unread_replies"] = seen.Reply.ID, append([]string{}, seen.Unread...)
	}
	_, err := c.tryAda(p, http.MethodPatch, "/api/v2/me/marks/message/"+seen.Root, body)
	return err
}

func (c *conversationsOfAda) tryReplySaying(p *dispatchProcess, agent, root, body string) error {
	_, err := c.try(p, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true",
		map[string]any{"actor": seedSession(agent), "attempt": 1, "body": body}, agentBearer())
	return err
}

type mutedConversationRow struct {
	Root  string `json:"thread_id"`
	Muted *bool  `json:"muted"`
}

func (c *conversationsOfAda) mutedOn(t *testing.T, p *dispatchProcess, root string) bool {
	t.Helper()
	answer, err := c.tryAda(p, http.MethodGet, "/api/v2/me/threads?"+url.Values{"kind": {"agent"}, "state": {"dismissed"}, "limit": {"100"}}.Encode(), nil)
	var listed struct {
		Items []mutedConversationRow `json:"items"`
	}
	if err == nil {
		err = json.Unmarshal(answer, &listed)
	}
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(listed.Items, func(row mutedConversationRow) bool { return row.Root == root })
	return at >= 0 && listed.Items[at].Muted != nil && *listed.Items[at].Muted
}

func (c *conversationsOfAda) listed(t *testing.T, p *dispatchProcess, state, root string) conversationRow {
	t.Helper()
	rows, err := c.tryList(p, state)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(rows, func(row conversationRow) bool { return row.Root == root })
	if at < 0 {
		t.Fatalf("the %s lists no conversation %s under state=%s", c.builds.buildName(p), root, state)
	}
	return rows[at]
}

// TestAMutedConversationStaysDismissedAndReadOnBothBuilds: a person mutes a conversation with an agent on this build, from
// the Inbox and from Done. The agent's replies through either build leave it dismissed and read in the answers of both. A
// restore on the release before ends the mute, and so does an unmute on this build; after that, a reply brings the
// conversation back on both.
func TestAMutedConversationStaysDismissedAndReadOnBothBuilds(t *testing.T) {
	t.Parallel()
	c := startMuteBuilds(t)
	const agent = "session-of-the-mute"
	root, err := c.tryBegin(c.older, agent)
	if err != nil || root == "" {
		t.Fatalf("begin a conversation with %s: %q %v", agent, root, err)
	}
	c.awaitDelivered(t, root)
	want := conversationsShown{marks: map[string]conversationMarks{}, counts: map[string]int{}}
	step := func(p *dispatchProcess, what string, err error, stands conversationMarks, muted bool) {
		t.Helper()
		when := "after " + what + " on the " + c.builds.buildName(p)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		want.marks[root] = stands
		want.counts = map[string]int{}
		if !stands.dismissed && stands.unread > 0 {
			want.counts[agent] = stands.unread
		}
		for _, server := range []*dispatchProcess{c.older, c.newer} {
			if shown := c.shownBy(t, server); !reflect.DeepEqual(shown, want) {
				t.Errorf("%s, the %s shows %v, want %v", when, c.builds.buildName(server), shown, want)
			}
		}
		if got := c.mutedOn(t, c.newer, root); got != muted {
			t.Errorf("%s, the %s lists the conversation with muted %t, want %t", when, c.builds.buildName(c.newer), got, muted)
		}
	}
	replies := 0
	reply := func(p *dispatchProcess, what string, stands conversationMarks, muted bool) {
		t.Helper()
		replies++
		step(p, what, c.tryReplySaying(p, agent, root, fmt.Sprintf("It burns, %d.", replies)), stands, muted)
	}

	reply(c.older, "the first reply", conversationMarks{unread: 1}, false)
	reply(c.older, "the second reply", conversationMarks{unread: 2}, false)
	step(c.newer, "a mute from the Inbox", c.tryMute(c.newer, c.listed(t, c.newer, "inbox", root), true), conversationMarks{dismissed: true}, true)
	reply(c.older, "a reply to the muted conversation", conversationMarks{dismissed: true}, true)
	reply(c.newer, "a reply to the muted conversation", conversationMarks{dismissed: true}, true)
	step(c.older, "a restore", c.tryRestore(c.older, root), conversationMarks{}, false)
	reply(c.older, "a reply after the restore", conversationMarks{unread: 1}, false)
	step(c.older, "a dismissal", c.tryDismiss(c.older, c.listed(t, c.older, "inbox", root)), conversationMarks{dismissed: true}, false)
	step(c.newer, "a mute from Done", c.tryMute(c.newer, c.listed(t, c.newer, "dismissed", root), true), conversationMarks{dismissed: true}, true)
	reply(c.newer, "a reply to the muted conversation", conversationMarks{dismissed: true}, true)
	step(c.newer, "an unmute", c.tryMute(c.newer, conversationRow{Root: root}, false), conversationMarks{dismissed: true}, false)
	reply(c.older, "a reply after the unmute", conversationMarks{unread: 1}, false)

	if apart := storetest.ConversationsApart(t, c.builds.database); len(apart) != 0 {
		t.Errorf("the older tables differ from user_threads for %q", apart)
	}
	stop(t, c.older, c.newer)
	c.requireNoDeadlocks("the mute of a conversation on both builds")
}

func restoreTheReplyRuleBeforeTheMute(t *testing.T, database *store.Store) {
	t.Helper()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	rule := ""
	for _, migration := range migrations {
		if found := replyClearsDismissal.FindString(migration.SQL); found != "" && migration.Version < conversationsKeepMuteVersion {
			rule = found
		}
	}
	if rule == "" {
		t.Fatalf("no embedded migration before %d defines user_agent_comment_thread_dismissed_clear(), so the control has no rule to restore", conversationsKeepMuteVersion)
	}
	if _, err := database.Pool.Exec(t.Context(), rule); err != nil {
		t.Fatalf("restore the reply rule of the migrations before %d: %v", conversationsKeepMuteVersion, err)
	}
}

// TestWithoutTheMuteRuleAReplyEndsTheMuteOnBothBuilds is the control of TestAMutedConversationStaysDismissedAndReadOnBothBuilds:
// with the reply rule of the migrations before the mute, the first reply brings the muted conversation back on both builds.
func TestWithoutTheMuteRuleAReplyEndsTheMuteOnBothBuilds(t *testing.T) {
	t.Parallel()
	c := startMuteBuilds(t)
	restoreTheReplyRuleBeforeTheMute(t, c.builds.database)
	const agent = "session-of-the-mute-control"
	root, err := c.tryBegin(c.older, agent)
	if err != nil || root == "" {
		t.Fatalf("begin a conversation with %s: %q %v", agent, root, err)
	}
	c.awaitDelivered(t, root)
	if err := c.tryReplySaying(c.older, agent, root, "It burns."); err != nil {
		t.Fatal(err)
	}
	if err := c.tryMute(c.newer, c.listed(t, c.newer, "inbox", root), true); err != nil {
		t.Fatal(err)
	}
	if !c.mutedOn(t, c.newer, root) {
		t.Fatalf("the %s lists the conversation as not muted after the mute", c.builds.buildName(c.newer))
	}
	if err := c.tryReplySaying(c.older, agent, root, "It still burns."); err != nil {
		t.Fatal(err)
	}
	want := conversationsShown{marks: map[string]conversationMarks{root: {unread: 1}}, counts: map[string]int{agent: 1}}
	for _, server := range []*dispatchProcess{c.older, c.newer} {
		if shown := c.shownBy(t, server); !reflect.DeepEqual(shown, want) {
			t.Errorf("without the mute rule, after a reply to the muted conversation, the %s shows %v, want %v", c.builds.buildName(server), shown, want)
		}
	}
	stop(t, c.older, c.newer)
	c.requireNoDeadlocks("the control of the mute of a conversation on both builds")
}
