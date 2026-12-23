package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	mentionAlice = "alice@example.com"
	mentionBob   = "bob@example.com"
	mentionCarol = "carol@example.com"
	mentionGhost = "never-signed-in@example.com"

	aliceLink = "[@Alice](dispatch://person/alice@example.com)"
	bobLink   = "[@Bob](dispatch://person/bob@example.com)"
	carolLink = "[@Carol](dispatch://person/carol@example.com)"
	ghostLink = "[@Ghost](dispatch://person/never-signed-in@example.com)"
)

type mentionFixture struct {
	handler  http.Handler
	database *store.Store
	issue    string
}

func newMentionFixture(t *testing.T) mentionFixture {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, mentionAlice, mentionBob, mentionCarol)
	issue := createInteractionIssue(t, handler, "TEST", "Mention recipients", "An issue to discuss.")
	return mentionFixture{handler: handler, database: database, issue: issue.Key}
}

func (f mentionFixture) issuePath(collection string) string {
	return "/api/v1/issues/" + f.issue + "/" + collection
}

func (f mentionFixture) request(t *testing.T, login, method, path string, input any, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, f.handler, method, path, input, login)
	if response.Code != status {
		t.Fatalf("%s %s as %s: status = %d, want %d; body = %s", method, path, login, response.Code, status, response.Body.String())
	}
	return response
}

func (f mentionFixture) comment(t *testing.T, login string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.request(t, login, http.MethodPost, f.issuePath("comments"), input, http.StatusCreated)
}

func (f mentionFixture) ask(t *testing.T, question string) *httptest.ResponseRecorder {
	t.Helper()
	return f.request(t, mentionAlice, http.MethodPost, f.issuePath("asks"), map[string]any{
		"question": question, "asked_of": mentionBob,
	}, http.StatusCreated)
}

func (f mentionFixture) answer(t *testing.T, id, answer string) *httptest.ResponseRecorder {
	t.Helper()
	return f.request(t, mentionBob, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
		"text": answer, "expected_edited_at": nil,
	}, http.StatusOK)
}

func requireMentionPeople(t *testing.T, response *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	got := decodeBody[struct {
		People []string `json:"people"`
	}](t, response).People
	if !slices.Equal(got, want) {
		t.Errorf("people = %q, want %q; body = %s", got, want, response.Body.String())
	}
}

func (f mentionFixture) threadRowCount(t *testing.T, login, thread string, want int) {
	t.Helper()
	var got int
	err := f.database.Pool.QueryRow(t.Context(), `
		select count(*) from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&got)
	if err != nil {
		t.Fatalf("count %s's stored rows for %s: %v", login, thread, err)
	}
	if got != want {
		t.Errorf("%s has %d stored rows for thread %s, want %d", login, got, thread, want)
	}
}

func (f mentionFixture) requireIssueWrites(t *testing.T, wantComments, wantThreads int) {
	t.Helper()
	var comments, threads int
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from comments where issue_key = $1),
		       (select count(*) from user_threads where issue_key = $1)
	`, f.issue).Scan(&comments, &threads); err != nil {
		t.Fatalf("read persisted comments and thread rows: %v", err)
	}
	if comments != wantComments || threads != wantThreads {
		t.Errorf("the issue has %d comments and %d thread rows, want %d and %d", comments, threads, wantComments, wantThreads)
	}
}

func (f mentionFixture) v2Threads(t *testing.T, login, state string) []displaymodel.MyReplyRow {
	t.Helper()
	response := f.request(t, login, http.MethodGet, "/api/v2/me/threads?state="+state, nil, http.StatusOK)
	return decodeBody[struct {
		Items []displaymodel.MyReplyRow `json:"items"`
	}](t, response).Items
}

func (f mentionFixture) inbox(t *testing.T, login, state string) inbox.Page {
	t.Helper()
	actor := model.BrowserActor(login)
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		t.Fatalf("bind %s's browser credential: %v", login, err)
	}
	page, err := inbox.Read(t.Context(), f.database.Pool, inbox.Request{
		Reader: login, Who: actor, Credential: credential, State: state,
		WaitingOn: inbox.WaitingOnMe, RewriteBound: askRewriteBound(),
	})
	if err != nil {
		t.Fatalf("inbox.Read for %s, state=%s: %v", login, state, err)
	}
	return page
}

