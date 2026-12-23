package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// inboxCountsCase is shared with the browser's count-rule tests in
// packages/dispatch/web/src/features/inbox/inbox-counts.test.ts. Only the browser evaluates the
// credential-request and unread-thread fields when checking the combined sidebar count.
type inboxCountsCase struct {
	Name         string                `json:"name"`
	Viewer       string                `json:"viewer"`
	Now          time.Time             `json:"now"`
	Project      string                `json:"project"`
	Asks         []inboxCountsTableAsk `json:"asks"`
	WaitingCount int                   `json:"waiting_count"`
	Sessions     []sessionAskCount     `json:"sessions"`
}

type inboxCountsTableAsk struct {
	inboxCountRow
	Document *inboxDocument `json:"document"`
}

// project is the ask's project, as the project clause of inboxListedAsks reads it: its issue's,
// else its document's. A project key holds no hyphen, so an issue's project is the part of its key
// before the first one, the rule the web application reads a key's project by (issueProject,
// packages/dispatch/web/src/lib/issue-key.ts).
func (ask inboxCountsTableAsk) project() string {
	if ask.IssueKey != nil {
		project, _, _ := strings.Cut(*ask.IssueKey, "-")
		return project
	}
	if ask.Document != nil {
		return ask.Document.Project
	}
	return ""
}

// TestTheInboxCountRulesMatchTheSharedTable checks both count rules against the cases the browser
// also reads, including project filtering and the order of each session's issue keys.
func TestTheInboxCountRulesMatchTheSharedTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/inbox-counts.json")
	if err != nil {
		t.Fatalf("read the table: %v", err)
	}
	var cases []inboxCountsCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("UNKNOWN: the shared table of inbox counts holds no case")
	}
	for _, row := range cases {
		var asks []inboxCountRow
		for _, ask := range row.Asks {
			if row.Project == "" || ask.project() == row.Project {
				asks = append(asks, ask.inboxCountRow)
			}
		}
		if got := asksWaitingOn(asks, row.Viewer, row.Now); got != row.WaitingCount {
			t.Errorf("%s: asksWaitingOn = %d, want %d", row.Name, got, row.WaitingCount)
		}
		got, err := json.Marshal(sessionAskCounts(asks, row.Viewer, row.Now))
		if err != nil {
			t.Fatalf("%s: encode the sessions: %v", row.Name, err)
		}
		want, err := json.Marshal(row.Sessions)
		if err != nil {
			t.Fatalf("%s: encode the table's sessions: %v", row.Name, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: sessionAskCounts = %s, want %s", row.Name, got, want)
		}
	}
}

// The two projects of TestTheCountReadsAgreeWithTheInbox. alice creates both, so each defaults to
// her; countsPrivateProject turns private, owned by alice, once its asks are seeded.
const (
	countsPublicProject  = "TALLY"
	countsPrivateProject = "HUSH"
)

func makeInboxFixtureProjectPrivate(t *testing.T, database *store.Store, deps Deps) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make "+countsPrivateProject+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, countsPrivateProject, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, countsPrivateProject, model.ProjectPrivate, by)
		return err
	})
}

