package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// baseStoreThenReleaseOne is a store a build before release 1 wrote: a database migrated through
// that build's migrations (openMovedPostsBase), base writes made there by SQL (base), each as that
// build stored it, and then release 1's migrations, whose copy carries each stored message to the
// comment with its id.
func baseStoreThenReleaseOne(t *testing.T, base func(*store.Store)) *store.Store {
	t.Helper()
	database := openMovedPostsBase(t)
	base(database)
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the base's writes through release one's migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
	return database
}

// openMovedPostsBase is a store on a clone of the database the base release's runner migrated
// through its newest migration (storetest.MovedPostsBaseMigration), before release one's
// migrations. Every test that writes the base's rows clones one template under one key, so a test
// binary migrates it once.
func openMovedPostsBase(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "the base release's schema, before release one's migrations", func(databaseURL string) error {
		ctx := context.Background()
		earlier, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer earlier.Pool.Close()
		return earlier.MigrateThrough(ctx, storetest.MovedPostsBaseMigration)
	})
}

// execAll runs each statement on database with its arguments, failing t on the first refusal.
func execAll(t *testing.T, database *store.Store, what string, statements ...[]any) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement[0].(string), statement[1:]...); err != nil {
			t.Fatalf("%s: %s: %v", what, statement[0], err)
		}
	}
}

