package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	hiddenHolder       = "role-session-of-the-private-project"
	visibleHolder      = "role-session-of-the-public-project"
	hiddenHolderTitle  = "Title of the private role session"
	visibleHolderTitle = "Title of the public role session"
	insideDaemonToken  = "a-daemon-token-of-the-private-project"
	fullOutsider       = "bob"
	limitedOutsider    = "carol"
	secondOutsider     = "erin"
)

var holderOutsiders = []string{fullOutsider, limitedOutsider, secondOutsider}

var roleHolderReads = []string{
	"/api/v1/issues/{key}/role-holders",
	"/api/v2/issues/{key}/role-holder-set",
	"/api/v2/issues/{key}/role-holder-session-set",
}

// listReadsOf is how often a read of role holders asks which sessions its reader lists. Only a limited member's own
// session, which has no project, is found that way.
func listReadsOf(login string) int {
	if login == limitedOutsider {
		return 1
	}
	return 0
}

func newHiddenHolderRig(t *testing.T, serving testServerOptions) *privateProjectRig {
	t.Helper()
	rig := newPrivateProjectRig(t, serving)
	seedMember(t, rig.database, rig.deps, fullOutsider, "full", "")
	seedMember(t, rig.database, rig.deps, limitedOutsider, "restricted", brokerTestProject)
	rig.seedReader(t, followerReader{login: secondOutsider, kind: "full", project: secondPrivateProject})
	rig.broker.Says(insideDaemonToken, liveDaemonTokenOf(rig.caller.jkt, privateTestProject))
	for session, project := range map[string]string{hiddenHolder: privateTestProject, visibleHolder: brokerTestProject} {
		seedBroadcastSession(t, rig, session, project)
		answer := liveNamedToken(rig.caller.jkt)
		answer.Session, answer.Projects = session, []string{project}
		rig.broker.Says("a-token-of-"+session, answer)
	}
	return rig
}

func postAsHolder(t *testing.T, rig *privateProjectRig, issue, session, title, body string) {
	t.Helper()
	requireTaken(t, "post as "+session, rig.send(t, "a-token-of-"+session, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":  body,
		"actor": model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: title}},
	}), http.StatusCreated)
}

