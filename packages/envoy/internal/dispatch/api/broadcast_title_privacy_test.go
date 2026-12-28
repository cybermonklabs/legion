package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestBroadcastTitlesFollowTheCurrentReader(t *testing.T) {
	t.Parallel()
	const (
		included      = "broadcast-hidden-title-recipient"
		excluded      = "broadcast-hidden-title-exclusion"
		readable      = "broadcast-readable-title-exclusion"
		includedTitle = "Unreadable broadcast recipient title"
		excludedTitle = "Unreadable broadcast exclusion title"
		readableTitle = "Readable stored broadcast title"
		listenerTitle = "Readable listener broadcast title"
	)
	const sessions = `[
		{"session_id":"broadcast-hidden-title-recipient","title":"Unreadable broadcast recipient title","capabilities":["steer"]},
		{"session_id":"broadcast-hidden-title-exclusion","title":"Unreadable broadcast exclusion title","capabilities":["aside"]},
		{"session_id":"broadcast-readable-title-exclusion","title":"Readable listener broadcast title","capabilities":["aside"]}
	]`
	for _, caller := range []struct {
		name         string
		kind         string
		private      bool
		wantHidden   string
		wantReadable string
	}{
		{"limited-member", "restricted", true, "", readableTitle},
		{"full-member-without-private-project", "full", true, "", readableTitle},
		{"unrestricted-all-public", "full", false, excludedTitle, listenerTitle},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := newBroadcastListener(t, sessions)
			rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
			for _, session := range []string{included, excluded, readable} {
				seedBroadcastSession(t, rig, session, brokerTestProject)
			}
			writeBroadcastSessionTitles(t, rig, privateTestProject, map[string]string{included: includedTitle, excluded: excludedTitle})
			writeBroadcastSessionTitles(t, rig, brokerTestProject, map[string]string{readable: readableTitle})
			if caller.private {
				rig.makePrivate(t)
			}
			seedMember(t, rig.database, rig.deps, "bob", caller.kind, brokerTestProject)
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					path := "/api/" + version + "/broadcasts"
					send := func(ids []string, key string) *httptest.ResponseRecorder {
						t.Helper()
						return keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{
							"body": "Report status.", "delivery": "steer", "session_ids": ids,
						}, "bob", key)
					}
					noHiddenTitles := func(response *httptest.ResponseRecorder) {
						t.Helper()
						if !caller.private {
							return
						}
						for _, title := range []string{includedTitle, excludedTitle} {
							if strings.Contains(response.Body.String(), title) {
								t.Errorf("answer exposes the unreadable title %q: %s", title, response.Body.String())
							}
						}
					}
					var original broadcastResponse
					for attempt := range 2 {
						response := send([]string{included, excluded, readable}, "broadcast-title-"+version)
						requireTaken(t, "send the visible selection", response, http.StatusCreated)
						noHiddenTitles(response)
						got := decodeBody[broadcastResponse](t, response)
						if len(got.Recipients) != 1 || got.Recipients[0].SessionID != included ||
							got.Recipients[0].Message.Target == nil || *got.Recipients[0].Message.Target != "session:"+included {
							t.Fatalf("visible recipient was not retained: %s", response.Body.String())
						}
						if len(got.Excluded) != 2 || got.Excluded[0].SessionID != excluded ||
							got.Excluded[0].Title != caller.wantHidden || got.Excluded[0].Reason != "does not advertise steer" ||
							got.Excluded[1].SessionID != readable || got.Excluded[1].Title != caller.wantReadable ||
							got.Excluded[1].Reason != "does not advertise steer" {
							t.Errorf("exclusions do not retain exactly the readable titles: %s", response.Body.String())
						}
						if attempt == 0 {
							original = got
						} else if !replayed(response) || got.ID != original.ID ||
							got.Recipients[0].Message.ID != original.Recipients[0].Message.ID ||
							!slices.Equal(got.Excluded, original.Excluded) {
							t.Errorf("keyed repeat changed the broadcast or its exclusions: first=%#v repeat=%s", original, response.Body.String())
						}
					}
					empty := send([]string{excluded, readable}, "broadcast-title-empty-"+version)
					requireTaken(t, "refuse a selection with no supported delivery", empty, http.StatusBadRequest)
					noHiddenTitles(empty)
					name := excluded
					if caller.wantHidden != "" {
						name = caller.wantHidden
					}
					for _, wording := range []string{`"code":"BROADCAST_EMPTY"`, name + " does not advertise steer", caller.wantReadable + " does not advertise steer"} {
						if !strings.Contains(empty.Body.String(), wording) {
							t.Errorf("empty selection omits %q: %s", wording, empty.Body.String())
						}
					}
				})
			}
		})
	}
}