// TestTheCountReadsAgreeWithTheInbox checks that count reads agree with the Inbox for two people
// across public and private projects.
//
// Project access is set directly because no route writes a project's owner or visibility.
// Alice owns the private project; Bob is neither its owner nor a member.
//
// For alice and for bob: the waiting count answers {count} alone, asksWaitingOn over their Inbox's
// rows; each project's count answers the status their read of that project's issues (GET
// /api/v2/projects/{key}/issues) answers, and where that is 200, asksWaitingOn over their Inbox's
// rows of that project; the per-session read answers sessionAskCounts over their Inbox's rows; and
// the unread count of GET /api/v1/me/replies at limit 1, the read the Inbox number adds, is the
// total its whole read answers. The answered ask, the closed issue's ask and the dismissed thread
// are in no answer: no Inbox row, no session entry or issue key, and no thread of the replies.
func TestTheCountReadsAgreeWithTheInbox(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, countsPublicProject, countsPrivateProject)
	// bob files his own issue first, which signs him in, so an ask can be handed to him.
	bobsIssue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Bob's key rotation", "assignee": "bob"}, "bob")).Key
	nobodysIssue := requireCreatedIssue(t, agentRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "The vault's audit", "actor": sessionActor()}, "agent-token")).Key
	alicesIssue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPublicProject, "title": "Alice's release"}, "alice")).Key
	closingIssue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPublicProject, "title": "Alice's finished release"}, "alice")).Key
	const (
		asker         = "session-counts-asker"
		closedAsker   = "session-counts-closed"
		documentAsker = "session-counts-document"
		answeredAsker = "session-counts-answered"
		privateAsker  = "session-counts-private"
	)
	send := func(name, method, target string, body any, login string, want int) {
		t.Helper()
		if response := dispatchRequest(t, handler, method, target, body, login); response.Code != want {
			t.Fatalf("%s: status=%d body=%s, want %d", name, response.Code, response.Body.String(), want)
		}
	}

	openAskAs(t, handler, alicesIssue, asker, "Which way first?")
	handed := openAskAs(t, handler, alicesIssue, asker, "Who signs it off?")
	send("hand an ask to bob", http.MethodPut, "/api/v1/asks/"+handed+"/asked-of", map[string]any{"asked_of": "bob"}, "alice", http.StatusOK)
	agentTurn := openAskAs(t, handler, alicesIssue, asker, "Shall I go on?")
	if reply := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+alicesIssue+"/comments", map[string]any{
		"body": "Still working on it.", "ask_id": agentTurn, "turn": "agent", "actor": map[string]any{"kind": "session", "id": asker},
	}); reply.Code != http.StatusCreated {
		t.Fatalf("reply to the ask with turn agent: status=%d body=%s", reply.Code, reply.Body.String())
	}
	snoozed := openAskAs(t, handler, alicesIssue, asker, "Which day?")
	send("snooze an ask for an hour", http.MethodPut, "/api/v1/me/asks/"+snoozed+"/snooze",
		map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}, "alice", http.StatusOK)
	closed := openAskAs(t, handler, closingIssue, closedAsker, "Is it out?")
	closeIssue(t, handler, closingIssue)
	document := createProjectDocument(t, handler, countsPublicProject, "Runbook", "# Runbook\n\nStep one.\n")
	if asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Does step one still hold?", "actor": map[string]any{"kind": "session", "id": documentAsker},
	}); asked.Code != http.StatusCreated {
		t.Fatalf("ask on the project document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	answered := openAskAs(t, handler, alicesIssue, answeredAsker, "Ship it?")
	send("answer an ask", http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice", http.StatusOK)
	send("an ask bob writes", http.MethodPost, "/api/v1/issues/"+alicesIssue+"/asks", map[string]any{"question": "Can I take the notes?"}, "bob", http.StatusCreated)
	dismissed := seedUnreadThread(t, handler, "/api/v1/issues/"+alicesIssue+"/comments", "Are the release notes current?")
	if !slices.Contains(unreadThreads(t, handler, "alice"), dismissed) {
		t.Fatalf("UNKNOWN: alice's unread threads do not hold %s before she dismisses it, so its dismissal proves nothing", dismissed)
	}
	if count := dismissRows(t, handler, database, "alice", inboxDismissReplyPrefix+dismissed); count != 1 {
		t.Fatalf("alice's dismissal of %s changed %d threads, want 1", dismissed, count)
	}
	bobsPrivateAsk := openAskAs(t, handler, bobsIssue, privateAsker, "Which key goes first?")
	alicesPrivateAsk := openAskAs(t, handler, nobodysIssue, privateAsker, "Which vault first?")
	privateDocument := createProjectDocument(t, handler, countsPrivateProject, "Vault handbook", "# Vault handbook\n")
	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+privateDocument.ID+"/asks", map[string]any{
		"question": "Does the handbook still apply?", "actor": map[string]any{"kind": "session", "id": privateAsker},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the private project's document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	privateAskIDs := []string{bobsPrivateAsk, alicesPrivateAsk, decodeBody[model.Ask](t, asked).ID}
	awaitSettledDocuments(t, database)

	makeInboxFixtureProjectPrivate(t, database, deps)

	seeded := map[string]map[string]int{
		"alice": {"": 5, countsPublicProject: 3, countsPrivateProject: 2},
		"bob":   {"": 1, countsPublicProject: 1, countsPrivateProject: 0},
	}

	leftOut := map[string]string{answered: "the answered ask", closed: "the closed issue's ask", dismissed: "the dismissed thread"}
	for _, login := range []string{"alice", "bob"} {
		t.Run(login, func(t *testing.T) {
			read := func(target string) []byte {
				t.Helper()
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
				}
				return response.Body.Bytes()
			}
			var privateAsks askListV2
			if err := json.Unmarshal(read("/api/v2/asks?author_session="+privateAsker), &privateAsks); err != nil {
				t.Fatal(err)
			}
			var wantIDs []string
			if login == "alice" {
				wantIDs = slices.Clone(privateAskIDs)
				slices.Sort(wantIDs)
			}
			var ids []string
			for _, item := range privateAsks.Items {
				ids = append(ids, item.ID)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, wantIDs) || privateAsks.Count != len(wantIDs) || privateAsks.WaitingOnHuman != len(wantIDs) {
				t.Errorf("GET /api/v2/asks as %s lists %v, counts %d total and %d on a human; want %v and %d for both counts",
					login, ids, privateAsks.Count, privateAsks.WaitingOnHuman, wantIDs, len(wantIDs))
			}
			for _, target := range []string{
				"/api/v1/asks/open?author_session=" + privateAsker,
				"/api/v1/asks/open?project=" + countsPrivateProject,
			} {
				var page openAsksResponse
				if err := json.Unmarshal(read(target), &page); err != nil {
					t.Fatal(err)
				}
				ids := make([]string, len(page.Asks))
				for i, ask := range page.Asks {
					ids[i] = ask.ID
				}
				slices.Sort(ids)
				if !slices.Equal(ids, wantIDs) || page.Count != len(wantIDs) || page.WaitingOnHuman != len(wantIDs) {
					t.Errorf("GET %s as %s lists %v, counts %d total and %d on a human; want %v and %d for both counts",
						target, login, ids, page.Count, page.WaitingOnHuman, wantIDs, len(wantIDs))
				}
			}

			inboxOf := func(target string) []inboxCountRow {
				t.Helper()
				type inboxRow struct {
					inboxCountRow
					ID string `json:"id"`
				}
				var decoded []inboxRow
				if err := json.Unmarshal(read(target), &decoded); err != nil {
					t.Fatalf("decode GET %s as %s: %v", target, login, err)
				}
				if target == "/api/v1/inbox" {
					for _, id := range privateAskIDs {
						listed := slices.ContainsFunc(decoded, func(row inboxRow) bool { return row.ID == id })
						if listed != (login == "alice") {
							t.Errorf("GET %s as %s lists private ask %s: %t, want %t", target, login, id, listed, login == "alice")
						}
					}
				}
				rows := make([]inboxCountRow, len(decoded))
				for index, row := range decoded {
					if what, out := leftOut[row.ID]; out {
						t.Errorf("GET %s as %s lists %s %s", target, login, what, row.ID)
					}
					rows[index] = row.inboxCountRow
				}
				return rows
			}
			holdCount := func(target string, body []byte, rows []inboxCountRow, scope string, now time.Time) {
				t.Helper()
				want := asksWaitingOn(rows, login, now)
				if got, answer := strings.TrimSpace(string(body)), fmt.Sprintf(`{"count":%d}`, want); got != answer {
					t.Errorf("GET %s as %s answered %s, want %s: asksWaitingOn over the rows the Inbox lists %s", target, login, got, answer, login)
				}
				if pinned, held := seeded[login][scope]; held && want != pinned {
					t.Errorf("GET %s as %s answered %s; the Inbox counts %d, want both %d", target, login, body, want, pinned)
				}
			}

			inbox := inboxOf("/api/v1/inbox")
			waitingCount := read("/api/v1/me/asks/waiting-count")
			var bySession sessionAskCountsRead
			if err := json.Unmarshal(read("/api/v1/me/asks/by-session"), &bySession); err != nil {
				t.Fatalf("decode the per-session read as %s: %v", login, err)
			}
			var unread, replies displaymodel.MyRepliesResponse
			if err := json.Unmarshal(read("/api/v1/me/replies?kind=reply,agent&limit=1"), &unread); err != nil {
				t.Fatalf("decode the unread count as %s: %v", login, err)
			}
			if err := json.Unmarshal(read("/api/v1/me/replies?kind=reply,agent"), &replies); err != nil {
				t.Fatalf("decode the unread threads as %s: %v", login, err)
			}
			now := time.Now()

			holdCount("/api/v1/me/asks/waiting-count", waitingCount, inbox, "", now)
			got, err := json.Marshal(bySession.Sessions)
			if err != nil {
				t.Fatalf("encode the per-session read: %v", err)
			}
			want, err := json.Marshal(sessionAskCounts(inbox, login, now))
			if err != nil {
				t.Fatalf("encode sessionAskCounts: %v", err)
			}
			if string(got) != string(want) {
				t.Errorf("GET /api/v1/me/asks/by-session as %s answered %s, want %s: sessionAskCounts over the rows the Inbox lists %s",
					login, got, want, login)
			}
			hasPrivateSession := slices.ContainsFunc(bySession.Sessions, func(entry sessionAskCount) bool {
				return entry.SessionID == privateAsker
			})
			if hasPrivateSession != (login == "alice") {
				t.Errorf("GET /api/v1/me/asks/by-session as %s lists the private project's session: %t, want %t", login, hasPrivateSession, login == "alice")
			}
			for _, entry := range bySession.Sessions {
				if entry.SessionID == answeredAsker || entry.SessionID == closedAsker {
					t.Errorf("GET /api/v1/me/asks/by-session as %s holds an entry for %s, which wrote no ask the Inbox lists", login, entry.SessionID)
				}
				if slices.Contains(entry.IssueKeys, closingIssue) {
					t.Errorf("GET /api/v1/me/asks/by-session as %s names the closed issue %s for %s", login, closingIssue, entry.SessionID)
				}
			}
			if unread.Total != replies.Total {
				t.Errorf("GET /api/v1/me/replies?kind=reply,agent&limit=1 as %s counts %d unread threads, want the %d its whole read answers",
					login, unread.Total, replies.Total)
			}
			for _, row := range replies.Rows {
				if what, out := leftOut[row.ThreadID]; out {
					t.Errorf("GET /api/v1/me/replies?kind=reply,agent as %s lists %s %s", login, what, row.ThreadID)
				}
			}

			for _, project := range []string{countsPublicProject, countsPrivateProject} {
				target := "/api/v1/projects/" + project + "/asks/waiting-count"
				count := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
				issues := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/issues", nil, login)
				if count.Code != issues.Code {
					t.Errorf("GET %s as %s answered %d %s, want the %d GET /api/v2/projects/%s/issues answers %s",
						target, login, count.Code, count.Body.String(), issues.Code, project, login)
					continue
				}
				if issues.Code != http.StatusOK {
					if got, want := responseCode(t, count), responseCode(t, issues); got != want {
						t.Errorf("GET %s as %s refused %s, want the %s its read of the project's issues refuses", target, login, got, want)
					}
					t.Logf("%s's reads of %s's count and issues both answer %d", login, project, issues.Code)
					continue
				}
				rows := inboxOf("/api/v1/inbox?project=" + project)
				holdCount(target, count.Body.Bytes(), rows, project, now)
				if project == countsPrivateProject {
					t.Logf("%s's /api/v1/inbox lists %d asks of the private project %s, of which %d wait on %s",
						login, len(rows), project, asksWaitingOn(rows, login, now), login)
				}
			}
		})
	}
}

// TestTheInboxKeepsConversationAsksWithoutASessionOwner covers a stored conversation ask
// when a private project exists but no session ownership or project index has been recorded.
func TestTheInboxKeepsConversationAsksWithoutASessionOwner(t *testing.T) {
	t.Parallel()
	handler, database, deps, server := newRegisteredTestServer(t, testServerOptions{})
	createTestProject(t, handler, countsPrivateProject)
	const session = "session-counts-conversation"
	issue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Private rollout", "assignee": "bob"}, "bob")).Key
	privateAsk := openAskAs(t, handler, issue, session, "Which release is ready?")
	makeInboxFixtureProjectPrivate(t, database, deps)

	askID, _ := seedStoredConversationAsk(t, database, session, "bob")
	var recipients []model.WriteRecipient
	if err := server.addRecordedWriteRecipients(t.Context(), model.Event{
		Type: "ask.opened", Payload: map[string]any{"id": askID},
	}, func(recipient model.WriteRecipient) {
		recipients = append(recipients, recipient)
	}); err != nil {
		t.Fatal(err)
	}
	if len(recipients) != 1 || recipients[0].Kind != "person" ||
		recipients[0].ID != "bob" || recipients[0].State != "inbox" {
		t.Errorf("the conversation ask's Inbox recipients: %+v, want Bob only", recipients)
	}

	for _, tc := range []struct {
		login     string
		ids       []string
		issueKeys []string
		waiting   int
	}{
		{login: "bob", ids: []string{askID}, waiting: 1},
		{login: "alice", ids: []string{askID, privateAsk}, issueKeys: []string{issue}},
	} {
		t.Run(tc.login, func(t *testing.T) {
			read := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				response := dispatchRequest(t, handler, http.MethodGet, path, nil, tc.login)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
				}
				return response
			}
			checkIDs := func(route string, ids []string) {
				t.Helper()
				want := slices.Clone(tc.ids)
				slices.Sort(want)
				slices.Sort(ids)
				if !slices.Equal(ids, want) {
					t.Errorf("%s lists %v, want %v", route, ids, want)
				}
			}
			inbox := decodeBody[[]inboxAsk](t, read("/api/v1/inbox"))
			var ids []string
			for _, row := range inbox {
				ids = append(ids, row.ID)
			}
			checkIDs("Inbox", ids)
			if got := decodeBody[asksWaitingCount](t, read("/api/v1/me/asks/waiting-count")).Count; got != tc.waiting {
				t.Errorf("waiting count: %d, want %d", got, tc.waiting)
			}
			perSession := decodeBody[sessionAskCountsRead](t, read("/api/v1/me/asks/by-session")).Sessions
			if len(perSession) != 1 || perSession[0].SessionID != session ||
				perSession[0].WaitingOnYou != tc.waiting || !slices.Equal(perSession[0].IssueKeys, tc.issueKeys) {
				t.Errorf("per-session counts: %+v, want %s with %d waiting on you and keys %v",
					perSession, session, tc.waiting, tc.issueKeys)
			}
			open := decodeBody[openAsksResponse](t, read("/api/v1/asks/open?author_session="+session))
			ids = ids[:0]
			for _, row := range open.Asks {
				ids = append(ids, row.ID)
			}
			checkIDs("v1 open asks", ids)
			page := decodeBody[askListV2](t, read("/api/v2/asks?author_session="+session+"&include=thread"))
			ids = ids[:0]
			for _, row := range page.Items {
				ids = append(ids, row.ID)
			}
			checkIDs("v2 asks", ids)
			if open.Count != len(tc.ids) || open.WaitingOnHuman != len(tc.ids) ||
				page.Count != len(tc.ids) || page.WaitingOnHuman != len(tc.ids) {
				t.Errorf("open ask totals (v1 %d/%d, v2 %d/%d) want %d total and waiting on a human in both",
					open.Count, open.WaitingOnHuman, page.Count, page.WaitingOnHuman, len(tc.ids))
			}
			checkConversationAskInUnifiedInbox(t, handler, tc.login, tc.ids, tc.waiting)
		})
	}
}

