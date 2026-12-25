package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	followerReader       = "follower-reader@example.com"
	followerOwner        = "follower-owner@example.com"
	privateFollower      = "priv-held-session"
	daemonFollower       = "legion-daemon:TEST"
	claimKeyFollower     = "priv-claim-key-session"
	stoppedFollower      = "priv-stopped-session"
	publicFollower       = "test-held-session"
	unregisteredFollower = "never-registered-session"
	privateFollowerRole  = "legion-priv-priv-1-reviewer"
)

type followerReachFixture struct {
	handler                     http.Handler
	database                    *store.Store
	server                      *server
	clockOffset                 *atomic.Int64
	registryUnavailable         *atomic.Bool
	sessionReadUnavailable      *atomic.Bool
	publicFollowerClaimsPrivate *atomic.Bool
	askID                       string
	askV2ID                     string
	root                        string
}

func newFollowerReachFixture(t *testing.T, rosterUnavailable bool) followerReachFixture {
	t.Helper()
	return newFollowerReachFixtureWithRoles(t, rosterUnavailable, privateFollowerRole, "legion-test-test-1-reviewer")
}

func newFollowerReachFixtureWithRoles(t *testing.T, rosterUnavailable bool, privateRole, publicRole string) followerReachFixture {
	t.Helper()
	listener := newQueueingListener(t, map[string]fakeSession{
		stoppedFollower: {stopped: true},
	})
	behind, err := url.Parse(listener.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	registryUnavailable := new(atomic.Bool)
	sessionReadUnavailable := new(atomic.Bool)
	publicFollowerClaimsPrivate := new(atomic.Bool)
	live := map[string]map[string]any{
		privateFollower:  liveRow(privateFollower, fakeSession{}),
		publicFollower:   liveRow(publicFollower, fakeSession{}),
		claimKeyFollower: liveRow(claimKeyFollower, fakeSession{}),
	}
	live[privateFollower]["roles"] = []string{privateRole}
	live[publicFollower]["roles"] = []string{publicRole}
	live[claimKeyFollower]["roles"] = []string{"PRIV.lead-reviewer"}
	privateClaimRow := liveRow(publicFollower, fakeSession{})
	privateClaimRow["roles"] = []string{"PRIV.lead-reviewer"}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("view") == listenerwire.SessionReachView {
			if registryUnavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			session, ok := strings.CutPrefix(r.URL.Path, "/v1/registry/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			row := live[session]
			if session == publicFollower && sessionReadUnavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if session == publicFollower && publicFollowerClaimsPrivate.Load() {
				row = privateClaimRow
			}
			if row == nil && session != stoppedFollower {
				WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeDispatchReachNotFound, Error: "no proved registration"})
				return
			}
			roles, _ := row["roles"].([]string)
			projects := []string{privateTestProject}
			if session == publicFollower && !publicFollowerClaimsPrivate.Load() {
				projects = []string{"TEST"}
			}
			WriteJSON(w, http.StatusOK, listenerwire.SessionReach{
				SessionID: session, Revision: "registration-" + session, Projects: projects, Roles: append([]string{}, roles...),
				Topics: []string{},
			})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
			if rosterUnavailable {
				w.WriteHeader(http.StatusServiceUnavailable)
			} else {
				_ = json.NewEncoder(w).Encode([]map[string]any{live[privateFollower], live[publicFollower], live[claimKeyFollower]})
			}
			return
		}
		if session, ok := strings.CutPrefix(r.URL.Path, "/v1/registry/"); ok && r.Method == http.MethodGet && live[session] != nil {
			if session == publicFollower {
				switch {
				case sessionReadUnavailable.Load():
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				case publicFollowerClaimsPrivate.Load():
					_ = json.NewEncoder(w).Encode(privateClaimRow)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(live[session])
			return
		}
		if session, ok := strings.CutPrefix(r.URL.Path, "/v1/legion/agents/sessions/"); ok && r.Method == http.MethodGet {
			if registryUnavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if session == daemonFollower {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: "session_id is invalid"})
			} else if session == stoppedFollower {
				_ = json.NewEncoder(w).Encode(listenerwire.LegionAgentAnswer{LegionAgent: listenerwire.LegionAgent{RoleToken: privateFollowerRole}})
			} else {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: "unknown legion agent " + session})
			}
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	offset := new(atomic.Int64)
	testClock := clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: front.URL, clock: testClock})
	issue := createInteractionIssue(t, handler, "TEST", "A public issue", "before")
	createInteractionIssue(t, handler, privateTestProject, "A private issue", "before")
	seedExec(t, database, "project member kinds", `insert into people (email, member_kind)
		values ($1, 'full'), ($2, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, followerOwner, followerReader)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, privateTestProject, followerOwner, by); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, privateTestProject, model.ProjectPrivate, by); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, "TEST", access.PrincipalPerson, followerReader, by); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	askID := createChangeableAsk(t, handler, issue.Key).ID
	askV2ID := createChangeableAsk(t, handler, issue.Key).ID
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "Which release?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("post root comment: %d %s", created.Code, created.Body.String())
	}
	return followerReachFixture{
		handler: handler, database: database, server: served, registryUnavailable: registryUnavailable,
		clockOffset:            offset,
		sessionReadUnavailable: sessionReadUnavailable, publicFollowerClaimsPrivate: publicFollowerClaimsPrivate,
		askID: askID, askV2ID: askV2ID, root: decodeBody[model.Comment](t, created).ID,
	}
}

func TestFollowerControllerRoleUsesTheDaemonsProjectName(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	for _, key := range []string{privateTestProject, "TEST"} {
		if _, err := legion.PutSettings(t.Context(), f.database.Pool, key, "http://localhost/state", model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	seedExec(t, f.database, "controller project names", `insert into legion_observations (project, issue_key, field, value)
		values ($1, $2, $3, '{"project":"Another/Daemon"}'), ('TEST', $2, $3, '{"project":123}')`,
		privateTestProject, legion.AdmissionKey, legion.FieldSettings)
	mapping, err := legion.ReadControllerRoles(t.Context(), f.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mapping["legion-anotherdaemon-controller"], []string{privateTestProject}) ||
		len(mapping["legion-priv-controller"]) != 0 || len(mapping["legion-123-controller"]) != 0 {
		t.Errorf("controller mappings = %v, want only the daemon's recorded name", mapping)
	}
}

func (f followerReachFixture) writePaths() []string {
	return []string{"/api/v1/asks/" + f.askID, "/api/v2/asks/" + f.askV2ID, "/api/v1/comments/" + f.root}
}

func (f followerReachFixture) change(t *testing.T, method, path, session, actor string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, f.handler, method, path+"/followers/"+session, nil, actor)
}

func (f followerReachFixture) mustFollow(t *testing.T, path, session, actor string) {
	t.Helper()
	r := f.change(t, http.MethodPut, path, session, actor)
	if r.Code != http.StatusNoContent && r.Code != http.StatusOK {
		t.Fatalf("%s follows %s on %s: %d %s", actor, session, path, r.Code, r.Body.String())
	}
	if strings.HasPrefix(path, "/api/v2/") && (r.Code != http.StatusOK || decodeBody[model.AskFollower](t, r).SessionID != session) {
		t.Fatalf("v2 follow did not return %s: %d %s", session, r.Code, r.Body.String())
	}
}

func (f followerReachFixture) state(t *testing.T, session string) (int, int, int, int) {
	t.Helper()
	var asks, threads, adds, removes int
	if err := f.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from ask_followers where ask_id in ($1, $4) and session_id = $3),
		(select count(*) from comment_thread_follows where comment_id = $2 and session_id = $3 and follows),
		(select count(*) from events where type in ('ask.follower_added', 'thread.follower_added') and payload->>'session_id' = $3),
		(select count(*) from events where type in ('ask.follower_removed', 'thread.follower_removed') and payload->>'session_id' = $3)`,
		f.askID, f.root, session, f.askV2ID).Scan(&asks, &threads, &adds, &removes); err != nil {
		t.Fatal(err)
	}
	return asks, threads, adds, removes
}

