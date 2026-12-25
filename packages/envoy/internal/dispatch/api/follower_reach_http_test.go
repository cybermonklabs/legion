package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestUnreachableFollowerWritesAreIndistinguishableAndLeaveNoRows(t *testing.T) {
	f := newFollowerReachFixture(t, false)
	private := liveRow(privateFollower, fakeSession{})
	private["roles"] = []string{privateFollowerRole}
	public := liveRow(publicFollower, fakeSession{})
	public["roles"] = []string{"legion-test-test-1-reviewer"}
	stopped := liveRow(stoppedFollower, fakeSession{})
	stopped["state"] = "stopped"
	listenerURL, _ := newReachHTTPListener(t, nil, []map[string]any{private, public}, []map[string]any{stopped}, map[string][]string{
		privateFollower: {privateTestProject},
		publicFollower:  {"TEST"},
		stoppedFollower: {privateTestProject},
	})
	f.handler, _, _ = newTestServer(t, testServerOptions{store: f.database, envoyURL: listenerURL})
	paths := f.writePaths()
	for _, route := range []struct {
		name     string
		path     string
		status   int
		isThread bool
	}{
		{"v1_ask", paths[0], http.StatusNoContent, false},
		{"v2_ask", paths[1], http.StatusOK, false},
		{"v1_thread", paths[2], http.StatusNoContent, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			state := func(session string) [3]int {
				t.Helper()
				asks, _, adds, _ := f.state(t, session)
				var threads int
				err := f.database.Pool.QueryRow(t.Context(), `select count(*) from comment_thread_follows where comment_id = $1 and session_id = $2`, f.root, session).Scan(&threads)
				if err != nil {
					t.Fatal(err)
				}
				return [3]int{asks, threads, adds}
			}
			put := func(session string) {
				t.Helper()
				r := f.change(t, http.MethodPut, route.path, session, followerReader)
				if r.Code != route.status {
					t.Fatalf("PUT for %s returned %d %s, want %d", session, r.Code, r.Body.String(), route.status)
				}
				if route.status == http.StatusOK {
					got := decodeBody[model.AskFollower](t, r)
					if got.SessionID != session || got.Since.IsZero() {
						t.Errorf("PUT for %s returned %+v, want acknowledgement with session ID and since", session, got)
					}
				} else if strings.TrimSpace(r.Body.String()) != "" {
					t.Errorf("PUT for %s returned body %s, want empty acknowledgement", session, r.Body.String())
				}
			}
			want := state(publicFollower)
			if route.isThread {
				want[1]++
			} else {
				want[0]++
			}
			want[2]++
			put(publicFollower)
			if got := state(publicFollower); got != want {
				t.Fatalf("reachable PUT left [ask rows, thread rows, add events] %v, want %v", got, want)
			}
			for _, session := range []string{privateFollower, stoppedFollower, unregisteredFollower} {
				t.Run(session, func(t *testing.T) {
					before := state(session)
					put(session)
					if got := state(session); got != before {
						t.Errorf("unreachable PUT changed [ask rows, thread rows, add events] from %v to %v", before, got)
					}
				})
			}
		})
	}
}

const (
	reachHTTPPrivateTitle = "Private reviewer title"
	reachHTTPPublicTitle  = "Public reviewer title"
	reachHTTPWideTopic    = "notifications.dispatch.>"
	reachHTTPKnownReader  = "reach-known-full-reader@example.com"
)