const storedConversationQuestion = "Which date should I use?"

func seedStoredConversationAsk(t *testing.T, database *store.Store, session, askedOf string) (string, string) {
	t.Helper()
	// The write route no longer opens asks on conversation files.
	var askID, artifactID string
	var openedAt time.Time
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
			values ($1, 'plan', 'plan.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text), 1)
			returning id, created_by
		), opened as (
			insert into asks (artifact_id, author, question, asked_of)
			select id, created_by, $2, $3 from file
			returning id, artifact_id, author, question, asked_of, state, created_at
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
		select artifact_id, 1, 'ask.opened', author, to_jsonb(opened), false, created_at
		from opened returning payload->>'id', artifact_id::text, created_at, id`,
		session, storedConversationQuestion, askedOf).Scan(&askID, &artifactID, &openedAt, &eventID); err != nil {
		t.Fatalf("store the conversation ask: %v", err)
	}
	accessWrite(t, database, "store the conversation ask's node", func(tx pgx.Tx) error {
		project, parties := graphstore.SessionScope("", session)
		author := model.Actor{Kind: "session", ID: session}
		node := graphstore.AskNode(askID, project, parties, author, openedAt)
		node.SourceEvent = eventID
		return graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
	})
	return askID, artifactID
}

func TestStoredConversationAskByID(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	handler, database, deps := rig.handler, rig.database, rig.deps
	createTestProject(t, handler, countsPrivateProject)
	createTestProject(t, handler, countsPublicProject)
	makeInboxFixtureProjectPrivate(t, database, deps)
	seedMember(t, database, deps, "bob", "full", "")
	seedMember(t, database, deps, "bystander@example.com", "restricted", countsPublicProject)
	seedMember(t, database, deps, "session-owner@example.com", "restricted", countsPublicProject)
	const session = "session-conversation-ask-read"
	askID, artifactID := seedStoredConversationAsk(t, database, session, "bystander@example.com")
	seedExec(t, database, "tie the session to the limited member",
		`insert into session_owners (session_id, login) values ($1, $2)`, session, "session-owner@example.com")

	for _, tc := range []struct {
		name, login string
		status      int
	}{
		{"full_member", "bob", http.StatusOK},
		{"limited_session_owner", "session-owner@example.com", http.StatusOK},
		{"limited_nonparty", "bystander@example.com", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					path := "/api/" + version + "/asks/" + askID
					if version == "v2" {
						path += "?include=thread"
					}
					response := dispatchRequest(t, handler, http.MethodGet, path, nil, tc.login)
					if response.Code != tc.status {
						t.Fatalf("GET %s: got %d %s, want %d", path, response.Code, response.Body.String(), tc.status)
					}
					if tc.status != http.StatusOK {
						return
					}
					type askFields struct {
						ID       string `json:"id"`
						Question string `json:"question"`
					}
					var got askFields
					if version == "v1" {
						got = decodeBody[struct {
							Ask askFields `json:"ask"`
						}](t, response).Ask
					} else {
						got = decodeBody[askFields](t, response)
					}
					if got.ID != askID || got.Question != storedConversationQuestion {
						t.Errorf("GET %s returned %+v, want %s with question %q", path, got, askID, storedConversationQuestion)
					}
				})
			}
		})
	}
	t.Run("full_member_cannot_read_the_file", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/artifacts/" + artifactID
			file := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			if file.Code != http.StatusNotFound {
				t.Errorf("GET %s: got %d %s, want 404", path, file.Code, file.Body.String())
			}
		}
	})

	checkInbox := func(t *testing.T) {
		for _, path := range []string{"/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone"} {
			limited := dispatchRequest(t, handler, http.MethodGet, path, nil, "bystander@example.com")
			if limited.Code != http.StatusForbidden && (limited.Code != http.StatusOK || strings.Contains(limited.Body.String(), askID)) {
				t.Errorf("limited non-party GET %s: got %d %s, want 403 or a list without %s",
					path, limited.Code, limited.Body.String(), askID)
			}
			full := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), askID) {
				t.Errorf("full member GET %s: got %d %s, want 200 listing %s", path, full.Code, full.Body.String(), askID)
			}
		}
	}
	askMark := "/api/v2/me/marks/ask/" + askID
	threadMark := "/api/v2/me/marks/thread/" + askID
	readThread := "/api/v1/me/threads/" + askID + "/read"
	readThrough := map[string]any{"read_through": databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)}
	snooze := "/api/v1/me/asks/" + askID + "/snooze"
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	checkThreadMarks := func(t *testing.T) {
		requireTaken(t, "read the ask mark", dispatchRequest(t, handler, http.MethodGet, askMark, nil, "bob"), http.StatusOK)
		requireTaken(t, "read the thread mark", dispatchRequest(t, handler, http.MethodGet, threadMark, nil, "bob"), http.StatusOK)
		requireTaken(t, "mark the thread read through v2", dispatchRequest(t, handler, http.MethodPatch, threadMark, readThrough, "bob"), http.StatusOK)
		requireTaken(t, "mark the thread read through v1", dispatchRequest(t, handler, http.MethodPut, readThread, readThrough, "bob"), http.StatusNoContent)
		requireTaken(t, "unsnooze through the per-item ask mark", dispatchRequest(t, handler, http.MethodPatch,
			askMark, map[string]any{"snoozed_until": nil}, "bob"), http.StatusOK)
		refused := dispatchRequest(t, handler, http.MethodPut, snooze, map[string]any{"snoozed_until": until}, "bob")
		if !answersCode(t, refused, apicode.NotFound) || refused.Code != http.StatusNotFound {
			t.Errorf("snooze without a project: got %d %s, want 404 NOT_FOUND", refused.Code, refused.Body.String())
		}
		var stored bool
		if err := database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from user_threads where login = 'bob' and thread_id = $1)`, askID).Scan(&stored); err != nil {
			t.Fatalf("check the projectless thread's mark: %v", err)
		}
		if stored {
			t.Error("the projectless thread unexpectedly stores a mark")
		}
	}

	t.Run("Inbox_with_a_private_project", checkInbox)
	accessWrite(t, database, "make "+countsPrivateProject+" public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, countsPrivateProject, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	t.Run("Inbox_without_a_private_project", checkInbox)
	t.Run("thread_marks_without_a_private_project", checkThreadMarks)
	makeInboxFixtureProjectPrivate(t, database, deps)

	askV1 := "/api/v1/asks/" + askID
	askV2 := "/api/v2/asks/" + askID
	t.Run("limited_nonparty_cannot_act", func(t *testing.T) {
		for _, tc := range []struct {
			method, path string
			body         map[string]any
			status       int
		}{
			{http.MethodGet, askV1 + "/followers", nil, http.StatusNotFound},
			{http.MethodPatch, askV1, map[string]any{"question": "Different words?"}, http.StatusNotFound},
			{http.MethodPatch, askV2, map[string]any{"question": "Different words?"}, http.StatusNotFound},
			{http.MethodPut, askV1 + "/asked-of", map[string]any{"asked_of": "bob"}, http.StatusNotFound},
			{http.MethodPost, askV1 + "/answer", map[string]any{"text": "Use Friday.", "expected_edited_at": nil}, http.StatusNotFound},
			{http.MethodPut, askV2 + "/state", map[string]any{"state": "answered", "text": "Use Friday.", "expected_edited_at": nil}, http.StatusNotFound},
			// The Inbox snooze route refuses every limited member, even for a missing ID.
			{http.MethodPut, snooze, map[string]any{"snoozed_until": until}, http.StatusForbidden},
			{http.MethodDelete, snooze, nil, http.StatusForbidden},
			{http.MethodGet, askMark, nil, http.StatusForbidden},
			{http.MethodGet, threadMark, nil, http.StatusForbidden},
			{http.MethodPatch, threadMark, readThrough, http.StatusForbidden},
			{http.MethodPut, readThread, readThrough, http.StatusForbidden},
		} {
			response := dispatchRequest(t, handler, tc.method, tc.path, tc.body, "bystander@example.com")
			if response.Code != tc.status {
				t.Errorf("%s %s: got %d %s, want %d", tc.method, tc.path, response.Code, response.Body.String(), tc.status)
			}
			missing := dispatchRequest(t, handler, tc.method, strings.Replace(tc.path, askID, missingAsk, 1), tc.body, "bystander@example.com")
			if differences := answerDifferences(response, missing, strings.NewReplacer(missingAsk, askID)); len(differences) != 0 {
				t.Errorf("%s %s differs from a missing ask: %s", tc.method, tc.path, strings.Join(differences, "; "))
			}
		}
	})
	t.Run("full_member_reads_followers", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, askV1+"/followers", nil, "bob")
		requireTaken(t, "read followers", response, http.StatusOK)
	})
	t.Run("full_member_still_cannot_answer", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodPost, askV1+"/answer",
			map[string]any{"text": "Use Friday.", "expected_edited_at": nil}, "bob")
		requireTaken(t, "answer without an artifact-event route", response, http.StatusNotFound)
	})
	t.Run("thread_marks_with_a_private_project", checkThreadMarks)
	t.Run("limited_session_credentials", func(t *testing.T) {
		caller := newBrokerCaller(t)
		for _, tc := range []struct {
			name, session string
			want          int
		}{
			{"unrelated", "different-limited-session", http.StatusNotFound},
			{"file_session", session, http.StatusOK},
		} {
			token := liveNamedToken(caller.jkt)
			token.Session = tc.session
			token.Person = "bystander@example.com"
			token.Projects = []string{countsPublicProject}
			rig.broker.Says(tc.name, token)
			for _, path := range []string{askV1, askV2 + "?include=thread", askV1 + "/followers"} {
				response := rig.serve(caller.presenting(t, http.MethodGet, path, tc.name, nil))
				requireTaken(t, tc.name+" credential GET "+path, response, tc.want)
			}
		}
	})
}