func TestAFollowAcknowledgesHiddenAndUnknownSessionsWithoutChangingThem(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	for _, session := range []string{privateFollower, stoppedFollower, claimKeyFollower, publicFollower, unregisteredFollower} {
		for _, path := range f.writePaths() {
			f.mustFollow(t, path, session, followerReader)
		}
		want := [3]int{}
		if session == publicFollower {
			want = [3]int{2, 1, 3}
		}
		if a, th, adds, _ := f.state(t, session); [3]int{a, th, adds} != want {
			t.Errorf("follow of %s saved ask=%d thread=%d adds=%d; want %v", session, a, th, adds, want)
		}
	}
}

func TestFollowerReaderNeedsRegistrationProofForItsOwnSession(t *testing.T) {
	t.Parallel()
	for _, outage := range []bool{false, true} {
		f := newFollowerReachFixture(t, false)
		f.registryUnavailable.Store(outage)
		hidden, err := f.server.hiddenSessionsOf(t.Context(), []string{privateFollower, unregisteredFollower}, func(context.Context) (model.Viewer, error) {
			return model.Viewer{Session: privateFollower, Sees: []string{privateTestProject}}, nil
		})
		if err != nil || hidden[privateFollower] != outage || !hidden[unregisteredFollower] {
			t.Errorf("hidden followers with registration outage=%t: (%v, %v)", outage, hidden, err)
		}
	}
}

