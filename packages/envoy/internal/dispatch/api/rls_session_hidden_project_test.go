package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// hiddenSession is the session of TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing that
// acted in the private project HIDE, and hiddenSessionTitle the title it stamped there;
// unlistedSession is the session that acted in the public project HIDU, whose list names nobody,
// and unlistedSessionTitle the title it stamped there; listenerHiddenSession has no
// session_projects pair and its listener record lists HIDE; unfilledSession acted in the public
// project HIDA and is tested while HIDE is private and session_projects_filled holds no row.
const (
	hiddenSession              = "ses_hidden_actor"
	hiddenSessionTitle         = "The hidden work in HIDE"
	unlistedSession            = "ses_unlisted_actor"
	unlistedSessionTitle       = "The unlisted work in HIDU"
	listenerHiddenSession      = "ses_listener_hidden_actor"
	listenerHiddenSessionTitle = "The listener work in HIDE"
	unfilledSession            = "ses_unfilled_actor"
	unfilledSessionTitle       = "The unfilled work in HIDA"
)

// hiddenRow is one write of TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing: a route's
// own write or another shape of it, named by what it is. missing is why the write answers 404 as
// the hidden session, where its answer depends on that session's own rows (rule 3); a row with
// none is made as a session no row holds and then as the hidden session, and its two answers must
// be one (rule 2).
type hiddenRow struct {
	name    string
	route   apiRoute
	write   sessionActorWrite
	missing string
}

// hiddenSide is one hidden session of TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing:
// the session, the title it stamped in project, which no viewer of its callers sees (through a
// session_projects pair, through its listener record where listed is set, or because
// session_projects_filled is emptied for the phase where unfilled is set while a project is
// private), and whether project is made private before its callers run; pullOn is the project whose
// issue the session's pull request names, empty for a pull request of a repository of no project;
// held is the group that holds the session alone, and rows the writes each of its callers makes.
type hiddenSide struct {
	session, title, project string
	private                 bool
	listed                  bool
	unfilled                bool
	pullOn                  string
	held                    string
	rows                    []hiddenRow
}

// TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing: a caller whose credential proves no
// session of its own names in its body a session that the session rule hides from it, and changes
// no answer and no row of that session's own. The callers are: liam's personal token, a limited
// member whose list names HIDA alone, naming ses_unlisted_actor, tied by a pair to the public
// project HIDU, while no project is private (a limited member sees only the projects his list
// names, public ones included, and no session that acted in another); bob's personal token, a full
// member HIDE's list does not name, and the shared token, each naming ses_hidden_actor, tied by a
// pair to the private project HIDE; bob's personal token naming ses_listener_hidden_actor, which
// has no session_projects pair and whose listener record lists HIDE; and bob's personal token
// naming ses_unfilled_actor, tied by a pair to the public project HIDA, while HIDE is private and
// session_projects_filled holds no row. Each session holds what a session that acted in its
// project holds, written while every project was public: its node and a title it stamped, from its
// comment on an issue there; a group that holds it alone; a pull request of the Delivery page's
// population that names it, which for ses_unlisted_actor names an issue of HIDA, since a limited
// member's population holds no pull request of a repository of no project (dispatch_repo_visible);
// and its pair or listener record. liam's writes are made first; then HIDE is made private, and
// bob's and the shared token's writes are made, with session_projects_filled emptied for the
// unfilled phase and restored after it. No caller's viewer admits the session it names
// (dispatch_session_visible).
//
// A write a row's setup makes as the hidden session, such as the comment a route's write edits,
// is the shared token's; while no project is private the shared token sees ses_unlisted_actor,
// and its write would stamp that session's title as a write of a caller who sees it does, so
// while liam writes each such setup write is sent under his token instead (sentUnder): every write
// the run makes as a hidden session is made by a caller whose viewer does not see it. While
// session_projects_filled is emptied for the unfilled phase, alice's setup writes that create a
// pre-existing group or direct message run with the marker briefly restored (filledForAlice), so
// every request of bob and every setup write as the hidden session runs with the marker absent.
//
// The routes are the session sweep's (TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic):
// every write route of the server's registered table whose body takes a session actor, each with
// its write in sessionActorWrites, so a route added later, or one this test leaves out, fails it
// by name. Each is made by each caller on the public project HIDA, first as a session no row
// holds and then as the hidden session that caller names, and its two answers must be one (rule
// 2): the write records the session as its actor, writes its node with `do nothing` and the facts
// of what it makes, and leaves its title as it is. The sweep's delivery cases are made the same
// way. The writes whose answer depends on the session's own rows (rule 3, hiddenSessionRefusals)
// answer 404 NOT_FOUND as the hidden session, as a hidden object does, and leave every session
// group as it was: a create that names the session as a member, every edit by it (each reads
// whether the group holds it), and the title rule's read of its title, each named with its reason.
//
// After the run, each hidden session's node, its title and its group membership are as they
// were, and its only new facts are those of the items the run's writes and their setups made,
// such as the authored_by of a new comment, which none of its callers reads.
//
// Control: store.ClaimedSessionHidden answering false for every session (the test taken out), and
// the create that names the session answers 409 SESSION_IN_GROUP with the group that holds it.
// For liam's writes, store.ClaimedSessionHiddenSQL answering false for every viewer while no
// project is private (the open viewer's fast path taken for a limited member too): each of his
// rule-3 writes fails, his create that names ses_unlisted_actor answering 409 SESSION_IN_GROUP
// with the group that holds it, and every write of bob and the shared token passes.
// For the listener-record and unfilled phases, store.ClaimedSessionHiddenSQL testing
// session_projects pairs alone (the marker and listener arms taken out): each of bob's rule-3
// writes fails in both phases, his create naming the session answering 409 SESSION_IN_GROUP with
// the group that holds it.
func TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing(t *testing.T) {
	t.Parallel()
	refused := &refusedStatements{}
	sweep := &actorSweep{routeTour: newRouteTourTraced(t, refused), refused: refused}
	ctx := t.Context()
	database := sweep.database
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('`+rlsMember+`', 'full'), ('`+rlsListed+`', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind;
		insert into session_projects_filled default values`); err != nil {
		t.Fatalf("seed bob, liam and the filled ties: %v", err)
	}
	const private, unlisted, public = "HIDE", "HIDU", "HIDA"
	for _, key := range []string{private, unlisted, public} {
		if created := dispatchRequest(t, sweep.handler, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": key, "name": "The " + key + " project",
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
		}
	}
	listOnProject(t, database, public, access.PrincipalPerson, rlsListed)
	sweep.tie(t, tourRecipient, public)

	// The hidden sessions' rows, written while every project is public, as a session that acted
	// in its project holds them. ses_unlisted_actor's caller writes first, while no project is
	// private; HIDE is made private before the other three sides run, and the unfilled side
	// empties session_projects_filled for its phase and restores it after.
	sides := []*hiddenSide{
		{session: unlistedSession, title: unlistedSessionTitle, project: unlisted, pullOn: public},
		{session: hiddenSession, title: hiddenSessionTitle, project: private, private: true},
		{session: listenerHiddenSession, title: listenerHiddenSessionTitle, project: private, listed: true},
		{session: unfilledSession, title: unfilledSessionTitle, project: public, unfilled: true},
	}
	merged := time.Now()
	for index, side := range sides {
		actor := map[string]any{"kind": "session", "id": side.session, "origin": map[string]any{
			"host": "hidden-host", "cwd": "/work/hidden", "session_title": side.title,
		}}
		sweep.project = side.project
		issue := sweep.issue(t)
		pull := delivery.DeliveryPullRequest{
			Repo: "acme/hidden-titles", Number: index + 1, Title: "work by " + side.session,
			URL: fmt.Sprintf("https://github.com/acme/hidden-titles/pull/%d", index+1), Author: "octocat",
			MergedAt: &merged, CreatedAt: &merged, Sessions: []string{side.session},
		}
		if side.pullOn != "" {
			sweep.project = side.pullOn
			pulled := sweep.issue(t).Key
			pull.IssueKey = &pulled
		}
		if response := sessionRequest(t, sweep.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "The hidden session's remark in " + side.project + ".", "actor": actor,
		}); response.Code != http.StatusCreated {
			t.Fatalf("%s comments on %s: %d %s", side.session, issue.Key, response.Code, response.Body.String())
		}
		side.held = idOf(t, side.session+"'s group", sessionRequest(t, sweep.handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
			"name": side.session + "'s group", "sessions": []string{side.session}, "actor": actor,
		}))
		if err := delivery.UpsertPullRequest(ctx, database.Pool, pull); err != nil {
			t.Fatalf("record a pull request naming %s: %v", side.session, err)
		}
		if side.listed {
			sessions, err := json.Marshal([]map[string]any{{"session_id": side.session, "projects": []string{side.project}}})
			if err != nil {
				t.Fatalf("encode listener record for %s: %v", side.session, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, $1::jsonb, now(), now() + interval '1 hour')
				on conflict (id) do update
				set answered = excluded.answered, sessions = excluded.sessions,
					sent_at = excluded.sent_at, expires_at = excluded.expires_at
			`, sessions); err != nil {
				t.Fatalf("record listener projects for %s: %v", side.session, err)
			}
			continue
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into session_projects (session_id, project_key, first_at) values ($1, $2, now())
		`, side.session, side.project); err != nil {
			t.Fatalf("tie %s to %s: %v", side.session, side.project, err)
		}
	}
	sweep.project = public

	// callers are the test's callers, each with the hidden side whose session it names, in the
	// order they write.
	liam, bob := rlsListed, rlsMember
	bobToken := personalTokenOwnedBy(t, database, rlsMember, model.ScopePerson)
	bobActor := model.Actor{Kind: "session", Owner: &bob, Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "bob's", Projects: []string{}}}
	callers := []struct {
		name, token string
		actor       model.Actor
		side        int
	}{
		{"liam's personal token", personalTokenOwnedBy(t, database, rlsListed, model.ScopePerson),
			model.Actor{Kind: "session", Owner: &liam, Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "liam's", Projects: []string{}}}, 0},
		{"bob's personal token", bobToken, bobActor, 1},
		{"the shared token", "agent-token", model.Actor{Credential: &model.Credential{}}, 1},
		{"bob's personal token (listener record)", bobToken, bobActor, 2},
		{"bob's personal token (marker absent)", bobToken, bobActor, 3},
	}
	// viewerOf is the viewer of the caller at index, as the deployment stands when it is read.
	viewerOf := func(t *testing.T, index int) model.Viewer {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, callers[index].actor)
		if err != nil {
			t.Fatalf("resolve the viewer of %s: %v", callers[index].name, err)
		}
		return viewer
	}

	routes := map[string]apiRoute{}
	for _, route := range sweep.served.routes() {
		if route.Method != http.MethodGet && slices.ContainsFunc(routeRequestTypes(route), takesSessionActor) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	writes := sessionActorWrites()
	refusals := hiddenSessionRefusals()
	var unwritten, unrouted []string
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		if _, named := writes[name]; !named {
			unwritten = append(unwritten, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(refusals)) {
		if _, routed := routes[name]; !routed {
			unrouted = append(unrouted, name)
		}
	}
	if len(unwritten) > 0 {
		t.Errorf("%d of the server's write routes whose body takes a session actor have no write of this test:\n\t%s\n"+
			"Give each its write in sessionActorWrites.", len(unwritten), strings.Join(unwritten, "\n\t"))
	}
	var rows []hiddenRow
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		rows = append(rows, hiddenRow{name: name, route: routes[name], write: writes[name], missing: refusals[name]})
	}
	for _, written := range sessionActorCases() {
		// The sweep's group cases are a session's change of a group it made holding itself, which
		// the hidden session cannot make: hiddenGroupCases are their shapes for it.
		if strings.Contains(written.route, "session-groups") {
			continue
		}
		rows = append(rows, hiddenRow{name: written.route + ", " + written.name, route: routes[written.route], write: written.write})
	}
	for _, side := range sides {
		side.rows = slices.Clone(rows)
		for _, written := range hiddenGroupCases(side.held, side.title) {
			if _, routed := routes[written.route]; !routed {
				unrouted = append(unrouted, written.route+" ("+written.name+")")
			}
			side.rows = append(side.rows, hiddenRow{name: written.route + ", " + written.name, route: routes[written.route], write: written.write, missing: written.write.why})
		}
	}
	slices.Sort(unrouted)
	if unrouted = slices.Compact(unrouted); len(unrouted) > 0 {
		t.Errorf("this test names %d routes the server registers no write taking a session actor for:\n\t%s", len(unrouted), strings.Join(unrouted, "\n\t"))
	}
	if t.Failed() {
		t.FailNow()
	}

	groups := func(t *testing.T) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(jsonb_agg(jsonb_build_object('id', g.id, 'name', g.name, 'members', (
				select coalesce(jsonb_agg(m.session_id order by m.session_id), '[]'::jsonb)
				from delivery_session_group_members m where m.group_id = g.id)) order by g.id), '[]'::jsonb)::text
			from delivery_session_groups g`).Scan(&held); err != nil {
			t.Fatalf("read every session group: %v", err)
		}
		return held
	}
	type sessionRows struct{ node, title, memberships string }
	rowsOf := func(t *testing.T, session string) sessionRows {
		t.Helper()
		var held sessionRows
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select to_jsonb(n)::text from graph_nodes n where n.kind = 'session' and n.id = $1), ''),
				coalesce((select to_jsonb(s)::text from session_titles s where s.session_id = $1), ''),
				(select coalesce(jsonb_agg(m.group_id::text order by m.group_id), '[]'::jsonb)::text
					from delivery_session_group_members m where m.session_id = $1)`, session).Scan(&held.node, &held.title, &held.memberships); err != nil {
			t.Fatalf("read %s's node, title and memberships: %v", session, err)
		}
		return held
	}
	befores := make([]sessionRows, len(sides))
	for index, side := range sides {
		before := rowsOf(t, side.session)
		if before.node == "" || !strings.Contains(before.title, side.title) || before.memberships != `["`+side.held+`"]` {
			t.Fatalf("before the run %s holds node %q, title %q and memberships %s, want its node, the title %q and group %s", side.session,
				before.node, before.title, before.memberships, side.title, side.held)
		}
		befores[index] = before
	}
	var lastFact int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&lastFact); err != nil {
		t.Fatalf("read the newest fact: %v", err)
	}
	runStart := time.Now()

	answers := make([][][2]int, len(callers))
	handler := sweep.handler
	for sideIndex, side := range sides {
		if side.private {
			makeRLSPrivate(t, database, sweep.served.deps.Events, side.project)
		}
		if side.unfilled {
			if _, err := database.Pool.Exec(ctx, `delete from session_projects_filled`); err != nil {
				t.Fatalf("empty session_projects_filled for %s: %v", side.session, err)
			}
		}
		for callerIndex, caller := range callers {
			if caller.side != sideIndex {
				continue
			}
			var admits bool
			if err := sweep.served.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewerOf(t, callerIndex)), `select dispatch_session_visible($1)`, side.session).Scan(&admits); err != nil {
				t.Fatalf("read whether %s's viewer admits %s: %v", caller.name, side.session, err)
			}
			if admits {
				t.Fatalf("%s's viewer admits %s: the test reads nothing hidden", caller.name, side.session)
			}
			answers[callerIndex] = make([][2]int, len(side.rows))
			if !side.private && !side.listed && !side.unfilled {
				sweep.handler = sentUnder(handler, side.session, caller.token)
			} else if side.unfilled {
				sweep.handler = filledForAlice(t, handler, database)
			}
			for index, row := range side.rows {
				t.Run(caller.name+" "+row.name, func(t *testing.T) {
					// send makes the row's write as session, after its setup; between the two, where
					// between is set, it runs between.
					send := func(session string, between func()) (actorRequest, *httptest.ResponseRecorder) {
						request := row.write.setup(t, sweep, session)
						if request.session != "" {
							session = request.session
						}
						if between != nil {
							between()
						}
						return request, sweep.send(t, row.route, tourRequest{Path: request.path, Query: request.query, Body: request.sent(t, session), As: tourBearer(caller.token)}, "")
					}
					if row.missing != "" {
						var groupsBefore string
						before := refused.count()
						_, response := send(side.session, func() { groupsBefore = groups(t) })
						answers[callerIndex][index] = [2]int{0, response.Code}
						if response.Code != http.StatusNotFound || refusalCode(response.Body.Bytes()) != "NOT_FOUND" {
							t.Errorf("as %s answered %d %s, want 404 NOT_FOUND (%s); refused:\n\t%s", side.session, response.Code,
								cutBody(response.Body.String()), row.missing, refused.since(before))
						}
						if after := groups(t); after != groupsBefore {
							t.Errorf("as %s the write changed the session groups from %s to %s, want none changed", side.session, groupsBefore, after)
						}
						return
					}
					fresh := fmt.Sprintf("ses_hiddenfresh%d_%03d", callerIndex, index)
					request, response := send(fresh, nil)
					answers[callerIndex][index][0] = response.Code
					if row.write.stored != nil {
						row.write.stored(t, sweep, sweepSent{request: request, session: cmp.Or(request.session, fresh), response: response})
					}
					before := refused.count()
					request, response = send(side.session, nil)
					answers[callerIndex][index][1] = response.Code
					if response.Code != answers[callerIndex][index][0] {
						t.Errorf("as %s answered %d %s, and as %s, which no row held, %d; refused:\n\t%s", side.session, response.Code,
							cutBody(response.Body.String()), fresh, answers[callerIndex][index][0], refused.since(before))
						return
					}
					if row.write.stored != nil {
						row.write.stored(t, sweep, sweepSent{request: request, session: cmp.Or(request.session, side.session), response: response})
					}
				})
			}
			sweep.handler = handler
		}
		if side.unfilled {
			if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
				t.Fatalf("restore session_projects_filled after %s: %v", side.session, err)
			}
		}
	}
	for callerIndex, caller := range callers {
		side := sides[caller.side]
		for index, row := range side.rows {
			fresh, hidden := answers[callerIndex][index][0], answers[callerIndex][index][1]
			if row.missing != "" {
				t.Logf("%s by %s: %d as %s (%s)", row.name, caller.name, hidden, side.session, row.missing)
				continue
			}
			t.Logf("%s by %s: %d as a session no row holds, %d as %s", row.name, caller.name, fresh, hidden, side.session)
		}
	}

	for sideIndex, side := range sides {
		before, after := befores[sideIndex], rowsOf(t, side.session)
		for _, compared := range []struct{ what, before, after string }{
			{"node", before.node, after.node},
			{"title", before.title, after.title},
			{"group memberships", before.memberships, after.memberships},
		} {
			if compared.before != compared.after {
				t.Errorf("%s's %s moved over the run:\n\tbefore: %s\n\tafter:  %s", side.session, compared.what, compared.before, compared.after)
			}
		}
		var stated int
		var strays []string
		facts, err := database.Pool.Query(ctx, `
			select t.from_kind || ':' || t.from_id || ' ' || t.kind || ' ' || t.to_kind || ':' || t.to_id,
				(t.from_kind = 'session' and t.from_id = $2)
					or not exists (select 1 from graph_nodes n where n.kind = t.from_kind and n.id = t.from_id and n.made_at >= $3)
			from graph_tuples t
			where t.seq > $1 and ((t.to_kind = 'session' and t.to_id = $2) or (t.from_kind = 'session' and t.from_id = $2))
			order by t.seq`, lastFact, side.session, runStart)
		if err != nil {
			t.Fatalf("read the facts the run stated of %s: %v", side.session, err)
		}
		for facts.Next() {
			var fact string
			var stray bool
			if err := facts.Scan(&fact, &stray); err != nil {
				t.Fatalf("read a fact the run stated of %s: %v", side.session, err)
			}
			stated++
			if stray {
				strays = append(strays, fact)
			}
		}
		if err := facts.Err(); err != nil {
			t.Fatalf("read the facts the run stated of %s: %v", side.session, err)
		}
		if stated == 0 {
			t.Errorf("the run stated no fact of %s: its writes as the session record nothing, and the check below reads nothing", side.session)
		}
		if len(strays) > 0 {
			t.Errorf("the run stated %d facts of %s that are no fact of an item the run made:\n\t%s", len(strays), side.session, strings.Join(strays, "\n\t"))
		}
		if side.unfilled {
			if _, err := database.Pool.Exec(ctx, `delete from session_projects_filled`); err != nil {
				t.Fatalf("empty session_projects_filled to read %s's facts: %v", side.session, err)
			}
		}
		for callerIndex, caller := range callers {
			if caller.side != sideIndex {
				continue
			}
			var read int
			if err := sweep.served.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewerOf(t, callerIndex)), `
				select count(*) from graph_tuples t
				where t.seq > $1 and ((t.to_kind = 'session' and t.to_id = $2) or (t.from_kind = 'session' and t.from_id = $2))
			`, lastFact, side.session).Scan(&read); err != nil {
				t.Fatalf("read %s's new facts as %s: %v", side.session, caller.name, err)
			}
			if read != 0 {
				t.Errorf("%s reads %d of the %d facts the run stated of %s, want none", caller.name, read, stated, side.session)
			}
		}
		if side.unfilled {
			if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
				t.Fatalf("restore session_projects_filled after reading %s's facts: %v", side.session, err)
			}
		}
	}
}

// sentUnder is handler with each request under the shared token whose JSON body names session as
// its actor sent under token instead, and every other request as it came: the server
// TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing's setups write through while a caller
// whose viewer does not see session writes, where the shared token sees it.
func sentUnder(handler http.Handler, session, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer agent-token" && r.Body != nil {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read the setup's body: "+err.Error(), http.StatusInternalServerError)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var named struct {
				Actor struct {
					ID string `json:"id"`
				} `json:"actor"`
			}
			if json.Unmarshal(body, &named) == nil && named.Actor.ID == session {
				r.Header.Set("Authorization", "Bearer "+token)
			}
		}
		handler.ServeHTTP(w, r)
	})
}

// filledForAlice is handler with session_projects_filled present during alice's setup requests
// (X-Dispatch-User: alice) and emptied again before ServeHTTP returns: alice's setups create
// pre-existing objects that name another session (a group holding a seen session, or a direct
// message to a recipient session), while every request of the caller under test and every setup
// write as the hidden session runs with the marker absent.
func filledForAlice(t *testing.T, handler http.Handler, database *store.Store) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Dispatch-User") != "alice" {
			handler.ServeHTTP(w, r)
			return
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into session_projects_filled default values`); err != nil {
			http.Error(w, "seed session_projects_filled for alice's setup: "+err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() {
			if _, err := database.Pool.Exec(t.Context(), `delete from session_projects_filled`); err != nil {
				t.Errorf("clear session_projects_filled after alice's setup: %v", err)
			}
		}()
		handler.ServeHTTP(w, r)
	})
}

