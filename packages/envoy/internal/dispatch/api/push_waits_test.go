package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSenderAgreesWithTheInboxCount(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	handler, database, deps := newTestServer(t, testServerOptions{clock: clock})
	const project = "WAIT"
	const privateProject = "HUSH"
	createTestProject(t, handler, project, privateProject)
	people := []string{"alice", "bob"}

	personRequest := func(method, target string, body any, login string, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, method, target, body, login)
		if response.Code != want {
			t.Fatalf("%s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
		}
		return response
	}
	makeIssue := func(project, title, assignee string) model.Issue {
		t.Helper()
		return requireCreatedIssue(t, personRequest(http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "spec": "A spec", "assignee": assignee,
		}, "alice", http.StatusCreated))
	}
	agentWrite := func(target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = sessionActor()
		response := sessionRequest(t, handler, http.MethodPost, target, body)
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s as the agent: status=%d body=%s, want 201", target, response.Code, response.Body.String())
		}
		return response
	}

	check := func(step, askID, wantLogin string) WaitingPair {
		t.Helper()
		now := clock.Now()
		type key struct{ ask, login string }
		want := map[key]bool{}
		for _, login := range people {
			inbox := personRequest(http.MethodGet, "/api/v1/inbox", nil, login, http.StatusOK)
			rows := decodeBody[[]struct {
				ID string `json:"id"`
				inboxCountRow
			}](t, inbox)
			count := 0
			for _, row := range rows {
				if row.WaitingOn == "human" && row.WaitingOnPerson == login &&
					(row.SnoozedUntil == nil || !row.SnoozedUntil.After(now)) {
					want[key{row.ID, login}] = true
					count++
				}
			}
			countResponse := personRequest(http.MethodGet, "/api/v1/me/asks/waiting-count", nil, login, http.StatusOK)
			if got := decodeBody[asksWaitingCount](t, countResponse).Count; got != count {
				t.Errorf("%s: Inbox count for %s = %d, want %d from the Inbox rows", step, login, got, count)
			}
			if waits := want[key{askID, login}]; waits != (login == wantLogin) {
				t.Errorf("%s: Inbox says ask %s waits on %s = %t, want %t", step, askID, login, waits, login == wantLogin)
			}
			waits, err := AskWaitsOn(ctx, database.Pool, askID, login, now)
			if err != nil || waits != (login == wantLogin) {
				t.Errorf("%s: AskWaitsOn(%s, %s) = %t, %v; want %t, nil", step, askID, login, waits, err, login == wantLogin)
			}
		}
		pairs, err := WaitingPairs(ctx, database.Pool, people, now)
		if err != nil {
			t.Fatalf("%s: WaitingPairs: %v", step, err)
		}
		got := make(map[key]bool, len(pairs))
		var moved WaitingPair
		for _, pair := range pairs {
			k := key{pair.AskID, pair.Login}
			if got[k] {
				t.Errorf("%s: WaitingPairs returned %v twice", step, k)
			}
			got[k] = true
			if pair.AskID == askID && pair.Login == wantLogin {
				moved = pair
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: WaitingPairs returned %v, want Inbox's %v", step, got, want)
		}
		return moved
	}

	issue := makeIssue(project, "Release plan", "alice")
	issuePath := "/api/v1/issues/" + issue.Key
	ask := createIssueAsk(t, handler, issue.Key, "Which checks go first?")
	pair := check("ask.opened from a new ask", ask, "alice")
	if pair.ProjectKey != project || pair.IssueKey == nil || *pair.IssueKey != issue.Key ||
		pair.IssueTitle == nil || *pair.IssueTitle != issue.Title || pair.Question != "Which checks go first?" ||
		pair.DocumentSlug != nil || pair.DocumentName != nil || pair.EditedAt != nil {
		t.Errorf("issue ask projection = %+v", pair)
	}

	approvalPath := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/approval-requests"
	approval := func(summary string) string {
		t.Helper()
		return decodeBody[struct{ Ask model.Ask }](t, agentWrite(approvalPath, map[string]any{"summary": summary})).Ask.ID
	}
	approvalID := approval("Sets the order of the checks.")
	check("ask.opened from an approval request", approvalID, "alice")
	if _, err := replaceDocumentText(database, deps.Docs, issue.PrimaryArtifactID, "A revised spec",
		model.Actor{Kind: "session", ID: sessionActor()["id"].(string)}); err != nil {
		t.Fatalf("revise the document under review: %v", err)
	}
	personRequest(http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]any{"summary": "Revised"}, "alice", http.StatusCreated)
	check("ask.edited from a new approval version", approvalID, "")
	if got := approval("Adds the rollback budget."); got != approvalID {
		t.Fatalf("hand-back opened %s, want the approval request %s", got, approvalID)
	}
	if pair := check("ask.handed_back", approvalID, "alice"); pair.EditedAt == nil {
		t.Error("the reworded approval has no EditedAt in WaitingPairs")
	}

	agentWrite(issuePath+"/comments", map[string]any{"body": "Still working on it.", "ask_id": ask, "turn": "agent"})
	check("agent's turn", ask, "")
	agentWrite(issuePath+"/comments", map[string]any{"body": "Please choose the order.", "ask_id": ask, "turn": "human"})
	check("comment.created gives the human the turn", ask, "alice")
	handAskOn(t, handler, ask, "bob", "alice")
	check("ask.asked_of", ask, "bob")
	for _, tc := range []struct {
		name   string
		logins []string
	}{
		{"only the requested person", []string{"alice"}},
		{"one person named repeatedly in mixed case", []string{" ALICE ", "Alice", "Alice"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pairs, err := WaitingPairs(ctx, database.Pool, tc.logins, clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(pairs) != 1 || pairs[0].AskID != approvalID || pairs[0].Login != "alice" {
				t.Errorf("WaitingPairs(%q) = %+v, want only Alice's approval %s", tc.logins, pairs, approvalID)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		logins []string
	}{
		{"blank logins", []string{"", " \t"}},
		{"empty login list", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No recipient means no database read, even if other asks are waiting.
			pairs, err := WaitingPairs(ctx, nil, tc.logins, clock.Now())
			if err != nil || len(pairs) != 0 {
				t.Errorf("WaitingPairs(%q) = %+v, %v; want no pairs and no error", tc.logins, pairs, err)
			}
		})
	}

	until := clock.Now().Add(time.Hour)
	personRequest(http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze",
		map[string]string{"snoozed_until": until.Format(time.RFC3339)}, "bob", http.StatusOK)
	check("snoozed", ask, "")
	clock.Advance(time.Hour)
	check("snooze ends without a write", ask, "bob")

	reopened := makeIssue(project, "Reopen this release", "alice")
	reopenedAsk := createIssueAsk(t, handler, reopened.Key, "Can we release now?")
	closeIssue(t, handler, reopened.Key)
	check("issue close withdraws the ask", reopenedAsk, "")
	personRequest(http.MethodPatch, "/api/v1/issues/"+reopened.Key, map[string]any{"status": "todo"}, "alice", http.StatusOK)
	if opened := askEventCounts(t, handler, reopened.Key, reopenedAsk)["ask.opened"]; opened != 2 {
		t.Fatalf("reopened issue's ask has %d opening events, want one initial and one restored", opened)
	}
	check("issue.updated and ask.opened from reopening an issue", reopenedAsk, "alice")
	personRequest(http.MethodPatch, "/api/v1/issues/"+reopened.Key, map[string]any{"assignee": "bob"}, "alice", http.StatusOK)
	check("issue.updated from changing the assignee", reopenedAsk, "bob")

	// Closing through the route also withdraws the ask. Keep this ask open to test the
	// separate closed-issue filter.
	seedExec(t, database, "close the issue without withdrawing its ask",
		`update issues set status = 'done', closed_at = now() where key = $1`, reopened.Key)
	check("open ask on a closed issue", reopenedAsk, "")

	unassigned := makeIssue(project, "Use the default assignee", "alice")
	unassignIssue(t, handler, unassigned.Key)
	defaultAsk := createIssueAsk(t, handler, unassigned.Key, "Who takes this one?")
	check("before changing the project default", defaultAsk, "alice")
	putDefaultAssignee(t, handler, project, "bob")
	check("settings.project_default_assignee.updated", defaultAsk, "bob")

	document := createProjectDocument(t, handler, project, "Runbook", "# Runbook\n\nStep one.\n")
	docAsk := decodeBody[model.Ask](t, agentWrite("/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Does step one still hold?",
	})).ID
	if pair := check("ask on a project document", docAsk, "bob"); pair.ProjectKey != project ||
		pair.DocumentSlug == nil || *pair.DocumentSlug != document.Slug || pair.DocumentName == nil ||
		*pair.DocumentName != document.Name || pair.IssueKey != nil || pair.IssueTitle != nil ||
		pair.Question != "Does step one still hold?" {
		t.Errorf("project document ask projection = %+v", pair)
	}

	privateIssue := makeIssue(privateProject, "Restrict access to these notes", "bob")
	privateAsk := createIssueAsk(t, handler, privateIssue.Key, "Which notes can we publish?")
	check("before the project becomes private", privateAsk, "bob")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, privateProject, owner.ID, owner); err != nil {
		t.Fatalf("give the project to alice: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, privateProject, model.ProjectPrivate, owner); err != nil {
		t.Fatalf("make the project private: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check("recipient cannot read the private project", privateAsk, "")
}

func TestTheSenderChecksAccessToAConversationFile(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx, now := testwait.Context(t), time.Now()
	seedExec(t, database, "tie the conversation to alice",
		`insert into session_owners (session_id, login) values ($1, 'alice')`, conversationSession)

	// The write routes do not open asks on conversation files. Seed a stored ask to
	// exercise the read rule for this owner shape.
	var askID string
	if err := database.Pool.QueryRow(ctx, `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id, created_by
		)
		insert into asks (artifact_id, author, question, asked_of)
		select id, created_by, 'Can you review the notes?', 'bob' from file
		returning id::text`, conversationSession).Scan(&askID); err != nil {
		t.Fatalf("store the ask on a project-less conversation file: %v", err)
	}

	check := func(want bool) {
		t.Helper()
		pairs, err := WaitingPairs(ctx, database.Pool, []string{"alice", "bob"}, now)
		if err != nil {
			t.Errorf("read pairs with bob's access = %t: %v", want, err)
		} else if want {
			if len(pairs) != 1 || pairs[0].AskID != askID || pairs[0].Login != "bob" || pairs[0].ProjectKey != "" ||
				pairs[0].SessionID == nil || *pairs[0].SessionID != conversationSession ||
				pairs[0].DocumentSlug == nil || *pairs[0].DocumentSlug != "notes-png" {
				t.Errorf("WaitingPairs = %+v, want ask %s for bob on %s/notes-png with no project", pairs, askID, conversationSession)
			}
		} else if len(pairs) != 0 {
			t.Errorf("WaitingPairs = %+v, want no pair after bob loses access", pairs)
		}
		if got, err := AskWaitsOn(ctx, database.Pool, askID, "bob", now); err != nil || got != want {
			t.Errorf("AskWaitsOn(%s, bob) = %t, %v; want %t, nil", askID, got, err, want)
		}
	}
	check(true)
	seedExec(t, database, "restrict bob so he cannot read alice's conversation",
		`update people set member_kind = 'restricted' where email = 'bob'`)
	check(false)
}
