package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

// relayOnce makes one try of each pending intent of the post, so that two posts are compared after the same tries.
func (rig *messageRecipientRig) relayOnce(t *testing.T, post string) {
	t.Helper()
	for _, intent := range intentsOf(t, rig.database, post) {
		if intent.State != model.IntentPending {
			continue
		}
		if _, err := rig.served.background().RelayIntent(context.Background(), intent, nil, model.Fence{}); err != nil {
			t.Fatalf("relay the intent for %s of %s: %v", intent.Target, post, err)
		}
	}
}

type settledTry struct {
	State, Session, Failure string
	Attempts                int
	Intent, IntentFailure   string
	Tries                   int
	NextTry                 string
}

func (rig *messageRecipientRig) settledTry(t *testing.T, post, role string) settledTry {
	t.Helper()
	var encoded string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		with attempts as (
			select attempt, state, coalesce(session_id, '') as session_id, coalesce(error, '') as error
			from message_deliveries where message_id = $1::uuid
			union all
			select attempt, state, coalesce(session_id, ''), coalesce(error, '')
			from comment_deliveries where comment_id = $1::uuid
		)
		select jsonb_build_object(
			'State', a.state, 'Session', a.session_id, 'Failure', a.error, 'Attempts', (select count(*) from attempts),
			'Intent', i.state, 'IntentFailure', coalesce(i.last_error, ''), 'Tries', i.attempt_count,
			'NextTry', case
				when i.next_attempt_at is null then 'none'
				when i.next_attempt_at between i.claimed_at + make_interval(secs => $2)
					and clock_timestamp() + make_interval(secs => $2) then 'after the first back-off'
				else 'another time' end)::text
		from attempts a join delivery_intents i on i.post_id = $1::uuid and i.attempt = a.attempt
		order by a.attempt desc limit 1
	`, post, retry.Delay(1).Seconds()).Scan(&encoded); err != nil {
		t.Fatalf("read the try of %s: %v", post, err)
	}
	var settled settledTry
	if err := json.Unmarshal([]byte(strings.ReplaceAll(encoded, role, "<role>")), &settled); err != nil {
		t.Fatal(err)
	}
	return settled
}

// postToRole answers the post's id with what its writer reads of it, before and after the relay's one try.
func (rig *messageRecipientRig) postToRole(t *testing.T, writer messageWriter, kind, issue, role string) (string, map[string]string) {
	t.Helper()
	body := messageTo("role:" + role)
	if kind == "comments" {
		body = mentioning("role:" + role)
	}
	answer := writer.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/"+kind, body)
	if answer.Code != http.StatusCreated {
		t.Fatalf("%s posts to the role %s: %d %s, want 201", writer.name, role, answer.Code, answer.Body.String())
	}
	post := decodeBody[struct {
		ID string `json:"id"`
	}](t, answer).ID
	rig.relayOnce(t, post)
	readings := map[string]string{
		"the answer": readingOf(answer),
		"the post":   readingOf(writer.send(t, http.MethodGet, "/api/v2/"+kind+"/"+post, nil)),
	}
	for name, text := range readings {
		readings[name] = withoutGenerated(strings.ReplaceAll(text, issue, "<issue>"), role)
	}
	return post, readings
}

func TestARoleWithAHiddenHolderSettlesAsAVacantRole(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	createPlainIssue(t, rig.handler, "PLAIN")
	outsider := rig.person(recipientOutside)
	controller := func(_, agent string) string {
		return contracts.ControllerRoleToken(map[string]string{"reviewer": "open", "tester": "plain"}[agent])
	}
	ownIssue := func(issue, agent string) string { return legionclaim.RoleToken("open", issue, agent) }
	otherIssue := func(_, agent string) string { return legionclaim.RoleToken("open", "OPEN-9000", agent) }
	const vacant = "no holder for role <role>"
	failed := settledTry{State: "failed", Failure: vacant, Attempts: 1, Intent: "failed", IntentFailure: vacant, NextTry: "none"}
	kept := settledTry{State: "queued", Attempts: 1, Intent: "queued", NextTry: "none"}
	for _, row := range []struct {
		name             string
		role             func(issue, agent string) string
		answering        bool
		message, comment settledTry
	}{
		{"an ordinary role", func(_, agent string) string { return agent + "-of-the-day" }, true, failed, failed},
		{"a Legion role that no daemon answers for", otherIssue, false, failed, failed},
		{"the Legion role of the issue", ownIssue, false, failed, kept},
		{"a Legion role that its daemon answers for", otherIssue, true, kept, kept},
		{"the controller of a project", controller, true, failed, failed},
	} {
		for _, writer := range []messageWriter{outsider, rig.person(recipientLimited), rig.person(recipientElsewhere)} {
			t.Run(row.name+"/"+writer.name, func(t *testing.T) {
				rig.answering.Store(row.answering)
				for kind, want := range map[string]settledTry{"messages": row.message, "comments": row.comment} {
					issue, other := rig.newIssue(t), rig.newIssue(t)
					held, unheld := row.role(issue, "reviewer"), row.role(other, "tester")
					rig.hold(held, recipientInVault)
					hiddenPost, hidden := rig.postToRole(t, writer, kind, issue, held)
					vacantPost, empty := rig.postToRole(t, writer, kind, other, unheld)
					requireSameReadings(t, hidden, empty)
					if got := rig.settledTry(t, vacantPost, unheld); got != want {
						t.Errorf("one of the %s for a vacant role settles as %+v, want %+v", kind, got, want)
					}
					if got := rig.settledTry(t, hiddenPost, held); got != want {
						t.Errorf("one of the %s for a role with a hidden holder settles as %+v, want %+v", kind, got, want)
					}
				}
			})
		}
	}
	t.Run("a Legion role of a hidden project that its daemon answers for", func(t *testing.T) {
		rig.answering.Store(true)
		of := func(project string) string {
			return legionclaim.RoleToken(project, strings.ToUpper(project)+"-9000", "reviewer")
		}
		for _, kind := range []string{"messages", "comments"} {
			hiddenRole, noRole := of("vault"), of(recipientNoProject)
			hiddenPost, hidden := rig.postToRole(t, outsider, kind, rig.newIssue(t), hiddenRole)
			vacantPost, empty := rig.postToRole(t, outsider, kind, rig.newIssue(t), noRole)
			requireSameReadings(t, hidden, empty)
			for post, role := range map[string]string{hiddenPost: hiddenRole, vacantPost: noRole} {
				if got := rig.settledTry(t, post, role); got != failed {
					t.Errorf("one of the %s for %s settles as %+v, want %+v", kind, role, got, failed)
				}
			}
		}
	})
	t.Run("a Legion role while the listener publishes nothing", func(t *testing.T) {
		rig.answering.Store(true)
		rig.publishDown.Store(true)
		defer rig.publishDown.Store(false)
		issue := rig.newIssue(t)
		held, unheld := otherIssue(issue, "planner"), otherIssue(issue, "merger")
		rig.hold(held, recipientInVault)
		hiddenPost, _ := rig.postToRole(t, outsider, "messages", issue, held)
		vacantPost, _ := rig.postToRole(t, outsider, "messages", issue, unheld)
		hidden, empty := rig.settledTry(t, hiddenPost, held), rig.settledTry(t, vacantPost, unheld)
		if hidden != empty || empty.State != "pending" || empty.Tries != 1 || empty.NextTry != "after the first back-off" {
			t.Errorf("a refused publish leaves %+v for a hidden holder and %+v for a vacant role, want both retried after the first back-off", hidden, empty)
		}
	})
	if targets := rig.sends.targets(); len(targets) != 0 {
		t.Errorf("the listener was sent posts for %v, want none for a hidden holder", targets)
	}
}

func TestAPostReachesTheRolesHolderThatItsWriterSees(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	rig.answering.Store(true)
	for _, kind := range []string{"messages", "comments"} {
		post, _ := rig.postToRole(t, rig.person(recipientInsider), kind, rig.issue, recipientVaultRole)
		if got := rig.settledTry(t, post, recipientVaultRole); got.State != "sent" || got.Session != recipientInVault {
			t.Errorf("a member's post among the %s settles as %+v, want it sent to %s", kind, got, recipientInVault)
		}
	}
	role := legionclaim.RoleToken("open", "OPEN-9001", "reviewer")
	rig.hold(role, recipientInVault)
	outsider := rig.person(recipientOutside)
	kept, _ := rig.postToRole(t, outsider, "messages", rig.issue, role)
	if got := rig.settledTry(t, kept, role); got.State != "queued" || got.Session != "" {
		t.Fatalf("the outsider's post to the held Legion role settles as %+v, want it kept", got)
	}
	rig.hold(role, recipientInOpen)
	if retry := outsider.send(t, http.MethodPost, "/api/v2/messages/"+kept+"/deliveries", map[string]any{"delivery": "btw"}); retry.Code != http.StatusCreated {
		t.Fatalf("retry once a visible session holds the role: %d %s", retry.Code, retry.Body.String())
	}
	rig.relayOnce(t, kept)
	if got := rig.settledTry(t, kept, role); got.State != "sent" || got.Session != recipientInOpen {
		t.Errorf("with a visible holder the post settles as %+v, want it sent to %s", got, recipientInOpen)
	}
	if targets := rig.sends.targets(); !slices.Equal(targets, []string{recipientInOpen, recipientInVault, recipientInVault}) {
		t.Errorf("the listener was sent posts for %v, want the member's two and the outsider's one for the visible holder", targets)
	}
}

func TestACredentialOfSeveralProjectsReachesTheHoldersOfThoseAlone(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	rig := newMessageRecipientRig(t, messageRecipientOptions{broker: broker})
	seedExec(t, rig.database, "a second private project", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('SEALED', 'Sealed', 'alice', 'alice', 'private')
	`)
	const dave = "dave@d.example"
	seedMember(t, rig.database, rig.storeDeps(), dave, "full", "VAULT")
	caller := newBrokerCaller(t)
	presenting := func(name, token string, answer ciphertoken.Introspection) messageWriter {
		broker.Says(token, answer)
		return messageWriter{name, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			response := httptest.NewRecorder()
			var sent any
			if body != nil {
				sent = body
			}
			rig.handler.ServeHTTP(response, caller.presenting(t, method, path, token, sent))
			return response
		}}
	}
	service := func(token string, projects ...string) messageWriter {
		return presenting("a service of "+strings.Join(projects, " and "), token, liveJobPublicToken(caller.jkt, projects...))
	}
	ofDavesAgent := liveNamedToken(caller.jkt)
	ofDavesAgent.Person, ofDavesAgent.Projects = dave, []string{"OPEN"}
	personal := func(projects ...string) messageWriter {
		name := strings.TrimSuffix("dave's token of "+strings.Join(projects, " and "), " of ")
		minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "projects": projects}, dave)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %s: %d %s", name, minted.Code, minted.Body.String())
		}
		token := decodeBody[agentTokenResponse](t, minted).Token
		return messageWriter{name, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			if body == nil {
				return agentRequest(t, rig.handler, method, path, nil, token)
			}
			body["actor"] = map[string]string{"kind": "session", "id": "session-of-dave"}
			return agentRequest(t, rig.handler, method, path, body, token)
		}}
	}
	person, ofOpen := personal("VAULT", "OPEN"), personal("OPEN")
	role := legionclaim.RoleToken("open", "OPEN-9002", "reviewer")
	rig.hold(role, recipientInVault)
	rig.answering.Store(true)
	storedProjects := func(post string) []string {
		var projects []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select writer_projects from delivery_intents where post_id = $1::uuid order by attempt desc limit 1`,
			post).Scan(&projects); err != nil {
			t.Fatal(err)
		}
		return projects
	}
	ofTheVault := service("a-service-of-the-vault", "SEALED", "VAULT")
	for _, row := range []struct {
		writer   messageWriter
		projects []string
		reaches  bool
	}{
		{ofTheVault, []string{"SEALED", "VAULT"}, true},
		{service("a-service-of-others", "OPEN", "SEALED"), []string{"OPEN", "SEALED"}, false},
		{person, []string{"VAULT", "OPEN"}, true},
		{rig.person(recipientInsider), nil, true},
		{presenting("an agent of dave's on OPEN", "a-token-of-daves-agent", ofDavesAgent), nil, false},
		{ofOpen, []string{"OPEN"}, false},
		{personal(), nil, true},
		{service("a-service-of-the-vault-alone", "VAULT"), []string{"VAULT"}, true},
	} {
		t.Run(row.writer.name, func(t *testing.T) {
			for _, kind := range []string{"messages", "comments"} {
				post, readings := rig.postToRole(t, row.writer, kind, rig.issue, role)
				want := settledTry{State: "queued", Attempts: 1, Intent: "queued", NextTry: "none"}
				if row.reaches {
					want.State, want.Session, want.Intent = "sent", recipientInVault, "sent"
				}
				if got := rig.settledTry(t, post, role); got != want {
					t.Errorf("its post among the %s settles as %+v, want %+v", kind, got, want)
				}
				stored := storedProjects(post)
				slices.Sort(stored)
				if expected := slices.Sorted(slices.Values(row.projects)); !slices.Equal(stored, expected) {
					t.Errorf("the intent of its post among the %s lists %v, want %v", kind, stored, expected)
				}
				for name, text := range readings {
					if strings.Contains(text, "SEALED") {
						t.Errorf("%s names a project of the sending credential: %s", name, text)
					}
				}
				if row.reaches {
					continue
				}
				for _, other := range []messageWriter{rig.person(recipientInsider), ofTheVault, rig.person(dave)} {
					again := map[string]any{"delivery": "btw"}
					if kind == "comments" {
						again["target"] = "role:" + role
					}
					if response := other.send(t, http.MethodPost, "/api/v2/"+kind+"/"+post+"/deliveries", again); response.Code != http.StatusCreated {
						t.Fatalf("%s tries the post among the %s again: %d %s", other.name, kind, response.Code, response.Body.String())
					}
					rig.relayOnce(t, post)
					want.Attempts++
					if got := rig.settledTry(t, post, role); got != want {
						t.Errorf("its post among the %s, tried again by %s, settles as %+v, want %+v", kind, other.name, got, want)
					}
				}
			}
		})
	}
	t.Run("dave's token of OPEN addresses a session", func(t *testing.T) {
		for session, reached := range map[string]int{recipientInVault: 0, recipientInOpen: 1} {
			target := "session:" + session
			for kind, body := range map[string]map[string]any{"messages": messageTo(target), "comments": mentioning(target)} {
				before := rig.sends.targets()
				answer := ofOpen.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/"+kind, body)
				if answer.Code != http.StatusCreated {
					t.Fatalf("one of the %s for %s: %d %s, want 201", kind, session, answer.Code, answer.Body.String())
				}
				rig.relayOnce(t, decodeBody[struct {
					ID string `json:"id"`
				}](t, answer).ID)
				want := slices.Sorted(slices.Values(append(before, slices.Repeat([]string{session}, reached)...)))
				if targets := rig.sends.targets(); !slices.Equal(targets, want) {
					t.Errorf("one of its %s for %s leaves the listener with sends to %v, want %v", kind, session, targets, want)
				}
			}
		}
	})

	answer := person.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", messageTo("role:"+role))
	post := requireCreatedMessage(t, answer).ID
	seedExec(t, rig.database, "take VAULT from dave", `delete from project_access where project_key = 'VAULT' and principal = $1`, dave)
	rig.relayOnce(t, post)
	if got := rig.settledTry(t, post, role); got.State != "queued" || got.Session != "" {
		t.Errorf("once dave has lost VAULT his waiting post settles as %+v, want it kept from the session of VAULT", got)
	}
}

// TestAPostWithoutARecordedListReachesTheHoldersOfItsOwnProject takes the list off a post's first intent, as a build before
// the list left it. The control of each writer is the same post with its list.
func TestAPostWithoutARecordedListReachesTheHoldersOfItsOwnProject(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	insider := rig.person(recipientInsider)
	role := legionclaim.RoleToken("open", "OPEN-9002", "reviewer")
	rig.hold(role, recipientInVault)
	rig.answering.Store(true)
	for _, row := range []struct {
		name, issue string
		recorded    bool
		reaches     bool
	}{
		{"a public issue's post with its list", rig.issue, true, true},
		{"a public issue's post without it", rig.issue, false, false},
		{"the private issue's post without it", rig.vaultIssue, false, true},
	} {
		for _, kind := range []string{"messages", "comments"} {
			t.Run(row.name+" among the "+kind, func(t *testing.T) {
				body := messageTo("role:" + role)
				if kind == "comments" {
					body = mentioning("role:" + role)
				}
				answer := insider.send(t, http.MethodPost, "/api/v2/issues/"+row.issue+"/"+kind, body)
				if answer.Code != http.StatusCreated {
					t.Fatalf("post to the role: %d %s, want 201", answer.Code, answer.Body.String())
				}
				post := decodeBody[struct {
					ID string `json:"id"`
				}](t, answer).ID
				if !row.recorded {
					seedExec(t, rig.database, "a post of a build before the list", `update delivery_intents set writer_projects = null where post_id = $1::uuid`, post)
				}
				rig.relayOnce(t, post)
				want := settledTry{State: "queued", Attempts: 1, Intent: "queued", NextTry: "none"}
				if row.reaches {
					want.State, want.Session, want.Intent = "sent", recipientInVault, "sent"
				}
				if got := rig.settledTry(t, post, role); got != want {
					t.Errorf("the post settles as %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestAStoredPostReachesOnlyASessionThatItsAuthorSees(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	target := "role:" + recipientVaultRole
	seedExec(t, rig.database, "a second private project", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('SEALED', 'Sealed', 'alice', 'alice', 'private')
	`)
	byToken := func(revoked bool, projects ...string) string {
		var id string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			insert into agent_tokens (owner, name, token_hash, prefix, projects, revoked_at)
			values ($1, 'of an earlier build', sha256(gen_random_uuid()::text::bytea), 'prefix', $2, case when $3 then now() end)
			returning id::text
		`, recipientInsider, projects, revoked).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return `{"kind":"user","id":"` + recipientInsider + `","act":{"token_id":"` + id + `"}}`
	}
	for _, row := range []struct {
		name, author         string
		reaches, reachesOpen bool
	}{
		{"a notice of the server", `{"kind":"system","id":"dispatch"}`, true, true},
		{"a member's post of an earlier build", `{"kind":"user","id":"` + recipientInsider + `"}`, false, true},
		{"an outsider's post of an earlier build", `{"kind":"user","id":"` + recipientOutside + `"}`, false, true},
		{"a limited member's post of an earlier build", `{"kind":"user","id":"` + recipientLimited + `"}`, false, true},
		{"a post by a member's token of two other projects", byToken(false, "OPEN", "SEALED"), false, true},
		{"a post by a member's revoked token of two other projects", byToken(true, "OPEN", "SEALED"), false, true},
		{"a post by a member's token of the project", byToken(false, "OPEN", "VAULT"), true, true},
		{"a post by a member's revoked token of the project", byToken(true, "OPEN", "VAULT"), true, true},
		{"a post by a member's token that is gone", `{"kind":"user","id":"` + recipientInsider +
			`","act":{"token_id":"00000000-0000-4000-8000-000000000000"}}`, false, false},
		{"a post that names no person", `{"kind":"session","id":"session-of-an-earlier-build"}`, false, true},
		{"a post by a member's agent that names no token", `{"kind":"session","id":"session-of-an-earlier-build","owner":"` + recipientInsider + `"}`, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var post string
			var recorded bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				insert into messages (issue_key, author, body, target) values ($1, $2::jsonb, 'A stored post.', $3)
				returning id::text, writer_recorded
			`, rig.issue, row.author, target).Scan(&post, &recorded); err != nil {
				t.Fatal(err)
			}
			if recorded {
				t.Fatal("the row records its writing credential, so it is no post of an earlier build")
			}
			requireReach := func(when string) {
				t.Helper()
				for session, want := range map[string]bool{recipientInVault: row.reaches, recipientInOpen: row.reachesOpen} {
					allowed, err := rig.served.postRecipientAccess(t.Context(),
						listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: post}, target, session)
					if err != nil || allowed != want {
						t.Errorf("%s it may reach %s = %t, %v; want %t", when, session, allowed, err, want)
					}
				}
			}
			requireReach("as stored")
			rig.tryAgain(t, rig.person(recipientInsider), post, "btw")
			requireReach("tried again by a member who sees both")
		})
	}
}