func publishHoldersInside(t *testing.T, rig *privateProjectRig, issue string, holders ...issueRoleHolderSetEntry) []issueRoleHolderSetRecord {
	t.Helper()
	response := rig.send(t, insideDaemonToken, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", map[string]any{"holders": holders})
	requireTaken(t, "publish the role holders of "+issue, response, http.StatusOK)
	return decodeBody[issueRoleHolderSet](t, response).Holders
}

func readRoleAnswerAs(t *testing.T, rig *privateProjectRig, path, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	requireTaken(t, path+" as "+login, response, http.StatusOK)
	return response
}

func requireNoHiddenHolder(t *testing.T, what, body string) {
	t.Helper()
	for _, secret := range []string{hiddenHolder, hiddenHolderTitle} {
		if strings.Contains(body, secret) {
			t.Errorf("%s names the hidden session by %q: %s", what, secret, body)
		}
	}
}

func rolesHeld(holders []issueRoleHolderSetRecord) []string {
	held := make([]string, len(holders))
	for index, holder := range holders {
		held[index] = holder.Role + " " + holder.Session
	}
	return held
}

func TestHiddenRoleHoldersLeaveTheCollaboratorAndHolderReads(t *testing.T) {
	t.Parallel()
	queries := &projectEventQueries{}
	rig := newHiddenHolderRig(t, testServerOptions{tracer: queries})
	changes := []struct {
		name, first, second string
		outside             []string
	}{
		{"a hidden architect gave way to a visible one", hiddenHolder, visibleHolder, []string{"architect " + visibleHolder}},
		{"a visible architect gave way to a hidden one", visibleHolder, hiddenHolder, []string{}},
	}
	issues := make([]string, len(changes))
	recorded := make([]map[string]time.Time, len(changes))
	paths := func(issue string) []string {
		reads := []string{"/api/v1/issues/" + issue + "/collaborators", "/api/v2/issues/" + issue + "/collaborators"}
		for _, read := range roleHolderReads {
			reads = append(reads, strings.Replace(read, "{key}", issue, 1))
		}
		return reads
	}
	for index, change := range changes {
		issue := rig.issue(t, brokerTestProject, change.name, nil)
		issues[index], recorded[index] = issue, map[string]time.Time{}
		postAsHolder(t, rig, issue, hiddenHolder, hiddenHolderTitle, "The first readable note.")
		postAsHolder(t, rig, issue, visibleHolder, visibleHolderTitle, "Another readable note.")
		for _, session := range []string{change.first, change.second} {
			held := publishHoldersInside(t, rig, issue, issueRoleHolderSetEntry{
				Role: "architect", Session: session, Claim: claimTokenOf(issue, "architect"), WorksStep: true,
			})
			if len(held) != 1 || held[0].Session != session {
				t.Fatalf("the publication answered %+v, want architect %s", held, session)
			}
			recorded[index][session] = held[0].RecordedAt
			awaitDatabasePast(t, rig.database, held[0].RecordedAt)
		}
	}
	awaitBackgroundWrites(t, rig.served)
	queries.take()
	public := map[string]string{}
	for index, change := range changes {
		for _, path := range paths(issues[index]) {
			public[path] = readRoleAnswerAs(t, rig, path, brokerTestPerson).Body.String()
			if !strings.Contains(public[path], change.second) {
				t.Errorf("with no private project, %s lost its architect: %s", path, public[path])
			}
			if body := readRoleAnswerAs(t, rig, path, fullOutsider).Body.String(); body != public[path] {
				t.Errorf("with no private project, two full members read %s apart: %s / %s", path, public[path], body)
			}
		}
	}
	if _, sessions := queries.take(); sessions != 0 {
		t.Errorf("with no private project, the reads asked %d times which sessions a full member sees, want none", sessions)
	}
	rig.makePrivate(t)

	for index, change := range changes {
		issue := issues[index]
		t.Run(change.name, func(t *testing.T) {
			for _, path := range paths(issue) {
				if body := readRoleAnswerAs(t, rig, path, brokerTestPerson).Body.String(); body != public[path] {
					t.Errorf("the private project's member reads %s as %s, want the public answer %s", path, body, public[path])
				}
			}
			inside := decodeBody[collaboratorsAnswer](t, readRoleAnswerAs(t, rig, paths(issue)[0], brokerTestPerson))
			if got := inside.sessionIDs(); !slices.Equal(got, []string{change.second, change.first}) {
				t.Fatalf("the member's agents are %v, want both architects, the current one first", got)
			}
			if replaced := inside.Agents[1].Legion; replaced == nil || replaced.ReplacedBy == nil || *replaced.ReplacedBy != change.second {
				t.Errorf("the member reads the replaced architect as %+v, want it replaced by %s", replaced, change.second)
			}
			for _, login := range holderOutsiders {
				t.Run(login, func(t *testing.T) {
					for _, path := range paths(issue) {
						queries.take()
						body := readRoleAnswerAs(t, rig, path, login).Body.String()
						if _, sessions := queries.take(); sessions != listReadsOf(login) {
							t.Errorf("%s asked %d times which sessions %s lists, want %d", path, sessions, login, listReadsOf(login))
						}
						requireNoHiddenHolder(t, path, body)
					}
					first := decodeBody[collaboratorsAnswer](t, readRoleAnswerAs(t, rig, paths(issue)[0], login))
					if got := first.sessionIDs(); !slices.Equal(got, []string{visibleHolder}) {
						t.Fatalf("the outsider's agents are %v, want the visible session alone", got)
					}
					agent := first.Agents[0]
					if agent.Title == nil || *agent.Title != visibleHolderTitle || !slices.Equal(agent.Reasons, []string{"posted"}) {
						t.Errorf("the visible session lost its title or its reason: %+v", agent)
					}
					if legion := agent.Legion; legion == nil || legion.Role != "architect" ||
						legion.StartedAt != timestampValue(recorded[index][visibleHolder]) || legion.ReplacedBy != nil || legion.ReplacedAt != nil {
						t.Errorf("the visible architect reads %+v, want its own start and no replacement", legion)
					}
					second := decodeBody[struct {
						Items []collaboratorV2 `json:"items"`
						Total int              `json:"total"`
					}](t, readRoleAnswerAs(t, rig, paths(issue)[1], login))
					sessions := []string{}
					for _, row := range second.Items {
						if row.Kind == "session" {
							sessions = append(sessions, row.SessionID)
						}
					}
					if !slices.Equal(sessions, []string{visibleHolder}) || second.Total != len(second.Items) {
						t.Errorf("the v2 page lists sessions %v in %d of %d rows, want the visible session alone and a total of the rows listed",
							sessions, len(second.Items), second.Total)
					}
					for _, path := range paths(issue)[2:] {
						answer := decodeBody[issueRoleHolderSet](t, readRoleAnswerAs(t, rig, path, login))
						if answer.Issue != issue || answer.Holders == nil || !slices.Equal(rolesHeld(answer.Holders), change.outside) {
							t.Errorf("%s answers %+v, want %s with %v", path, answer, issue, change.outside)
						}
					}
				})
			}
		})
	}
}

func TestAHiddenFoldHolderHasNoStandIn(t *testing.T) {
	t.Parallel()
	rig := newHiddenHolderRig(t, testServerOptions{})
	rig.makePrivate(t)
	issue := rig.issue(t, brokerTestProject, "Two sessions of one role", nil)
	publishHoldersInside(t, rig, issue,
		issueRoleHolderSetEntry{Role: "tester", Session: hiddenHolder, Claim: claimTokenOf(issue, "tester"), WorksStep: true},
		issueRoleHolderSetEntry{Role: "tester", Session: visibleHolder},
	)
	for index, inside := range [][]string{
		{"tester " + hiddenHolder}, {"tester " + hiddenHolder}, {"tester " + hiddenHolder, "tester " + visibleHolder},
	} {
		path := strings.Replace(roleHolderReads[index], "{key}", issue, 1)
		outside := []string{}
		if len(inside) == 2 {
			outside = []string{"tester " + visibleHolder}
		}
		if got := rolesHeld(decodeBody[issueRoleHolderSet](t, readRoleAnswerAs(t, rig, path, brokerTestPerson)).Holders); !slices.Equal(got, inside) {
			t.Errorf("the member reads %s as %v, want %v", path, got, inside)
		}
		for _, login := range holderOutsiders {
			answer := decodeBody[issueRoleHolderSet](t, readRoleAnswerAs(t, rig, path, login))
			if answer.Holders == nil || !slices.Equal(rolesHeld(answer.Holders), outside) {
				t.Errorf("%s reads %s as %+v, want %v", login, path, answer.Holders, outside)
			}
		}
	}
}

func TestRoleHolderWritesStoreHiddenSessionsAndLeaveThemOutOfTheAnswer(t *testing.T) {
	t.Parallel()
	rig := newHiddenHolderRig(t, testServerOptions{})
	rig.makePrivate(t)
	holders := []issueRoleHolder{{Role: "architect", Session: hiddenHolder}, {Role: "tester", Session: visibleHolder}}
	both := []string{"architect " + hiddenHolder, "tester " + visibleHolder}
	visible := []string{"tester " + visibleHolder}
	for _, route := range roleHolderReads {
		t.Run(route, func(t *testing.T) {
			issue := rig.issue(t, brokerTestProject, "Holders written through one route", nil)
			path := strings.Replace(route, "{key}", issue, 1)
			outside := func() *httptest.ResponseRecorder {
				return bearerRequest(t, rig.handler, http.MethodPut, path, map[string]any{"holders": holders, "actor": daemonSessionOf(brokerTestProject)})
			}
			inside := func() *httptest.ResponseRecorder {
				return rig.send(t, insideDaemonToken, http.MethodPut, path, map[string]any{"holders": holders})
			}
			for _, write := range []struct {
				name string
				send func() *httptest.ResponseRecorder
				want []string
			}{
				{"an outside daemon's new set", outside, visible},
				{"an outside daemon's repeat of the stored set", outside, visible},
				{"an inside daemon's proof of the stored set", inside, both},
				{"an inside daemon's repeat of the stored set", inside, both},
			} {
				response := write.send()
				requireTaken(t, write.name, response, http.StatusOK)
				body := response.Body.String()
				answer := decodeBody[issueRoleHolderSet](t, response)
				if answer.Issue != issue || !slices.Equal(rolesHeld(answer.Holders), write.want) {
					t.Errorf("%s answers %s, want %v", write.name, body, write.want)
				}
				for _, table := range []string{"issue_role_holders", "issue_role_session_holders"} {
					var stored []string
					if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(role || ' ' || session order by role) from `+table+` where issue_key = $1`,
						issue).Scan(&stored); err != nil || !slices.Equal(stored, both) {
						t.Errorf("after %s, %s holds %v (%v), want %v", write.name, table, stored, err, both)
					}
				}
			}
			var events int
			var whole bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*), coalesce(bool_and(payload->'holders' @> jsonb_build_array(
					jsonb_build_object('role', 'architect', 'session', $2::text), jsonb_build_object('role', 'tester', 'session', $3::text))), false)
				from events where issue_key = $1 and type = 'issue.role_holders_changed'
			`, issue, hiddenHolder, visibleHolder).Scan(&events, &whole); err != nil || events != 1 || !whole {
				t.Errorf("the writes left %d change events, naming both sessions: %t (%v), want one that names both", events, whole, err)
			}
		})
	}
}

type roleChange struct{ holders, previous []string }

func roleChangesIn(t *testing.T, issue string, events []feedEvent) []roleChange {
	t.Helper()
	var changes []roleChange
	for _, event := range events {
		if event.Type != "issue.role_holders_changed" || event.IssueKey == nil || *event.IssueKey != issue {
			continue
		}
		var payload struct {
			Key             string                     `json:"key"`
			Holders         []issueRoleHolderSetRecord `json:"holders"`
			PreviousHolders []issueRoleHolderSetRecord `json:"previous_holders"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s: %v", event.Payload, err)
		}
		if payload.Key != issue || payload.Holders == nil || payload.PreviousHolders == nil {
			t.Errorf("the change lost its key or answers no list: %s", event.Payload)
		}
		changes = append(changes, roleChange{rolesHeld(payload.Holders), rolesHeld(payload.PreviousHolders)})
	}
	return changes
}

// A list that replaces another changes only the entries that its writer can see, with this one exception: an entry of the
// role holders that stayed because the daemon cannot see its session could never be taken out.
func TestADaemonsRoleHolderListTakesOutTheHolderItCannotSee(t *testing.T) {
	t.Parallel()
	rig := newHiddenHolderRig(t, testServerOptions{})
	rig.makePrivate(t)
	hidden, shown := issueRoleHolder{Role: "architect", Session: hiddenHolder}, issueRoleHolder{Role: "tester", Session: visibleHolder}
	visible := []string{"tester " + visibleHolder}
	for _, route := range roleHolderReads {
		t.Run(route, func(t *testing.T) {
			issue := rig.issue(t, brokerTestProject, "A list that leaves out its hidden holder", nil)
			path := strings.Replace(route, "{key}", issue, 1)
			for _, write := range []struct {
				holders []issueRoleHolder
				stored  []string
			}{
				{[]issueRoleHolder{hidden, shown}, []string{"architect " + hiddenHolder, "tester " + visibleHolder}},
				{[]issueRoleHolder{shown}, visible},
			} {
				response := bearerRequest(t, rig.handler, http.MethodPut, path, map[string]any{"holders": write.holders, "actor": daemonSessionOf(brokerTestProject)})
				requireTaken(t, "publish the daemon's list", response, http.StatusOK)
				requireNoHiddenHolder(t, "the daemon's answer", response.Body.String())
				if held := rolesHeld(decodeBody[issueRoleHolderSet](t, response).Holders); !slices.Equal(held, visible) {
					t.Errorf("the daemon's answer holds %v, want %v", held, visible)
				}
				for _, table := range []string{"issue_role_holders", "issue_role_session_holders"} {
					var stored []string
					if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(role || ' ' || session order by role) from `+table+` where issue_key = $1`,
						issue).Scan(&stored); err != nil || !slices.Equal(stored, write.stored) {
						t.Errorf("%s holds %v (%v), want %v", table, stored, err, write.stored)
					}
				}
			}
			events := readRoleAnswerAs(t, rig, "/api/v1/issues/"+issue+"/events", fullOutsider)
			requireNoHiddenHolder(t, "the issue's events", events.Body.String())
			want := []roleChange{{visible, []string{}}, {visible, visible}}
			if got := roleChangesIn(t, issue, decodeBody[[]feedEvent](t, events)); !reflect.DeepEqual(got, want) {
				t.Errorf("the events answer the changes %v, want %v", got, want)
			}
		})
	}
}