func TestFollowerWritesAreAcknowledgedWithoutChangesWhenTheRegistryCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	for _, path := range f.writePaths() {
		f.mustFollow(t, path, stoppedFollower, followerOwner)
		f.mustFollow(t, path, privateFollower, followerOwner)
	}
	f.clockOffset.Store(int64(30 * time.Second))
	f.registryUnavailable.Store(true)
	for _, path := range f.writePaths() {
		f.mustFollow(t, path, stoppedFollower, followerReader)
		f.mustFollow(t, path, privateFollower, followerReader)
		f.mustFollow(t, path, unregisteredFollower, followerReader)
	}
	if a, th, adds, _ := f.state(t, stoppedFollower); a != 2 || th != 1 || adds != 3 {
		t.Errorf("saved ask=%d thread=%d additions=%d during outage; want 2, 1, 3", a, th, adds)
	}
	if a, th, adds, removes := f.state(t, unregisteredFollower); [4]int{a, th, adds, removes} != [4]int{} {
		t.Errorf("a follow without registration proof wrote ask=%d thread=%d adds=%d removes=%d", a, th, adds, removes)
	}
	if got := f.listed(t, f.writePaths()[0]+"/followers", followerReader); len(got) != 0 {
		t.Errorf("restricted reader sees %v while registry cannot answer", got)
	}
	who := model.Actor{Kind: "user", ID: followerReader}
	route := model.Route{Kind: "session", ID: stoppedFollower}
	key := "TEST-1"
	if allowed, err := f.server.writerJudge(t.Context(), who, &key, nil)(route); allowed || err == nil {
		t.Errorf("delivery during outage = (%t, %v), want retry without delivery", allowed, err)
	}
	if allowed, err := f.server.followerTopicVisible(t.Context(), stoppedFollower); allowed || err == nil {
		t.Errorf("public topic during outage = (%t, %v), want retry without publication", allowed, err)
	}
	for _, path := range f.writePaths() {
		absent := f.change(t, http.MethodDelete, path, unregisteredFollower, followerReader)
		for _, id := range []string{stoppedFollower, privateFollower} {
			present := f.change(t, http.MethodDelete, path, id, followerReader)
			if present.Code != absent.Code || present.Body.String() != absent.Body.String() {
				t.Errorf("unfollow %s on %s during outage: %d %s; absent follower: %d %s",
					id, path, present.Code, present.Body.String(), absent.Code, absent.Body.String())
			}
		}
	}
	for _, id := range []string{stoppedFollower, privateFollower} {
		if a, th, _, removes := f.state(t, id); a != 2 || th != 1 || removes != 0 {
			t.Errorf("%s: saved ask=%d thread=%d removals=%d during outage; want 2, 1, 0", id, a, th, removes)
		}
	}
	f.registryUnavailable.Store(false)
	for _, path := range f.writePaths() {
		f.mustFollow(t, path, stoppedFollower, followerReader)
		r := f.change(t, http.MethodDelete, path, stoppedFollower, followerReader)
		want := http.StatusNotFound
		if strings.Contains(path, "/comments/") {
			want = http.StatusNoContent
		}
		if r.Code != want {
			t.Errorf("hidden unfollow on %s with healthy registry: %d %s, want %d", path, r.Code, r.Body.String(), want)
		}
	}
	if allowed, err := f.server.writerJudge(t.Context(), who, &key, nil)(route); allowed || err != nil {
		t.Errorf("delivery with healthy registry = (%t, %v), want known denial", allowed, err)
	}
	if allowed, err := f.server.followerTopicVisible(t.Context(), stoppedFollower); allowed || err != nil {
		t.Errorf("public topic with a healthy registry = (%t, %v), want known denial", allowed, err)
	}
	if allowed, err := f.server.followerTopicVisible(t.Context(), publicFollower); !allowed || err != nil {
		t.Errorf("public topic for a public follower = (%t, %v), want publication", allowed, err)
	}
}

