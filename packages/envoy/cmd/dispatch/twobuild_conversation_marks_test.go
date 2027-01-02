//go:build twobuild

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	conversationPerson      = "ada"
	longestConversationMark = 3 * time.Second
	lastMigrationOfComments = 20270102002800
)

type conversationsOfPerson struct {
	person   string
	builds   *twoBuilds
	listener *intentListener
	older    *dispatchProcess
	newer    *dispatchProcess
	replies  atomic.Int64
	stored   sync.Map

	requireNoDeadlocks func(what string)
}

func startOlderConversations(t *testing.T) *conversationsOfPerson {
	t.Helper()
	builds := unmigratedPair(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	c := &conversationsOfPerson{person: conversationPerson, builds: builds, listener: startIntentListener(t), requireNoDeadlocks: watchDeadlocks(t, builds.database)}
	c.older = builds.startPrevious(t, c.listener.env())
	if migrateRead[bool](t, builds.database, `select exists (select from information_schema.columns where table_name = 'user_threads' and column_name = 'agent_session_id')`) {
		t.Skipf("the %s holds conversations in user_threads itself, so it cannot cross the migration that moves them there", builds.previousName())
	}
	if !migrateRead[bool](t, builds.database, `select exists (select from schema_migrations where version = $1)`, lastMigrationOfComments) {
		t.Skipf("the %s lacks the migration %d, so its conversations with agents are no comments yet", builds.previousName(), lastMigrationOfComments)
	}
	return c
}

func (c *conversationsOfPerson) startNewer(t *testing.T) {
	t.Helper()
	c.builds.migrateLane(t, c.builds.executable)
	c.newer = c.builds.startCurrent(t, c.listener.env())
}

func (c *conversationsOfPerson) now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

type refusedConversationWrite struct {
	status int
	text   string
}

func (refused *refusedConversationWrite) Error() string { return refused.text }

func (c *conversationsOfPerson) try(p *dispatchProcess, method, path string, body any, header http.Header) ([]byte, error) {
	input := []byte{}
	if body != nil {
		var err error
		if input, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	began := time.Now()
	answer, err := p.trySend(method, path, string(input), header)
	took := time.Since(began)
	if err != nil {
		return nil, fmt.Errorf("the %s: %s %s: %w", c.builds.buildName(p), method, path, err)
	}
	if took > longestConversationMark {
		return nil, fmt.Errorf("the %s answers %s %s %s in %s, want within %s", c.builds.buildName(p), method, path, input, took, longestConversationMark)
	}
	if answer.status != http.StatusOK && answer.status != http.StatusCreated {
		return nil, &refusedConversationWrite{answer.status, fmt.Sprintf("the %s answers %s %s %s with %s, want 200 or 201", c.builds.buildName(p), method, path, input, answer)}
	}
	return answer.body, nil
}

func (c *conversationsOfPerson) tryPerson(p *dispatchProcess, method, path string, body any) ([]byte, error) {
	return c.try(p, method, path, body, asUser(c.person))
}

func (c *conversationsOfPerson) tryReply(p *dispatchProcess, agent, root string) error {
	body := fmt.Sprintf("It burns, by look %d.", c.replies.Add(1))
	answer, err := c.try(p, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true",
		map[string]any{"actor": seedSession(agent), "attempt": 1, "body": body}, agentBearer())
	if err != nil {
		return err
	}
	var stored struct {
		ID        string `json:"id"`
		Body      string `json:"body"`
		Duplicate bool   `json:"duplicate"`
	}
	if err := json.Unmarshal(answer, &stored); err != nil {
		return err
	}
	if stored.Duplicate || stored.Body != body {
		return fmt.Errorf("the %s answers the reply %q with %s, want it stored as a new one", c.builds.buildName(p), body, answer)
	}
	c.stored.Store(root, append(c.repliesUnder(root), stored.ID))
	return nil
}

func (c *conversationsOfPerson) repliesUnder(root string) []string {
	stored, _ := c.stored.Load(root)
	replies, _ := stored.([]string)
	return replies
}

func (c *conversationsOfPerson) newest(root string, count int) []string {
	replies := c.repliesUnder(root)
	return replies[max(len(replies)-count, 0):]
}

func (c *conversationsOfPerson) tryBegin(p *dispatchProcess, agent string) (string, error) {
	answer, err := c.tryPerson(p, http.MethodPost, "/api/v1/agents/"+agent+"/messages", map[string]any{"body": "Is it lit?", "delivery": "aside"})
	if err != nil {
		return "", err
	}
	var begun struct {
		ID string `json:"id"`
	}
	return begun.ID, json.Unmarshal(answer, &begun)
}

func (c *conversationsOfPerson) tryAnswer(p *dispatchProcess, agent, root string) error {
	_, err := c.tryPerson(p, http.MethodPost, "/api/v1/agents/"+agent+"/messages",
		map[string]any{"body": "Thank you.", "delivery": "aside", "in_reply_to": root})
	return err
}

func (c *conversationsOfPerson) tryDismiss(p *dispatchProcess, seen conversationRow) error {
	_, err := c.tryPerson(p, http.MethodPatch, "/api/v2/me/marks/message/"+seen.Root,
		map[string]any{"dismissed": true, "newest_reply": seen.Reply.ID, "unread_replies": append([]string{}, seen.Unread...)})
	return err
}

func (c *conversationsOfPerson) tryRestore(p *dispatchProcess, root string) error {
	_, err := c.tryPerson(p, http.MethodPatch, "/api/v2/me/marks/message/"+root, map[string]any{"dismissed": false})
	return err
}

func (c *conversationsOfPerson) tryMarkAgent(p *dispatchProcess, agent string, mark map[string]any) error {
	_, err := c.tryPerson(p, http.MethodPatch, "/api/v2/me/marks/agent/"+agent, mark)
	return err
}

func (c *conversationsOfPerson) tryReadInbox(p *dispatchProcess) error {
	_, err := c.tryPerson(p, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": c.now(), "kind": []string{"agent"}})
	return err
}

func (c *conversationsOfPerson) tryDismissInbox(p *dispatchProcess) error {
	_, err := c.tryPerson(p, http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": c.now(), "kind": []string{"agent"}})
	return err
}

const agentPutAside = "session-that-ada-pins"

var readsOfOtherMarks = []string{
	"/api/v2/me/threads?kind=reply&state=unread", "/api/v2/me/threads?kind=reply&state=inbox", "/api/v2/me/threads?kind=reply&state=dismissed",
	"/api/v2/me/marks?kind=thread", "/api/v2/me/marks?kind=ask", "/api/v2/me/marks?kind=issue", "/api/v2/me/marks?kind=agent&id=" + agentPutAside,
}

func (c *conversationsOfPerson) leaveOtherMarks(t *testing.T) {
	t.Helper()
	issue, _ := c.older.createIssue(t)
	var question struct {
		ID string `json:"id"`
	}
	asked := c.older.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"Which way?"}`, http.StatusCreated)
	if err := json.Unmarshal(asked, &question); err != nil || question.ID == "" {
		t.Fatalf("ask on %s: %v: %s", issue, err, asked)
	}
	mark := func(method, path string, body map[string]any) []byte {
		t.Helper()
		answer, err := c.tryPerson(c.older, method, path, body)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	answered := func(text string) {
		t.Helper()
		var comment struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(mark(http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": text}), &comment); err != nil {
			t.Fatal(err)
		}
		c.older.call(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "Yes.", "reply_to": comment.ID}), http.StatusCreated)
	}
	mark(http.MethodPatch, "/api/v2/me/marks/ask/"+question.ID, map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)})
	mark(http.MethodPatch, "/api/v2/me/marks/issue/"+issue, map[string]any{"pinned": true, "pinned_items": []string{"ask:" + question.ID}})
	mark(http.MethodPatch, "/api/v2/me/marks/agent/"+agentPutAside, map[string]any{"pinned": true, "read_through": c.now()})
	answered("Is this one done?")
	mark(http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": c.now(), "kind": []string{"reply"}})
	answered("Is this one read?")
	mark(http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": c.now(), "kind": []string{"reply"}})
	answered("Is this one new?")
}

func (c *conversationsOfPerson) otherMarksOn(t *testing.T, p *dispatchProcess) []any {
	t.Helper()
	answers := make([]any, len(readsOfOtherMarks))
	for at, path := range readsOfOtherMarks {
		raw, err := c.tryPerson(p, http.MethodGet, path, nil)
		if err == nil {
			err = json.Unmarshal(raw, &answers[at])
		}
		if err != nil {
			t.Fatal(err)
		}
		answer, isPage := answers[at].(map[string]any)
		items, _ := answer["items"].([]any)
		if !isPage || len(items) == 0 {
			t.Fatalf("the %s answers %s with %s, want at least one item", c.builds.buildName(p), path, raw)
		}
		delete(answer, "as_of")
		dropUnmuted(answer)
	}
	return answers
}

func dropUnmuted(answer any) {
	switch held := answer.(type) {
	case map[string]any:
		if held["muted"] == false {
			delete(held, "muted")
		}
		for _, inner := range held {
			dropUnmuted(inner)
		}
	case []any:
		for _, inner := range held {
			dropUnmuted(inner)
		}
	}
}

type conversationRow struct {
	Root  string `json:"thread_id"`
	Reply struct {
		ID string `json:"id"`
	} `json:"reply"`
	Unread []string `json:"unread_reply_ids"`
}

func (c *conversationsOfPerson) tryList(p *dispatchProcess, state string) ([]conversationRow, error) {
	answer, err := c.tryPerson(p, http.MethodGet, "/api/v2/me/threads?"+url.Values{"kind": {"agent"}, "state": {state}, "limit": {"100"}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var listed struct {
		Items []conversationRow `json:"items"`
	}
	return listed.Items, json.Unmarshal(answer, &listed)
}

type conversationMarks struct {
	dismissed bool
	unread    int
	replies   string
}

type conversationsShown struct {
	marks  map[string]conversationMarks
	counts map[string]int
}

var conversationReads = []string{
	"/api/v2/me/threads?kind=agent&state=unread", "/api/v2/me/threads?kind=agent&state=inbox", "/api/v2/me/threads?kind=agent&state=dismissed",
	"/api/v2/me/inbox?state=unread", "/api/v2/me/inbox?state=inbox",
	"/api/v2/me/marks?kind=message", "/api/v1/me/agents/state",
}

func (c *conversationsOfPerson) requireSameAnswers(t *testing.T, when string) {
	t.Helper()
	if c.newer == nil {
		return
	}
	for _, path := range conversationReads {
		answers := make([]any, 2)
		for side, server := range []*dispatchProcess{c.older, c.newer} {
			raw, err := c.tryPerson(server, http.MethodGet, path, nil)
			if err == nil {
				err = json.Unmarshal(raw, &answers[side])
			}
			if err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			if answer, ok := answers[side].(map[string]any); ok {
				delete(answer, "as_of")
				dropUnmuted(answer)
			}
		}
		if !reflect.DeepEqual(answers[0], answers[1]) {
			t.Errorf("%s, the builds answer %s with\n%v\nand\n%v", when, path, answers[0], answers[1])
		}
	}
}

func (c *conversationsOfPerson) shownBy(t *testing.T, p *dispatchProcess) conversationsShown {
	t.Helper()
	shown := conversationsShown{marks: map[string]conversationMarks{}, counts: map[string]int{}}
	rows := map[string][]conversationRow{}
	for _, state := range []string{"unread", "inbox", "dismissed"} {
		listed, err := c.tryList(p, state)
		if err != nil {
			t.Fatal(err)
		}
		rows[state] = listed
	}
	for _, row := range rows["inbox"] {
		shown.marks[row.Root] = conversationMarks{unread: len(row.Unread), replies: strings.Join(row.Unread, " ")}
	}
	for _, row := range rows["dismissed"] {
		if _, both := shown.marks[row.Root]; both {
			t.Errorf("the %s lists %s as dismissed and in the Inbox", c.builds.buildName(p), row.Root)
		}
		shown.marks[row.Root] = conversationMarks{dismissed: true, unread: len(row.Unread), replies: strings.Join(row.Unread, " ")}
	}
	unread := slices.DeleteFunc(slices.Clone(rows["inbox"]), func(row conversationRow) bool { return len(row.Unread) == 0 })
	if !reflect.DeepEqual(rows["unread"], unread) && len(rows["unread"])+len(unread) > 0 {
		t.Errorf("the %s lists %v as unread, and %v of the Inbox hold an unread reply", c.builds.buildName(p), rows["unread"], unread)
	}
	raw, err := c.tryPerson(p, http.MethodGet, "/api/v1/me/agents/state", nil)
	states := map[string]struct {
		Unread int `json:"unread_replies"`
	}{}
	if err == nil {
		err = json.Unmarshal(raw, &states)
	}
	if err != nil {
		t.Fatal(err)
	}
	for agent, state := range states {
		if state.Unread > 0 {
			shown.counts[agent] = state.Unread
		}
	}
	return shown
}

// TestConversationMarksOfTheReleaseBeforeCrossTheMigration: the marks that the release before left on conversations with agents
// stand after the migration, and each mark of either build is at once in the answers of both. The marks of the same person on
// threads, questions, issues and agents stay as they were.
func TestConversationMarksOfTheReleaseBeforeCrossTheMigration(t *testing.T) {
	t.Parallel()
	c := startOlderConversations(t)
	want := conversationsShown{marks: map[string]conversationMarks{}, counts: map[string]int{}}
	agents := map[string]string{}
	c.leaveOtherMarks(t)
	others := c.otherMarksOn(t, c.older)
	require := func(when string) {
		t.Helper()
		c.requireSameAnswers(t, when)
		want.counts = map[string]int{}
		for root, marks := range want.marks {
			if !marks.dismissed && marks.unread > 0 {
				want.counts[agents[root]] += marks.unread
			}
		}
		for _, server := range []*dispatchProcess{c.older, c.newer} {
			if server == nil {
				continue
			}
			if shown := c.shownBy(t, server); !reflect.DeepEqual(shown, want) {
				t.Errorf("%s, the %s shows %v, want %v", when, c.builds.buildName(server), shown, want)
			}
			if shown := c.otherMarksOn(t, server); !reflect.DeepEqual(shown, others) {
				t.Errorf("%s, the %s shows the other marks as\n%v\nwant\n%v", when, c.builds.buildName(server), shown, others)
			}
		}
	}
	step := func(server *dispatchProcess, root, what string, err error, stands conversationMarks) {
		t.Helper()
		when := fmt.Sprintf("after %s on the %s", what, c.builds.buildName(server))
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		stands.replies = strings.Join(c.newest(root, stands.unread), " ")
		want.marks[root] = stands
		require(when)
	}
	begin := func(server *dispatchProcess, agent string) string {
		t.Helper()
		root, err := c.tryBegin(server, agent)
		if err != nil || root == "" {
			t.Fatalf("begin a conversation with %s: %q %v", agent, root, err)
		}
		agents[root] = agent
		c.awaitDelivered(t, root)
		step(server, root, "the first reply", c.tryReply(server, agent, root), conversationMarks{unread: 1})
		step(server, root, "the second reply", c.tryReply(server, agent, root), conversationMarks{unread: 2})
		return root
	}
	seen := func(server *dispatchProcess, root string) conversationRow {
		t.Helper()
		rows, err := c.tryList(server, "inbox")
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(rows, func(row conversationRow) bool { return row.Root == root })
		if at < 0 {
			t.Fatalf("the Inbox on the %s holds no conversation %s", c.builds.buildName(server), root)
		}
		return rows[at]
	}
	dismiss := func(server *dispatchProcess, root string) {
		t.Helper()
		step(server, root, "a dismissal", c.tryDismiss(server, seen(server, root)), conversationMarks{dismissed: true})
	}
	readFirst := func(server *dispatchProcess, root string, left int) {
		t.Helper()
		first := slices.Clone(seen(server, root).Unread)[:1]
		step(server, root, "a read of one reply", c.tryMarkAgent(server, agents[root], map[string]any{"read_replies": first}), conversationMarks{unread: left})
	}

	dismissed, read, restored := begin(c.older, "session-of-the-older"), begin(c.older, "session-of-the-older"), begin(c.older, "session-of-the-older")
	dismiss(c.older, dismissed)
	readFirst(c.older, read, 1)
	dismiss(c.older, restored)
	step(c.older, restored, "a restore", c.tryRestore(c.older, restored), conversationMarks{})
	c.startNewer(t)
	require("after the migration")

	for side, server := range []*dispatchProcess{c.older, c.newer} {
		other := []*dispatchProcess{c.newer, c.older}[side]
		agent := fmt.Sprintf("session-of-side-%d", side)
		root, beside := begin(server, agent), begin(other, agent)
		readFirst(server, root, 1)
		readFirst(other, root, 0)
		step(other, root, "a third reply", c.tryReply(other, agent, root), conversationMarks{unread: 1})
		dismiss(server, root)
		step(other, root, "a restore", c.tryRestore(other, root), conversationMarks{})
		dismiss(other, root)
		step(server, root, "a reply to a dismissed conversation", c.tryReply(server, agent, root), conversationMarks{unread: 1})
		step(server, root, "the person's own answer", c.tryAnswer(server, agent, root), conversationMarks{})
		step(other, root, "a reply after the answer", c.tryReply(other, agent, root), conversationMarks{unread: 1})
		want.marks[beside] = conversationMarks{}
		step(server, root, "a read of the agent", c.tryMarkAgent(server, agent, map[string]any{"read_through": c.now()}), conversationMarks{})
		step(other, root, "a reply after the read", c.tryReply(other, agent, root), conversationMarks{unread: 1})
		for each, marks := range want.marks {
			want.marks[each] = conversationMarks{dismissed: marks.dismissed}
		}
		step(server, root, "a read of the whole Inbox", c.tryReadInbox(server), conversationMarks{})
	}
	if apart := storetest.ConversationsApart(t, c.builds.database); len(apart) != 0 {
		t.Errorf("the older tables differ from user_threads for %q", apart)
	}
}

func (c *conversationsOfPerson) awaitDelivered(t *testing.T, post string) {
	t.Helper()
	testwait.Until(t, "the delivery of "+post+" to its agent", func() (int, bool) {
		owed := migrateRead[int](t, c.builds.database, `select count(*) from delivery_intents where state = 'pending'`)
		return owed, owed == 0 && len(c.listener.sendsOf(post)) > 0
	})
}

// TestBothBuildsMarkConversationsAtOnce: one person marks their conversations on both builds at once while the agents reply, and
// each mark is stored within the bound, with no deadlock, in the tables of both builds. Another person marks a conversation that
// nobody else marks, on one build and then on the other, and after each mark both builds show what it must leave.
func TestBothBuildsMarkConversationsAtOnce(t *testing.T) {
	t.Parallel()
	const clients, agents = 8, 2
	c := startOlderConversations(t)
	c.startNewer(t)
	servers := []*dispatchProcess{c.older, c.newer}
	type conversation struct{ root, agent string }
	var conversations []conversation
	for n := range 2 * agents {
		agent := fmt.Sprintf("session-of-the-load-%d", n%agents)
		root, err := c.tryBegin(servers[n%2], agent)
		if err != nil {
			t.Fatal(err)
		}
		c.awaitDelivered(t, root)
		if err := c.tryReply(servers[n%2], agent, root); err != nil {
			t.Fatal(err)
		}
		conversations = append(conversations, conversation{root, agent})
	}
	alone := &conversationsOfPerson{person: "bela", builds: c.builds, listener: c.listener, older: c.older, newer: c.newer}
	const agentOfOne = "session-of-one-client"
	own, err := alone.tryBegin(c.older, agentOfOne)
	if err != nil {
		t.Fatal(err)
	}
	c.awaitDelivered(t, own)
	stands := func(after, state string, unread ...string) error {
		for _, server := range servers {
			rows, err := alone.tryList(server, state)
			if err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].Root != own || !slices.Equal(rows[0].Unread, unread) {
				return fmt.Errorf("after %s, the %s lists %v as %s, want %s with the unread replies %q", after, c.builds.buildName(server), rows, state, own, unread)
			}
		}
		return nil
	}
	markAlone := func(turn int) error {
		first, second := servers[turn%2], servers[(turn+1)%2]
		if err := alone.tryReply(first, agentOfOne, own); err != nil {
			return err
		}
		reply := alone.newest(own, 1)
		if err := stands("a reply", "inbox", reply...); err != nil {
			return err
		}
		if err := alone.tryMarkAgent(second, agentOfOne, map[string]any{"read_replies": reply}); err != nil {
			return err
		}
		if err := stands("a read of the reply", "inbox"); err != nil {
			return err
		}
		rows, err := alone.tryList(first, "inbox")
		if err != nil {
			return err
		}
		if err := alone.tryDismiss(first, rows[0]); err != nil {
			return err
		}
		if err := stands("a dismissal", "dismissed"); err != nil {
			return err
		}
		if err := alone.tryRestore(second, own); err != nil {
			return err
		}
		return stands("a restore", "inbox")
	}
	var dismissed, refused atomic.Int64
	seed := uint64(time.Now().UnixNano())
	t.Logf("the seed of the writes is %d", seed)
	mark := func(random *rand.Rand) error {
		server, on := servers[random.IntN(2)], conversations[random.IntN(len(conversations))]
		switch random.IntN(7) {
		case 0:
			return c.tryRestore(server, on.root)
		case 1:
			return c.tryMarkAgent(server, on.agent, map[string]any{"read_through": c.now()})
		case 2:
			return c.tryReadInbox(server)
		case 3:
			return c.tryDismissInbox(server)
		case 4:
			return c.tryAnswer(server, on.agent, on.root)
		}
		rows, err := c.tryList(server, "inbox")
		if err != nil || len(rows) == 0 {
			return err
		}
		seen := rows[random.IntN(len(rows))]
		if random.IntN(2) == 0 || len(seen.Unread) == 0 {
			err := c.tryDismiss(server, seen)
			var refusal *refusedConversationWrite
			if errors.As(err, &refusal) && refusal.status == http.StatusConflict {
				refused.Add(1)
				return nil
			}
			if err == nil {
				dismissed.Add(1)
			}
			return err
		}
		at := slices.IndexFunc(conversations, func(on conversation) bool { return on.root == seen.Root })
		return c.tryMarkAgent(server, conversations[at].agent, map[string]any{"read_replies": seen.Unread[:1]})
	}
	loads := map[string]*agreementLoad{"the one client of another person": startAgreementLoad(t, markAlone)}
	for n := range clients {
		random := rand.New(rand.NewPCG(seed, uint64(n)))
		loads[fmt.Sprintf("client %d of the person", n)] = startAgreementLoad(t, func(int) error { return mark(random) })
	}
	for n := range agents {
		loads[fmt.Sprintf("agent %d", n)] = startAgreementLoad(t, func(turn int) error {
			on := conversations[(n+turn*agents)%len(conversations)]
			return c.tryReply(servers[turn/agents%2], on.agent, on.root)
		})
	}
	testwait.Span(t, 3*time.Second, "the span is the load: eight clients of one person mark on both builds for that long")
	for who, load := range loads {
		load.finish(t, who)
	}
	t.Logf("%d dismissals of one conversation stood, and %d were refused because it had changed", dismissed.Load(), refused.Load())
	if dismissed.Load() == 0 {
		t.Error("no dismissal of one conversation stood")
	}

	c.requireSameAnswers(t, "after the marks of both builds at once")
	if apart := storetest.ConversationsApart(t, c.builds.database); len(apart) != 0 {
		t.Errorf("after the marks of both builds at once, the older tables differ from user_threads for %q", apart)
	}
	stop(t, servers...)
	c.requireNoDeadlocks("the marks of both builds at once")
}
