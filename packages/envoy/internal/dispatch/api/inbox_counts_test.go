package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// inboxCountsCase is one case of testdata/inbox-counts.json, the one table of cases the server's
// count reads (asksWaitingOn, sessionAskCounts) and the browser's rules are held to:
// TestTheInboxCountRulesMatchTheSharedTable reads it here, and
// packages/dispatch/web/src/features/inbox/inbox-counts.test.ts applies waitingOnYou, needsYou,
// tallyBySession and sessionIssueKeys to the same rows. Asks are rows as GET /api/v1/inbox lists
// them, open asks only, and credential_requests rows as GET /api/v1/credential-requests answers
// them. waiting_count, sidebar and sessions are the answers, over the asks of project alone
// where the case names one.
type inboxCountsCase struct {
	Name               string                 `json:"name"`
	Viewer             string                 `json:"viewer"`
	Now                time.Time              `json:"now"`
	Project            string                 `json:"project"`
	Asks               []inboxCountsTableAsk  `json:"asks"`
	CredentialRequests []inboxCountsTableGate `json:"credential_requests"`
	Unread             int                    `json:"unread"`
	WaitingCount       int                    `json:"waiting_count"`
	Sidebar            int                    `json:"sidebar"`
	Sessions           []sessionAskCount      `json:"sessions"`
}

// inboxCountsTableAsk is one ask of the table: the fields the count rules read (inboxCountRow),
// and the issue or the project document that owns it, which a case that names a project narrows
// by.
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

// inboxCountsTableGate is one credential request of the table, as the broker lists it: a row with
// no state is from a broker older than the field, and is pending.
type inboxCountsTableGate struct {
	RecordID    string  `json:"record_id"`
	State       *string `json:"state"`
	RequestedAt string  `json:"requested_at"`
}

// awaitsDecision is the browser's rule of the same name (@legion/contracts): every credential
// request but an expired one waits on a decision.
func (request inboxCountsTableGate) awaitsDecision() bool {
	return request.State == nil || *request.State != "expired"
}

// TestTheInboxCountRulesMatchTheSharedTable holds the server's two count rules to the shared table
// (c-count step 1 and c-session-counts step 1, whose web half reads the same file): for each case,
// over its asks, narrowed to its project where it names one, asksWaitingOn answers waiting_count
// and sessionAskCounts answers sessions, field for field and in its order. The table's sidebar is
// its waiting_count, the credential requests that await a decision and its unread threads, which
// is the sum the browser draws, so a case that miscounts it fails here too.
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
		pending := 0
		for _, request := range row.CredentialRequests {
			if request.awaitsDecision() {
				pending++
			}
		}
		if sum := row.WaitingCount + pending + row.Unread; sum != row.Sidebar {
			t.Errorf("%s: the table's sidebar is %d, want %d: its waiting_count %d, the %d credential requests that await a decision and its %d unread threads",
				row.Name, row.Sidebar, sum, row.WaitingCount, pending, row.Unread)
		}
	}
}

// The two projects of TestTheCountReadsAgreeWithTheInbox. alice creates both, so each defaults to
// her; countsPrivateProject turns private, owned by alice, once its asks are seeded.
const (
	countsPublicProject  = "TALLY"
	countsPrivateProject = "HUSH"
)

// TestTheCountReadsAgreeWithTheInbox holds the statement of the count reads to the rows GET
// /api/v1/inbox lists, on Postgres, for two people and each scope: it is the regression test beside
// c-count-filters, which checks the same on a running server.
//
// Seeded through the API, in countsPublicProject: on alice's issue, an ask waiting on her, one
// handed to bob, one whose last reply has turn agent, one she snoozed for an hour, an ask she
// answered and one bob wrote; an ask on an issue that closed; an ask on a project document; and a
// reply thread of alice's that she dismissed. In countsPrivateProject, whose default assignee is
// alice and never bob, an ask on bob's own issue, which waits on him through its assignee, and one
// on an issue nobody holds, which waits on alice through the project's default. Then, in one
// transaction, alice comes to own countsPrivateProject and it turns private (access.SetOwner,
// access.SetVisibility), as makePrivate does: no route writes a project's owner or visibility, and
// the owner arm of the rule (store.PersonSeesProjectSQL) gives alice the project, while bob is
// neither its owner nor on its list.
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
	ctx := context.Background()
	createTestProject(t, handler, countsPublicProject, countsPrivateProject)
	// bob files his own issue first, which signs him in, so an ask can be handed to him.
	bobsIssue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Bob's key rotation"}, "bob")).Key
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
	openAskAs(t, handler, bobsIssue, privateAsker, "Which key goes first?")
	openAskAs(t, handler, nobodysIssue, privateAsker, "Which vault first?")
	awaitSettledDocuments(t, database)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, countsPrivateProject, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", countsPrivateProject, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, countsPrivateProject, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", countsPrivateProject, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}

	// The rules' counts over each person's Inbox the seed gives, where it pins one: alice's three
	// asks of the public project (the one waiting on her, the document's and bob's) and the private
	// project's one through its default; bob's one of the public project, handed to him.
	seeded := map[string]map[string]int{
		"alice": {"": 4, countsPublicProject: 3, countsPrivateProject: 1},
		"bob":   {countsPublicProject: 1},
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
			inboxOf := func(target string) []inboxCountRow {
				t.Helper()
				var rows []inboxCountRow
				if err := json.Unmarshal(read(target), &rows); err != nil {
					t.Fatalf("decode GET %s as %s: %v", target, login, err)
				}
				for _, row := range rows {
					if what, out := leftOut[row.ID]; out {
						t.Errorf("GET %s as %s lists %s %s", target, login, what, row.ID)
					}
				}
				return rows
			}
			// holdCount holds a count read's answer to the number alone, the rule's count over rows.
			holdCount := func(target string, body []byte, rows []inboxCountRow, scope string, now time.Time) {
				t.Helper()
				want := asksWaitingOn(rows, login, now)
				if got, answer := strings.TrimSpace(string(body)), fmt.Sprintf(`{"count":%d}`, want); got != answer {
					t.Errorf("GET %s as %s answered %s, want %s: asksWaitingOn over the rows the Inbox lists %s", target, login, got, answer, login)
				}
				if pinned, held := seeded[login][scope]; held && want != pinned {
					t.Errorf("asksWaitingOn over %s's Inbox rows of %q is %d, want the %d the seed gives", login, scope, want, pinned)
				}
			}

			inbox := inboxOf("/api/v1/inbox")
			waitingCount := read("/api/v1/me/asks/waiting-count")
			var bySession sessionAskCountsRead
			if err := json.Unmarshal(read("/api/v1/me/asks/by-session"), &bySession); err != nil {
				t.Fatalf("decode the per-session read as %s: %v", login, err)
			}
			var unread, replies model.MyRepliesResponse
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