func TestFollowerUnfollowWhenTheSessionReadCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	for _, path := range f.writePaths() {
		f.mustFollow(t, path, publicFollower, followerReader)
	}
	f.sessionReadUnavailable.Store(true)
	for _, path := range f.writePaths() {
		missing := f.change(t, http.MethodDelete, path, unregisteredFollower, followerReader)
		want := http.StatusNotFound
		if strings.Contains(path, "/comments/") {
			want = http.StatusNoContent
		}
		if missing.Code != want {
			t.Fatalf("unfollow of non-follower on %s: %d %s; want %d", path, missing.Code, missing.Body.String(), want)
		}
		got := f.change(t, http.MethodDelete, path, publicFollower, followerReader)
		if got.Code != missing.Code || got.Body.String() != missing.Body.String() {
			t.Errorf("unfollow on %s during session outage: %d %s; want the non-follower answer %d %s",
				path, got.Code, got.Body.String(), missing.Code, missing.Body.String())
		}
	}
	if a, th, adds, removes := f.state(t, publicFollower); a != 2 || th != 1 || adds != 3 || removes != 0 {
		t.Errorf("unfollows during the session outage left ask=%d thread=%d adds=%d removes=%d; want 2, 1, 3, 0", a, th, adds, removes)
	}
	f.sessionReadUnavailable.Store(false)
	for _, path := range f.writePaths() {
		got := f.change(t, http.MethodDelete, path, publicFollower, followerReader)
		if got.Code != http.StatusNoContent {
			t.Errorf("unfollow on %s after the session read recovered: %d %s; want 204", path, got.Code, got.Body.String())
		}
	}
	if a, th, _, removes := f.state(t, publicFollower); a != 0 || th != 0 || removes != 3 {
		t.Errorf("unfollows after the session read recovered left ask=%d thread=%d removes=%d; want 0, 0, 3", a, th, removes)
	}
}

func TestFollowerWritesUseTheCredentialAndNotABodySuppliedIdentity(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	token := mintPersonalToken(t, f.handler, followerOwner, "person without private access", []string{model.ScopePerson}).Token
	for _, path := range f.writePaths() {
		for _, session := range []string{privateFollower, unregisteredFollower} {
			f.mustFollow(t, path, session, followerOwner)
		}
		for _, target := range []string{privateFollower, unregisteredFollower} {
			url := path + "/followers/" + target
			legacy := sessionRequest(t, f.handler, http.MethodDelete, url, map[string]model.Actor{
				"actor": {Kind: "session", ID: target},
			})
			if target == unregisteredFollower {
				f.mustFollow(t, path, target, followerOwner)
			}
			personal := agentRequest(t, f.handler, http.MethodDelete, url, nil, token)
			want := http.StatusNotFound
			if strings.Contains(path, "/comments/") {
				want = http.StatusNoContent
			}
			if legacy.Code != want || personal.Code != want {
				t.Errorf("unfollow %s: legacy %d %s; personal %d %s; want both %d",
					url, legacy.Code, legacy.Body.String(), personal.Code, personal.Body.String(), want)
			}
		}
	}
	if a, th, _, removes := f.state(t, privateFollower); a != 2 || th != 1 || removes != 0 {
		t.Errorf("credentials lacking reach left %d ask rows, %d thread rows, and %d removal events", a, th, removes)
	}
}