// appendBaseEvent appends to the log of issue, or of project where issue is "", an event of kind
// with payload as the build before release 1 appended it: the owner's next seq, and its last_seq
// moved to the event.
func appendBaseEvent(t *testing.T, database *store.Store, issue, project, kind string, payload any) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the %s payload: %v", kind, err)
	}
	var issueKey, projectKey any
	if issue != "" {
		issueKey = issue
	} else {
		projectKey = project
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with appended as (
			insert into events (issue_key, project_key, seq, type, actor, payload, notify)
			values ($1, $2, coalesce((select last_seq from issues where key = $1) + 1, (select last_seq from projects where key = $2) + 1),
			        $3, '{"kind":"user","id":"alice"}', $4::jsonb, false)
			returning seq, created_at
		), issue as (
			update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = $1
		)
		update projects set last_seq = appended.seq from appended where projects.key = $2
	`, issueKey, projectKey, kind, encoded); err != nil {
		t.Fatalf("append the base's %s: %v", kind, err)
	}
}

// The base's posts these tests carry: a thread of an issue, and a direct conversation alice began
// with session s1, each a root and a reply.
const (
	movedIssueRoot   = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a01"
	movedIssueReply  = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a02"
	movedDirectRoot  = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a03"
	movedDirectReply = "5d0f7a10-3b2c-4e51-9a64-0c1d2e3f4a04"
)

// A message alice sent to a role on the release before this one, carried to the comment side with
// no owner, whose first attempt then reached session s-role and so gave it that owner
// (mirror_move_owner), and which s-role answered, is one conversation of s-role's: GET
// /api/v1/agents/s-role/comments lists it once and unread, alice's Inbox lists it once as an
// Agent row holding the unread reply, and her Agents badge counts that one reply. The three reads
// take the same roots, so the badge and the list agree with the conversation. Production change
// that fails it: the Inbox's roots and the badge's (myAgentRootFilter, unreadDirectRepliesCTE)
// leaving out a root that carried_role marks, as the release before left out a message to a role,
// which the conversation window lists.
func TestTheAgentInboxCountsWhatTheConversationShows(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedExec(t, database, "the base's message to a role", `insert into messages (id, author, body, target, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'A question for the planner.', 'role:planner', now() - interval '2 minutes')`, movedDirectRoot)
	seedAttempts(t, database, "its attempt", `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'btw', 's-role', 'sent')`, movedDirectRoot)
	execAll(t, database, "write its owner's answer",
		[]any{`insert into messages (id, author, body, in_reply_to, target, created_at)
		       values ($1, '{"kind":"session","id":"s-role"}', 'The planner answers.', $2, 'role:planner', now() - interval '1 minute')`,
			movedDirectReply, movedDirectRoot},
	)
	var owner, role *string
	if err := database.Pool.QueryRow(context.Background(),
		`select direct_session_id, carried_role from comments where id = $1`, movedDirectRoot).Scan(&owner, &role); err != nil ||
		owner == nil || *owner != "s-role" || role == nil || *role != "role:planner" {
		t.Fatalf("the carried role post's owner and mark are %v and %v (%v), want s-role and role:planner", owner, role, err)
	}
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return response
	}
	conversations := 0
	for _, row := range decodeBody[page[struct {
		ID     string `json:"id"`
		Unread bool   `json:"unread"`
	}]](t, read("/api/v1/agents/s-role/comments")).Items {
		if row.ID == movedDirectRoot && row.Unread {
			conversations++
		}
	}
	inbox := 0
	for _, row := range decodeBody[displaymodel.MyRepliesResponse](t, read("/api/v1/me/replies?kind=agent&state=unread")).Rows {
		if row.ThreadID == movedDirectRoot && row.Reply.ID == movedDirectReply {
			inbox++
		}
	}
	badge := decodeBody[userAgentStates](t, read("/api/v1/me/agents/state"))["s-role"].UnreadReplies
	if conversations != 1 || inbox != 1 || badge != 1 {
		t.Fatalf("s-role's conversation is listed unread %d times, alice's Inbox lists it %d times and her badge counts %d unread replies; want each 1",
			conversations, inbox, badge)
	}
}

// A message thread the release before this one wrote is the thread of the comment with its
// root's id, and alice's Inbox row of it, which that release keyed as kind message
// (user_threads.kind), reads as a comment thread: the list draws it as kind comment at the
// comment's address, a Mark all read narrowed to type comment marks it, and one narrowed to type
// message, which names no row, leaves it unread. Production change that fails it: the Inbox
// reading the row's stored kind (myRepliesPageRows, inboxReplyMatchQuery) rather than message as
// comment.
func TestTheInboxReadTypeMessageReadsAsComment(t *testing.T) {
	t.Parallel()
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		execAll(t, database, "write the base's message thread",
			[]any{`insert into projects (key, name, default_assignee) values ('INBX', 'An Inbox', 'alice')`},
			[]any{`insert into issues (key, project_key, number, title, created_by, rank)
			       values ('INBX-1', 'INBX', 1, 'A message thread', '{"kind":"user","id":"alice"}', 'U0001')`},
			[]any{`insert into messages (id, issue_key, author, body, created_at)
			       values ($1, 'INBX-1', '{"kind":"user","id":"alice"}', 'The thread''s root.', now() - interval '2 minutes')`, movedIssueRoot},
			[]any{`insert into messages (id, issue_key, author, body, in_reply_to, created_at)
			       values ($1, 'INBX-1', '{"kind":"user","id":"bob"}', 'Bob''s reply.', $2, now() - interval '1 minute')`, movedIssueReply, movedIssueRoot},
		)
	})
	var kind string
	if err := database.Pool.QueryRow(context.Background(),
		`select kind from user_threads where login = 'alice' and thread_id = $1`, movedIssueRoot).Scan(&kind); err != nil || kind != "message" {
		t.Fatalf("alice's Inbox row of the base's thread is kind %q (%v), want message, as the release before stored it", kind, err)
	}
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	unread := func() *displaymodel.MyReplyRow {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?state=unread", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("alice's unread Inbox rows: status=%d body=%s", response.Code, response.Body.String())
		}
		rows := decodeBody[displaymodel.MyRepliesResponse](t, response).Rows
		if index := slices.IndexFunc(rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == movedIssueRoot }); index >= 0 {
			return &rows[index]
		}
		return nil
	}
	row := unread()
	if row == nil {
		t.Fatal("alice's unread Inbox rows do not list the base's thread")
	}
	if row.Kind != "comment" || row.Ref != "/issues/INBX-1/comments/"+movedIssueRoot || row.Reply.ID != movedIssueReply {
		t.Fatalf("the base's thread is drawn as kind %q at %q with reply %q, want kind comment at /issues/INBX-1/comments/%s with reply %s",
			row.Kind, row.Ref, row.Reply.ID, movedIssueRoot, movedIssueReply)
	}
	for _, mark := range []struct {
		typ    string
		marked int
	}{{"message", 0}, {"comment", 1}} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read-by-type", map[string]any{
			"type": []string{mark.typ}, "read_through": time.Now().UTC().Format(time.RFC3339Nano),
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("Mark all read under type %s: status=%d body=%s", mark.typ, response.Code, response.Body.String())
		}
		if marked := decodeBody[inboxReadResponse](t, response).Marked; marked != mark.marked {
			t.Fatalf("Mark all read under type %s marked %d threads, want %d", mark.typ, marked, mark.marked)
		}
	}
	if row := unread(); row != nil {
		t.Fatalf("after Mark all read under type comment the base's thread is still unread: %+v", *row)
	}
}

// The mark of kind message on a direct conversation, GET /api/v2/me/marks/message/{id}, reads the
// conversation's dismissal on the comment side (user_agent_comment_thread_dismissed): a
// conversation the release before this one wrote and alice dismissed there, which the copy
// carried, and one this release began and alice dismissed, which has no message side, each read
// as dismissed, by id and in the list of her message marks. Production change that fails it: the
// marks of kind message read from user_agent_thread_dismissed (messageMarksQuery), which holds no
// row of the second.
func TestTheMarkKindMessageReadsAsComment(t *testing.T) {
	t.Parallel()
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		execAll(t, database, "write the base's direct conversation and alice's dismissal of it",
			[]any{`insert into messages (id, author, body, target, created_at)
			       values ($1, '{"kind":"user","id":"alice"}', 'A one-off question.', 'session:s1', now() - interval '2 minutes')`, movedDirectRoot},
			[]any{`insert into messages (id, author, body, in_reply_to, target, created_at)
			       values ($1, '{"kind":"session","id":"s1"}', 'An answer.', $2, 'session:s1', now() - interval '1 minute')`, movedDirectReply, movedDirectRoot},
			[]any{`insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', $1, now())`, movedDirectRoot},
		)
	})
	var begun string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, created_at, send_key_form)
		values ('s1', '{"kind":"user","id":"alice"}', 'A question this release sent.', now() - interval '1 minute', 'message')
		returning id::text`).Scan(&begun); err != nil {
		t.Fatalf("write this release's direct post: %v", err)
	}
	execAll(t, database, "answer and dismiss this release's conversation",
		[]any{`insert into comments (direct_session_id, reply_to, author, body, send_key_form)
		       values ('s1', $1, '{"kind":"session","id":"s1"}', 'Its answer.', 'message')`, begun},
		[]any{`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'alice', now())`, begun},
	)
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	listed := map[string]bool{}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?kind=message", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("alice's message marks: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, mark := range decodeBody[page[markV2]](t, response).Items {
		listed[mark.ID] = mark.Dismissed != nil && *mark.Dismissed
	}
	for _, conversation := range []struct{ what, root string }{
		{"the conversation the base wrote and alice dismissed there", movedDirectRoot},
		{"the conversation this release began and alice dismissed", begun},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/message/"+conversation.root, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", conversation.what, response.Code, response.Body.String())
		}
		mark := decodeBody[markV2](t, response)
		if mark.Dismissed == nil || !*mark.Dismissed || mark.DismissedAt == nil {
			t.Errorf("%s: its mark reads %s, want dismissed with its time", conversation.what, response.Body.String())
		}
		if !listed[conversation.root] {
			t.Errorf("%s: alice's message marks %v do not list it dismissed", conversation.what, listed)
		}
	}
}

// GET /api/v1/issues/{key}/comments?order=activity&person=none answers the agents' threads: each
// thread in which no person wrote and that is on no text, a thread the release before this one
// wrote as messages among them. person=in answers the threads a person wrote in. Neither answers a
// thread whose root the issue project's daemon wrote on no text, also once a person replied in it,
// so each other thread is on one of the two pages. Production change that fails it: the route
// refusing person=none (parseThreadPage taking "in" alone), which answers 400 INVALID_QUERY.
func TestTheCommentThreadsListTakesPersonNone(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	const key = "AGNT-1"
	execAll(t, database, "write the issue and its threads",
		[]any{`insert into projects (key, name, default_assignee) values ('AGNT', 'The agents', 'alice')`},
		[]any{`insert into issues (key, project_key, number, title, created_by, rank)
		       values ('AGNT-1', 'AGNT', 1, 'Agents talk', '{"kind":"user","id":"alice"}', 'U0001')`},
	)
	thread := func(rootAuthor, replyAuthor model.Actor) string {
		t.Helper()
		encode := func(actor model.Actor) string {
			encoded, err := json.Marshal(actor)
			if err != nil {
				t.Fatalf("encode %+v: %v", actor, err)
			}
			return string(encoded)
		}
		var root string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'A thread''s root.') returning id::text`,
			key, encode(rootAuthor)).Scan(&root); err != nil {
			t.Fatalf("write a root by %+v: %v", rootAuthor, err)
		}
		execAll(t, database, "write a reply", []any{`insert into comments (issue_key, reply_to, author, body)
			values ($1, $2, $3::jsonb, 'A reply.')`, key, root, encode(replyAuthor)})
		return root
	}
	session := func(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }
	agents := thread(session("s-alpha"), session("s-beta"))
	people := thread(session("s-alpha"), model.Actor{Kind: "user", ID: "alice"})
	daemon := thread(session(legionDaemonSessionOf(key)), session("s-alpha"))
	answeredDaemon := thread(session(legionDaemonSessionOf(key)), model.Actor{Kind: "user", ID: "alice"})
	execAll(t, database, "write the base's thread of agents' messages",
		[]any{`insert into messages (id, issue_key, author, body, created_at)
		       values ($1, $2, '{"kind":"session","id":"s-alpha"}', 'The base''s root.', now() - interval '2 minutes')`, movedIssueRoot, key},
		[]any{`insert into messages (id, issue_key, author, body, in_reply_to, created_at)
		       values ($1, $2, '{"kind":"session","id":"s-beta"}', 'The base''s reply.', $3, now() - interval '1 minute')`, movedIssueReply, key, movedIssueRoot},
	)
	listed := func(person string) []string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments?order=activity&person="+person, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the threads under person=%s: status=%d body=%s", person, response.Code, response.Body.String())
		}
		ids := []string{}
		for _, row := range decodeBody[struct {
			Threads []struct {
				Comment struct {
					ID string `json:"id"`
				} `json:"comment"`
			} `json:"threads"`
		}](t, response).Threads {
			ids = append(ids, row.Comment.ID)
		}
		slices.Sort(ids)
		return ids
	}
	for _, page := range []struct {
		person string
		want   []string
	}{
		{"none", []string{agents, movedIssueRoot}},
		{"in", []string{people}},
	} {
		slices.Sort(page.want)
		if got := listed(page.person); !slices.Equal(got, page.want) {
			t.Errorf("person=%s lists %v, want %v (the agents' thread %s, the base's %s, the person's %s, the daemon's %s and %s, which a person answered)",
				page.person, got, page.want, agents, movedIssueRoot, people, daemon, answeredDaemon)
		}
	}
}