func TestHiddenRoleHoldersLeaveTheirChangeEvents(t *testing.T) {
	t.Parallel()
	queries := &projectEventQueries{}
	rig := newHiddenHolderRig(t, testServerOptions{lifetime: t.Context(), tracer: queries})
	rig.makePrivate(t)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=role-holder-test", asUser(login)).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	readers := append([]string{brokerTestPerson}, holderOutsiders...)
	watchers := slices.DeleteFunc(slices.Clone(readers), func(login string) bool { return login == limitedOutsider })
	live := map[string]*socketClient{}
	for _, login := range watchers {
		live[login] = dial(login)
		subscribeEvents(t, live[login], "events", nil)
	}
	hidden, visible, none := []string{"architect " + hiddenHolder}, []string{"architect " + visibleHolder}, []string{}
	issues := map[string]struct{ inside, outside []roleChange }{}
	for _, change := range []struct {
		name            string
		sessions        []string
		inside, outside []roleChange
	}{
		{"a hidden architect gives way to a visible one", []string{hiddenHolder, visibleHolder},
			[]roleChange{{hidden, none}, {visible, hidden}}, []roleChange{{none, none}, {visible, none}}},
		{"a visible architect gives way to a hidden one", []string{visibleHolder, hiddenHolder},
			[]roleChange{{visible, none}, {hidden, visible}}, []roleChange{{visible, none}, {none, visible}}},
	} {
		issue := rig.issue(t, brokerTestProject, change.name, nil)
		issues[issue] = struct{ inside, outside []roleChange }{change.inside, change.outside}
		for _, session := range change.sessions {
			publishHoldersInside(t, rig, issue, issueRoleHolderSetEntry{Role: "architect", Session: session})
		}
	}
	marker := rig.issue(t, brokerTestProject, "End of the role changes", nil)
	check := func(t *testing.T, login, issue string, events []feedEvent) {
		t.Helper()
		want := issues[issue].outside
		if login == brokerTestPerson {
			want = issues[issue].inside
		}
		if got := roleChangesIn(t, issue, events); !reflect.DeepEqual(got, want) {
			t.Errorf("%s reads the role changes of %s as %v, want %v", login, issue, got, want)
		}
	}
	read := func(t *testing.T, login string, client *socketClient) {
		t.Helper()
		var events []feedEvent
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == marker {
				break
			}
			if login != brokerTestPerson {
				requireNoHiddenHolder(t, event.Type, string(frame.Event))
			}
			events = append(events, event)
		}
		for issue := range issues {
			check(t, login, issue, events)
		}
	}
	for _, login := range watchers {
		t.Run(login+"/live", func(t *testing.T) { read(t, login, live[login]) })
		t.Run(login+"/replay", func(t *testing.T) {
			client := dial(login)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("the replay left out events: %+v", start)
			}
			read(t, login, client)
		})
	}
	awaitBackgroundWrites(t, rig.served)
	for _, login := range readers {
		for issue := range issues {
			for _, version := range []string{"v1", "v2"} {
				t.Run(login+"/"+version+"/"+issue, func(t *testing.T) {
					path := "/api/" + version + "/issues/" + issue + "/events"
					queries.take()
					response := readRoleAnswerAs(t, rig, path, login)
					if _, sessions := queries.take(); sessions != listReadsOf(login) {
						t.Errorf("a page of two role changes asked %d times which sessions %s lists, want %d", sessions, login, listReadsOf(login))
					}
					if login != brokerTestPerson {
						requireNoHiddenHolder(t, path, response.Body.String())
					}
					var events []feedEvent
					if version == "v1" {
						events = decodeBody[[]feedEvent](t, response)
					} else {
						events = decodeBody[struct{ Items []feedEvent }](t, response).Items
					}
					check(t, login, issue, events)
				})
			}
		}
	}
}

