package api

import (
	"cmp"
	"fmt"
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
// acted in the private project HIDE, and hiddenSessionTitle the title it stamped there.
const (
	hiddenSession      = "ses_hidden_actor"
	hiddenSessionTitle = "The hidden work in HIDE"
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

// TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing (INFRA-6168 R2 and R3; INFRA-3862
// r-visibility-rule): a caller whose credential proves no session of its own names in its body a
// session tied to a private project it does not see, and changes no answer and no row of that
// session's own. The callers are bob's personal token, a full member HIDE's list does not name,
// and the shared token. The session, ses_hidden_actor, holds what a session that acted in HIDE
// holds, written while HIDE was public: its node and a title it stamped, from its comment on a
// HIDE issue; a group that holds it alone; a pull request of the Delivery page's population that
// names it; and its session_projects pair with HIDE. Then HIDE is made private, and neither
// caller's viewer admits the session (dispatch_session_visible).
//
// The routes are the session sweep's (TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic):
// every write route of the server's registered table whose body takes a session actor, each with
// its write in sessionActorWrites, so a route added later, or one this test leaves out, fails it
// by name. Each is made by each caller on the public project HIDA, first as a session no row
// holds and then as ses_hidden_actor, and its two answers must be one (rule 2): the write records
// the session as its actor, writes its node with `do nothing` and the facts of what it makes, and
// leaves its title as it is. The sweep's delivery cases are made the same way. The writes whose
// answer depends on the session's own rows (rule 3, hiddenSessionRefusals) answer 404 NOT_FOUND
// as the hidden session, as a hidden object does, and leave every session group as it was: a
// create that names the session as a member, every edit by it (each reads whether the group holds
// it), and the title rule's read of its title, each named with its reason.
//
// After the run, the session's node, its title and its group membership are as they were, and its
// only new facts are those of the items the run's writes and their setups made, such as the
// authored_by of a new comment, which neither caller reads.
//
// Control: store.ClaimedSessionHidden answering false for every session (the test taken out), and
// the create that names the session answers 409 SESSION_IN_GROUP with the group that holds it.
func TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing(t *testing.T) {
	t.Parallel()
	refused := &refusedStatements{}
	sweep := &actorSweep{routeTour: newRouteTourTraced(t, refused), refused: refused}
	ctx := t.Context()
	database := sweep.database
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('`+rlsMember+`', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind;
		insert into session_projects_filled default values`); err != nil {
		t.Fatalf("seed bob and the filled ties: %v", err)
	}
	const private, public = "HIDE", "HIDA"
	for _, key := range []string{private, public} {
		if created := dispatchRequest(t, sweep.handler, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": key, "name": "The " + key + " project",
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
		}
	}
	sweep.tie(t, tourRecipient, public)

	// The hidden session's rows, written while HIDE is public, as a session that acted there
	// holds them.
	hiddenActor := map[string]any{"kind": "session", "id": hiddenSession, "origin": map[string]any{
		"host": "hidden-host", "cwd": "/work/hidden", "session_title": hiddenSessionTitle,
	}}
	sweep.project = private
	privateIssue := sweep.issue(t)
	if response := sessionRequest(t, sweep.handler, http.MethodPost, "/api/v1/issues/"+privateIssue.Key+"/comments", map[string]any{
		"body": "The hidden session's remark in HIDE.", "actor": hiddenActor,
	}); response.Code != http.StatusCreated {
		t.Fatalf("the hidden session comments on %s: %d %s", privateIssue.Key, response.Code, response.Body.String())
	}
	held := idOf(t, "the hidden session's group", sessionRequest(t, sweep.handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "the hidden session's group", "sessions": []string{hiddenSession}, "actor": hiddenActor,
	}))
	merged := time.Now()
	if err := delivery.UpsertPullRequest(ctx, database.Pool, delivery.DeliveryPullRequest{
		Repo: "acme/hidden-titles", Number: 1, Title: "work by " + hiddenSession,
		URL: "https://github.com/acme/hidden-titles/pull/1", Author: "octocat",
		MergedAt: &merged, CreatedAt: &merged, Sessions: []string{hiddenSession},
	}); err != nil {
		t.Fatalf("record a pull request naming %s: %v", hiddenSession, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects (session_id, project_key, first_at) values ($1, $2, now())
	`, hiddenSession, private); err != nil {
		t.Fatalf("tie %s to %s: %v", hiddenSession, private, err)
	}
	makeRLSPrivate(t, database, sweep.served.deps.Events, private)
	sweep.project = public

	bob := rlsMember
	callers := []struct {
		name, token string
		actor       model.Actor
	}{
		{"bob's personal token", personalTokenOwnedBy(t, database, rlsMember, model.ScopePerson),
			model.Actor{Kind: "session", Owner: &bob, Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "bob's", Projects: []string{}}}},
		{"the shared token", "agent-token", model.Actor{Credential: &model.Credential{}}},
	}
	viewers := make([]model.Viewer, len(callers))
	for index, caller := range callers {
		viewer, err := access.Resolve(ctx, database.Pool, caller.actor)
		if err != nil {
			t.Fatalf("resolve the viewer of %s: %v", caller.name, err)
		}
		viewers[index] = viewer
		var admits bool
		if err := sweep.served.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewer), `select dispatch_session_visible($1)`, hiddenSession).Scan(&admits); err != nil {
			t.Fatalf("read whether %s's viewer admits %s: %v", caller.name, hiddenSession, err)
		}
		if admits {
			t.Fatalf("%s's viewer admits %s, which a session_projects pair ties to the private %s: the test reads nothing hidden", caller.name, hiddenSession, private)
		}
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
	for _, written := range hiddenGroupCases(held) {
		if _, routed := routes[written.route]; !routed {
			unrouted = append(unrouted, written.route+" ("+written.name+")")
		}
		rows = append(rows, hiddenRow{name: written.route + ", " + written.name, route: routes[written.route], write: written.write, missing: written.write.why})
	}
	if len(unrouted) > 0 {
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
	rowsOf := func(t *testing.T) sessionRows {
		t.Helper()
		var held sessionRows
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select to_jsonb(n)::text from graph_nodes n where n.kind = 'session' and n.id = $1), ''),
				coalesce((select to_jsonb(s)::text from session_titles s where s.session_id = $1), ''),
				(select coalesce(jsonb_agg(m.group_id::text order by m.group_id), '[]'::jsonb)::text
					from delivery_session_group_members m where m.session_id = $1)`, hiddenSession).Scan(&held.node, &held.title, &held.memberships); err != nil {
			t.Fatalf("read %s's node, title and memberships: %v", hiddenSession, err)
		}
		return held
	}
	before := rowsOf(t)
	if before.node == "" || !strings.Contains(before.title, hiddenSessionTitle) || before.memberships != `["`+held+`"]` {
		t.Fatalf("before the run %s holds node %q, title %q and memberships %s, want its node, the title %q and group %s", hiddenSession,
			before.node, before.title, before.memberships, hiddenSessionTitle, held)
	}
	var lastFact int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&lastFact); err != nil {
		t.Fatalf("read the newest fact: %v", err)
	}
	runStart := time.Now()

	answers := make([][][2]int, len(callers))
	for callerIndex, caller := range callers {
		answers[callerIndex] = make([][2]int, len(rows))
		for index, row := range rows {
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
					_, response := send(hiddenSession, func() { groupsBefore = groups(t) })
					answers[callerIndex][index] = [2]int{0, response.Code}
					if response.Code != http.StatusNotFound || refusalCode(response.Body.Bytes()) != "NOT_FOUND" {
						t.Errorf("as %s answered %d %s, want 404 NOT_FOUND (%s); refused:\n\t%s", hiddenSession, response.Code,
							cutBody(response.Body.String()), row.missing, refused.since(before))
					}
					if after := groups(t); after != groupsBefore {
						t.Errorf("as %s the write changed the session groups from %s to %s, want none changed", hiddenSession, groupsBefore, after)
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
				request, response = send(hiddenSession, nil)
				answers[callerIndex][index][1] = response.Code
				if response.Code != answers[callerIndex][index][0] {
					t.Errorf("as %s answered %d %s, and as %s, which no row held, %d; refused:\n\t%s", hiddenSession, response.Code,
						cutBody(response.Body.String()), fresh, answers[callerIndex][index][0], refused.since(before))
					return
				}
				if row.write.stored != nil {
					row.write.stored(t, sweep, sweepSent{request: request, session: cmp.Or(request.session, hiddenSession), response: response})
				}
			})
		}
	}
	for callerIndex, caller := range callers {
		for index, row := range rows {
			fresh, hidden := answers[callerIndex][index][0], answers[callerIndex][index][1]
			if row.missing != "" {
				t.Logf("%s by %s: %d as %s (%s)", row.name, caller.name, hidden, hiddenSession, row.missing)
				continue
			}
			t.Logf("%s by %s: %d as a session no row holds, %d as %s", row.name, caller.name, fresh, hidden, hiddenSession)
		}
	}

	after := rowsOf(t)
	for _, compared := range []struct{ what, before, after string }{
		{"node", before.node, after.node},
		{"title", before.title, after.title},
		{"group memberships", before.memberships, after.memberships},
	} {
		if compared.before != compared.after {
			t.Errorf("%s's %s moved over the run:\n\tbefore: %s\n\tafter:  %s", hiddenSession, compared.what, compared.before, compared.after)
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
		order by t.seq`, lastFact, hiddenSession, runStart)
	if err != nil {
		t.Fatalf("read the facts the run stated of %s: %v", hiddenSession, err)
	}
	for facts.Next() {
		var fact string
		var stray bool
		if err := facts.Scan(&fact, &stray); err != nil {
			t.Fatalf("read a fact the run stated of %s: %v", hiddenSession, err)
		}
		stated++
		if stray {
			strays = append(strays, fact)
		}
	}
	if err := facts.Err(); err != nil {
		t.Fatalf("read the facts the run stated of %s: %v", hiddenSession, err)
	}
	if stated == 0 {
		t.Errorf("the run stated no fact of %s: its writes as the session record nothing, and the check below reads nothing", hiddenSession)
	}
	if len(strays) > 0 {
		t.Errorf("the run stated %d facts of %s that are no fact of an item the run made:\n\t%s", len(strays), hiddenSession, strings.Join(strays, "\n\t"))
	}
	for index, caller := range callers {
		var read int
		if err := sweep.served.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewers[index]), `
			select count(*) from graph_tuples t
			where t.seq > $1 and ((t.to_kind = 'session' and t.to_id = $2) or (t.from_kind = 'session' and t.from_id = $2))
		`, lastFact, hiddenSession).Scan(&read); err != nil {
			t.Fatalf("read %s's new facts as %s: %v", hiddenSession, caller.name, err)
		}
		if read != 0 {
			t.Errorf("%s reads %d of the %d facts the run stated of %s, want none", caller.name, read, stated, hiddenSession)
		}
	}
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
// while held holds it, which answered 409 SESSION_IN_GROUP naming held; and the title rule's reads
// of its title, the name of a new group outside which it is, and alice's group renamed to it.
func hiddenGroupCases(held string) []sessionActorCase {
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
		tests+"; before the test it answered 409 SESSION_IN_GROUP naming the group that holds it",
		func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: map[string]any{"add": []string{session}}}
		})
	add("the hidden session names a new group its own title, outside it", http.MethodPost, "/delivery/session-groups", "/session-groups", titled,
		func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{body: map[string]any{"name": hiddenSessionTitle, "sessions": []string{sweep.seenSession(t)}}}
		})
	add("the hidden session renames alice's group to its own title", http.MethodPatch, groups, groupsV2, tests+"; "+titled,
		func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: map[string]any{"name": hiddenSessionTitle}}
		})
	return cases
}