func TestAKeptBroadcastRefusalFollowsTheTitlesProject(t *testing.T) {
	t.Parallel()
	const session, title, reader = "broadcast-public-session-private-title", "A title that becomes private", "broadcast-reader@example.com"
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+session+`","title":"`+title+`","capabilities":["aside"]}]`)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	seedBroadcastSession(t, rig, session, brokerTestProject)
	writeBroadcastSessionTitles(t, rig, privateTestProject, map[string]string{session: title})
	seedMember(t, rig.database, rig.deps, reader, "full", "")
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/broadcasts"
			send := func(key string) *httptest.ResponseRecorder {
				return keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"body": "Report status.", "delivery": "steer", "session_ids": []string{session},
				}, reader, key)
			}
			key := "title-refusal-" + version
			first := send(key)
			if first.Code != http.StatusBadRequest || replayed(first) || !strings.Contains(first.Body.String(), title) {
				t.Fatalf("first refusal: %d %s", first.Code, first.Body)
			}
			again := send(key)
			if again.Code != first.Code || !replayed(again) || again.Body.String() != first.Body.String() {
				t.Fatalf("readable repeat: %d %s; want %s", again.Code, again.Body, first.Body)
			}
			rig.makePrivate(t)
			hidden := send(key)
			if hidden.Code != first.Code || !replayed(hidden) || hidden.Body.String() != withheldAnswer("BROADCAST_EMPTY") {
				t.Fatalf("hidden title repeat: %d %s", hidden.Code, hidden.Body)
			}
			fresh := send(key + "-new")
			if fresh.Code != http.StatusBadRequest || strings.Contains(fresh.Body.String(), title) ||
				!strings.Contains(fresh.Body.String(), session+" does not advertise steer") {
				t.Fatalf("fresh refusal with a visible session: %d %s", fresh.Code, fresh.Body)
			}
			accessWrite(t, rig.database, "make the title public again", func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, privateTestProject, model.ProjectPublic,
					model.Actor{Kind: "user", ID: brokerTestPerson}, nil)
				return err
			})
		})
	}
}