func TestACollaboratorsTitleFollowsItsOwnProtection(t *testing.T) {
	t.Parallel()
	rig := newHiddenHolderRig(t, testServerOptions{})
	writeBroadcastSessionTitles(t, rig, privateTestProject, map[string]string{visibleHolder: hiddenHolderTitle})
	issue := rig.issue(t, brokerTestProject, "A visible session with a hidden title", nil)
	publishHoldersInside(t, rig, issue, issueRoleHolderSetEntry{Role: "architect", Session: visibleHolder})
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + issue + "/collaborators"
		if body := readRoleAnswerAs(t, rig, path, brokerTestPerson).Body.String(); !strings.Contains(body, visibleHolder) || !strings.Contains(body, hiddenHolderTitle) {
			t.Errorf("the member reads %s without the session or its title: %s", path, body)
		}
		for _, login := range holderOutsiders {
			body := readRoleAnswerAs(t, rig, path, login).Body.String()
			if !strings.Contains(body, visibleHolder) || strings.Contains(body, hiddenHolderTitle) {
				t.Errorf("%s reads %s as %s, want the session without the title it may not see", login, path, body)
			}
			if version == "v1" && !strings.Contains(body, `"title":null`) {
				t.Errorf("a hidden title reads apart from a session that has none: %s", body)
			}
		}
	}
}