func mentionInboxThread(t *testing.T, page inbox.Page, thread string) displaymodel.MyReplyRow {
	t.Helper()
	if len(page.Threads) != 1 || page.Threads[0].ThreadID != thread {
		t.Fatalf("inbox.Read threads = %+v, want only %s", page.Threads, thread)
	}
	stored := page.Threads[0]
	row, answered, err := scanMyReplyRow(stored.Row, testOrigins)
	if err != nil {
		t.Fatalf("read inbox.Read's row for %s: %v", thread, err)
	}
	if answered != stored.Answer.Held() {
		t.Fatalf("inbox.Read for %s: answer flag = %v, answer record held = %v", thread, answered, stored.Answer.Held())
	}
	if answered {
		ask, err := scanMyReplyAnswer(stored.Answer)
		if err != nil {
			t.Fatalf("read inbox.Read's answer for %s: %v", thread, err)
		}
		answerReply(&row.Reply, ask, testOrigins)
	}
	return row
}

func requireMentionNewest(t *testing.T, surface string, row displaymodel.MyReplyRow, thread, kind, line, author string, at time.Time, unreadCount int) {
	t.Helper()
	if row.ThreadID != thread || row.Unread != (unreadCount > 0) || row.UnreadCount != unreadCount {
		t.Errorf("%s: thread=%s unread=%v unread_count=%d, want %s/%v/%d", surface,
			row.ThreadID, row.Unread, row.UnreadCount, thread, unreadCount > 0, unreadCount)
	}
	if row.Reply.FirstLine != line || row.Reply.Author.Kind != "user" || row.Reply.Author.ID != author ||
		row.Reply.Kind != kind || !row.Reply.CreatedAt.Equal(at) {
		t.Errorf("%s: newest write = %+v, want kind=%s text=%q author=%s at %s", surface, row.Reply, kind, line, author, at)
	}
}

func TestAMentionedNonparticipantGetsAnUnreadRow(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	root := decodeBody[model.Comment](t, f.comment(t, mentionAlice, map[string]any{"body": "The rollout started."}))
	prior := decodeBody[model.Comment](t, f.comment(t, mentionCarol, map[string]any{
		"body": "The first checks passed.", "reply_to": root.ID,
	}))
	f.threadRowCount(t, mentionBob, root.ID, 0)
	if page := f.inbox(t, mentionBob, inbox.StateUnread); len(page.Threads) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Fatalf("before the mention, Bob has %d thread rows and %d unread, want neither", len(page.Threads), page.Counts.ThreadsUnread)
	}

	body := "Can " + bobLink + " check the rollout?"
	response := f.comment(t, mentionAlice, map[string]any{"body": body, "reply_to": root.ID})
	written := decodeBody[model.Comment](t, response)
	requireMentionPeople(t, response, mentionBob)
	page := f.inbox(t, mentionBob, inbox.StateUnread)
	if page.Counts.ThreadsUnread != 1 {
		t.Errorf("Bob's Inbox unread thread count = %d, want 1", page.Counts.ThreadsUnread)
	}
	row := mentionInboxThread(t, page, root.ID)
	requireMentionNewest(t, "inbox.Read", row, root.ID, "reply", body, mentionAlice, written.CreatedAt, 1)
	if row.Kind != "comment" || row.Reply.ID != written.ID || row.ReadThrough == nil ||
		!row.ReadThrough.Equal(written.CreatedAt.Add(-time.Microsecond)) || row.ReadThrough.Before(prior.CreatedAt) {
		t.Errorf("Inbox row = %+v, want comment %s, read through the older reply but not the mention", row, written.ID)
	}

	listed := getMyReplies(t, f.handler, mentionBob, "?state=unread")
	drawn := replyRow(t, listed, root.ID)
	requireMentionNewest(t, "v1 unread", drawn, root.ID, "reply", body, mentionAlice, written.CreatedAt, 1)
	if drawn.Version == nil {
		t.Fatal("v1 unread row has no dismissal version")
	}
	dismiss := func(version int64, want int) {
		t.Helper()
		id := "reply:" + root.ID
		response := f.request(t, mentionBob, http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{
			"threads": []string{id}, "seen_replies": map[string]any{id: map[string]int64{"version": version}},
		}, http.StatusOK)
		if got := dismissedBy(t, response); got != want {
			t.Fatalf("dismiss at version %d changed %d rows, want %d", version, got, want)
		}
	}

	// An ordinary later reply reaches Bob too. A dismissal from the old page must not bury it.
	const laterBody = "The rollout is now complete."
	later := decodeBody[model.Comment](t, f.comment(t, mentionCarol, map[string]any{
		"body": laterBody, "reply_to": root.ID,
	}))
	dismiss(*drawn.Version, 0)
	fresh := replyRow(t, getMyReplies(t, f.handler, mentionBob, "?state=unread"), root.ID)
	requireMentionNewest(t, "v1 after the later reply", fresh, root.ID, "reply", laterBody, mentionCarol, later.CreatedAt, 2)
	if fresh.Version == nil || *fresh.Version != *drawn.Version+1 {
		t.Fatalf("the later reply did not advance the drawn version once: old=%+v new=%+v", drawn, fresh)
	}
	dismiss(*fresh.Version, 1)
	if got := getMyReplies(t, f.handler, mentionBob, "?state=inbox").Rows; len(got) != 0 {
		t.Errorf("v1 inbox after dismissal = %+v, want no rows", got)
	}
	dismissed := replyRow(t, getMyReplies(t, f.handler, mentionBob, "?state=dismissed"), root.ID)
	if dismissed.DismissedAt == nil {
		t.Error("v1 dismissed row has no dismissal mark")
	}
	if got := restoreRows(t, f.handler, mentionBob, "reply:"+root.ID); got != 1 {
		t.Fatalf("restore changed %d rows, want 1", got)
	}
	if response := markThreadRead(t, f.handler, mentionBob, root.ID, fresh.Reply.CreatedAt); response.Code != http.StatusNoContent {
		t.Fatalf("mark read: status = %d, body = %s", response.Code, response.Body.String())
	}
	page = f.inbox(t, mentionBob, inbox.StateUnread)
	if len(page.Threads) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Errorf("after marking read, Bob has %d unread thread rows and count %d, want neither", len(page.Threads), page.Counts.ThreadsUnread)
	}
	read := replyRow(t, getMyReplies(t, f.handler, mentionBob, "?state=inbox"), root.ID)
	requireMentionNewest(t, "v1 inbox after mark read", read, root.ID, "reply", laterBody, mentionCarol, later.CreatedAt, 0)
}

