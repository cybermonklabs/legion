package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	privateTitleProject = "VAULT"
	privateTitle        = "Private title canary for access checks"
	publicTitle         = "Public title control for access checks"
)

var privateTitleReaders = []struct {
	login string
	sees  bool
}{{"bob", false}, {"dan", false}, {"carol", true}}

func seedPrivateTitleProject(t *testing.T, h http.Handler, db *store.Store) {
	t.Helper()
	createTestProject(t, h, privateTitleProject)
	seedPeople(t, db, "bob", "carol", "dan")
	seedExec(t, db, "private project owned by alice", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	seedExec(t, db, "direct members carol and dan", `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('VAULT', 'person', 'carol', '{"kind":"user","id":"alice"}'), ('VAULT', 'person', 'dan', '{"kind":"user","id":"alice"}')`)
}

func revokePrivateTitleMembership(t *testing.T, db *store.Store) {
	t.Helper()
	seedExec(t, db, "revoke dan's membership", `delete from project_access where project_key = 'VAULT' and principal_kind = 'person' and principal = 'dan'`)
}

func createPrivateTitleIssue(t *testing.T, h http.Handler) string {
	t.Helper()
	response := dispatchRequest(t, h, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": privateTitleProject, "title": privateTitle, "spec": "Private spec",
	}, "alice")
	return requireCreatedIssue(t, response).Key
}

func requirePrivateTitle(t *testing.T, surface, body string, sees bool) {
	t.Helper()
	if strings.Contains(body, privateTitle) != sees {
		t.Errorf("%s: private title present = %t, want %t", surface, !sees, sees)
	}
}

func TestPrivateTitleGlobalEvents(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedPrivateTitleProject(t, rig.handler, rig.database)
	since := eventHead(t, rig.database)
	clients := make([]*socketClient, len(privateTitleReaders))
	for i, reader := range privateTitleReaders {
		clients[i] = rig.openBuild(t, gws.DefaultDialer, "dev", asUser(reader.login)).read()
		subscribeEvents(t, clients[i], "events", &since)
	}
	revokePrivateTitleMembership(t, rig.database)
	private := createPrivateTitleIssue(t, rig.handler)
	public := createInteractionIssue(t, rig.handler, "TEST", publicTitle, "Public spec")
	checkSocket := func(t *testing.T, client *socketClient, sees bool) {
		t.Helper()
		seen, titleSeen := false, false
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == private {
				seen = true
				titleSeen = titleSeen || strings.Contains(string(frame.Event), privateTitle)
			}
			if event.IssueKey != nil && *event.IssueKey == public.Key && strings.Contains(string(frame.Event), publicTitle) {
				break
			}
		}
		if seen != sees {
			t.Errorf("WebSocket private issue event present = %t, want %t", seen, sees)
		}
		if titleSeen != sees {
			t.Errorf("WebSocket private issue title present = %t, want %t", titleSeen, sees)
		}
	}
	for i, reader := range privateTitleReaders {
		t.Run(reader.login+"/live", func(t *testing.T) { checkSocket(t, clients[i], reader.sees) })
		t.Run(reader.login+"/replay", func(t *testing.T) {
			client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser(reader.login)).read()
			subscribeEvents(t, client, "events", &since)
			checkSocket(t, client, reader.sees)
		})
	}
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		for _, reader := range privateTitleReaders {
			t.Run(reader.login+route, func(t *testing.T) {
				response := dispatchRequest(t, rig.handler, http.MethodGet, route, nil, reader.login)
				body := response.Body.String()
				if response.Code != http.StatusOK || !strings.Contains(body, publicTitle) {
					t.Fatalf("public event control: status=%d, body=%s", response.Code, body)
				}
				requirePrivateTitle(t, route, body, reader.sees)
				if strings.Contains(body, private) != reader.sees {
					t.Errorf("%s: private issue event present = %t, want %t", route, !reader.sees, reader.sees)
				}
			})
		}
	}
	requirePrivateTitleAnonymous(t, rig.handler, "/api/v1/events/log", "/api/v2/events", "/ws/live")
}

