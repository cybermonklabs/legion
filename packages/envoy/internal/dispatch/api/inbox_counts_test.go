package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// TestTheCountReadsAgreeWithTheInbox checks that count reads agree with the Inbox for two people
// across public and private projects.
//
// Project access is set directly because no route writes a project's owner or visibility.
// Alice owns the private project; Bob is neither its owner nor a member.
//
// For alice and for bob: the waiting count answers {count} alone, asksWaitingOn over their Inbox's
// rows; each project's count at /api/v1 answers 200 and asksWaitingOn over their Inbox's rows of
// that project, the project bob may not see included; each project's count at /api/v2 answers the
// status their read of that project's issues (GET /api/v2/projects/{key}/issues) answers, and
// where that is 200, the same count; the per-session read answers sessionAskCounts over their
// Inbox's rows; and the unread count of GET /api/v1/me/replies at limit 1, the read the Inbox
// number adds, is the total its whole read answers. The answered ask, the closed issue's ask and
// the dismissed thread are in no answer: no Inbox row, no session entry or issue key, and no
// thread of the replies.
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
	// After the commit below, Rollback answers pgx.ErrTxClosed, which is no failure.
	defer func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back the access writes: %v", err)
		}
	}()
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
	// project's one through its default; bob's one of the public project, handed to him, and the
	// private project's one on the issue he filed, which /api/v1 counts though he may not see the
	// project.
	seeded := map[string]map[string]int{
		"alice": {"": 4, countsPublicProject: 3, countsPrivateProject: 1},
		"bob":   {countsPublicProject: 1, countsPrivateProject: 1},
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
				var decoded []struct {
					inboxCountRow
					ID string `json:"id"`
				}
				if err := json.Unmarshal(read(target), &decoded); err != nil {
					t.Fatalf("decode GET %s as %s: %v", target, login, err)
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
					t.Errorf("asksWaitingOn over %s's Inbox rows of %q is %d, want the %d the seed gives", login, scope, want, pinned)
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
				rows := inboxOf("/api/v1/inbox?project=" + project)
				atV1 := "/api/v1/projects/" + project + "/asks/waiting-count"
				holdCount(atV1, read(atV1), rows, project, now)
				if project == countsPrivateProject {
					t.Logf("%s's /api/v1/inbox lists %d asks of the private project %s, of which %d wait on %s",
						login, len(rows), project, asksWaitingOn(rows, login, now), login)
				}
				target := "/api/v2/projects/" + project + "/asks/waiting-count"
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
				holdCount(target, count.Body.Bytes(), rows, project, now)
			}
		})
	}
}

// TestTheV1ProjectWaitingCountAnswersAProjectItsCallerMayNotSee holds the bytes GET
// /api/v1/projects/{key}/asks/waiting-count answers a caller who may not see the project: 200 and
// the count of the project's open asks waiting on that caller, as it answers a project the caller
// may see. The /api/v2 form answers that caller 404 PROJECT_NOT_FOUND, as GET
// /api/v2/projects/{key}/issues does.
//
// Project access is set directly because no route writes a project's owner or visibility. Alice
// owns the private project; bob is neither its owner nor a member, and one of its asks waits on
// him.
func TestTheV1ProjectWaitingCountAnswersAProjectItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createTestProject(t, handler, countsPrivateProject)
	// bob files his own issue first, which signs him in, so an ask can be handed to him.
	bobsIssue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Bob's key rotation"}, "bob")).Key
	handed := openAskAs(t, handler, bobsIssue, "session-counts-private", "Which key goes first?")
	if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+handed+"/asked-of",
		map[string]any{"asked_of": "bob"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("hand the ask to bob: status=%d body=%s", response.Code, response.Body.String())
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	// After the commit below, Rollback answers pgx.ErrTxClosed, which is no failure.
	defer func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back the access writes: %v", err)
		}
	}()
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
	issues := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+countsPrivateProject+"/issues", nil, "bob")
	if issues.Code != http.StatusNotFound {
		t.Fatalf("UNKNOWN: bob's read of %s's issues answered %d %s, want 404: the project is not hidden from him",
			countsPrivateProject, issues.Code, issues.Body.String())
	}

	atV1 := "/api/v1/projects/" + countsPrivateProject + "/asks/waiting-count"
	if response := dispatchRequest(t, handler, http.MethodGet, atV1, nil, "bob"); response.Code != http.StatusOK ||
		response.Body.String() != "{\"count\":1}\n" {
		t.Errorf("GET %s as bob answered %d %q, want 200 %q", atV1, response.Code, response.Body.String(), "{\"count\":1}\n")
	}
	atV2 := "/api/v2/projects/" + countsPrivateProject + "/asks/waiting-count"
	if response := dispatchRequest(t, handler, http.MethodGet, atV2, nil, "bob"); response.Code != http.StatusNotFound ||
		responseCode(t, response) != "PROJECT_NOT_FOUND" {
		t.Errorf("GET %s as bob answered %d %s, want 404 PROJECT_NOT_FOUND", atV2, response.Code, response.Body.String())
	}
}