func newReachHTTPListener(t *testing.T, interests map[string][]string, live, stopped []map[string]any, projects map[string][]string) (string, *fakeListener) {
	t.Helper()
	behind, listener := newFakeListener(t, interests, live)
	upstream, err := url.Parse(behind)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	registered := make(map[string]map[string]any, len(live)+len(stopped))
	for _, rows := range [][]map[string]any{live, stopped} {
		for _, row := range rows {
			registered[row["session_id"].(string)] = row
		}
	}
	interestRevisions := make(map[string]uint64, len(interests))
	for id := range interests {
		interestRevisions[id] = 1
	}
	scopeRevision := func(id string) string { return "registration-" + id }
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const guardedRoute = "/v1/dispatch/subscribers/unsubscribe"
		scopeView := r.Method == http.MethodGet && r.URL.Query().Get("view") == "dispatch_reach"
		guardedRemoval := r.Method == http.MethodPost && r.URL.Path == guardedRoute
		if (scopeView || guardedRemoval) && r.Header.Get("Authorization") != "Bearer dispatch-test-account-token" {
			t.Errorf("%s %s did not use the test Dispatch service credential", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if scopeView {
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			row := registered[id]
			if row == nil {
				WriteJSON(w, http.StatusNotFound, map[string]string{"code": "dispatch_reach_not_found", "error": "no proved registration"})
				return
			}
			listener.mu.Lock()
			defer listener.mu.Unlock()
			// An old registered row without project evidence yields an unusable service response.
			WriteJSON(w, http.StatusOK, map[string]any{
				"session_id": id, "projects": projects[id], "roles": row["roles"], "revision": scopeRevision(id),
				"topics": append([]string{}, listener.interests[id]...), "interest_revision": interestRevisions[id],
			})
			return
		}
		if guardedRemoval {
			var input struct {
				OperationID      int64    `json:"operation_id"`
				SessionID        string   `json:"session_id"`
				Topics           []string `json:"topics"`
				ScopeRevision    string   `json:"scope_revision"`
				InterestRevision uint64   `json:"interest_revision"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode guarded unsubscribe: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			defer listener.mu.Unlock()
			listener.calls = append(listener.calls, unsubscribeCall{sessionID: input.SessionID, topics: input.Topics})
			held := listener.interests[input.SessionID]
			if input.OperationID <= 0 || projects[input.SessionID] == nil || input.ScopeRevision != scopeRevision(input.SessionID) ||
				input.InterestRevision == 0 || input.InterestRevision != interestRevisions[input.SessionID] || len(input.Topics) == 0 ||
				slices.ContainsFunc(input.Topics, func(topic string) bool { return !slices.Contains(held, topic) }) {
				t.Errorf("guarded unsubscribe did not match the current proof or interests: %+v", input)
				w.WriteHeader(http.StatusConflict)
				return
			}
			listener.interests[input.SessionID] = slices.DeleteFunc(held, func(topic string) bool { return slices.Contains(input.Topics, topic) })
			interestRevisions[input.SessionID]++
			WriteJSON(w, http.StatusOK, map[string]any{"applied": true, "operation_id": input.OperationID, "scope_revision": input.ScopeRevision})
			return
		}
		if sessionID, ok := strings.CutPrefix(r.URL.Path, "/v1/registry/"); ok && r.Method == http.MethodGet {
			for _, row := range live {
				if row["session_id"] == sessionID {
					WriteJSON(w, http.StatusOK, row)
					return
				}
			}
			if slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), "stopped") {
				for _, row := range stopped {
					if row["session_id"] == sessionID {
						WriteJSON(w, http.StatusOK, row)
						return
					}
				}
			}
			WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session", "state": "gone"})
			return
		}
		if sessionID, ok := strings.CutPrefix(r.URL.Path, "/v1/legion/agents/sessions/"); ok && r.Method == http.MethodGet {
			WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown legion agent " + sessionID})
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	return front.URL, listener
}

type reachHTTPSubscriberFixture struct {
	followerReachFixture
	listener *fakeListener
	document model.Artifact
	live     []map[string]any
}

func newReachHTTPSubscriberFixture(t *testing.T, publicExact bool) reachHTTPSubscriberFixture {
	t.Helper()
	f := newFollowerReachFixture(t, false)
	document := createProjectDocument(t, f.handler, "TEST", "Reach notes", "# Reach notes\n")
	private := liveRow(privateFollower, fakeSession{title: reachHTTPPrivateTitle})
	private["roles"] = []string{privateFollowerRole}
	public := liveRow(publicFollower, fakeSession{title: reachHTTPPublicTitle})
	public["roles"] = []string{"legion-test-test-1-reviewer"}
	live := []map[string]any{private, public}
	issueTopic := "notifications.dispatch.issue.TEST-1.>"
	documentTopic := "notifications.dispatch.document.TEST." + document.Slug + ".>"
	publicTopics := []string{reachHTTPWideTopic}
	if publicExact {
		publicTopics = []string{issueTopic, documentTopic}
	}
	listenerURL, listener := newReachHTTPListener(t, map[string][]string{
		privateFollower: {issueTopic, documentTopic},
		publicFollower:  publicTopics,
	}, live, nil, map[string][]string{privateFollower: {privateTestProject}, publicFollower: {"TEST"}})
	f.handler, _, _ = newTestServer(t, testServerOptions{store: f.database, envoyURL: listenerURL})
	return reachHTTPSubscriberFixture{f, listener, document, live}
}

func (f reachHTTPSubscriberFixture) paths(version string) []struct {
	name  string
	path  string
	topic string
} {
	return []struct {
		name  string
		path  string
		topic string
	}{
		{"issue", "/api/" + version + "/issues/TEST-1/subscribers", "notifications.dispatch.issue.TEST-1.>"},
		{"document", "/api/" + version + "/artifacts/" + f.document.ID + "/subscribers", "notifications.dispatch.document.TEST." + f.document.Slug + ".>"},
	}
}

func TestSubscriberAndKnownSessionReadsUseTheReachDecision(t *testing.T) {
	f := newReachHTTPSubscriberFixture(t, false)
	reachHTTPSeedRoster(t, f.followerReachFixture, f.live)
	f.mustFollow(t, f.writePaths()[0], privateFollower, followerOwner)
	for _, version := range []string{"v1", "v2"} {
		for _, route := range f.paths(version) {
			t.Run(version+"_"+route.name, func(t *testing.T) {
				read := func(actor string) *httptest.ResponseRecorder {
					t.Helper()
					r := dispatchRequest(t, f.handler, http.MethodGet, route.path, nil, actor)
					if r.Code != http.StatusOK {
						t.Fatalf("%s lists subscribers: %d %s", actor, r.Code, r.Body.String())
					}
					return r
				}
				rowsOf := func(r *httptest.ResponseRecorder) []subscriber {
					t.Helper()
					if version == "v1" {
						return decodeBody[[]subscriber](t, r)
					}
					p := decodeBody[page[subscriber]](t, r)
					if p.Total != len(p.Items) {
						t.Errorf("subscriber page total %d, want %d visible items", p.Total, len(p.Items))
					}
					return p.Items
				}
				owner := rowsOf(read(followerOwner))
				privateIndex := slices.IndexFunc(owner, func(row subscriber) bool { return row.SessionID == privateFollower })
				if len(owner) != 2 || privateIndex < 0 {
					t.Fatalf("owner subscribers = %+v, want public and private sessions", owner)
				}
				private := owner[privateIndex]
				if private.Title != reachHTTPPrivateTitle || !private.Removable || !slices.Equal(private.Topics, []string{route.topic}) {
					t.Fatalf("owner private subscriber = %+v, want titled session with exact removable interest %s", private, route.topic)
				}
				restricted := read(followerReader)
				rows := rowsOf(restricted)
				if strings.Contains(restricted.Body.String(), privateFollower) || strings.Contains(restricted.Body.String(), reachHTTPPrivateTitle) {
					t.Errorf("restricted subscriber response disclosed the private session: %s", restricted.Body.String())
				}
				if len(rows) != 1 || rows[0].SessionID != publicFollower || rows[0].Title != reachHTTPPublicTitle ||
					rows[0].Removable || rows[0].Via != reachHTTPWideTopic || !slices.Equal(rows[0].Topics, []string{reachHTTPWideTopic}) {
					t.Errorf("restricted subscribers = %+v, want only the public session on its broader interest", rows)
				}
			})
		}
	}
	reachHTTPSeedKnownReader(t, f.followerReachFixture)
	for _, route := range reachHTTPKnownPaths {
		t.Run(route.name, func(t *testing.T) {
			owner := route.read(t, f.handler, followerOwner, privateFollower, publicFollower)
			held := route.sessions(t, owner)
			if len(held) != 2 || held[0].SessionID != privateFollower || held[0].Title == nil || *held[0].Title != reachHTTPPrivateTitle ||
				held[1].SessionID != publicFollower || held[1].Title == nil || *held[1].Title != reachHTTPPublicTitle {
				t.Fatalf("owner lookup = %s, want both titled sessions", owner.Body.String())
			}
			missing := route.read(t, f.handler, reachHTTPKnownReader, unregisteredFollower)
			if got := route.sessions(t, missing); len(got) != 0 {
				t.Fatalf("absent session lookup = %s, want empty response", missing.Body.String())
			}
			guess := route.read(t, f.handler, reachHTTPKnownReader, privateFollower)
			if guess.Body.String() != missing.Body.String() {
				t.Errorf("guessed private follower lookup = %s, absent lookup = %s", guess.Body.String(), missing.Body.String())
			}
			batch := route.read(t, f.handler, reachHTTPKnownReader, privateFollower, publicFollower, unregisteredFollower)
			got := route.sessions(t, batch)
			if len(got) != 1 || got[0].SessionID != publicFollower || got[0].Title == nil || *got[0].Title != reachHTTPPublicTitle ||
				strings.Contains(batch.Body.String(), privateFollower) || strings.Contains(batch.Body.String(), reachHTTPPrivateTitle) {
				t.Errorf("restricted lookup = %s, want only the titled public session", batch.Body.String())
			}
		})
	}
}

type reachHTTPKnownRoute struct {
	name string
	path string
}

var reachHTTPKnownPaths = []reachHTTPKnownRoute{
	{"v1_known", "/api/v1/agents/known"},
	{"v2_known", "/api/v2/known-sessions"},
}

func (route reachHTTPKnownRoute) read(t *testing.T, handler http.Handler, actor string, ids ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := dispatchRequest(t, handler, http.MethodGet, route.path+"?"+url.Values{"id": ids}.Encode(), nil, actor)
	if r.Code != http.StatusOK {
		t.Fatalf("%s reads known sessions %v: %d %s", actor, ids, r.Code, r.Body.String())
	}
	return r
}

func (route reachHTTPKnownRoute) sessions(t *testing.T, r *httptest.ResponseRecorder) []knownSession {
	t.Helper()
	if route.name == "v1_known" {
		return decodeBody[knownSessions](t, r).Sessions
	}
	p := decodeBody[page[knownSession]](t, r)
	if p.Total != len(p.Items) {
		t.Errorf("known-session page total %d, want %d visible items", p.Total, len(p.Items))
	}
	return p.Items
}

func reachHTTPSeedKnownReader(t *testing.T, f followerReachFixture) {
	t.Helper()
	// Known-session routes require a full member. This member has no grant for PRIV.
	seedExec(t, f.database, "full member without private project access", `
		insert into people (email, member_kind) values ($1, 'full')`, reachHTTPKnownReader)
}

func reachHTTPSeedRoster(t *testing.T, f followerReachFixture, rows []map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "listener roster snapshot", `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() + interval '5 minutes')
		on conflict (id) do update
		set answered = excluded.answered, sessions = excluded.sessions,
		    sent_at = excluded.sent_at, expires_at = excluded.expires_at`, string(encoded))
}

func TestUnreachableUnsubscribeLeavesInterestAndEventsUntouched(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			f := newReachHTTPSubscriberFixture(t, true)
			for _, route := range f.paths(version) {
				t.Run(route.name, func(t *testing.T) {
					remove := func(id string) *httptest.ResponseRecorder {
						t.Helper()
						return dispatchRequest(t, f.handler, http.MethodDelete, route.path+"/"+id, nil, followerReader)
					}
					interest := func(id string) []string {
						t.Helper()
						f.listener.mu.Lock()
						defer f.listener.mu.Unlock()
						return slices.Clone(f.listener.interests[id])
					}
					eventCounts := func(id string) [2]int {
						t.Helper()
						var counts [2]int
						err := f.database.Pool.QueryRow(t.Context(), `
							select count(*) filter (where type = 'subscription.remove_requested'),
							       count(*) filter (where type = 'subscription.removed')
							from events where payload->>'session_id' = $1`, id).Scan(&counts[0], &counts[1])
						if err != nil {
							t.Fatal(err)
						}
						return counts
					}
					publicBefore := eventCounts(publicFollower)
					beforeCalls := len(f.listener.unsubscribeCalls())
					public := remove(publicFollower)
					if public.Code != http.StatusNoContent {
						t.Fatalf("public unsubscribe = %d %s, want 204", public.Code, public.Body.String())
					}
					calls := f.listener.unsubscribeCalls()
					if len(calls) != beforeCalls+1 || calls[beforeCalls].sessionID != publicFollower ||
						!slices.Equal(calls[beforeCalls].topics, []string{route.topic}) || slices.Contains(interest(publicFollower), route.topic) {
						t.Fatalf("public unsubscribe calls = %+v, remaining interest = %v, want removal of %s", calls, interest(publicFollower), route.topic)
					}
					if got, want := eventCounts(publicFollower), [2]int{publicBefore[0] + 1, publicBefore[1] + 1}; got != want {
						t.Fatalf("public unsubscribe left [request events, completions] %v, want %v", got, want)
					}
					missing := remove(unregisteredFollower)
					if code, _ := refusalOf(t, missing); missing.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
						t.Fatalf("absent unsubscribe = %d %s, want 404 SUBSCRIBER_NOT_FOUND", missing.Code, missing.Body.String())
					}
					privateBefore := interest(privateFollower)
					if !slices.Contains(privateBefore, route.topic) {
						t.Fatalf("test requires a private interest at %s, got %v", route.topic, privateBefore)
					}
					eventsBefore := eventCounts(privateFollower)
					beforeCalls = len(f.listener.unsubscribeCalls())
					private := remove(privateFollower)
					if private.Code != missing.Code || private.Body.String() != missing.Body.String() {
						t.Errorf("private unsubscribe = %d %s, absent unsubscribe = %d %s", private.Code, private.Body.String(), missing.Code, missing.Body.String())
					}
					if got := len(f.listener.unsubscribeCalls()); got != beforeCalls {
						t.Errorf("private unsubscribe sent %d listener mutations, want zero", got-beforeCalls)
					}
					if got := interest(privateFollower); !slices.Equal(got, privateBefore) {
						t.Errorf("private unsubscribe changed the interest row from %v to %v", privateBefore, got)
					}
					if got := eventCounts(privateFollower); got != eventsBefore {
						t.Errorf("private unsubscribe changed [request events, completions] from %v to %v", eventsBefore, got)
					}
				})
			}
		})
	}
}

const (
	reachHTTPRoleless          = "reach-roleless-private"
	reachHTTPRolelessStopped   = "reach-roleless-stopped"
	reachHTTPUnproved          = "reach-unproved-registration"
	reachHTTPRolelessTitle     = "Registered private session"
	reachHTTPRolelessStopTitle = "Stopped private session"
	reachHTTPUnprovedTitle     = "Session without proved scope"
)

func TestFollowerHTTPReadsRequireProvedRegistration(t *testing.T) {
	f := newFollowerReachFixture(t, false)
	public := liveRow(publicFollower, fakeSession{title: reachHTTPPublicTitle})
	private := liveRow(reachHTTPRoleless, fakeSession{title: reachHTTPRolelessTitle})
	stopped := liveRow(reachHTTPRolelessStopped, fakeSession{title: reachHTTPRolelessStopTitle})
	stopped["state"] = "stopped"
	unproved := liveRow(reachHTTPUnproved, fakeSession{title: reachHTTPUnprovedTitle})
	live := []map[string]any{public, private, unproved}
	listenerURL, _ := newReachHTTPListener(t, nil, live, []map[string]any{stopped}, map[string][]string{
		publicFollower:           {"TEST"},
		reachHTTPRoleless:        {privateTestProject},
		reachHTTPRolelessStopped: {privateTestProject},
	})
	handler, _, _ := newTestServer(t, testServerOptions{store: f.database, envoyURL: listenerURL})
	reachHTTPSeedRoster(t, f, live)
	for _, session := range []string{publicFollower, reachHTTPRoleless, reachHTTPRolelessStopped, reachHTTPUnproved} {
		seedExec(t, f.database, "existing ask follower", `
			insert into ask_followers (ask_id, session_id) values ($1, $2)`, f.askID, session)
		seedExec(t, f.database, "existing thread follower", `
			insert into comment_thread_follows (comment_id, session_id, follows) values ($1, $2, true)`, f.root, session)
	}

	for _, route := range []struct {
		name string
		path string
	}{
		{"v1_ask_followers", "/api/v1/asks/" + f.askID + "/followers"},
		{"v2_ask_thread", "/api/v2/asks/" + f.askID + "?include=thread"},
		{"v1_comment_followers", "/api/v1/comments/" + f.root + "/followers"},
		{"v2_comment_followers", "/api/v2/comments/" + f.root + "/followers"},
	} {
		t.Run(route.name, func(t *testing.T) {
			type followers struct {
				Followers []knownSession `json:"followers"`
			}
			read := func(actor string) ([]string, string) {
				t.Helper()
				r := dispatchRequest(t, handler, http.MethodGet, route.path, nil, actor)
				if r.Code != http.StatusOK {
					t.Fatalf("%s reads followers: %d %s", actor, r.Code, r.Body.String())
				}
				content := decodeBody[struct {
					followers
					Thread *followers `json:"thread"`
				}](t, r)
				entries := content.Followers
				if content.Thread != nil {
					entries = content.Thread.Followers
				}
				if entries == nil {
					t.Fatalf("%s read did not include a follower list: %s", actor, r.Body.String())
				}
				var ids []string
				for _, entry := range entries {
					ids = append(ids, entry.SessionID)
				}
				slices.Sort(ids)
				return ids, r.Body.String()
			}
			if owner, _ := read(followerOwner); !slices.Contains(owner, publicFollower) ||
				!slices.Contains(owner, reachHTTPRoleless) || !slices.Contains(owner, reachHTTPRolelessStopped) {
				t.Fatalf("owner followers = %v, want public, private live and private stopped controls", owner)
			} else if slices.Contains(owner, reachHTTPUnproved) {
				t.Errorf("owner followers disclosed a session without registration proof: %v", owner)
			}
			restricted, body := read(followerReader)
			if !slices.Equal(restricted, []string{publicFollower}) || strings.Contains(body, reachHTTPRolelessTitle) ||
				strings.Contains(body, reachHTTPRolelessStopTitle) || strings.Contains(body, reachHTTPUnprovedTitle) {
				t.Errorf("restricted followers = %s, want only the proved public session", body)
			}
		})
	}

	reachHTTPSeedKnownReader(t, f)
	for _, route := range reachHTTPKnownPaths {
		t.Run(route.name, func(t *testing.T) {
			ownerResponse := route.read(t, handler, followerOwner, publicFollower, reachHTTPRoleless, reachHTTPRolelessStopped)
			owner := route.sessions(t, ownerResponse)
			if len(owner) != 3 || owner[0].SessionID != publicFollower || owner[1].SessionID != reachHTTPRoleless ||
				owner[1].Title == nil || *owner[1].Title != reachHTTPRolelessTitle || owner[2].SessionID != reachHTTPRolelessStopped {
				t.Fatalf("authorized known-session lookup = %s, want public plus live and stopped private sessions", ownerResponse.Body.String())
			}
			publicResponse := route.read(t, handler, reachHTTPKnownReader, publicFollower)
			if allowed := route.sessions(t, publicResponse); len(allowed) != 1 || allowed[0].SessionID != publicFollower ||
				allowed[0].Title == nil || *allowed[0].Title != reachHTTPPublicTitle {
				t.Fatalf("public known-session lookup = %s, want one titled public session", publicResponse.Body.String())
			}
			missing := route.read(t, handler, reachHTTPKnownReader, unregisteredFollower)
			if got := route.sessions(t, missing); len(got) != 0 {
				t.Fatalf("absent known-session lookup = %s, want empty response", missing.Body.String())
			}
			for _, session := range []string{reachHTTPRoleless, reachHTTPRolelessStopped, reachHTTPUnproved} {
				r := route.read(t, handler, reachHTTPKnownReader, session)
				if r.Body.String() != missing.Body.String() {
					t.Errorf("lookup of %s returned %s; absent lookup returned %s", session, r.Body.String(), missing.Body.String())
				}
			}
			noProof := route.read(t, handler, followerOwner, reachHTTPUnproved)
			if noProof.Body.String() != missing.Body.String() {
				t.Errorf("owner lookup of an unproved registration returned %s; absent lookup returned %s", noProof.Body.String(), missing.Body.String())
			}
		})
	}
}