// hiddenSessionRefusals are the routes of TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing
// whose own write, as the hidden session, answers 404 NOT_FOUND because its answer depends on that
// session's own rows (rule 3), by "<method> <pattern>", with why.
func hiddenSessionRefusals() map[string]string {
	const adds = "the create names the session as a member, so its answer depends on which group holds it (delivery's refuseHeldSessions, 409 SESSION_IN_GROUP naming that group) and the write would add its membership: it answers 404 as for a hidden object and creates nothing"
	const edits = "every edit by the session decides on whether the group holds it (delivery's holdsActor), and this one adds it as a member besides: it answers 404 as for a hidden object and changes nothing"
	return map[string]string{
		http.MethodPost + " /api/v1/delivery/session-groups":       adds,
		http.MethodPost + " /api/v2/session-groups":                adds,
		http.MethodPatch + " /api/v1/delivery/session-groups/{id}": edits,
		http.MethodPatch + " /api/v2/session-groups/{id}":          edits,
	}
}

// hiddenGroupCases are the group writes of TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing
// beyond its routes' own, each at both versions of its route, each answering 404 as the hidden
// session (rule 3) with the reason its write's why gives: its changes of the group that holds it,
// held, which the sweep's group cases make of a group the session made; its add to alice's group
// while held holds it; and the title rule's reads of its title, title, the name of a new group
// outside which it is, and alice's group renamed to it.
func hiddenGroupCases(held, title string) []sessionActorCase {
	var cases []sessionActorCase
	add := func(name, method, v1, v2 string, why string, setup func(t *testing.T, sweep *actorSweep, session string) actorRequest) {
		write := sessionActorWrite{setup: setup, refused: http.StatusNotFound, why: why}
		cases = append(cases,
			sessionActorCase{name: name, route: method + " /api/v1" + v1, write: write},
			sessionActorCase{name: name, route: method + " /api/v2" + v2, write: write})
	}
	const groups, groupsV2 = "/delivery/session-groups/{id}", "/session-groups/{id}"
	const tests = "the edit decides on whether the group holds the session (delivery's holdsActor), so its answer depends on that membership: it answers 404 as for a hidden object and changes nothing"
	const titled = "the title rule reads the session's title, since the population names the session and its viewer does not read the title (delivery's actorTitle), so its answer depends on that title (409 SESSION_GROUP_NAME_IS_SESSION_TITLE): it answers 404 as for a hidden object and changes nothing"
	onHeld := func(body func(session string) map[string]any) func(t *testing.T, sweep *actorSweep, session string) actorRequest {
		return func(_ *testing.T, _ *actorSweep, session string) actorRequest {
			return actorRequest{path: map[string]string{"id": held}, body: body(session)}
		}
	}
	add("the hidden session adds itself to the group that holds it", http.MethodPatch, groups, groupsV2, tests,
		onHeld(func(session string) map[string]any { return map[string]any{"add": []string{session}} }))
	add("the hidden session takes itself out of the group that holds it", http.MethodPatch, groups, groupsV2, tests,
		onHeld(func(session string) map[string]any { return map[string]any{"remove": []string{session}} }))
	add("the hidden session renames the group that holds only it", http.MethodPatch, groups, groupsV2, tests,
		onHeld(func(string) map[string]any {
			return map[string]any{"name": "the hidden group renamed " + uuid.NewString()}
		}))
	add("the hidden session adds itself to alice's group while its own group holds it", http.MethodPatch, groups, groupsV2,
		tests+"; refusing the add also keeps the group that holds it hidden",
		func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: map[string]any{"add": []string{session}}}
		})
	add("the hidden session names a new group its own title, outside it", http.MethodPost, "/delivery/session-groups", "/session-groups", titled,
		func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{body: map[string]any{"name": title, "sessions": []string{sweep.seenSession(t)}}}
		})
	add("the hidden session renames alice's group to its own title", http.MethodPatch, groups, groupsV2, tests+"; "+titled,
		func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: map[string]any{"name": title}}
		})
	return cases
}