func TestAnUnfollowOfASessionItsWriterMayNotReachAnswersAsANonFollower(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	for _, session := range []string{privateFollower, stoppedFollower, claimKeyFollower} {
		paths := f.writePaths()
		for _, path := range paths {
			f.mustFollow(t, path, session, followerOwner)
		}
		for _, path := range paths {
			missing := f.change(t, http.MethodDelete, path, unregisteredFollower, followerReader)
			want := http.StatusNotFound
			if strings.Contains(path, "/comments/") {
				want = http.StatusNoContent
			}
			if missing.Code != want {
				t.Fatalf("unfollow of non-follower on %s: %d %s; want %d", path, missing.Code, missing.Body.String(), want)
			}
			r := f.change(t, http.MethodDelete, path, session, followerReader)
			if r.Code != missing.Code || r.Body.String() != missing.Body.String() {
				t.Errorf("restricted unfollow of %s on %s: %d %s; absent session returned %d %s", session, path, r.Code, r.Body.String(), missing.Code, missing.Body.String())
			}
		}
		if a, th, _, removes := f.state(t, session); a != 2 || th != 1 || removes != 0 {
			t.Errorf("restricted unfollows of %s left ask=%d thread=%d removes=%d; want 2, 1, 0", session, a, th, removes)
			continue
		}
		for _, path := range paths {
			r := f.change(t, http.MethodDelete, path, session, followerOwner)
			if r.Code != http.StatusNoContent {
				t.Errorf("owner unfollows %s on %s: %d %s", session, path, r.Code, r.Body.String())
			}
		}
		if a, th, _, removes := f.state(t, session); a != 0 || th != 0 || removes != 3 {
			t.Errorf("owner unfollows of %s left ask=%d thread=%d removes=%d; want 0, 0, 3", session, a, th, removes)
		}
	}
	var tombstones int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from comment_thread_follows where comment_id = $1 and session_id = $2`, f.root, unregisteredFollower).Scan(&tombstones); err != nil {
		t.Fatal(err)
	}
	if _, _, _, removes := f.state(t, unregisteredFollower); tombstones != 0 || removes != 0 {
		t.Errorf("leaving a thread without following it saved %d rows and appended %d removal events; want neither", tombstones, removes)
	}
}

func (f followerReachFixture) listed(t *testing.T, path, actor string) []string {
	t.Helper()
	r := dispatchRequest(t, f.handler, http.MethodGet, path, nil, actor)
	if r.Code != http.StatusOK {
		t.Fatalf("%s reads %s: %d %s", actor, path, r.Code, r.Body.String())
	}
	var followers []model.AskFollower
	switch {
	case strings.HasPrefix(path, "/api/v1/inbox"):
		for _, ask := range decodeBody[[]inboxAsk](t, r) {
			if ask.ID == f.askID {
				followers = ask.Thread.Followers
			}
		}
	case strings.HasPrefix(path, "/api/v2/me/inbox"):
		for _, item := range decodeBody[meInbox](t, r).Items {
			if item.Ask != nil && item.Ask.ID == f.askID {
				followers = item.Ask.Thread.Followers
			}
		}
	case strings.HasPrefix(path, "/api/v1/issues/"):
		for _, ask := range decodeBody[[]issueAskRow](t, r) {
			if ask.ID == f.askID && ask.Thread != nil {
				followers = ask.Thread.Followers
			}
		}
	case strings.HasPrefix(path, "/api/v2/issues/"), strings.HasPrefix(path, "/api/v2/asks?"):
		for _, ask := range decodeBody[struct {
			Items []askV2 `json:"items"`
		}](t, r).Items {
			if ask.ID == f.askID && ask.Thread != nil {
				followers = ask.Thread.Followers
			}
		}
	default:
		type response struct {
			Followers []model.AskFollower `json:"followers"`
		}
		got := decodeBody[struct {
			response
			Thread *response `json:"thread"`
		}](t, r)
		followers = got.Followers
		if got.Thread != nil {
			followers = got.Thread.Followers
		}
	}
	if followers == nil {
		t.Fatalf("%s reads %s without the target follower list", actor, path)
	}
	var sessions []string
	for _, follower := range followers {
		switch follower.SessionID {
		case privateFollower, stoppedFollower, publicFollower, claimKeyFollower:
			sessions = append(sessions, follower.SessionID)
		}
	}
	slices.Sort(sessions)
	return sessions
}

func TestAFollowerListLeavesOutAnAgentOfAProjectItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		outage  bool
		visible []string
	}{
		{name: "live and stopped private agents", visible: []string{publicFollower}},
		{name: "roster unavailable", outage: true, visible: []string{publicFollower}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowerReachFixture(t, row.outage)
			seedExec(t, f.database, "a full member who cannot see PRIV", `update people set member_kind = 'full' where email = $1`, followerReader)
			for _, session := range []string{privateFollower, stoppedFollower, publicFollower, claimKeyFollower} {
				f.mustFollow(t, f.writePaths()[0], session, followerOwner)
				f.mustFollow(t, f.writePaths()[2], session, followerOwner)
			}
			for _, path := range []string{
				"/api/v1/asks/" + f.askID + "/followers", "/api/v1/asks/" + f.askID,
				"/api/v2/asks/" + f.askID + "?include=thread",
				"/api/v1/comments/" + f.root + "/followers", "/api/v2/comments/" + f.root + "/followers",
				"/api/v1/issues/TEST-1/asks?thread=1", "/api/v2/issues/TEST-1/asks?include=thread",
				"/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone&issue=TEST-1",
				"/api/v2/asks?include=thread",
			} {
				all := []string{claimKeyFollower, privateFollower, stoppedFollower, publicFollower}
				if got := f.listed(t, path, followerOwner); !slices.Equal(got, all) {
					t.Errorf("owner reads %s: %v, want %v", path, got, all)
				}
				if got := f.listed(t, path, followerReader); !slices.Equal(got, row.visible) {
					t.Errorf("restricted reader reads %s: %v, want %v", path, got, row.visible)
				}
			}
		})
	}
}

func TestAskReplyRecipientsUseTheWritersActualProjectAccess(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	for _, id := range []string{privateFollower, stoppedFollower, publicFollower, claimKeyFollower} {
		f.mustFollow(t, f.writePaths()[0], id, followerOwner)
	}
	seedExec(t, f.database, "existing follower without registration proof",
		`insert into ask_followers (ask_id, session_id) values ($1, $2)`, f.askID, daemonFollower)
	for _, row := range []struct {
		writer   string
		newClaim bool
		want     []string
	}{
		{writer: followerOwner, want: []string{daemonFollower, claimKeyFollower, privateFollower, stoppedFollower, publicFollower}},
		{writer: followerReader, want: []string{daemonFollower, publicFollower}},
		{writer: followerReader, newClaim: true, want: []string{daemonFollower}},
	} {
		f.publicFollowerClaimsPrivate.Store(row.newClaim)
		if row.newClaim {
			f.clockOffset.Add(int64(6 * time.Second))
		}
		r := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/TEST-1/comments",
			map[string]string{"ask_id": f.askID, "body": "Release it."}, row.writer)
		if r.Code != http.StatusCreated {
			t.Fatalf("%s replies to ask: %d %s", row.writer, r.Code, r.Body.String())
		}
		comment := decodeBody[model.Comment](t, r)
		var eventID int64
		if err := f.database.Pool.QueryRow(t.Context(),
			`select id from events where type = 'comment.created' and payload->>'id' = $1`, comment.ID).Scan(&eventID); err != nil {
			t.Fatal(err)
		}
		selected, err := outbox.SelectWriteDestinations(t.Context(), outbox.Deps{
			Store: f.database, WriterJudge: f.server.background().WriterJudge,
		}, []int64{eventID})
		if err != nil || len(selected) != 1 {
			t.Fatalf("select destinations for %s's reply: %v, %v", row.writer, selected, err)
		}
		var got []string
		for _, item := range selected[0].Items {
			if item.Kind == "session" && slices.Contains([]string{privateFollower, stoppedFollower, publicFollower, claimKeyFollower, daemonFollower}, item.ID) {
				got = append(got, item.ID)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("%s's direct copies reach %v, want %v", row.writer, got, row.want)
		}
	}
}

func TestFollowerDeniedRoleDeliveryUsesTheUnheldRoleAnswer(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	if _, err := legion.PutSettings(t.Context(), f.database.Pool, privateTestProject, "http://localhost/state", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "controller project name", `insert into legion_observations (project, issue_key, field, value)
		values ($1, $2, $3, '{"project":"privdelivery"}')`, privateTestProject, legion.AdmissionKey, legion.FieldSettings)
	alias := "role:" + followerDeliveryControllerAlias
	control := followerMessageAttempt(t, f.message(t, followerOwner, alias))
	requireFollowerMessageReached(t, control, followerDeliveryControllerSession, "sent")
	denied := followerMessageAttempt(t, f.message(t, followerReader, alias))
	if denied.State != "failed" || denied.SessionID != "" || denied.EnvelopeID != nil ||
		deref(denied.Error) != "no holder for role release-triage" {
		t.Errorf("denied role delivery = %+v, error %q; want the ordinary unheld role answer with no resolved session", denied, deref(denied.Error))
	}
	if got := len(f.listener.sentTo(followerDeliveryControllerSession)); got != 1 {
		t.Errorf("listener took %d sends; want only the authorized writer's", got)
	}
}