func TestAMentionOfAParticipantChangesNothingMore(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	root := decodeBody[model.Comment](t, f.comment(t, mentionBob, map[string]any{"body": "The job started."}))
	f.comment(t, mentionAlice, map[string]any{"body": "It is running.", "reply_to": root.ID})
	before := replyRow(t, getMyReplies(t, f.handler, mentionBob, "?state=unread"), root.ID)
	if before.Version == nil || before.ReadThrough == nil || before.UnreadCount != 1 {
		t.Fatalf("Bob's existing row before mention = %+v, want a versioned row with one unread reply", before)
	}

	body := "Thanks, " + bobLink + "."
	written := decodeBody[model.Comment](t, f.comment(t, mentionAlice, map[string]any{"body": body, "reply_to": root.ID}))
	after := replyRow(t, getMyReplies(t, f.handler, mentionBob, "?state=unread"), root.ID)
	if after.Version == nil || *after.Version != *before.Version+1 || after.ReadThrough == nil || !after.ReadThrough.Equal(*before.ReadThrough) {
		t.Errorf("Bob's mention changed more than an ordinary reply: before=%+v after=%+v", before, after)
	}
	requireMentionNewest(t, "v1 participant row", after, root.ID, "reply", body, mentionAlice, written.CreatedAt, 2)
	f.threadRowCount(t, mentionBob, root.ID, 1)
}

func TestAMentionDoesNotReachTheWriter(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	response := f.comment(t, mentionAlice, map[string]any{"body": "Note to " + aliceLink + "."})
	written := decodeBody[model.Comment](t, response)
	requireMentionPeople(t, response)
	f.threadRowCount(t, mentionAlice, written.ID, 1)
	mark, unread := threadMark(t, f.database, mentionAlice, written.ID)
	if unread || !mark.Equal(written.CreatedAt) {
		t.Errorf("the ordinary writer row has read_through=%s unread=%v, want %s and false", mark, unread, written.CreatedAt)
	}
}

func TestAMentionNamedTwiceIsOneRow(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"two body links", map[string]any{"body": bobLink + " can ask " + bobLink + " about the build."}},
		{"explicit target and body link", map[string]any{"body": "For " + bobLink, "mentions": []map[string]string{{"target": "person:" + mentionBob}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := f.comment(t, mentionAlice, tc.body)
			written := decodeBody[model.Comment](t, response)
			requireMentionPeople(t, response, mentionBob)
			f.threadRowCount(t, mentionBob, written.ID, 1)
			row := replyRow(t, getMyReplies(t, f.handler, mentionBob, "?state=unread"), written.ID)
			if row.Reply.ID != written.ID || row.UnreadCount != 1 {
				t.Errorf("Bob's row = %+v, want the one write %s unread", row, written.ID)
			}
		})
	}
}