func seedBroadcastSession(t *testing.T, rig *privateProjectRig, session, project string) {
	t.Helper()
	seedExec(t, rig.database, "session "+session, `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, session, project)
}

// A title takes its writing credential's project only where that credential is held to one, as a session's broker token
// is; a full member's personal token is held to none, whatever it lists.
func writeBroadcastSessionTitles(t *testing.T, rig *privateProjectRig, project string, titles map[string]string) {
	t.Helper()
	issue := rig.issue(t, project, "Broadcast title writer", nil)
	for session, title := range titles {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Session, answer.Projects = session, []string{project}
		token := "a-title-writer-of-" + session
		rig.broker.Says(token, answer)
		written := rig.send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body":  "A titled session's note.",
			"actor": model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: title}},
		})
		requireTaken(t, "write the session's title", written, http.StatusCreated)
	}
}

func requireBroadcastExcluding(
	t *testing.T, what string, response *httptest.ResponseRecorder, recipient string, want []broadcastExclusion,
) broadcastResponse {
	t.Helper()
	requireTaken(t, what, response, http.StatusCreated)
	got := decodeBody[broadcastResponse](t, response)
	if !equalStrings(sendTargets(got), []string{recipient}) {
		t.Fatalf("%s: recipients are not %s alone: %s", what, recipient, response.Body.String())
	}
	excluded := decodeBody[struct {
		Excluded []broadcastExclusion `json:"excluded"`
	}](t, response).Excluded
	if !slices.Equal(excluded, want) {
		t.Errorf("%s: excluded = %#v, want %#v", what, excluded, want)
	}
	return got
}

func TestARepeatedBroadcastAnswersAHiddenSessionAsAMissingOne(t *testing.T) {
	t.Parallel()
	const (
		visible = "broadcast-repeat-visible"
		hidden  = "broadcast-repeat-hidden"
		missing = "broadcast-repeat-missing"
	)
	const sessions = `[
		{"session_id":"broadcast-repeat-visible","title":"Visible broadcast session","capabilities":["steer"]},
		{"session_id":"broadcast-repeat-hidden","title":"Hidden broadcast session","capabilities":["steer"]}
	]`
	want := []broadcastExclusion{
		{SessionID: hidden, Reason: contracts.NoLiveSession},
		{SessionID: missing, Reason: contracts.NoLiveSession},
	}
	for _, kind := range []string{"restricted", "full"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			listener, _ := newBroadcastListener(t, sessions)
			rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
			seedBroadcastSession(t, rig, visible, brokerTestProject)
			seedBroadcastSession(t, rig, hidden, privateTestProject)
			rig.makePrivate(t)
			seedMember(t, rig.database, rig.deps, "bob", kind, brokerTestProject)
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					send := func() *httptest.ResponseRecorder {
						t.Helper()
						return keyedRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/broadcasts", map[string]any{
							"body": "Report status.", "delivery": "steer", "session_ids": []string{visible, hidden, missing},
						}, "bob", "broadcast-repeat-"+version)
					}
					first := requireBroadcastExcluding(t, "first send", send(), visible, want)
					response := send()
					repeat := requireBroadcastExcluding(t, "keyed repeat", response, visible, want)
					if !replayed(response) || repeat.ID != first.ID {
						t.Errorf("the repeat did not answer broadcast %s: %s", first.ID, response.Body.String())
					}
				})
			}
		})
	}
}

func TestARepeatedBroadcastAnswersASessionHiddenSinceAsAMissingOne(t *testing.T) {
	t.Parallel()
	const (
		visible = "broadcast-since-visible"
		hidden  = "broadcast-since-hidden"
		missing = "broadcast-since-missing"
		title   = "Broadcast session hidden since"
		reader  = "bob@example.com"
	)
	const sessions = `[
		{"session_id":"broadcast-since-visible","title":"Visible broadcast session","capabilities":["steer"]},
		{"session_id":"broadcast-since-hidden","title":"Broadcast session hidden since","capabilities":["aside"]}
	]`
	for _, kind := range []string{"restricted", "full"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			listener, _ := newBroadcastListener(t, sessions)
			rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
			seedBroadcastSession(t, rig, visible, brokerTestProject)
			seedBroadcastSession(t, rig, hidden, privateTestProject)
			writeBroadcastSessionTitles(t, rig, privateTestProject, map[string]string{hidden: title})
			rig.makePrivate(t)
			seedMember(t, rig.database, rig.deps, reader, kind, brokerTestProject)
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					send := func() *httptest.ResponseRecorder {
						t.Helper()
						return keyedRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/broadcasts", map[string]any{
							"body": "Report status.", "delivery": "steer", "session_ids": []string{visible, hidden, missing},
						}, reader, "broadcast-since-"+version)
					}
					seedMember(t, rig.database, rig.deps, reader, kind, privateTestProject)
					first := requireBroadcastExcluding(t, "send while the session is visible", send(), visible, []broadcastExclusion{
						{SessionID: hidden, Title: title, Reason: "does not advertise steer"},
						{SessionID: missing, Reason: contracts.NoLiveSession},
					})
					accessWrite(t, rig.database, "take the reader off the private project", func(tx pgx.Tx) error {
						_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject,
							access.PrincipalPerson, reader, model.Actor{Kind: "user", ID: brokerTestPerson})
						return err
					})
					response := send()
					repeat := requireBroadcastExcluding(t, "repeat once the session is hidden", response, visible, []broadcastExclusion{
						{SessionID: hidden, Reason: contracts.NoLiveSession},
						{SessionID: missing, Reason: contracts.NoLiveSession},
					})
					if !replayed(response) || repeat.ID != first.ID {
						t.Errorf("the repeat did not answer broadcast %s: %s", first.ID, response.Body.String())
					}
				})
			}
		})
	}
}