// A moved post's reference, dispatch://<key>/message/<id>, and its web address,
// <origin>/issues/<key>/messages/<id>, each written before release 1, open the comment with its
// id: the reference reads answer that comment's node and its words, and the post read at a cut
// before release 1's migrations answers it as the message stood then. Production change that
// fails it: the reference reads resolving kind message to the message tables, which release 1 does
// not read, or the post read at a cut reading the moved post's comment from its comment.* events
// alone, of which it has none.
func TestAMovedPostsReferenceAndWebAddressOpenItsComment(t *testing.T) {
	t.Parallel()
	const key, words = "REFS-1", "The moved post's words."
	var cutBefore string
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		execAll(t, database, "write the base's project, issue and message",
			[]any{`insert into projects (key, name, default_assignee) values ('REFS', 'References', 'alice')`},
			[]any{`insert into issues (key, project_key, number, title, created_by, rank)
			       values ('REFS-1', 'REFS', 1, 'A cited message', '{"kind":"user","id":"alice"}', 'U0001')`},
		)
		appendBaseEvent(t, database, "", "REFS", "project.created",
			map[string]any{"key": "REFS", "name": "References", "open_asks": 0, "gated_steps": []string{}})
		var issue model.Issue
		if err := database.Pool.QueryRow(context.Background(), `
			select key, project_key, number, title, status, rank, created_at, updated_at from issues where key = $1`, key,
		).Scan(&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Rank, &issue.CreatedAt, &issue.UpdatedAt); err != nil {
			t.Fatalf("read the base's issue: %v", err)
		}
		alice := model.Actor{Kind: "user", ID: "alice"}
		issue.CreatedBy, issue.Labels, issue.BlockedBy, issue.Advances = &alice, []string{}, []string{}, []model.IssueAdvance{}
		issue.Components = model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}
		issue.ExternalLinks = []model.ExternalLink{}
		appendBaseEvent(t, database, key, "", "issue.created", model.NewIssueEventPayload(issue, model.ReferenceChanges{}))
		message := model.Message{ID: movedIssueRoot, IssueKey: new(key), Author: alice, Body: words, Deliveries: []model.MessageDelivery{}}
		if err := database.Pool.QueryRow(context.Background(), `
			insert into messages (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)
			returning created_at`, movedIssueRoot, key, words).Scan(&message.CreatedAt); err != nil {
			t.Fatalf("write the base's message: %v", err)
		}
		appendBaseEvent(t, database, key, "", "message.created", model.MessageEventPayload{Message: message})
		cut := databaseCut(t, database)
		awaitDatabasePast(t, database, cut.Time())
		cutBefore = cut.String()
	})
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	for _, reference := range []string{
		"dispatch://" + key + "/message/" + movedIssueRoot,
		testServerURL + "/issues/" + key + "/messages/" + movedIssueRoot,
	} {
		t.Run(reference, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?"+url.Values{"to": {reference}}.Encode(), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the reference read: status=%d body=%s", response.Code, response.Body.String())
			}
			if node := decodeBody[struct{ Node model.GraphNode }](t, response).Node; node.Kind != "comment" || node.ID != movedIssueRoot {
				t.Errorf("the reference read answers node %s %s, want the comment %s", node.Kind, node.ID, movedIssueRoot)
			}
			response = dispatchRequest(t, handler, http.MethodGet, "/api/v1/reference-targets?"+url.Values{"ref": {reference}}.Encode(), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the reference targets read: status=%d body=%s", response.Code, response.Body.String())
			}
			targets := decodeBody[displaymodel.ReferenceTargets](t, response).Targets
			if len(targets) != 1 || targets[0].Gone || !strings.Contains(targets[0].Name, "The moved post") {
				t.Errorf("the reference targets read answers %s, want the comment's words", response.Body.String())
			}
		})
	}
	for _, read := range []string{"/api/v1/comments/" + movedIssueRoot, "/api/v1/issues/" + key + "/messages/" + movedIssueRoot} {
		response := dispatchRequest(t, handler, http.MethodGet, withAsOfValue(t, read, cutBefore), nil, "alice")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), words) || !strings.Contains(response.Body.String(), movedIssueRoot) {
			t.Errorf("%s at a cut before the migration: status=%d body=%s, want the post as it stood", read, response.Code, response.Body.String())
		}
	}
}