func TestACitationReachesNobody(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	response := f.comment(t, mentionAlice, map[string]any{
		"body": "See [Bob](dispatch://person/bob@example.com) in the authors list.",
	})
	requireMentionPeople(t, response)
	f.threadRowCount(t, mentionBob, decodeBody[model.Comment](t, response).ID, 0)

	t.Run("image alt does not deliver but a nearby picker link does", func(t *testing.T) {
		response := f.comment(t, mentionAlice, map[string]any{
			"body": "![caption " + bobLink + "](image.png) Ask " + carolLink + ".",
		})
		written := decodeBody[model.Comment](t, response)
		requireMentionPeople(t, response, mentionCarol)
		f.threadRowCount(t, mentionBob, written.ID, 0)
		f.threadRowCount(t, mentionCarol, written.ID, 1)
	})

	t.Run("reference image alt does not deliver but a nearby picker link does", func(t *testing.T) {
		body := "![" + bobLink + "][logo] Ask " + carolLink + ".\n\n[logo]: /logo.png"
		display := pmdoc.ReadForDisplay(body, pmdoc.DisplayBody)
		if len(display.Children) == 0 || len(display.Children[0].Children) == 0 || display.Children[0].Children[0].Type != "image" {
			t.Fatal("the comment display must draw the reference image")
		}
		response := f.comment(t, mentionAlice, map[string]any{"body": body})
		written := decodeBody[model.Comment](t, response)
		requireMentionPeople(t, response, mentionCarol)
		f.threadRowCount(t, mentionBob, written.ID, 0)
		f.threadRowCount(t, mentionCarol, written.ID, 1)
	})
}

func TestAReferenceImageOnlySuppressesMentionsWhenDrawnAsAnImage(t *testing.T) {
	t.Parallel()
	image := "![" + bobLink + "][logo]"
	const definition = "[logo]: /logo.png"
	for _, row := range []struct {
		name, body string
		deliver    bool
	}{
		{"image drawn", image + "\n\n" + definition, false},
		{"definition in front matter", "---\n" + definition + "\n---\n" + image, true},
		{"quote after unclosed front matter", "---\n> " + definition + "\n\n" + image, true},
		{"leading zero cannot interrupt paragraph", "x\n01. " + definition + "\n\n" + image, true},
		{"image after front matter", "---\nheading: T\n---\n" + image + "\n\n" + definition, false},
		{"case-folded image after byte order mark and CRLF", "\uFEFFIntro\r\n\r\n" + image + "\r\n\r\n[LOGO]: /logo.png", false},
		{"image without a definition", image, true},
		{"definition only in a code block", image + "\n\n```\n" + definition + "\n```", true},
		{"reference link rather than image", "[" + bobLink + "][logo]\n\n" + definition, true},
		{"definition outside the fallback block", image + "\n\n" + definition + "\n\n| a |\n| - |\n| b | c |", true},
		{"footnote definition", "![" + bobLink + "][^n]\n\n[^n]: note", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			shown := false
			pmdoc.Walk(pmdoc.ReadForDisplay(row.body, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
				for _, mark := range node.Marks {
					if attrs, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && attrs.Href.Value() == "dispatch://person/"+mentionBob {
						shown = true
					}
				}
				return true
			})
			if shown != row.deliver {
				t.Fatalf("display drew Bob's link: %v, want %v", shown, row.deliver)
			}
			want := []string(nil)
			if row.deliver {
				want = []string{mentionBob}
			}
			if got := bodyPersonMentions(row.body, testOrigins); !slices.Equal(got, want) {
				t.Errorf("mention recipients = %q, want %q", got, want)
			}
			refs := pmdoc.ReadBodyReferences(row.body, testOrigins)
			wantRef := text.Located{
				Ref:           text.Ref{Kind: "person", ID: mentionBob},
				Offset:        strings.Index(row.body, "dispatch://person/"+mentionBob),
				PersonMention: row.deliver,
			}
			if len(refs) != 1 || refs[0] != wantRef {
				t.Errorf("body references = %+v, want %+v", refs, wantRef)
			}
		})
	}
}

func TestAMentionInCodeReachesNobody(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	for _, tc := range []struct{ name, body string }{
		{"inline", "Type `" + bobLink + "` to show the link source."},
		{"fenced", "An example link:\n\n```markdown\n" + bobLink + "\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := f.comment(t, mentionAlice, map[string]any{"body": tc.body})
			requireMentionPeople(t, response)
			f.threadRowCount(t, mentionBob, decodeBody[model.Comment](t, response).ID, 0)
		})
	}
}

