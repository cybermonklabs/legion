package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// planOf waits for the run to show a plan, and fails with the bar's reply when it ends without one.
func (w commandWitness) planOf(t *testing.T, path string) goingplan.Plan {
	t.Helper()
	run := testwait.Until(t, "the run to show a plan or end", func() (goingRunWithPlan, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		return run, run.State == "waiting" || run.State == "done" || run.State == "failed"
	})
	if run.State != "waiting" || run.Plan == nil {
		t.Fatalf("the run is %s with no plan; the bar said %q", run.State, w.replies(t, path))
	}
	return *run.Plan
}

func TestCommandBarMessagesAnAgentFromThePersonsWords(t *testing.T) {
	t.Parallel()
	const (
		implementer = "ses-impl-02"
		triage      = "ses-triage-01"
		body        = "Keep the winter times."
	)
	listed := `[{"session_id":"` + triage + `","title":"triage","last_seen":200}]`
	working := func(t *testing.T, w commandWitness, issue string) {
		t.Helper()
		wantStatus(t, "the implementer posts on the issue", bearerRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Started on the timetable.", "actor": claimActorBody(implementer, "impl-02")}), http.StatusCreated)
	}
	send := func(t *testing.T, w commandWitness, words, session, issue string) goingplan.Plan {
		t.Helper()
		yes := []string{"op:send", "pick:send:" + session}
		if issue != "" {
			yes = append(yes, "on:send:"+session+":"+issue)
		}
		startChangePlanner(t, w.server, &scriptedDecisions{
			yes:   yes,
			picks: map[string]string{"val:send:" + session + ":delivery": "aside"},
		}, `{"items":[{"id":"send:`+session+`","body":"`+body+`"}]}`)
		path := w.ask(t, goingRunInput{Words: words, Line: "do"})
		plan := w.planOf(t, path)
		var args struct{ Session, Issue string }
		if len(plan.Rows) != 1 || plan.Rows[0].Tool != "dispatch_send_to_agent" || json.Unmarshal(plan.Rows[0].Arguments, &args) != nil ||
			args.Session != session || args.Issue != issue {
			t.Fatalf("the plan does not send the message to %s on %q: %+v", session, issue, plan.Rows)
		}
		requireCommandStatus(t, "approve the message", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
		var on, author, agent, run string
		if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(issue_key, ''), author->>'id', author->'act'->>'agent', author->'act'->>'run'
			from messages where target = $1 and body = $2 and deleted_at is null`, "session:"+session, body).Scan(&on, &author, &agent, &run); err != nil {
			t.Fatalf("no message to %s: %v", session, err)
		}
		if on != issue || author != commandWitnessAlice || agent != model.ActAgentCommandBar || commandBarRuns+"/"+run != path {
			t.Fatalf("the message is on %q by %q through %q in run %q; want %q by %s through the command bar in %s",
				on, author, agent, run, issue, commandWitnessAlice, path)
		}
		return plan
	}

	t.Run("to_the_agent_on_the_issue", func(t *testing.T) {
		url, _ := sessionsListener(t, listed)
		w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url})
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
		working(t, w, issue)
		send(t, w, "tell the agent on "+issue+" to keep the winter times", implementer, issue)
	})

	t.Run("to_an_agent_on_no_issue", func(t *testing.T) {
		url, _ := sessionsListener(t, listed)
		w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url})
		plan := send(t, w, "message the triage agent: keep the winter times", triage, "")
		var after struct{ To string }
		if json.Unmarshal(plan.Rows[0].After, &after) != nil || after.To != "triage" {
			t.Errorf("the row names the agent %q (%s); want the title of the agent list, triage", after.To, plan.Rows[0].After)
		}
	})

	t.Run("from_a_restricted_member_to_the_agent_on_their_issue", func(t *testing.T) {
		url, _ := sessionsListener(t, listed)
		w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url})
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
		createTestIssue(t, w.bob, "VAULT", "Vault audit")
		seedExec(t, w.db, "alice owns the ferry project", `update projects set owner = $1 where key = $2`, commandWitnessAlice, commandWitnessProject)
		seedExec(t, w.db, "the vault is private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
		seedExec(t, w.db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, commandWitnessAlice)
		if listed := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/agents", nil, ""); listed.Code != http.StatusForbidden {
			t.Fatalf("a restricted member lists the agents: HTTP %d %s; this case needs the 403", listed.Code, listed.Body)
		}
		working(t, w, issue)
		send(t, w, "tell the agent on "+issue+" to keep the winter times", implementer, issue)
	})
}

// The same words to several agents at once are one row, and approving it sends one broadcast,
// which Dispatch keeps in the deployment's list of broadcasts.
func TestTheSameWordsToSeveralAgentsAreOneBroadcastRow(t *testing.T) {
	t.Parallel()
	listener, _ := newBroadcastListener(t, `[{"session_id":"ses-ops-a","title":"Deploy watcher","capabilities":["btw","aside","steer"],"last_seen":500},`+
		`{"session_id":"ses-ops-b","title":"Release runner","capabilities":["btw","aside","steer"],"last_seen":400}]`)
	w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: listener.URL})
	const body = "The deploy is frozen until monday."
	sessions := []string{"ses-ops-a", "ses-ops-b"}
	change := agentwire.PlanChange{Tool: "dispatch_send_to_agent", Arguments: commandJSON(t, map[string]any{
		"sessions": sessions, "delivery": "aside", "body": body})}
	path, client := w.propose(t, "tell both agents that the deploy is frozen", change)
	plan := w.readPlan(t, path)
	row := plan.Rows[0]
	var after struct {
		To, Delivery, Body string
		Sessions           []string
	}
	if len(plan.Rows) != 1 || row.Item != "broadcast" || json.Unmarshal(row.After, &after) != nil ||
		after.To != "Deploy watcher, Release runner" || !slices.Equal(after.Sessions, sessions) || after.Body != body {
		t.Fatalf("the plan shows %d rows; row 0 is %+v with %s; want one broadcast row naming both agents", len(plan.Rows), row, row.After)
	}
	requireCommandStatus(t, "approve the broadcast", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	var broadcasts, messages int
	if err := w.db.Pool.QueryRow(t.Context(), `select (select count(*) from broadcasts),
		(select count(*) from messages where broadcast_id is not null and deleted_at is null)`).Scan(&broadcasts, &messages); err != nil {
		t.Fatal(err)
	}
	if broadcasts != 1 || messages != len(sessions) {
		t.Fatalf("the approved row left %d broadcasts and %d messages; want 1 and %d", broadcasts, messages, len(sessions))
	}
	// The row's landing names the broadcast, and the attempts belong to the messages the broadcast
	// sent, so the row says what became of them and never waits for a delivery of its own.
	ids, err := w.db.Pool.Query(t.Context(), `select id::text from messages where broadcast_id is not null order by broadcast_position`)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := pgx.CollectRows(ids, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		states                    []string
		delivered, result, reason string
	}{
		{[]string{"", ""}, "waiting", "", ""},
		{[]string{"sent", ""}, "waiting", "", ""},
		{[]string{"sent", "queued"}, "queued", "sent_not_undone", ""},
		{[]string{"sent", "sent"}, "sent", "sent_not_undone", ""},
		{[]string{"sent", "failed"}, "refused", "", "no live session"},
	} {
		seedExec(t, w.db, "clear the attempts", `delete from message_deliveries where message_id = any($1::uuid[])`, sent)
		for at, state := range tc.states {
			if state == "" {
				continue
			}
			seedExec(t, w.db, "an attempt", `insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
				values ($1::uuid, 1, 'aside', $2, $3, case when $3 = 'failed' then 'no live session' end)`, sent[at], sessions[at], state)
		}
		if done := w.readPlan(t, path).Rows[0]; done.Delivered != tc.delivered || done.Result != tc.result || done.Reason != tc.reason {
			t.Fatalf("with the attempts %q the broadcast row reads delivered %q, result %q, reason %q; want %q, %q, %q",
				tc.states, done.Delivered, done.Result, done.Reason, tc.delivered, tc.result, tc.reason)
		}
	}
}

// A comment row says whom the comment reaches, read again at each read of the plan: a person who
// was unknown to Dispatch when the plan was made and is known by the time it is approved is named,
// and a person the comment route will not tell, because they cannot see the issue's project, is
// not named at all.
func TestACommentRowNamesWhomTheRouteWillTellWhenThePlanIsRead(t *testing.T) {
	t.Parallel()
	url, _ := sessionsListener(t, `[]`)
	w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
	seedExec(t, w.db, "a restricted person who sees another project only",
		`insert into people (email, name, member_kind) values ('dana@example.com', 'Dana', 'restricted')
		on conflict (email) do update set member_kind = 'restricted'`)
	body := "[@Erin](dispatch://person/erin@example.com) and [@Dana](dispatch://person/dana@example.com), read this."
	path, _ := w.propose(t, "comment on it", agentwire.PlanChange{Tool: "dispatch_comment",
		Arguments: commandJSON(t, map[string]string{"issue": issue, "body": body})})
	plan := w.readPlan(t, path)
	var shown struct{ Reaches []string }
	if json.Unmarshal(plan.Rows[0].After, &shown) != nil || len(shown.Reaches) != 0 {
		t.Fatalf("the comment reaches %q; want nobody: Erin is unknown and Dana cannot see %s", shown.Reaches, commandWitnessProject)
	}
	seedExec(t, w.db, "Erin joins Dispatch after the plan was made",
		`insert into people (email, name, member_kind) values ('erin@example.com', 'Erin', 'full')
		on conflict (email) do update set member_kind = 'full'`)
	again := w.readPlan(t, path).Rows[0]
	if json.Unmarshal(again.After, &shown) != nil ||
		!slices.Equal(shown.Reaches, []string{"person:erin@example.com"}) {
		t.Fatalf("the comment reaches %q; want person:erin@example.com alone; the row is class %q with %s", shown.Reaches, again.Class, again.After)
	}
}

// The plan refreshes the listener's answer before it opens its transaction, so a row is named from
// what the listener says now and not from a stored answer that has run out, and nothing inside the
// transaction waits for the listener.
func TestAPlanNamesAgentsFromAFreshListenerAnswer(t *testing.T) {
	t.Parallel()
	url, _ := sessionsListener(t, `[{"session_id":"ses-ramp-01","title":"Ramp worker","last_seen":500}]`)
	w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
	seedExec(t, w.db, "the session's project", `insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values ('ses-ramp-01', 'FERRY')`)
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "tell the ramp worker to wait"}, "")
	requireCommandStatus(t, "start command run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, request := e4Lease(t, w.server, id)
	seedExec(t, w.db, "a stored answer that has run out", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() - interval '1 second')
		on conflict (id) do update set answered = true, sessions = excluded.sessions,
			sent_at = now(), expires_at = now() - interval '1 second'`,
		`[{"session_id":"ses-ramp-01","title":"The title of an answer that ran out","last_seen":500}]`)
	request.Proposal = &agentwire.PlanProposal{Summary: "tell the ramp worker to wait",
		Changes: []agentwire.PlanChange{{Tool: "dispatch_send_to_agent", Arguments: commandJSON(t, map[string]string{
			"issue": issue, "session": "ses-ramp-01", "delivery": "aside", "body": "Wait for the parts."})}}}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the plan call: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	var after struct{ To string }
	row := w.readPlan(t, commandBarRuns+"/"+id).Rows[0]
	if json.Unmarshal(row.After, &after) != nil || after.To != "Ramp worker" {
		t.Errorf("the message row names the agent %q; want %q, the title the listener gives now", after.To, "Ramp worker")
	}
}

// A row names an agent as the person sees it: by the agent list's title, only for a session the
// person may see, and with what tells it apart from another agent of the same title.
func TestARowNamesAnAgentOnlyAsThePersonMaySeeIt(t *testing.T) {
	t.Parallel()
	listed := `[{"session_id":"ses-vault-01","title":"Vault breach auditor","last_seen":500},` +
		`{"session_id":"ses-rev-a","title":"Reviewer","roles":["reviewer"],"last_seen":400},` +
		`{"session_id":"ses-rev-b","title":"Reviewer","roles":["tester"],"last_seen":300},` +
		`{"session_id":"ses-board-a","title":"Board worker","last_seen":200},` +
		`{"session_id":"ses-board-b","title":"Board worker","last_seen":100}]`
	url, _ := sessionsListener(t, listed)
	w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	createTestIssue(t, w.bob, "VAULT", "Vault audit")
	seedExec(t, w.db, "the vault is private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
	seedExec(t, w.db, "the sessions' projects", `insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values ('ses-vault-01', 'VAULT'), ('ses-hidden-02', 'VAULT'),
		('ses-rev-a', 'FERRY'), ('ses-rev-b', 'FERRY'), ('ses-board-a', 'FERRY'), ('ses-board-b', 'FERRY')`)
	seedExec(t, w.db, "stored titles", `insert into session_titles (session_id, title, titled_at) values
		('ses-vault-01', 'Vault breach auditor', now()), ('ses-hidden-02', 'Hidden stored title', now())`)
	wantStatus(t, "a board worker posts on the issue", bearerRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Started.", "actor": claimActorBody("ses-board-a", "board-a")}), http.StatusCreated)
	send := func(session string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: "dispatch_send_to_agent", Arguments: commandJSON(t, map[string]string{
			"issue": issue, "session": session, "delivery": "aside", "body": "Rebase first."})}
	}
	ids := []string{"ses-vault-01", "ses-hidden-02", "ses-rev-a", "ses-board-a", "ses-board-b"}
	changes := []agentwire.PlanChange{{Tool: "dispatch_comment", Arguments: commandJSON(t, map[string]string{
		"issue": issue, "body": "[auditor](dispatch://agent/ses-vault-01) and [reviewer](dispatch://agent/ses-rev-a), look."})}}
	for _, id := range ids {
		changes = append(changes, send(id))
	}
	path, _ := w.propose(t, "tell them", changes...)
	plan := w.readPlan(t, path)
	var reaches struct{ Reaches []string }
	if json.Unmarshal(plan.Rows[0].After, &reaches) != nil ||
		!slices.Equal(reaches.Reaches, []string{"session:ses-vault-01", "Reviewer (reviewer) (session:ses-rev-a)"}) {
		t.Errorf("the comment reaches %q; want the hidden session by its id alone and the reviewer by its title and role", reaches.Reaches)
	}
	want := map[string]string{"ses-vault-01": "ses-vault-01", "ses-hidden-02": "ses-hidden-02", "ses-rev-a": "Reviewer (reviewer)",
		"ses-board-a": "Board worker (on " + issue + ")", "ses-board-b": "Board worker (ses-board-b)"}
	for at, id := range ids {
		var after struct{ To string }
		if json.Unmarshal(plan.Rows[at+1].After, &after) != nil || after.To != want[id] {
			t.Errorf("the message to %s names it %q; want %q", id, after.To, want[id])
		}
	}
	// A saved row is named again at each read: once the reviewer's session is in the private
	// project alone, the person no longer sees its title, in the message row or in what the
	// comment reaches, and a restricted member sees no title at all.
	seedExec(t, w.db, "the reviewer moves into the private project", `delete from session_projects where session_id = 'ses-rev-a';
		insert into session_projects (session_id, project_key) values ('ses-rev-a', 'VAULT')`)
	hidden := w.readPlan(t, path)
	if json.Unmarshal(hidden.Rows[0].After, &reaches) != nil ||
		!slices.Equal(reaches.Reaches, []string{"session:ses-vault-01", "session:ses-rev-a"}) {
		t.Errorf("after the reviewer is hidden the comment reaches %q; want both by their ids alone", reaches.Reaches)
	}
	var reviewer struct{ To string }
	if json.Unmarshal(hidden.Rows[1+slices.Index(ids, "ses-rev-a")].After, &reviewer) != nil || reviewer.To != "ses-rev-a" {
		t.Errorf("after the reviewer is hidden its message row names it %q; want %q", reviewer.To, "ses-rev-a")
	}
	var board struct{ To string }
	if json.Unmarshal(hidden.Rows[1+slices.Index(ids, "ses-board-a")].After, &board) != nil || board.To != want["ses-board-a"] {
		t.Errorf("after the reviewer is hidden the board worker's row names it %q; want %q", board.To, want["ses-board-a"])
	}
	// A restricted member, who may not list the agents at all, reads the same rows: the agents of
	// their own project by title, and every other session by its id.
	seedExec(t, w.db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, commandWitnessAlice)
	if listed := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/agents", nil, ""); listed.Code != http.StatusForbidden {
		t.Fatalf("a restricted member lists the agents: HTTP %d %s; this case needs the 403", listed.Code, listed.Body)
	}
	restricted := w.readPlan(t, path)
	if json.Unmarshal(restricted.Rows[0].After, &reaches) != nil ||
		!slices.Equal(reaches.Reaches, []string{"session:ses-vault-01", "session:ses-rev-a"}) {
		t.Errorf("a restricted member sees the comment reach %q; want both by their ids alone", reaches.Reaches)
	}
	want["ses-rev-a"] = "ses-rev-a"
	for at, id := range ids {
		var after struct{ To string }
		if json.Unmarshal(restricted.Rows[at+1].After, &after) != nil || after.To != want[id] {
			t.Errorf("a restricted member sees the message to %s named %q; want %q", id, after.To, want[id])
		}
	}
}

// A busy issue lists its people before its agents, so the planner reads every page of them.
func TestThePlannerFindsTheAgentOnALaterPageOfAnIssue(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	wantStatus(t, "bob comments", dispatchRequest(t, w.bob, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Noted."}, ""), http.StatusCreated)
	wantStatus(t, "the implementer posts on the issue", bearerRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Started.", "actor": claimActorBody("ses-impl-02", "impl-02")}), http.StatusCreated)
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "tell the agent", Line: "do"}, "")
	requireCommandStatus(t, "start a run", created, http.StatusCreated)
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "page-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run, agentPage: 1}
	agents, err := work.Agents(ctx, issue)
	if err != nil || len(agents) != 1 || agents[0].ID != "ses-impl-02" {
		t.Fatalf("read one row a page, the planner finds %+v (%v); want the implementer after the two people", agents, err)
	}
}

// claimedChange starts a run and claims it, so a test can make the planner's reads itself.
func claimedChange(t *testing.T, w commandWitness) *changeWork {
	t.Helper()
	ctx := t.Context()
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "tell the agent", Line: "do"}, "")
	requireCommandStatus(t, "start a run", created, http.StatusCreated)
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "read-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	return &changeWork{a: planner, run: *claim.Run}
}

// The planner reads every page of the agent list, and marks an agent the issue's role holders
// replaced, which the planner then leaves out of the whole list too.
func TestThePlannerReadsEveryAgentAndNoReplacedOne(t *testing.T) {
	t.Parallel()
	url_, _ := sessionsListener(t, `[{"session_id":"ses-a","title":"a","last_seen":300},{"session_id":"ses-b","title":"b","last_seen":200},{"session_id":"ses-triage-01","title":"triage","last_seen":100}]`)
	w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url_})
	work := claimedChange(t, w)
	work.agentPage = 1
	listed, err := work.Agents(t.Context(), "")
	if err != nil || len(listed) != 3 || listed[2].ID != "ses-triage-01" {
		t.Fatalf("read one agent a page, the planner lists %+v (%v); want all three, the triage agent last", listed, err)
	}
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	oldAt := roleRecordedAt(t, publishRoleHolders(t, w.handler, issue, []issueRoleHolder{{Role: "reviewer", Session: "ses-old-reviewer"}}), "reviewer")
	awaitDatabasePast(t, w.db, oldAt)
	publishRoleHolders(t, w.handler, issue, []issueRoleHolder{{Role: "reviewer", Session: "ses-new-reviewer"}})
	working, err := work.Agents(t.Context(), issue)
	if err != nil || len(working) != 2 || slices.ContainsFunc(working, func(agent changeplan.Agent) bool { return agent.Replaced != (agent.ID == "ses-old-reviewer") }) ||
		!slices.ContainsFunc(working, func(agent changeplan.Agent) bool { return agent.ID == "ses-new-reviewer" && agent.Role == "reviewer" }) {
		t.Fatalf("the agents on %s are %+v (%v); want the new reviewer, and the old one marked replaced", issue, working, err)
	}
}

