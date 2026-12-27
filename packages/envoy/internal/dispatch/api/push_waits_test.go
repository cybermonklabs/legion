package api

import (
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			if !now.After(time.Now().Add(time.Minute)) {
				unified := personRequest(http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, login, http.StatusOK)
				if got := decodeBody[meInbox](t, unified).Counts.AsksWaiting; got != count {
					t.Errorf("%s: unified Inbox count for %s = %d, want %d from the Inbox rows", step, login, got, count)
				}
			}
			if waits := want[key{askID, login}]; waits != (login == wantLogin) {
				t.Errorf("%s: Inbox says ask %s waits on %s = %t, want %t", step, askID, login, waits, login == wantLogin)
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
		pair.DocumentSlug != nil || pair.DocumentName != nil {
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
	check("ask.handed_back", approvalID, "alice")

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
	seedExec(t, database, "align snooze row with database clock after simulated hour",
		`update user_ask_snooze set snoozed_until = now() - interval '1 second' where ask_id = $1`, ask)
	clock.Set(time.Now().UTC().Truncate(time.Second))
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
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, privateProject, model.ProjectPrivate, owner, noWaitRestriction); err != nil {
		t.Fatalf("make the project private: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check("recipient cannot read the private project", privateAsk, "")
	seedExec(t, database, "list Bob on both projects",
		`insert into project_access (project_key, principal_kind, principal, added_by)
		 values ($1, 'person', 'bob', '{"kind":"user","id":"alice"}'),
		        ($2, 'person', 'bob', '{"kind":"user","id":"alice"}')`, project, privateProject)
	seedExec(t, database, "make Bob limited",
		`update people set member_kind = 'restricted' where email = 'bob'`)
	check("limited recipient sees a listed public project", ask, "bob")
	check("limited recipient sees a listed project document", docAsk, "bob")
	check("limited recipient sees a listed private project", privateAsk, "bob")
	seedExec(t, database, "remove Bob from the public project",
		`delete from project_access where project_key = $1 and principal = 'bob'`, project)
	check("limited recipient loses the public project's ask", ask, "")
	check("limited recipient loses the public project's document", docAsk, "")
	check("other listed project remains deliverable", privateAsk, "bob")
	bobPublicIssue := makeIssue(project, "Bob's public release", "bob")
	seedExec(t, database, "move the source into the unlisted project",
		`update asks set issue_key = $2 where id = $1`, privateAsk, bobPublicIssue.Key)
	seedExec(t, database, "move the ask.opened event into the unlisted project",
		`update events set issue_key = $2 where type = 'ask.opened' and payload->>'id' = $1`, privateAsk, bobPublicIssue.Key)
	check("source moved to an unlisted project", privateAsk, "")
	seedExec(t, database, "restore Bob to the public project",
		`insert into project_access (project_key, principal_kind, principal, added_by)
		 values ($1, 'person', 'bob', '{"kind":"user","id":"alice"}')`, project)
	check("source becomes deliverable after project access is restored", privateAsk, "bob")
	check("project document becomes deliverable after project access is restored", docAsk, "bob")
	seedExec(t, database, "remove Bob from the private project",
		`delete from project_access where project_key = $1 and principal = 'bob'`, privateProject)
	check("source no longer belongs to the revoked private project", privateAsk, "bob")
	seedExec(t, database, "move the source back to the hidden private project",
		`update asks set issue_key = $2 where id = $1`, privateAsk, privateIssue.Key)
	seedExec(t, database, "move the ask.opened event back to the hidden private project",
		`update events set issue_key = $2 where type = 'ask.opened' and payload->>'id' = $1`, privateAsk, privateIssue.Key)
	check("source returns to a hidden project", privateAsk, "")
}

func TestTheSenderChecksAccessToAConversationFile(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx, now := testwait.Context(t), time.Now()

	var askID string
	if err := database.Pool.QueryRow(ctx, `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
			values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text), 1)
			returning id, created_by
		), opened as (
			insert into asks (artifact_id, author, question, asked_of)
			select id, created_by, 'Can you review the notes?', 'bob' from file
			returning id, artifact_id, author, question, asked_of, state, created_at
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
		select artifact_id, 1, 'ask.opened', author, to_jsonb(opened), false, created_at
		from opened returning payload->>'id'`, conversationSession).Scan(&askID); err != nil {
		t.Fatalf("store the ask on a project-less conversation file: %v", err)
	}

	var partyAsk string
	if err := database.Pool.QueryRow(ctx, `
		with opened as (
			insert into asks (artifact_id, author, question, asked_of)
			select artifact_id, '{"kind":"user","id":"bob"}', 'Can I review my notes?', 'bob'
			from asks where id = $1
			returning id, artifact_id, author, question, asked_of, state, created_at
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
		select artifact_id, 2, 'ask.opened', author, to_jsonb(opened), false, created_at
		from opened returning payload->>'id'`, askID).Scan(&partyAsk); err != nil {
		t.Fatalf("store Bob's own ask on the projectless file: %v", err)
	}
	var aliceAsk string
	if err := database.Pool.QueryRow(ctx, `
		with opened as (
			insert into asks (artifact_id, author, question, asked_of)
			select artifact_id, author, 'Can Alice review the notes?', 'alice'
			from asks where id = $1
			returning id, artifact_id, author, question, asked_of, state, created_at
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
		select artifact_id, 3, 'ask.opened', author, to_jsonb(opened), false, created_at
		from opened returning payload->>'id'`, askID).Scan(&aliceAsk); err != nil {
		t.Fatalf("store Alice's ask on the projectless file: %v", err)
	}
	check := func(bobReadsFile bool, expected ...string) {
		t.Helper()
		want := make(map[string]bool, len(expected))
		for _, id := range expected {
			want[id] = true
		}
		pairs, err := WaitingPairs(ctx, database.Pool, []string{"alice", "bob"}, now)
		if err != nil {
			t.Fatalf("read conversation pairs: %v", err)
		}
		pushed := make(map[string]bool)
		aliceSawFile := false
		for _, pair := range pairs {
			if pair.ProjectKey != "" {
				t.Errorf("unexpected waiting pair project: %+v", pair)
			}
			switch pair.Login {
			case "alice":
				if pair.AskID != aliceAsk || pair.DocumentSlug == nil || *pair.DocumentSlug != "notes-png" ||
					pair.DocumentName == nil || *pair.DocumentName != "notes.png" {
					t.Errorf("authorized reader pair = %+v, want ask %s with notes-png/notes.png", pair, aliceAsk)
				}
				aliceSawFile = true
			case "bob":
				if pair.AskID != askID && pair.AskID != partyAsk {
					t.Errorf("unexpected waiting pair for bob: %+v", pair)
				}
				if bobReadsFile {
					if pair.DocumentSlug == nil || *pair.DocumentSlug != "notes-png" ||
						pair.DocumentName == nil || *pair.DocumentName != "notes.png" {
						t.Errorf("readable file pair for bob = %+v, want notes-png/notes.png", pair)
					}
				} else if pair.DocumentSlug != nil || pair.DocumentName != nil {
					t.Errorf("unreadable file pair for bob = %+v, want nil slug and name", pair)
				}
				pushed[pair.AskID] = true
			default:
				t.Errorf("unexpected waiting pair login: %+v", pair)
			}
		}
		if !aliceSawFile {
			t.Errorf("authorized reader alice missed ask %s on readable conversation file", aliceAsk)
		}
		inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "bob")
		requirePushAnswer(t, inbox, http.StatusOK, "")
		listed := make(map[string]bool)
		for _, row := range decodeBody[[]struct {
			ID string `json:"id"`
			inboxCountRow
		}](t, inbox) {
			if row.waitsOn("bob", now) {
				listed[row.ID] = true
			}
		}
		if !maps.Equal(listed, pushed) {
			t.Errorf("Bob's Inbox waits %v and sender pairs %+v disagree", listed, pairs)
		}
		if !maps.Equal(listed, want) {
			t.Errorf("Bob's Inbox waits %v, want %v", listed, want)
		}
		count := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/asks/waiting-count", nil, "bob")
		requirePushAnswer(t, count, http.StatusOK, "")
		if got := decodeBody[asksWaitingCount](t, count).Count; got != len(listed) {
			t.Errorf("Bob's Inbox listed %v and counted %d", listed, got)
		}
		v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox", nil, "bob")
		requirePushAnswer(t, v2, http.StatusOK, "")
		v2Listed := make(map[string]bool)
		for _, entry := range decodeBody[meInbox](t, v2).Items {
			if entry.Ask != nil && entry.Ask.WaitingOn == "human" && entry.Ask.WaitingOnPerson == "bob" {
				v2Listed[entry.Ask.ID] = true
			}
		}
		if !maps.Equal(v2Listed, want) {
			t.Errorf("Bob's unified Inbox waits %v, want %v", v2Listed, want)
		}
		unified := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, "bob")
		requirePushAnswer(t, unified, http.StatusOK, "")
		if got := decodeBody[meInbox](t, unified).Counts.AsksWaiting; got != len(listed) {
			t.Errorf("Bob's Inbox listed %v and the unified Inbox counted %d", listed, got)
		}
	}
	check(true, askID, partyAsk)
	seedExec(t, database, "make bob a restricted member",
		`update people set member_kind = 'restricted' where email = 'bob'`)
	check(false, partyAsk)
	seedExec(t, database, "remove Bob's projectless party",
		`update asks set author = '{"kind":"user","id":"alice"}' where id = $1`, partyAsk)
	seedExec(t, database, "align partyAsk ask.opened actor with alice",
		`update events set actor = '{"kind":"user","id":"alice"}' where type = 'ask.opened' and payload->>'id' = $1`, partyAsk)
	check(false)
	seedExec(t, database, "give Bob the original ask's projectless party",
		`update asks set author = '{"kind":"user","id":"bob"}' where id = $1`, askID)
	seedExec(t, database, "align askID ask.opened actor with bob",
		`update events set actor = '{"kind":"user","id":"bob"}' where type = 'ask.opened' and payload->>'id' = $1`, askID)
	check(false, askID)
}

func TestPushWaitingPairsMatchInboxWithHiddenNewestReply(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	handler, database, _ := newTestServer(t, testServerOptions{clock: clock})
	const project = "WAIT"
	createTestProject(t, handler, project)
	issue := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Hidden reply parity", "spec": "A spec", "assignee": "bob",
	}, "alice"))

	hiddenAgentForBob := createIssueAsk(t, handler, issue.Key, "Waiting on Bob despite hidden agent reply?")
	hiddenHumanForBob := createIssueAsk(t, handler, issue.Key, "Waiting on agent despite hidden human reply?")
	visibleAgentForAlice := createIssueAsk(t, handler, issue.Key, "Waiting on agent for Alice after readable reply?")
	visibleHumanForAlice := createIssueAsk(t, handler, issue.Key, "Waiting on Alice after readable human reply?")
	handAskOn(t, handler, visibleAgentForAlice, "alice", "alice")
	handAskOn(t, handler, visibleHumanForAlice, "alice", "alice")

	earlier := clock.Now().Add(-2 * time.Minute)
	newer := clock.Now().Add(-time.Minute)
	seedExec(t, database, "seed visible and reader-restricted newest replies", `
		insert into comments (issue_key, ask_id, author, body, turn, reader_person, created_at)
		values ($1, $2::uuid, '{"kind":"user","id":"alice"}', 'Hidden agent turn.', 'agent', 'alice', $6),
		       ($1, $3::uuid, '{"kind":"user","id":"alice"}', 'Visible agent turn.', 'agent', null, $7),
		       ($1, $3::uuid, '{"kind":"user","id":"alice"}', 'Hidden human turn.', 'human', 'alice', $6),
		       ($1, $4::uuid, '{"kind":"user","id":"alice"}', 'Readable agent turn for Alice.', 'agent', 'alice', $6),
		       ($1, $5::uuid, '{"kind":"user","id":"alice"}', 'Visible agent turn for Alice.', 'agent', null, $7),
		       ($1, $5::uuid, '{"kind":"user","id":"alice"}', 'Readable human turn for Alice.', 'human', 'alice', $6)
	`, issue.Key, hiddenAgentForBob, hiddenHumanForBob, visibleAgentForAlice, visibleHumanForAlice, newer, earlier)

	now := clock.Now()
	type key struct{ ask, login string }
	wantByPerson := map[string]map[string]bool{
		"bob":   {hiddenAgentForBob: true},
		"alice": {visibleHumanForAlice: true},
	}
	wantAll := map[key]bool{}
	for _, login := range []string{"alice", "bob"} {
		want := wantByPerson[login]
		for id := range want {
			wantAll[key{id, login}] = true
		}
		inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, login)
		requirePushAnswer(t, inbox, http.StatusOK, "")
		listed := make(map[string]bool)
		for _, row := range decodeBody[[]struct {
			ID string `json:"id"`
			inboxCountRow
		}](t, inbox) {
			if row.waitsOn(login, now) {
				listed[row.ID] = true
			}
		}
		if !maps.Equal(listed, want) {
			t.Errorf("%s /api/v1/inbox waiting = %v, want %v", login, listed, want)
		}
		count := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/asks/waiting-count", nil, login)
		requirePushAnswer(t, count, http.StatusOK, "")
		if got := decodeBody[asksWaitingCount](t, count).Count; got != len(want) {
			t.Errorf("%s /api/v1/me/asks/waiting-count = %d, want %d", login, got, len(want))
		}
		v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox", nil, login)
		requirePushAnswer(t, v2, http.StatusOK, "")
		v2Listed := make(map[string]bool)
		for _, entry := range decodeBody[meInbox](t, v2).Items {
			if entry.Ask != nil && entry.Ask.WaitingOn == "human" && entry.Ask.WaitingOnPerson == login {
				v2Listed[entry.Ask.ID] = true
			}
		}
		if !maps.Equal(v2Listed, want) {
			t.Errorf("%s /api/v2/me/inbox waiting = %v, want %v", login, v2Listed, want)
		}
		unified := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?shape=counts", nil, login)
		requirePushAnswer(t, unified, http.StatusOK, "")
		if got := decodeBody[meInbox](t, unified).Counts.AsksWaiting; got != len(want) {
			t.Errorf("%s /api/v2/me/inbox counts = %d, want %d", login, got, len(want))
		}
	}
	pairs, err := WaitingPairs(ctx, database.Pool, []string{"alice", "bob"}, now)
	if err != nil {
		t.Fatalf("WaitingPairs: %v", err)
	}
	got := make(map[key]bool, len(pairs))
	for _, pair := range pairs {
		k := key{pair.AskID, pair.Login}
		if got[k] {
			t.Errorf("WaitingPairs returned %v twice", k)
		}
		got[k] = true
	}
	if !maps.Equal(got, wantAll) {
		t.Errorf("WaitingPairs returned %v, want Inbox's %v", got, wantAll)
	}
}

func TestPushWaitsInheritTheAskProtectionUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	request := storetest.Request(t, database)
	ctx := t.Context()
	seedPeople(t, database, "alice", "bob", "carol")
	pushSQL(t, database, `insert into projects (key, name, owner, visibility, default_assignee)
		values ('PUB', 'Public', 'alice', 'public', 'alice'), ('PRIV', 'Private', 'alice', 'private', 'alice')`)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'Public release', '{"kind":"user","id":"alice"}', 'U'),
		       ('PRIV-1', 'PRIV', 1, 'Private release', '{"kind":"user","id":"alice"}', 'U')`)
	publicAsk, privateAsk, personalAsk := uuid.NewString(), uuid.NewString(), uuid.NewString()
	pushSQL(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'PUB-1', '{"kind":"user","id":"alice"}', 'Public?'),
		       ($2, 'PRIV-1', '{"kind":"user","id":"alice"}', 'Private?')`, publicAsk, privateAsk)
	file := uuid.NewString()
	pushSQL(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'push-protection-session', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, file)
	pushSQL(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'Personal?')`, personalAsk, file)
	pushSQL(t, database, `insert into push_waits (ask_id, login, found_at)
		select unnest($1::text[])::uuid, 'bob', now()`, []string{publicAsk, privateAsk, personalAsk})
	assertInherited := func() {
		t.Helper()
		var mismatched int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from push_waits w join asks a on a.id = w.ask_id
			where w.project_key is distinct from a.project_key or w.owner is distinct from a.owner
			   or w.parties is distinct from a.parties
		`).Scan(&mismatched); err != nil || mismatched != 0 {
			t.Fatalf("waits whose protection differs from their ask = %d, %v; want 0", mismatched, err)
		}
	}
	visible := func(person string, open bool, projects []string, ask string, want bool) {
		t.Helper()
		viewer := store.WithViewer(ctx, store.Viewer{Person: person, Open: open, Sees: projects})
		var role string
		var got bool
		if err := request.Pool.QueryRow(viewer, `
			select current_user::text, exists(select from push_waits where ask_id = $1)
		`, ask).Scan(&role, &got); err != nil || role != store.RequestRole || got != want {
			t.Fatalf("wait %s as %s (open=%t, projects=%v): role=%q visible=%t err=%v, want %s/%t",
				ask, person, open, projects, role, got, err, store.RequestRole, want)
		}
	}
	assertInherited()
	visible("bob", true, []string{"PUB"}, publicAsk, true)
	visible("bob", true, []string{"PUB"}, privateAsk, false)
	visible("bob", false, []string{"PRIV"}, privateAsk, true)
	visible("alice", false, nil, personalAsk, true)
	visible("bob", false, nil, personalAsk, false)

	pushSQL(t, database, `update asks set issue_key = 'PRIV-1' where id = $1`, publicAsk)
	assertInherited()
	visible("bob", true, []string{"PUB"}, publicAsk, false)
	visible("bob", false, []string{"PRIV"}, publicAsk, true)
	pushSQL(t, database, `update asks set author = '{"kind":"user","id":"carol"}' where id = $1`, personalAsk)
	assertInherited()
	visible("alice", false, nil, personalAsk, false)
	visible("carol", false, nil, personalAsk, true)
	visible("bob", false, nil, personalAsk, false)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update push_waits set project_key = null, owner = null, parties = null where ask_id = $1`, publicAsk); err != nil {
		t.Fatal(err)
	}
	if err := store.CopyKeys(ctx, tx, "asks", map[string]any{"id": publicAsk}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertInherited()
	tx, err = database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update push_waits set project_key = null, owner = null, parties = null`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	pushSQL(t, database, `delete from key_fills where table_name = 'push_waits'`)
	if err := database.FillKeys(ctx, slog.Default()); err != nil {
		t.Fatal(err)
	}
	assertInherited()
	visible("bob", true, []string{"PUB"}, privateAsk, false)
	visible("carol", false, nil, personalAsk, true)
	var filled bool
	if err := database.Pool.QueryRow(ctx, `select done_at is not null from key_fills where table_name = 'push_waits'`).Scan(&filled); err != nil || !filled {
		t.Fatalf("push_waits key fill completed = %t, %v; want true", filled, err)
	}
}

func TestPushServerRecordsRemainHiddenFromTheRequestRole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	request := storetest.Request(t, database)
	seedPeople(t, database, "alice", "bob")
	pushSQL(t, database, `insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', 'alice')`)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUSH-1', 'PUSH', 1, 'Release', '{"kind":"user","id":"alice"}', 'U')`)
	ask := uuid.NewString()
	pushSQL(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Release?')`, ask)
	pushSQL(t, database, `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, 'alice', 'key', 'auth', $2, 0, 'Phone')`, pushTestEndpoint, testServerURL)
	pushSQL(t, database, `insert into push_waits (ask_id, login, found_at) values ($1, 'alice', now())`, ask)
	pushSQL(t, database, `insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at)
		values ($1, 'alice', $2, now(), now())`, ask, pushTestEndpoint)
	for _, person := range []string{"alice", "bob"} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Open: true, Sees: []string{"PUSH"}})
		if err := pgx.BeginFunc(ctx, request.Pool, func(tx pgx.Tx) error {
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
				t.Fatalf("push server records are read as %q, %v; want %s", role, err, store.RequestRole)
			}
			requireClosedToRequest(t, ctx, tx, "push_subscriptions")
			requireClosedToRequest(t, ctx, tx, "push_deliveries")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