func TestAMentionDoesNotReachAPersonWhoCannotReadTheProject(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	// One signed-in member is listed on the private project; the other is not.
	seedExec(t, f.database, "make TEST private", `update projects set visibility = 'private', owner = $1 where key = 'TEST'`, mentionAlice)
	seedExec(t, f.database, "list Carol on TEST", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('TEST', 'person', $1, '{"kind":"user","id":"alice@example.com"}')
	`, mentionCarol)
	for _, tc := range []struct {
		login string
		sees  bool
	}{{mentionBob, false}, {mentionCarol, true}} {
		viewer, err := access.Resolve(t.Context(), f.database.Pool, model.BrowserActor(tc.login))
		if err != nil {
			t.Fatalf("resolve %s: %v", tc.login, err)
		}
		if got := slices.Contains(viewer.Sees, "TEST"); got != tc.sees {
			t.Fatalf("fixture: %s sees TEST = %v, want %v (viewer %+v)", tc.login, got, tc.sees, viewer)
		}
	}

	response := f.comment(t, mentionAlice, map[string]any{"body": "For " + bobLink + " and " + carolLink + "."})
	written := decodeBody[model.Comment](t, response)
	requireMentionPeople(t, response, mentionCarol)
	// A filtered read cannot expose an enrollment that should never have been stored.
	f.threadRowCount(t, mentionBob, written.ID, 0)
	f.threadRowCount(t, mentionCarol, written.ID, 1)
	if page := f.inbox(t, mentionBob, inbox.StateUnread); len(page.Threads) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Errorf("Bob's private-project Inbox read returned %d threads with %d unread, want neither", len(page.Threads), page.Counts.ThreadsUnread)
	}
}

func TestAnExplicitUnknownPersonIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("enrollment failure rolls back the comment", func(t *testing.T) {
		f := newMentionFixture(t)
		// Let the writer's own row through and refuse only the mentioned person's enrollment.
		seedExec(t, f.database, "refuse Bob's thread inserts", `
			alter table user_threads add constraint mention_test_refusal check (login <> 'bob@example.com')
		`)
		input := map[string]any{"body": "Please review, " + bobLink + "."}
		f.request(t, mentionAlice, http.MethodPost, f.issuePath("comments"), input, http.StatusInternalServerError)
		f.requireIssueWrites(t, 0, 0)

		seedExec(t, f.database, "allow Bob's thread inserts", `alter table user_threads drop constraint mention_test_refusal`)
		accepted := f.comment(t, mentionAlice, input)
		requireMentionPeople(t, accepted, mentionBob)
		f.requireIssueWrites(t, 1, 2)
	})
	f := newMentionFixture(t)
	response := f.request(t, mentionAlice, http.MethodPost, f.issuePath("comments"), map[string]any{
		"body": "For " + bobLink + ".", "mentions": []map[string]string{{"target": "person:" + mentionGhost}},
	}, http.StatusBadRequest)
	if got := decodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code; got != "MENTION_INPUT" {
		t.Errorf("unknown explicit person: code = %q, want MENTION_INPUT; body = %s", got, response.Body.String())
	}
	f.requireIssueWrites(t, 0, 0)

	// The same explicit target form, for a known person and with no body mention, must work.
	accepted := f.comment(t, mentionAlice, map[string]any{
		"body": "The logs are ready.", "mentions": []map[string]string{{"target": "person:" + mentionBob}},
	})
	requireMentionPeople(t, accepted, mentionBob)
	f.threadRowCount(t, mentionBob, decodeBody[model.Comment](t, accepted).ID, 1)
}

func TestABodyMentionOfAnUnknownLoginReachesNobody(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	response := f.comment(t, mentionAlice, map[string]any{"body": "For " + ghostLink + "."})
	requireMentionPeople(t, response)
	f.threadRowCount(t, mentionGhost, decodeBody[model.Comment](t, response).ID, 0)
}

func TestAMentionInAnAnswerReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	ask := decodeBody[model.Ask](t, f.ask(t, "Where are the logs?"))
	f.threadRowCount(t, mentionCarol, ask.ID, 0)

	body := "The logs are ready for " + carolLink + "."
	response := f.answer(t, ask.ID, body)
	answered := decodeBody[model.Ask](t, response)
	requireMentionPeople(t, response, mentionCarol)
	if answered.Answer == nil {
		t.Fatal("answer response has no answer")
	}
	row := mentionInboxThread(t, f.inbox(t, mentionCarol, inbox.StateUnread), ask.ID)
	requireMentionNewest(t, "inbox.Read after mention in answer", row, ask.ID, "answer", body, mentionBob, answered.Answer.At, 1)
}

func TestAMentionInAnIssueMessageReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	root := createIssueMessage(t, f.handler, f.issue, map[string]any{"body": "Is the build green?"}, mentionAlice)
	parent := createIssueMessage(t, f.handler, f.issue, map[string]any{
		"body": "Yes, the build is green.", "in_reply_to": root.ID,
	}, mentionBob)
	if parent.InReplyTo == nil || *parent.InReplyTo != root.ID {
		t.Fatalf("message reply parent = %v, want the root %s", parent.InReplyTo, root.ID)
	}
	f.threadRowCount(t, mentionCarol, root.ID, 0)
	body := "Can " + carolLink + " deploy it?"
	response := f.request(t, mentionAlice, http.MethodPost, f.issuePath("messages"), map[string]any{
		"body": body, "in_reply_to": parent.ID,
	}, http.StatusCreated)
	written := decodeBody[model.Message](t, response)
	requireMentionPeople(t, response, mentionCarol)
	if written.InReplyTo == nil || *written.InReplyTo != parent.ID {
		t.Fatalf("mention message parent = %v, want the intermediate reply %s", written.InReplyTo, parent.ID)
	}
	row := mentionInboxThread(t, f.inbox(t, mentionCarol, inbox.StateUnread), root.ID)
	requireMentionNewest(t, "inbox.Read for the message root", row, root.ID, "reply", body, mentionAlice, written.CreatedAt, 1)
	if row.Kind != "comment" || row.Reply.ID != written.ID || row.ReadThrough == nil || row.ReadThrough.Before(parent.CreatedAt) {
		t.Errorf("message thread = %+v, want the root's comment thread with only the newest reply unread", row)
	}
	f.threadRowCount(t, mentionCarol, parent.ID, 0)
	f.threadRowCount(t, mentionCarol, written.ID, 0)
}

func TestAMentionInAnAskQuestionReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	question := "Can " + carolLink + " review the rollout plan?"
	response := f.ask(t, question)
	ask := decodeBody[model.Ask](t, response)
	requireMentionPeople(t, response, mentionCarol)
	check := func(line, author, kind string, at time.Time, count int) {
		t.Helper()
		v1 := replyRow(t, getMyReplies(t, f.handler, mentionCarol, "?state=unread"), ask.ID)
		requireMentionNewest(t, "v1 unread", v1, ask.ID, kind, line, author, at, count)
		v2 := f.v2Threads(t, mentionCarol, "unread")
		if len(v2) != 1 {
			t.Fatalf("v2 unread returned %d rows, want 1: %+v", len(v2), v2)
		}
		requireMentionNewest(t, "v2 unread", v2[0], ask.ID, kind, line, author, at, count)
		page := f.inbox(t, mentionCarol, inbox.StateUnread)
		if len(page.Asks) != 0 || page.Counts.AsksWaiting != 0 || page.Counts.ThreadsUnread != 1 {
			t.Errorf("Carol's Inbox has %d asks and counts %+v, want just the unread thread (the ask waits on Bob)", len(page.Asks), page.Counts)
		}
		row := mentionInboxThread(t, page, ask.ID)
		requireMentionNewest(t, "inbox.Read", row, ask.ID, kind, line, author, at, count)
	}
	check(question, mentionAlice, "reply", ask.CreatedAt, 1)

	const answer = "Yes; the plan is ready to review."
	answered := decodeBody[model.Ask](t, f.answer(t, ask.ID, answer))
	if answered.Answer == nil {
		t.Fatal("answer response has no answer")
	}
	check(answer, mentionBob, "answer", answered.Answer.At, 2)

	if response := markThreadRead(t, f.handler, mentionCarol, ask.ID, ask.CreatedAt); response.Code != http.StatusNoContent {
		t.Fatalf("mark just the question read: status = %d, body = %s", response.Code, response.Body.String())
	}
	check(answer, mentionBob, "answer", answered.Answer.At, 1)
}

func TestTheQuestionCountsOnlyBeforeItWasRead(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	ask := decodeBody[model.Ask](t, f.ask(t, "Is the rollout ready?"))
	const reply = "All checks passed."
	replied := decodeBody[model.Comment](t, f.comment(t, mentionCarol, map[string]any{"body": reply, "ask_id": ask.ID}))
	asker := replyRow(t, getMyReplies(t, f.handler, mentionAlice, "?state=unread"), ask.ID)
	requireMentionNewest(t, "asker after the reply", asker, ask.ID, "reply", reply, mentionCarol, replied.CreatedAt, 1)
	const answer = "Yes, start the rollout."
	answered := decodeBody[model.Ask](t, f.answer(t, ask.ID, answer))
	if answered.Answer == nil {
		t.Fatal("answer response has no answer")
	}

	// The asker is unread on the reply and answer, and the replier on the answer alone.
	// Neither reader has an unread question: the asker wrote it; the replier wrote after it.
	for _, tc := range []struct {
		login string
		count int
		mark  time.Time
	}{{mentionAlice, 2, ask.CreatedAt}, {mentionCarol, 1, replied.CreatedAt}} {
		v1 := replyRow(t, getMyReplies(t, f.handler, tc.login, "?state=unread"), ask.ID)
		direct := mentionInboxThread(t, f.inbox(t, tc.login, inbox.StateUnread), ask.ID)
		for _, row := range []displaymodel.MyReplyRow{v1, direct} {
			requireMentionNewest(t, tc.login, row, ask.ID, "answer", answer, mentionBob, answered.Answer.At, tc.count)
			if row.ReadThrough == nil || !row.ReadThrough.Equal(tc.mark) {
				t.Errorf("%s's read mark = %v, want %s", tc.login, row.ReadThrough, tc.mark)
			}
		}
	}
}

func TestAMentionInV2WritesReachesThePerson(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	issue := "/api/v2/issues/" + f.issue
	commentResponse := f.request(t, mentionAlice, http.MethodPost, issue+"/comments",
		map[string]any{"body": "For " + carolLink}, http.StatusCreated)
	requireMentionPeople(t, commentResponse, mentionCarol)
	comment := decodeBody[model.Comment](t, commentResponse)
	f.threadRowCount(t, mentionCarol, comment.ID, 1)

	messageResponse := f.request(t, mentionAlice, http.MethodPost, issue+"/messages",
		map[string]any{"body": "For " + carolLink}, http.StatusCreated)
	requireMentionPeople(t, messageResponse, mentionCarol)
	message := decodeBody[model.Message](t, messageResponse)
	f.threadRowCount(t, mentionCarol, message.ID, 1)

	askResponse := f.request(t, mentionAlice, http.MethodPost, issue+"/asks",
		map[string]any{"question": "Can " + carolLink + " check the rollout?", "asked_of": mentionBob}, http.StatusCreated)
	requireMentionPeople(t, askResponse, mentionCarol)
	ask := decodeBody[model.Ask](t, askResponse)
	f.threadRowCount(t, mentionCarol, ask.ID, 1)

	answerResponse := f.request(t, mentionBob, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
		map[string]any{"state": "answered", "text": "The logs are ready for " + carolLink, "expected_edited_at": nil}, http.StatusOK)
	requireMentionPeople(t, answerResponse, mentionCarol)
	f.threadRowCount(t, mentionCarol, ask.ID, 1)
}

func TestARevokedPersonCannotReadTheirMentionedThread(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, mentionAlice, mentionBob, mentionCarol)
	issue := createInteractionIssue(t, handler, "TEST", "Private mention", "A rollout to discuss.")
	f := mentionFixture{handler: handler, database: database, issue: issue.Key}
	by := model.Actor{Kind: "user", ID: mentionAlice}
	accessWrite(t, database, "make the project private and name two readers", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "TEST", mentionAlice, by); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "TEST", "private", by); err != nil {
			return err
		}
		for _, login := range []string{mentionBob, mentionCarol} {
			if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, login, by); err != nil {
				return err
			}
		}
		return nil
	})
	response := f.comment(t, mentionAlice, map[string]any{"body": "Private rollout for " + bobLink + " and " + carolLink})
	requireMentionPeople(t, response, mentionBob, mentionCarol)
	comment := decodeBody[model.Comment](t, response)
	check := func(login string, want int) {
		t.Helper()
		v1 := getMyReplies(t, handler, login, "?state=unread&limit=1")
		v2 := f.v2Threads(t, login, "unread")
		page := f.inbox(t, login, inbox.StateUnread)
		wire := decodeBody[meInbox](t, f.request(t, login, http.MethodGet, "/api/v2/me/inbox?state=unread", nil, http.StatusOK))
		counts := decodeBody[meInbox](t, f.request(t, login, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, http.StatusOK))
		for _, view := range []struct {
			name string
			size int
		}{
			{"v1 rows", len(v1.Rows)}, {"v1 total", v1.Total}, {"v2 rows", len(v2)},
			{"Inbox rows", len(page.Threads)}, {"Inbox count", page.Counts.ThreadsUnread},
			{"v2 Inbox rows", len(wire.Items)}, {"v2 Inbox count", wire.Counts.ThreadsUnread},
			{"v2 counts-only unread", counts.Counts.ThreadsUnread},
		} {
			if view.size != want {
				t.Errorf("%s: %s = %d, want %d", login, view.name, view.size, want)
			}
		}
		if want == 1 {
			replyRow(t, v1, comment.ID)
			mentionInboxThread(t, page, comment.ID)
			if len(v2) == 1 && v2[0].ThreadID != comment.ID {
				t.Errorf("v2 returned %s, want %s", v2[0].ThreadID, comment.ID)
			}
			if len(wire.Items) == 1 && (wire.Items[0].Thread == nil || wire.Items[0].Thread.ThreadID != comment.ID) {
				t.Errorf("v2 Inbox returned %+v, want thread %s", wire.Items[0], comment.ID)
			}
		}
	}
	retired := decodeBody[model.Comment](t, f.comment(t, mentionAlice, map[string]any{
		"body": "Handled by " + bobLink + " and " + carolLink,
	}))
	positions := make(map[string]string, 2)
	for _, login := range []string{mentionBob, mentionCarol} {
		if got := dismissRows(t, handler, database, login, "reply:"+retired.ID); got != 1 {
			t.Fatalf("%s dismissed %d threads, want the new mention", login, got)
		}
		row := replyRow(t, getMyReplies(t, handler, login, "?state=dismissed"), retired.ID)
		if row.DismissedAt == nil {
			t.Fatalf("%s's dismissed thread has no position", login)
		}
		positions[login] = "/api/v2/me/threads?state=dismissed&after=" +
			url.QueryEscape(row.DismissedAt.Format(time.RFC3339Nano)+","+retired.ID)
		f.request(t, login, http.MethodGet, positions[login], nil, http.StatusOK)
	}
	document := "/api/v1/artifacts/" + issue.PrimaryArtifactID
	f.request(t, mentionBob, http.MethodGet, document, nil, http.StatusOK)
	check(mentionBob, 1)
	accessWrite(t, database, "remove Bob from the access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, mentionBob, by)
		return err
	})
	f.threadRowCount(t, mentionBob, comment.ID, 1)
	f.request(t, mentionBob, http.MethodGet, document, nil, http.StatusNotFound)
	f.request(t, mentionCarol, http.MethodGet, document, nil, http.StatusOK)
	check(mentionBob, 0)
	check(mentionCarol, 1)
	f.request(t, mentionBob, http.MethodGet, positions[mentionBob], nil, http.StatusBadRequest)
	f.request(t, mentionCarol, http.MethodGet, positions[mentionCarol], nil, http.StatusOK)
}

func TestASessionCanMentionItsPerson(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "session-that-mentions-its-person"
	credential := liveNamedToken(caller.jkt)
	credential.Person = mentionAlice
	rig.broker.Says(token, credential)
	seedPeople(t, rig.database, mentionAlice)
	seedProject(t, rig, brokerTestProject, "Broker")
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": brokerTestProject, "title": "Owner mention", "spec": "A rollout to discuss."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[model.Issue](t, created)
	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token,
		map[string]any{"body": "Ready for " + aliceLink}))
	if response.Code != http.StatusCreated {
		t.Fatalf("session comment returned %d: %s", response.Code, response.Body.String())
	}
	comment := decodeBody[model.Comment](t, response)
	if comment.Author.Kind != "session" || comment.Author.Owner == nil || *comment.Author.Owner != mentionAlice {
		t.Fatalf("writer = %+v, want the session with a distinct person owner", comment.Author)
	}
	requireMentionPeople(t, response, mentionAlice)
	replyRow(t, getMyReplies(t, rig.handler, mentionAlice, "?state=unread"), comment.ID)
}

func TestAPickerCanMentionAPersonWithAnApostropheInTheirLogin(t *testing.T) {
	t.Parallel()
	f := newMentionFixture(t)
	const login = "o'connor@example.com"
	const body = "Ready for [@O'Connor](dispatch://person/o'connor@example.com)."
	seedPeople(t, f.database, login)
	response := f.comment(t, mentionAlice, map[string]any{"body": body})
	requireMentionPeople(t, response, login)
	comment := decodeBody[model.Comment](t, response)
	page := f.inbox(t, login, inbox.StateUnread)
	row := mentionInboxThread(t, page, comment.ID)
	requireMentionNewest(t, "Inbox", row, comment.ID, "reply", body, mentionAlice, comment.CreatedAt, 1)
}