// When the agent listener is down, the bar plans the rest of the request and says why it left
// the message out.
func TestAMessageIsLeftOutWithItsReasonWhileTheListenerIsDown(t *testing.T) {
	t.Parallel()
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	w := newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: down.URL})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	if listed := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/agents", nil, ""); listed.Code != http.StatusServiceUnavailable {
		t.Fatalf("the agent list answers HTTP %d %s; this case needs the 503 of a listener that is down", listed.Code, listed.Body)
	}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:comment", "op:send", "only:comment", "pick:comment:" + issue}},
		`{"items":[{"id":"comment:`+issue+`","body":"The ramp opens on Friday."}]}`)
	path := w.ask(t, goingRunInput{Words: "comment on " + issue + " that the ramp opens friday and tell the triage agent", Line: "do"})
	plan := w.planOf(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Tool != "dispatch_comment" {
		t.Fatalf("the plan is %+v; want the comment alone", plan.Rows)
	}
	var steps string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data::text, ' | ' order by sequence), '') from going_run_events where run_id = $1::uuid`,
		strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(steps, "Left out: I could not read the list of agents, so I found no agent to message") {
		t.Fatalf("the run does not say why the message is left out: %s", steps)
	}
}

// Each read the planner makes goes through a route the read list mounts, and a read of a route it
// does not mount is an error, never an answer that there is nothing there.
func TestEveryReadOfThePlannerIsMounted(t *testing.T) {
	t.Parallel()
	for _, restricted := range []bool{false, true} {
		t.Run(map[bool]string{false: "a_member", true: "a_restricted_member"}[restricted], func(t *testing.T) {
			t.Parallel()
			readsEverything(t, restricted)
		})
	}
}

func readsEverything(t *testing.T, restricted bool) {
	url_, _ := sessionsListener(t, `[{"session_id":"ses-triage-01","title":"triage","last_seen":200}]`)
	ctx, w := t.Context(), newCookieCommandWitnessWith(t, storetest.Open(t), testServerOptions{envoyURL: url_})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	if restricted {
		createTestIssue(t, w.bob, "VAULT", "Vault audit")
		seedExec(t, w.db, "alice owns the ferry project", `update projects set owner = $1 where key = $2`, commandWitnessAlice, commandWitnessProject)
		seedExec(t, w.db, "the vault is private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
		seedExec(t, w.db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, commandWitnessAlice)
	}
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "read everything", Line: "do"}, "")
	requireCommandStatus(t, "start a run", created, http.StatusCreated)
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "read-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run}
	reads := map[string]func() error{
		"Issue":  func() error { _, _, err := work.Issue(ctx, issue); return err },
		"Issues": func() error { _, _, err := work.Issues(ctx, changeplan.Filter{}); return err },
		"Issues of a project": func() error {
			_, _, err := work.Issues(ctx, changeplan.Filter{Project: commandWitnessProject})
			return err
		},
		"Labels":            func() error { _, err := work.Labels(ctx, commandWitnessProject); return err },
		"Closest":           func() error { _, _, err := work.Closest(ctx, commandWitnessProject, "ferry"); return err },
		"Text":              func() error { _, err := work.Text(ctx, issue); return err },
		"Agents on issue":   func() error { _, err := work.Agents(ctx, issue); return err },
		"Agents everywhere": func() error { _, err := work.Agents(ctx, ""); return err },
		"People":            func() error { _, err := work.People(ctx); return err },
		"Projects":          func() error { _, err := work.Projects(ctx); return err },
	}
	for name, read := range reads {
		if err := read(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	var into any
	if found, err := work.read(ctx, "/api/v2/asks", url.Values{}, &into); err == nil || found {
		t.Errorf("a read of a route the list does not mount answers found=%v, err=%v; want an error", found, err)
	}
}