func checkConversationAskInUnifiedInbox(t *testing.T, handler http.Handler, login string, wantIDs []string, wantCount int) {
	t.Helper()
	list := readUnifiedInboxAs(t, handler, login, "?waiting_on=anyone")
	var ids []string
	for _, entry := range list.Items {
		if entry.Ask != nil {
			ids = append(ids, entry.Ask.ID)
		}
	}
	want := slices.Clone(wantIDs)
	slices.Sort(want)
	slices.Sort(ids)
	if !slices.Equal(ids, want) || list.Counts.AsksWaiting != wantCount {
		t.Errorf("unified Inbox as %s: asks %v, waiting count %d; want asks %v and count %d",
			login, ids, list.Counts.AsksWaiting, want, wantCount)
	}
	counts := readUnifiedInboxAs(t, handler, login, "?shape=counts")
	if counts.Counts.AsksWaiting != wantCount {
		t.Errorf("unified Inbox counts as %s: %d waiting asks, want %d", login, counts.Counts.AsksWaiting, wantCount)
	}
}

func readUnifiedInboxAs(t *testing.T, handler http.Handler, login, query string) meInbox {
	t.Helper()
	target := "/api/v2/me/inbox" + query
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return decodeBody[meInbox](t, response)
}

func TestTheInboxRepliesAndBulkReadOmitAHiddenProject(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, countsPublicProject, countsPrivateProject)
	replyOn := func(project string) string {
		t.Helper()
		issue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Release checklist"}, "bob"))
		root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Is the checklist ready?"}, "bob")
		sessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
		return root.ID
	}
	public, private := replyOn(countsPublicProject), replyOn(countsPrivateProject)
	checkUnread := func(thread string, want bool) {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(t.Context(), `select unread from user_threads where login = 'bob' and thread_id = $1`, thread).Scan(&got); err != nil {
			t.Fatalf("read thread %s: %v", thread, err)
		}
		if got != want {
			t.Errorf("thread %s is unread: %t, want %t", thread, got, want)
		}
	}
	checkUnread(public, true)
	checkUnread(private, true)
	seedMember(t, database, deps, "bob", "restricted", "")
	// The sight gate holds GET /api/v1/me/replies by no statement yet (sightUntilPrivate), so it
	// refuses a restricted member before the read holds the rows to the projects that member sees;
	// INFRA-7414's Wave E, which moves the route to its class, restores the empty page here.
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?limit=1", nil, "bob"); response.Code != http.StatusForbidden ||
		!strings.Contains(response.Body.String(), apicode.RestrictedMember.Name()) {
		t.Errorf("a restricted member's read of its replies answered %d %s, want the gate's 403 %s",
			response.Code, response.Body.String(), apicode.RestrictedMember.Name())
	}
	seedMember(t, database, deps, "bob", "full", "")
	held := beginGateHold(t, database, "Bob's Inbox marks")
	if err := lockPersonMarks(t.Context(), held.tx, "bob", marksAlone); err != nil {
		t.Fatal(err)
	}
	answer := serveRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read-by-type", map[string]any{
		"type": []string{"comment"}, "read_through": databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
	}, "bob")
	storetest.WaitForStatementBehind(t, database, held.tx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`)
	makeInboxFixtureProjectPrivate(t, database, deps)
	for _, query := range []string{"?limit=1", "?state=inbox"} {
		page := getMyReplies(t, handler, "bob", query)
		if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].ThreadID != public {
			t.Errorf("GET /api/v1/me/replies%s returned rows %+v and total %d; want only %s and total 1", query, page.Rows, page.Total, public)
		}
	}
	unified := readUnifiedInboxAs(t, handler, "bob", "")
	if len(unified.Items) != 1 || unified.Items[0].Thread == nil || unified.Items[0].Thread.ThreadID != public ||
		unified.Counts.ThreadsUnread != 1 {
		t.Errorf("unified Inbox returned %d items and %d unread threads; want only the public thread", len(unified.Items), unified.Counts.ThreadsUnread)
	}
	if got := readUnifiedInboxAs(t, handler, "bob", "?shape=counts").Counts.ThreadsUnread; got != 1 {
		t.Errorf("unified Inbox counts returned %d unread threads; want one public thread", got)
	}
	held.commit(t)
	marked := testwait.Receive(t, "the bulk mark to answer", answer)
	if marked.Code != http.StatusOK {
		t.Fatalf("mark comments read: status=%d body=%s", marked.Code, marked.Body.String())
	}
	if got := decodeBody[inboxReadResponse](t, marked).Marked; got != 1 {
		t.Errorf("mark comments read changed %d threads, want 1", got)
	}
	checkUnread(public, false)
	checkUnread(private, true)

	dismiss := func(restore bool) {
		t.Helper()
		response := postInboxDismiss(t, handler, "bob", map[string]any{
			"dismiss_through": databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano), "restore": restore,
		})
		if response.Code != http.StatusOK || decodeBody[inboxDismissResponse](t, response).Dismissed != 1 {
			t.Fatalf("filtered dismissal (restore=%t): status=%d body=%s, want one changed thread", restore, response.Code, response.Body.String())
		}
	}
	checkDismissed := func(thread string, want bool) {
		t.Helper()
		var dismissed bool
		if err := database.Pool.QueryRow(t.Context(), `select dismissed_at is not null from user_threads
			where login = 'bob' and thread_id = $1`, thread).Scan(&dismissed); err != nil || dismissed != want {
			t.Errorf("thread %s is dismissed: %t (error %v), want %t", thread, dismissed, err, want)
		}
	}
	dismiss(false)
	checkDismissed(public, true)
	checkDismissed(private, false)
	seedExec(t, database, "a dismissal from when Bob could read the private thread", `
		update user_threads set dismissed_at = replied_at where login = 'bob' and thread_id = $1`, private)
	dismiss(true)
	checkDismissed(public, false)
	checkDismissed(private, true)
}

func TestTheAskReadDoesNotMixOldAccessWithNewAsks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path  string
		empty []byte
	}{
		{"/api/v1/inbox", []byte("[]")},
		{"/api/v1/me/asks/waiting-count", []byte(`{"count":0}`)},
		{"/api/v2/asks", nil},
		{"/api/v1/asks/open?author_session=session-snapshot-ask", nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := newTestServer(t, testServerOptions{store: database})
			createTestProject(t, writer, countsPrivateProject)
			issue := requireCreatedIssue(t, dispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist", "assignee": "bob"}, "alice"))

			var askID string
			commits.Arm(func() {
				// The session's shared agent token sees the public projects alone (access.Resolve), and
				// the sight gate holds the ask create to that, so the ask is opened while the project
				// is still public. Both writes commit after the read of Bob's access, as the test needs.
				askID = openAskAs(t, writer, issue.Key, "session-snapshot-ask", "Is the checklist ready?")
				makeInboxFixtureProjectPrivate(t, database, deps)
			})
			response := dispatchRequest(t, handler, http.MethodGet, tc.path, nil, "bob")
			if !commits.Fired() || askID == "" {
				t.Fatal("no new ask landed while the request read project access")
			}
			if response.Code != http.StatusOK {
				t.Fatalf("read as Bob: status=%d body=%s", response.Code, response.Body.String())
			}
			if tc.empty != nil {
				if got := strings.TrimSpace(response.Body.String()); got != string(tc.empty) {
					t.Errorf("read as Bob returned %s, want %s", got, tc.empty)
				}
			} else if strings.HasPrefix(tc.path, "/api/v1/asks/") {
				if page := decodeBody[openAsksResponse](t, response); page.Count != 0 || len(page.Asks) != 0 {
					t.Errorf("open asks as Bob counted %d and returned %d asks, want none", page.Count, len(page.Asks))
				}
			} else if page := decodeBody[askListV2](t, response); page.Count != 0 || len(page.Items) != 0 {
				t.Errorf("read as Bob counted %d and returned %d asks, want none", page.Count, len(page.Items))
			}
			owner := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), askID) {
				t.Errorf("the owner cannot read the new ask: status=%d body=%s", owner.Code, owner.Body.String())
			}
		})
	}
}

func TestAnAskThreadHydratesInItsListSnapshot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/inbox", "/api/v2/asks?include=thread"} {
		t.Run(path, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(" as waiting_on_person")
			reader, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := newTestServer(t, testServerOptions{store: database})
			createTestProject(t, writer, countsPrivateProject)
			issue := requireCreatedIssue(t, dispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist"}, "alice"))
			ask := openAskAs(t, writer, issue.Key, "session-snapshot-thread", "Which checklist should we use?")
			first := createThreadComment(t, writer, issue.Key, map[string]any{"ask_id": ask, "body": "Use the public checklist."}, "alice")

			var newReply string
			commits.Arm(func() {
				makeInboxFixtureProjectPrivate(t, database, deps)
				newReply = createThreadComment(t, writer, issue.Key,
					map[string]any{"ask_id": ask, "body": "Here is the private gate."}, "alice").ID
			})
			replyIDs := func(login string) []string {
				t.Helper()
				response := dispatchRequest(t, reader, http.MethodGet, path, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("read %s as %s: status=%d body=%s", path, login, response.Code, response.Body.String())
				}
				var thread askThread
				if path == "/api/v1/inbox" {
					rows := decodeBody[[]inboxAsk](t, response)
					if len(rows) != 1 || rows[0].ID != ask {
						t.Fatalf("read as %s did not return the seeded ask", login)
					}
					thread = rows[0].Thread
				} else {
					page := decodeBody[askListV2](t, response)
					if len(page.Items) != 1 || page.Items[0].ID != ask || page.Items[0].Thread == nil {
						t.Fatalf("read as %s did not return the seeded ask and thread", login)
					}
					thread = *page.Items[0].Thread
				}
				ids := make([]string, 0, len(thread.Replies))
				for _, reply := range thread.Replies {
					ids = append(ids, reply.ID)
				}
				return ids
			}
			got := replyIDs("bob")
			if !commits.Fired() || newReply == "" {
				t.Fatal("no private reply landed between the root read and thread hydration")
			}
			if !slices.Equal(got, []string{first.ID}) {
				t.Errorf("Bob's thread contains %v, want only the public reply %s", got, first.ID)
			}
			if got := replyIDs("alice"); !slices.Equal(got, []string{first.ID, newReply}) {
				t.Errorf("the owner's thread contains %v, want both replies %s and %s", got, first.ID, newReply)
			}
		})
	}
}