func TestPrivateTitleInboxAndAnswers(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	seedPrivateTitleProject(t, h, db)
	issue := createPrivateTitleIssue(t, h)
	for _, login := range []string{"carol", "dan"} {
		open := func(question string) string {
			t.Helper()
			response := dispatchRequest(t, h, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": question}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("open ask: %d %s", response.Code, response.Body)
			}
			id := decodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
			response = dispatchRequest(t, h, http.MethodPut, "/api/v1/asks/"+id+"/asked-of", map[string]any{"asked_of": login}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("hand ask to %s: %d %s", login, response.Code, response.Body)
			}
			return id
		}
		id := open("Question to answer as " + login)
		response := dispatchRequest(t, h, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "My answer"}, login)
		if response.Code != http.StatusOK {
			t.Fatalf("answer as %s: %d %s", login, response.Code, response.Body)
		}
		open("Question still delivered to " + login)
	}
	const assigned = "/api/v1/inbox?assignee=me"
	const answers = "/api/v1/me/answers"
	const answersV2 = "/api/v2/me/answers"
	for _, route := range []string{assigned, answers, answersV2} {
		response := dispatchRequest(t, h, http.MethodGet, route, nil, "dan")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), privateTitle) {
			t.Fatalf("dan's pre-revocation control for %s: %d %s", route, response.Code, response.Body)
		}
	}
	revokePrivateTitleMembership(t, db)
	for _, route := range []string{"/api/v1/inbox", answers, answersV2, assigned} {
		for _, reader := range privateTitleReaders {
			t.Run(reader.login+route, func(t *testing.T) {
				response := dispatchRequest(t, h, http.MethodGet, route, nil, reader.login)
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body)
				}
				body := response.Body.String()
				requirePrivateTitle(t, route, body, reader.sees)
				if found := strings.Contains(body, issue) || strings.Contains(body, "Question "); found != reader.sees {
					t.Errorf("%s: private issue or question present = %t, want %t", route, found, reader.sees)
				}
			})
		}
	}
	requirePrivateTitleAnonymous(t, h, "/api/v1/inbox", answers, answersV2)
}

func TestPrivateTitleLegionBoard(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedPrivateTitleProject(t, rig.handler, rig.database)
	nameLegionDaemon(t, rig.handler, privateTitleProject, "http://legion-vault.internal:13370")
	seedLegionBoard(t, rig.database, privateTitleProject, time.Now())
	seedExec(t, rig.database, "private board card title", `update issues set title = $1 where key = 'VAULT-4'`, privateTitle)
	existing := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("dan")).read()
	existing.send(t, deliverySubscribe("board", legionView(privateTitleProject)))
	requirePrivateTitle(t, "Dan's board before revocation", string(existing.snapshot(t, "board").Body), true)
	revokePrivateTitleMembership(t, rig.database)
	routes := []string{"/api/v1/projects/VAULT/legion/board", "/api/v2/projects/VAULT/legion/board"}
	for _, reader := range privateTitleReaders {
		for _, route := range routes {
			t.Run(reader.login+route, func(t *testing.T) {
				response := dispatchRequest(t, rig.handler, http.MethodGet, route, nil, reader.login)
				want := http.StatusNotFound
				if reader.sees {
					want = http.StatusOK
				}
				if response.Code != want {
					t.Errorf("board status=%d, want %d", response.Code, want)
				}
				requirePrivateTitle(t, route, response.Body.String(), reader.sees)
			})
		}
		t.Run(reader.login+"/socket", func(t *testing.T) {
			client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser(reader.login)).read()
			client.send(t, deliverySubscribe("board", legionView(privateTitleProject)))
			switch frame := client.next(t, "the board response").(type) {
			case DeliveryLiveSnapshot:
				requirePrivateTitle(t, "WebSocket Legion board", string(frame.Body), reader.sees)
				if !reader.sees {
					t.Error("board snapshot sent to a non-member")
				}
			case LiveError:
				if reader.sees || frame.Code != "PROJECT_NOT_FOUND" {
					t.Errorf("board refusal = %#v", frame)
				}
			default:
				t.Errorf("unexpected board frame %T", frame)
			}
		})
	}
	renameIssue(t, rig.handler, "VAULT-4", "A new title after revocation")
	existing.refusal(t, "board", "PROJECT_NOT_FOUND")
	requirePrivateTitleAnonymous(t, rig.handler, routes...)
}

func requirePrivateTitleAnonymous(t *testing.T, h http.Handler, routes ...string) {
	t.Helper()
	for _, route := range routes {
		response := dispatchRequest(t, h, http.MethodGet, route, nil, "")
		if response.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s: status=%d, want 401", route, response.Code)
		}
		requirePrivateTitle(t, route, response.Body.String(), false)
	}
}