func TestRoleHolderAnswersUseTheGrantsOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	publish := func(t *testing.T, rig *privateProjectRig, issue string) *httptest.ResponseRecorder {
		t.Helper()
		return bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", map[string]any{
			"holders": []issueRoleHolder{{Role: "architect", Session: hiddenHolder}, {Role: "tester", Session: visibleHolder}},
			"actor":   daemonSessionOf(brokerTestProject),
		})
	}
	for _, row := range []struct {
		name string
		send func(*testing.T, *privateProjectRig, string) *httptest.ResponseRecorder
	}{
		{"the collaborators", func(t *testing.T, rig *privateProjectRig, issue string) *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/collaborators", nil, fullOutsider)
		}},
		{"a repeat of the stored set", publish},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newHiddenHolderRig(t, testServerOptions{tracer: hook})
			issue := rig.issue(t, brokerTestProject, "Grants that change during a read", nil)
			requireTaken(t, "publish the set", publish(t, rig, issue), http.StatusOK)
			public := row.send(t, rig, issue)
			requireTaken(t, row.name+" with no private project", public, http.StatusOK)
			if body := public.Body.String(); !strings.Contains(body, hiddenHolder) || !strings.Contains(body, visibleHolder) {
				t.Fatalf("with no private project the answer lost a session: %s", body)
			}
			awaitBackgroundWrites(t, rig.served)
			hook.act = func() { rig.makePrivate(t) }
			hook.armed.Store(true)
			response := row.send(t, rig, issue)
			if !hook.ran.Load() {
				t.Fatal("the project did not become private between the request's two reads of its caller")
			}
			requireTaken(t, row.name+" once the project is private", response, http.StatusOK)
			requireNoHiddenHolder(t, row.name, response.Body.String())
			if !strings.Contains(response.Body.String(), visibleHolder) {
				t.Errorf("the answer lost the visible session: %s", response.Body.String())
			}
		})
	}
}
