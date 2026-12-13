package api

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// writeCaller is one caller of TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller: a
// person at a browser, by login, or, where login is empty, a session a shared-token request names
// in its body's actor.
type writeCaller struct {
	name  string
	login string
}

// The three callers, each of whom sees every object a write of the test names: bob, a full
// member no access list names; lena, a limited member every public project of the test lists
// (callerWorld); and a session the shared token names, which acts for the shared token itself on
// a route whose body takes no actor. A case names its callers by these values, so a case that
// names a caller writeCallers does not hold does not compile.
var (
	fullMemberCaller    = writeCaller{name: "full member", login: rlsMember}
	limitedMemberCaller = writeCaller{name: "limited member", login: rlsGrouped}
	sessionCaller       = writeCaller{name: "session"}
)

// writeCallers are the three callers, in the order the test makes each write.
var writeCallers = []writeCaller{fullMemberCaller, limitedMemberCaller, sessionCaller}

// callerRefusal is a status a caller's write answers with every project public that is no 2xx,
// and why it answers it.
type callerRefusal struct {
	status int
	why    string
}

// callerCase is a write of TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller beside
// the one its route's own write makes: another shape of that route's write, made by the callers it
// names, each refused as write says (refused and why) for the session and as personRefused says
// for a person.
type callerCase struct {
	name, route   string
	callers       []writeCaller
	write         sessionActorWrite
	personRefused callerRefusal
}

// callerWorld is what the test's database holds beside the tour's own: bob and lena with their
// member kinds; the session ties filled, as the later slice's backfill leaves them; and a trigger
// that lists lena on each project made after it, as an owner's write of the list would, so lena is
// a limited member of every public project the test makes and of no other.
const callerWorld = `
	insert into people (email, member_kind) values ('bob', 'full'), ('lena', 'restricted')
	on conflict (email) do update set member_kind = excluded.member_kind;
	insert into session_projects_filled default values;
	create function public.callers_list_lena() returns trigger
	language plpgsql security definer set search_path = pg_catalog, public as $$
	begin
		insert into public.project_access (project_key, principal_kind, principal, added_by)
		values (new.key, 'person', 'lena', '{"kind":"user","id":"alice"}');
		return null;
	end $$;
	create trigger callers_list_lena after insert on public.projects
	for each row execute function public.callers_list_lena();`

// TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller (c-unrelated-private-writes): a
// private project that a request does not touch changes no answer for a caller who sees every
// object the request names. Every write route of the server's registered route table, test hooks
// left out, is made on a public project as each caller of writeCallers: bob and lena at a
// browser, and a session a shared-token request names in its body. Each write is made first
// while every project is public and then once SHUT, a project no write names, is private, and
// each answers the same status both times. With every project public, each answers a 2xx
// or its stated refusal: the status main gives, or the status required by a visibility,
// member-kind, ownership or administrator rule. A refusal that comes
// only from a write's own bookkeeping row, such as the change log's row of a session group's
// write, is a defect, not such a refusal. The cases of callerCases are made the same way: the
// refusals and the other shapes of a write that the caller's own rows decide - the session's own
// title, which a group name must not be outside the group; its own membership; its own search
// record, at the rank it holds and at one it does not; the deliveries that reach a session no
// viewer but its own sees.
//
// The routes are the server's own (routes()), so a route added later fails this test by name until
// it is given its write in sessionActorWrites or callerOnlyWrites, and a write those tables name
// that the server does not route fails it too. The writes are the session sweep's
// (TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic), each made by the caller: a
// person's setup is handed a session the person sees (actorSweep.stand), which a write that names a
// session names and which actorSweep.as sends as the person, and every session the setups tie acts
// for lena, so each caller sees it. Each route's answers are logged by caller.
func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller(t *testing.T) {
	t.Parallel()
	refused := &refusedStatements{}
	sweep := &actorSweep{routeTour: newRouteTourTraced(t, refused), refused: refused, owner: rlsGrouped}
	const private = "SHUT"
	if created := dispatchRequest(t, sweep.handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": private, "name": "The " + private + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", private, created.Code, created.Body.String())
	}
	if _, err := sweep.database.Pool.Exec(t.Context(), callerWorld); err != nil {
		t.Fatalf("seed the callers' world: %v", err)
	}
	phases := [2]struct{ name, project string }{{"every project public", "CALLA"}, {"one project private", "CALLB"}}
	for _, phase := range phases {
		if created := dispatchRequest(t, sweep.handler, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": phase.project, "name": "The " + phase.project + " project",
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", phase.project, created.Code, created.Body.String())
		}
	}
	sweep.tie(t, tourRecipient, phases[0].project, phases[1].project)

	// A test hook is mounted only with Deps.TestHooksEnabled, which no deployment sets, at its
	// /api/v1 path and its /api/v2 one (testHookRoutes).
	hooks := map[string]bool{}
	for _, declaration := range routeRegistry {
		if declaration.TestHook {
			hooks[declaration.Method+" "+declaration.Pattern] = true
			hooks[declaration.Method+" "+testHookV2Pattern(declaration.Pattern)] = true
		}
	}
	routes := map[string]apiRoute{}
	takesActor := map[string]bool{}
	for _, route := range sweep.served.routes() {
		name := route.Method + " " + route.Pattern
		if route.Method == http.MethodGet || hooks[name] {
			continue
		}
		routes[name] = route
		takesActor[name] = slices.ContainsFunc(routeRequestTypes(route), takesSessionActor)
	}
	writes := sessionActorWrites()
	for name, write := range callerOnlyWrites() {
		if _, named := writes[name]; named {
			t.Errorf("%s has a write in both sessionActorWrites and callerOnlyWrites", name)
		}
		writes[name] = write
	}
	refusals := callerRefusals()
	cases := callerCases()
	var unwritten, unrouted []string
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		if _, named := writes[name]; !named {
			unwritten = append(unwritten, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(writes)) {
		if _, routed := routes[name]; !routed {
			unrouted = append(unrouted, name)
		}
	}
	for _, caller := range []string{"full member", "limited member", "person"} {
		for _, name := range slices.Sorted(maps.Keys(refusals[caller])) {
			if _, routed := routes[name]; !routed {
				unrouted = append(unrouted, name+" (callerRefusals of "+caller+")")
			}
		}
	}
	for _, written := range cases {
		if _, routed := routes[written.route]; !routed {
			unrouted = append(unrouted, written.route+" ("+written.name+")")
		}
	}
	if len(unwritten) > 0 {
		t.Errorf("%d of the server's %d write routes have no write of this test:\n\t%s\n"+
			"Give each its write in sessionActorWrites or callerOnlyWrites.", len(unwritten), len(routes), strings.Join(unwritten, "\n\t"))
	}
	if len(unrouted) > 0 {
		t.Errorf("the writes of this test name %d routes the server registers no write for:\n\t%s", len(unrouted), strings.Join(unrouted, "\n\t"))
	}
	if t.Failed() {
		t.FailNow()
	}

	// rows are every route's write, by route, then every case, by its route and name; callers
	// names, for a case, the callers that make it, and every caller for a route's own write.
	type callerRow struct {
		name    string
		route   apiRoute
		write   sessionActorWrite
		callers []writeCaller
		person  callerRefusal
		isCase  bool
	}
	var rows []callerRow
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		rows = append(rows, callerRow{name: name, route: routes[name], write: writes[name]})
	}
	for _, written := range cases {
		rows = append(rows, callerRow{name: written.route + ", " + written.name, route: routes[written.route], write: written.write,
			callers: written.callers, person: written.personRefused, isCase: true})
	}
	// refusalOf is the status caller's write of row answers with every project public where that
	// is no 2xx, and why: the write's own for the session, and callerRefusals' for a person, where a
	// route's own write takes none from the session sweep's table, whose refusals are the shared
	// token's.
	refusalOf := func(caller writeCaller, row callerRow) callerRefusal {
		switch {
		case caller.login == "":
			return callerRefusal{row.write.refused, row.write.why}
		case row.isCase:
			return row.person
		}
		if refusal, named := refusals[caller.name][row.name]; named {
			return refusal
		}
		return refusals["person"][row.name]
	}
	makes := func(caller writeCaller, row callerRow) bool {
		return row.callers == nil || slices.Contains(row.callers, caller)
	}
	answers := make([][][2]int, len(writeCallers))
	for index := range answers {
		answers[index] = make([][2]int, len(rows))
	}
	for phase := range phases {
		if phase == 1 {
			makeRLSPrivate(t, sweep.database, sweep.served.deps.Events, private)
		}
		sweep.project = phases[phase].project
		for callerIndex, caller := range writeCallers {
			sweep.caller = caller
			for index, row := range rows {
				if !makes(caller, row) {
					continue
				}
				t.Run(phases[phase].name+" "+caller.name+" "+row.name, func(t *testing.T) {
					who := fmt.Sprintf("ses_callers%d_%03d", phase, index)
					if caller.login != "" {
						who = sweep.seenSession(t)
						sweep.stand = who
					}
					request := row.write.setup(t, sweep, who)
					sent := tourRequest{Path: request.path, Query: request.query, Header: request.header, As: tourPerson(caller.login)}
					switch {
					case caller.login != "":
						sent.Body = request.withoutActor(t)
					case takesActor[row.route.Method+" "+row.route.Pattern]:
						if request.session != "" {
							who = request.session
						}
						sent.Body, sent.As = request.sent(t, who), tourBearer("agent-token")
					default:
						sent.Body, sent.As = request.withoutActor(t), tourBearer("agent-token")
					}
					before := refused.count()
					response := sweep.send(t, row.route, sent, "")
					answers[callerIndex][index][phase] = response.Code
					refusal := refusalOf(caller, row)
					if want := sweepWant(refusal.status, response.Code); response.Code != want {
						t.Errorf("answered %d %s, want %d; refused:\n\t%s", response.Code, cutBody(response.Body.String()), want, refused.since(before))
						return
					}
					if row.write.stored != nil {
						row.write.stored(t, sweep, sweepSent{request: request, session: who, response: response})
					}
				})
			}
		}
	}
	sweep.caller, sweep.stand = writeCaller{}, ""
	var differing []string
	for callerIndex, caller := range writeCallers {
		for index, row := range rows {
			if !makes(caller, row) {
				continue
			}
			public, private := answers[callerIndex][index][0], answers[callerIndex][index][1]
			t.Logf("%s as the %s: %d with every project public, %d with one project private", row.name, caller.name, public, private)
			switch refusal := refusalOf(caller, row); {
			case refusal.status != 0 && public != refusal.status:
				differing = append(differing, fmt.Sprintf("%s as the %s answered %d with every project public, want %d (%s)",
					row.name, caller.name, public, refusal.status, refusal.why))
			case refusal.status == 0 && (public < 200 || public > 299):
				differing = append(differing, fmt.Sprintf("%s as the %s answered %d with every project public, want a 2xx", row.name, caller.name, public))
			}
			if private != public {
				differing = append(differing, fmt.Sprintf("%s as the %s answered %d with one project private, %d with every project public",
					row.name, caller.name, private, public))
			}
		}
	}
	if len(differing) > 0 {
		t.Errorf("%d answers of the writes differ from what they must be (0 is a write whose setup failed):\n\t%s",
			len(differing), strings.Join(differing, "\n\t"))
	}
}

// withoutActor is request's body as a person sends it, or the shared token on a route whose body
// takes no actor: the body itself, or none where the setup gives none.
func (request actorRequest) withoutActor(t *testing.T) any {
	t.Helper()
	if request.body == nil && request.file == "" {
		return nil
	}
	body := maps.Clone(request.body)
	if body == nil {
		body = map[string]any{}
	}
	return request.encoded(t, body)
}

// asCaller is who's request at target as the sweep's caller makes it, unsent: the caller at a
// browser where who stands for it, and else the shared token.
func (s *actorSweep) asCaller(who, method, target string) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	if s.caller.login != "" && who == s.stand {
		request.Header.Set("X-Dispatch-User", s.caller.login)
	} else {
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	return request
}

// ownSearch is who's search with no project filter, the command bar's usual search, as the sweep's
// caller makes it, answering its record's id, once the record is stored, and its first two hits:
// two issues alice files on the phase's project whose titles hold a word no other item holds, so
// the search reads two items. It runs the keyword leg alone (keywords_only, the bar's keystroke
// request), whose record names no project as the full search's does: this test is about the
// caller's own record, and a full search's time on a database this size has a case of its own
// (TestAFullMembersSearchAnswersWithinItsBoundWhileAProjectIsPrivate).
func (s *actorSweep) ownSearch(t *testing.T, who string) (string, []displaymodel.SearchResult) {
	t.Helper()
	word := "quill" + strings.Map(func(digit rune) rune { return 'a' + digit - '0' }, strconv.Itoa(s.next()))
	for _, topic := range []string{"harbour wall", "lamp oil"} {
		if created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": s.project, "title": "The " + word + " " + topic, "force": true,
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("file an issue on %s: %d %s", s.project, created.Code, created.Body.String())
		}
	}
	response := serveSearch(s.handler, s.asCaller(who, http.MethodGet, "/api/v2/search-results?keywords_only=true&q="+word))
	if response.Code != http.StatusOK {
		t.Fatalf("search %q as %s: %d %s", word, who, response.Code, response.Body.String())
	}
	answer := decodeBody[searchResultsV2](t, response)
	if answer.SearchID == "" || len(answer.Items) < 2 {
		t.Fatalf("the search of %q answered search_id %q and %d hits, want an id and two hits", word, answer.SearchID, len(answer.Items))
	}
	awaitBackgroundWrites(t, s.served)
	return answer.SearchID, answer.Items
}

// ownToken is a personal token of the sweep's caller where it is a person, minted at its browser,
// and else alice's, answering its id.
func (s *actorSweep) ownToken(t *testing.T) string {
	t.Helper()
	if s.caller.login == "" {
		return s.agentToken(t)
	}
	created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "a token the sweep holds", "scopes": []string{},
	}, s.caller.login)
	if created.Code != http.StatusCreated {
		t.Fatalf("mint %s's agent token: %d %s", s.caller.login, created.Code, created.Body.String())
	}
	return idOf(t, "the caller's token", created)
}

// callerOnlyWrites is the write of every route of TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller
// whose body takes no session actor, so the session sweep's table holds none, by "<method>
// <pattern>". A route the route tour (TestV2RouteTour) walks takes that step's setup where the
// write names nothing of its caller's own (fromTour), and a route of /api/v1 whose /api/v2
// successor takes the same path values takes its successor's step. refused and why are the
// shared token's, which acts for itself on these routes.
func callerOnlyWrites() map[string]sessionActorWrite {
	writes := map[string]sessionActorWrite{}
	v1 := func(method, core string, write sessionActorWrite) { writes[method+" /api/v1"+core] = write }
	v2 := func(method, core string, write sessionActorWrite) { writes[method+" /api/v2"+core] = write }
	both := func(method, core string, write sessionActorWrite) {
		v1(method, core, write)
		v2(method, core, write)
	}
	steps := map[string]tourStep{}
	for _, step := range tourSteps() {
		steps[step.name()] = step
	}
	fromTour := func(name string) sessionActorWrite {
		step, held := steps[name]
		return sessionActorWrite{setup: func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			t.Helper()
			if !held {
				t.Fatalf("the route tour has no step %q", name)
			}
			made := step.Setup(t, sweep.routeTour)
			request := actorRequest{path: made.Path, query: made.Query}
			switch body := made.Body.(type) {
			case nil:
			case map[string]any:
				request.body = body
			default:
				t.Fatalf("the route tour's step %q sends a body of %T, which the sweep sends no copy of", name, made.Body)
			}
			return request
		}}
	}
	// personScope is a route of the caller's own person or of a credential its person holds,
	// which needs the person scope the shared token does not hold (gateRouteScopes).
	personScope := func(write sessionActorWrite) sessionActorWrite {
		write.refused = http.StatusForbidden
		write.why = "the route needs the person scope, which the shared token does not hold: gateRouteScopes refuses it 403 OAUTH_SCOPE_REQUIRED before the handler"
		return write
	}
	onSetup := func(setup func(t *testing.T, sweep *actorSweep, who string) actorRequest) sessionActorWrite {
		return sessionActorWrite{setup: setup}
	}
	onNewProject := func(body func() map[string]any) sessionActorWrite {
		return onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"key": sweep.newProject(t)}, body: body()}
		})
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	// The documents: a removal, a rebuild, and a decision kept, each a person's write, which the
	// shared token is refused. A rename and a subscriber's end record the session that makes them,
	// so the session sweep's table writes them (sessionActorWrites).
	both(http.MethodDelete, "/artifacts/{id}", personScope(fromTour("DELETE /api/v2/artifacts/{id}")))
	v1(http.MethodPost, "/artifacts/{id}/rebuild", personScope(fromTour("POST /api/v2/artifacts/{id}/rebuilds")))
	v2(http.MethodPost, "/artifacts/{id}/rebuilds", personScope(fromTour("POST /api/v2/artifacts/{id}/rebuilds")))
	v2(http.MethodPut, "/issues/{key}/decisions/{block_id}/state", personScope(fromTour("PUT /api/v2/issues/{key}/decisions/{block_id}/state")))
	v1(http.MethodPost, "/artifacts/{id}/blocks/{block_id}/keep", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		issue := sweep.issue(t)
		// A decision is a `decision` block of a document, never a decisions.md heading, which an
		// upload is refused (409 DECISIONS_ARE_NODES).
		document := sweep.issueDocument(t, issue.Key, "choices.md", ":::decision{#keep-the-sweep-short}\nThe sweep reads one decision and keeps it.\n:::\n")
		read := dispatchRequest(t, sweep.handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read the decisions of %s: %d %s", issue.Key, read.Code, read.Body.String())
		}
		decisions := decodeBody[issueDecisions](t, read).Decisions
		if len(decisions) != 1 {
			t.Fatalf("the decisions of %s are %+v, want the one the sweep wrote", issue.Key, decisions)
		}
		return actorRequest{path: map[string]string{"id": document.ID, "block_id": decisions[0].BlockID},
			body: map[string]any{"text_sha256": decisions[0].TextSHA256}}
	})))
	// An ask handed to alice. A thread's reopen records the session that makes it, so the session
	// sweep's table writes it (sessionActorWrites).
	v1(http.MethodPut, "/asks/{id}/asked-of", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.aliceAsk(t, sweep.issue(t))}, body: map[string]any{"asked_of": "alice"}}
	})))
	// Rewrite and Define use the tour's model-backed ask fixtures; the shared token lacks their
	// person scope, while either person caller makes the real write.
	both(http.MethodPost, "/asks/{id}/rewrites", personScope(fromTour("POST /api/v2/asks/{id}/rewrites")))
	both(http.MethodPost, "/definitions", personScope(fromTour("POST /api/v2/definitions")))

	// The caller's own tokens, marks, reads, snoozes and Inbox, and its own conversation's
	// message, stop and broadcast.
	both(http.MethodPost, "/me/agent-tokens", personScope(fromTour("POST /api/v2/me/agent-tokens")))
	ownToken := func(body map[string]any) sessionActorWrite {
		return personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
			return actorRequest{path: map[string]string{"id": sweep.ownToken(t)}, body: maps.Clone(body)}
		}))
	}
	both(http.MethodDelete, "/me/agent-tokens/{id}", ownToken(nil))
	both(http.MethodPatch, "/me/agent-tokens/{id}", ownToken(map[string]any{"scopes": []string{model.ScopePerson}}))
	v2(http.MethodPatch, "/me/marks", personScope(fromTour("PATCH /api/v2/me/marks: named marks of several kinds")))
	v1(http.MethodPut, "/me/agents/{session_id}/state", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"session_id": sweep.seenSession(t)}, body: map[string]any{"pinned": true}}
	})))
	v1(http.MethodPut, "/me/documents/{id}/read", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.document(t)}, body: map[string]any{"version": 1}}
	})))
	v1(http.MethodPut, "/me/threads/{id}/read", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.routeTour.comment(t, sweep.issue(t))}, body: map[string]any{"read_through": now()}}
	})))
	snooze := func() map[string]any {
		return map[string]any{"snoozed_until": time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}
	}
	v1(http.MethodPut, "/me/asks/{id}/snooze", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"id": sweep.aliceAsk(t, sweep.issue(t))}, body: snooze()}
	})))
	v1(http.MethodDelete, "/me/asks/{id}/snooze", personScope(onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
		ask := sweep.aliceAsk(t, sweep.issue(t))
		if sweep.caller.login != "" {
			sweep.as(t, who, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze", snooze(), http.StatusOK)
		}
		return actorRequest{path: map[string]string{"id": ask}}
	})))
	v1(http.MethodPost, "/me/inbox/dismiss", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{body: map[string]any{"threads": []string{"reply:" + sweep.routeTour.comment(t, sweep.issue(t))}, "restore": true}}
	})))
	v1(http.MethodPost, "/me/inbox/read", personScope(onSetup(func(*testing.T, *actorSweep, string) actorRequest {
		return actorRequest{body: map[string]any{"read_through": now()}}
	})))
	threadMarks := func(t *testing.T, sweep *actorSweep) string {
		t.Helper()
		var marks string
		if err := sweep.database.Pool.QueryRow(t.Context(), `
			select coalesce(jsonb_agg(to_jsonb(u) order by u.login, u.thread_id), '[]'::jsonb)::text
			from user_threads u
		`).Scan(&marks); err != nil {
			t.Fatalf("read the threads' marks: %v", err)
		}
		return marks
	}
	typedInbox := func(mark string) sessionActorWrite {
		setupForCaller := func(t *testing.T, sweep *actorSweep, who string, caller tourCaller, seesProject bool) actorRequest {
			t.Helper()
			issue := sweep.issue(t)
			wantRead, wantRoot := http.StatusOK, http.StatusCreated
			if !seesProject {
				wantRead, wantRoot = http.StatusNotFound, http.StatusNotFound
			}
			read := sweep.send(t, apiRoute{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}"},
				tourRequest{Path: map[string]string{"key": issue.Key}, As: caller}, "")
			if read.Code != wantRead {
				t.Fatalf("read the typed Inbox issue as its caller: %d %s, want %d", read.Code, read.Body.String(), wantRead)
			}
			body := map[string]any{"body": "A remark of the session's own."}
			if caller.Login == "" && caller.Broker == nil {
				body["actor"] = titledActor(who)
			}
			created := sweep.send(t, apiRoute{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments"},
				tourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: caller}, "")
			if created.Code != wantRoot {
				t.Fatalf("start the typed Inbox thread as its caller: %d %s, want %d", created.Code, created.Body.String(), wantRoot)
			}
			if seesProject {
				root := decodeBody[model.Comment](t, created)
				wantKind := "user"
				if caller.Login == "" {
					wantKind = "session"
				}
				if root.Author.Kind != wantKind || (caller.Login != "" && root.Author.ID != caller.Login) {
					t.Fatalf("the typed Inbox root's author is %s:%s, want the configured %s caller", root.Author.Kind, root.Author.ID, wantKind)
				}
				// A session remains another author even when its owner is the person reading.
				replied := sweep.as(t, sweep.seenSession(t), http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
					map[string]any{"body": "The caller has not read this reply.", "reply_to": root.ID}, http.StatusCreated)
				reply := decodeBody[model.Comment](t, replied)
				if reply.Author.Kind == root.Author.Kind && reply.Author.ID == root.Author.ID {
					t.Fatal("the typed Inbox reply has the root's own author")
				}
			}
			request := actorRequest{body: map[string]any{"type": []string{"comment"}, "issue": issue.Key, mark: now()},
				made: map[string]string{"threads": "1"}}
			// Token-authored roots are sessions' threads, not their acting persons' Inbox rows.
			// The fixture's reader with no visible project cannot start a thread there at all.
			if caller.Login == "" || !seesProject {
				request.made["threads"] = "0"
				request.made["marks"] = threadMarks(t, sweep)
			}
			return request
		}
		write := onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
			caller := tourPerson(sweep.caller.login)
			if caller.Login == "" {
				caller = tourBearer("agent-token")
			}
			return setupForCaller(t, sweep, who, caller, true)
		})
		write.setupForCaller = setupForCaller
		write.stored = func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			var changed int
			if mark == "read_through" {
				changed = markedBy(t, sent.response)
			} else {
				changed = dismissedBy(t, sent.response)
			}
			if sent.request.made["threads"] == "0" {
				if changed != 0 {
					t.Errorf("the typed Inbox write changed %d threads, want none for a caller with no unread comment thread", changed)
				}
				if marks := threadMarks(t, sweep); marks != sent.request.made["marks"] {
					t.Errorf("the typed Inbox write changed thread marks without a caller-owned unread thread:\nbefore: %s\nafter: %s", sent.request.made["marks"], marks)
				}
				return
			}
			if changed != 1 {
				t.Errorf("the typed Inbox write changed %d threads, want the caller's one unread comment thread", changed)
			}
		}
		return personScope(write)
	}
	v1(http.MethodPost, "/me/inbox/dismiss-by-type", typedInbox("dismiss_through"))
	v1(http.MethodPost, "/me/inbox/read-by-type", typedInbox("read_through"))
	both(http.MethodPost, "/agents/{session_id}/messages", personScope(fromTour("POST /api/v2/agents/{session_id}/messages")))
	// The stop of a turn of the session the tour stops, whose stop the tour's agent stream answers
	// nothing_to_stop, tied to the phase's project as the message's recipient is to both, so each
	// caller sees it and the stop passes the route's check of a hidden session to reach the stream.
	stop := fromTour("POST /api/v2/agents/{session_id}/interrupts")
	both(http.MethodPost, "/agents/{session_id}/interrupts", personScope(onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
		request := stop.setup(t, sweep, who)
		sweep.tie(t, request.path["session_id"], sweep.project)
		return request
	})))
	both(http.MethodPost, "/broadcasts", personScope(fromTour("POST /api/v2/broadcasts")))

	// The credential routes, each relayed to the tour's secrets broker, which answers as its
	// step tells it: a grant's, a machine login's and a sign-in's revoke, a lookup of a request by
	// its code, and a request's approval, denial and dismissal.
	grant := personScope(fromTour("DELETE /api/v2/credential-grants/{id}"))
	v2(http.MethodDelete, "/credential-grants/{id}", grant)
	v1(http.MethodPost, "/credential-grants/{id}/revoke", grant)
	login := personScope(fromTour("DELETE /api/v2/machine-logins/{id}"))
	v2(http.MethodDelete, "/machine-logins/{id}", login)
	v1(http.MethodPost, "/machine-logins/{id}/revoke", login)
	signin := personScope(fromTour("DELETE /api/v2/me/signins/{id}"))
	v2(http.MethodDelete, "/me/signins/{id}", signin)
	v1(http.MethodPost, "/signins/{id}/revoke", signin)
	lookup := personScope(fromTour("POST /api/v2/machine-login-lookups"))
	v2(http.MethodPost, "/machine-login-lookups", lookup)
	v1(http.MethodPost, "/credential-requests/machine-lookup", lookup)
	v2(http.MethodPut, "/credential-requests/{id}/state", personScope(fromTour("PUT /api/v2/credential-requests/{id}/state")))
	v1(http.MethodPost, "/credential-requests/{id}/approve", personScope(fromTour("PUT /api/v2/credential-requests/{id}/state")))
	v1(http.MethodPost, "/credential-requests/{id}/deny", personScope(fromTour("PUT /api/v2/credential-requests/{id}/state: denied")))
	v1(http.MethodPost, "/credential-requests/{id}/dismiss", personScope(fromTour("PUT /api/v2/credential-requests/{id}/state: dismissed")))

	// The deployment's own: a deploy, a question to an answer run, and the markdown checks.
	both(http.MethodPost, "/deploys", fromTour("POST /api/v2/deploys"))
	// A run asked for under the shared token would be nobody's to read, which the route refuses.
	going := fromTour("POST /api/v2/going-requests")
	going.refused, going.why = http.StatusForbidden, "the shared token names nobody, so the run it asked for would be nobody's to read: the route refuses it 403 GOING_ASKER_NAMES_NOBODY"
	v1(http.MethodPost, "/going/requests", going)
	v2(http.MethodPost, "/going-requests", going)
	v1(http.MethodPost, "/markdown/round-trip", fromTour("POST /api/v2/markdown-round-trips"))
	v2(http.MethodPost, "/markdown-round-trips", fromTour("POST /api/v2/markdown-round-trips"))
	v1(http.MethodPost, "/markdown/file-round-trip", fromTour("POST /api/v2/markdown-file-round-trips"))
	v2(http.MethodPost, "/markdown-file-round-trips", fromTour("POST /api/v2/markdown-file-round-trips"))

	// The projects: an architecture sync, one source's and every source's, a search for an
	// issue's related work, a delivery rank decision, a CI job's results, and the settings of a
	// project of its own.
	sync := fromTour("POST /api/v2/projects/{key}/architecture-syncs")
	v2(http.MethodPost, "/projects/{key}/architecture-syncs", sync)
	v1(http.MethodPost, "/projects/{key}/architecture-sources/sync", sync)
	v1(http.MethodPost, "/projects/{key}/architecture-source/sync", sync)
	// The sync of one source reads the head of its branch through GitHub's commits route, which
	// the tour's GitHub answers here with the commit its branch read answers.
	v1(http.MethodPost, "/projects/{key}/architecture-sources/{owner}/{repo}/sync", onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
		request := sync.setup(t, sweep, who)
		repo := request.path["owner"] + "/" + request.path["repo"]
		sweep.github.answer(http.MethodGet, "/repos/"+repo+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, shaOne)
		})
		return request
	}))
	v2(http.MethodPost, "/projects/{key}/related-searches", fromTour("POST /api/v2/projects/{key}/related-searches"))
	v1(http.MethodPost, "/projects/{key}/related", onSetup(func(_ *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"key": sweep.project}, body: map[string]any{"title": "Astrolabe calibration", "keywords_only": true}}
	}))
	// A rank decision of two issues of the phase's project, one returned holding its slot and one
	// starting that waits for one, as the route tour's step reads it: a read of the line that names
	// nothing of its caller's own.
	both(http.MethodPost, "/projects/{key}/delivery-rank", onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		returned, starting := sweep.issue(t).Key, sweep.issue(t).Key
		return actorRequest{path: map[string]string{"key": sweep.project}, body: map[string]any{
			"returned": []string{returned}, "starting": []string{starting}, "holding": []string{returned}, "waiting": []string{starting},
		}}
	}))
	// Only a CI job's results token writes a spec check's result (spec_results_test.go).
	results := onNewProject(func() map[string]any {
		return map[string]any{"commit": headCommit, "check": "k1", "verdict": "pass", "observed": "ok  \texample.com/m/p\t0.01s"}
	})
	results.refused, results.why = http.StatusForbidden, resultsOnlyWhy
	v1(http.MethodPost, "/projects/{key}/results", results)
	v1(http.MethodPut, "/projects/{key}/default-assignee", personScope(onNewProject(func() map[string]any { return map[string]any{"assignee": "alice"} })))
	v1(http.MethodDelete, "/projects/{key}/proven-sessions", personScope(onNewProject(func() map[string]any { return nil })))
	v1(http.MethodDelete, "/projects/{key}/spec-sources/{owner}/{repo}", personScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		owner, name, _ := strings.Cut(sweep.architectureRepo(t), "/")
		if put := dispatchRequest(t, sweep.handler, http.MethodPut, "/api/v1/projects/"+sweep.project+"/spec-sources/"+owner+"/"+name,
			map[string]any{"branch": "main"}, "alice"); put.Code != http.StatusOK {
			t.Fatalf("save the spec source %s/%s: %d %s", owner, name, put.Code, put.Body.String())
		}
		return actorRequest{path: map[string]string{"key": sweep.project, "owner": owner, "repo": name}}
	})))
	// The route takes no body, so under the shared token it names no session.
	daemon := onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		key := sweep.newProject(t)
		if put := dispatchRequest(t, sweep.handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon",
			map[string]any{"state_url": "http://legion-sweep.example:13370"}, "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s's Legion daemon: %d %s", key, put.Code, put.Body.String())
		}
		return actorRequest{path: map[string]string{"key": key}}
	})
	daemon.refused, daemon.why = http.StatusBadRequest, "the route takes no body, so the shared token names no session as its actor: requireActor refuses a bearer whose actor is no session 400 ACTOR_KIND"
	both(http.MethodDelete, "/projects/{key}/legion/daemon", daemon)

	accessScope := func(write sessionActorWrite) sessionActorWrite {
		write.refused = http.StatusForbidden
		write.why = "the route needs the person and approve scopes, neither of which the shared token holds: gateRouteScopes refuses it 403 OAUTH_SCOPE_REQUIRED before the handler"
		return write
	}
	accessOwner := func(sweep *actorSweep) string {
		if sweep.caller == fullMemberCaller {
			return sweep.caller.login
		}
		return "alice"
	}
	seedAccess := func(t *testing.T, sweep *actorSweep, owner, method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, sweep.handler, method, path, body, owner)
		if response.Code != want {
			t.Fatalf("seed access: %s %s as %s answered %d %s, want %d", method, path, owner, response.Code, response.Body.String(), want)
		}
		return response
	}
	newAccessGroup := func(t *testing.T, sweep *actorSweep, owner string) string {
		t.Helper()
		name := fmt.Sprintf("sweep-access-%d", sweep.next())
		seedAccess(t, sweep, owner, http.MethodPut, "/api/v1/access-groups/"+name, map[string]any{"members": []string{}}, http.StatusOK)
		return name
	}
	newAccessProject := func(t *testing.T, sweep *actorSweep, who string) string {
		t.Helper()
		if sweep.caller != fullMemberCaller {
			return sweep.newProject(t)
		}
		key := fmt.Sprintf("SWP%d", sweep.next())
		sweep.as(t, who, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "The sweep's " + key + " project"}, http.StatusCreated)
		return key
	}

	both(http.MethodPut, "/access-groups/{name}", accessScope(fromTour("PUT /api/v2/access-groups/{name}")))
	both(http.MethodDelete, "/access-groups/{name}", accessScope(onSetup(func(t *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{path: map[string]string{"name": newAccessGroup(t, sweep, accessOwner(sweep))}}
	})))
	both(http.MethodPut, "/members/{email}", accessScope(fromTour("PUT /api/v2/members/{email}")))

	visibility := accessScope(onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
		return actorRequest{path: map[string]string{"key": newAccessProject(t, sweep, who)}, body: map[string]any{"visibility": "public"}}
	}))
	v1(http.MethodPatch, "/projects/{key}/access", visibility)
	v2(http.MethodPut, "/projects/{key}/access", visibility)

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		personGrant := accessScope(onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
			key := newAccessProject(t, sweep, who)
			const email = "member@example.com"
			if method == http.MethodDelete {
				seedAccess(t, sweep, accessOwner(sweep), http.MethodPut, "/api/v1/projects/"+key+"/access/people/"+email, nil, http.StatusOK)
			}
			return actorRequest{path: map[string]string{"key": key, "email": email}}
		}))
		v1(method, "/projects/{key}/access/people/{email}", personGrant)
		v2(method, "/projects/{key}/access/persons/{email}", personGrant)

		both(method, "/projects/{key}/access/groups/{name}", accessScope(onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
			key, owner := newAccessProject(t, sweep, who), accessOwner(sweep)
			name := newAccessGroup(t, sweep, owner)
			if method == http.MethodDelete {
				seedAccess(t, sweep, owner, http.MethodPut, "/api/v1/projects/"+key+"/access/groups/"+name, nil, http.StatusOK)
			}
			return actorRequest{path: map[string]string{"key": key, "name": name}}
		})))
	}
	both(http.MethodDelete, "/projects/{key}/access/tokens/{id}", accessScope(onSetup(func(t *testing.T, sweep *actorSweep, who string) actorRequest {
		key := newAccessProject(t, sweep, who)
		mint := seedAccess(t, sweep, accessOwner(sweep), http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": "sweep project token", "projects": []string{key},
		}, http.StatusCreated)
		return actorRequest{path: map[string]string{"key": key, "id": idOf(t, "the project token", mint)}}
	})))

	// The caller's own search, whose record names no project, and its first hit opened.
	both(http.MethodPost, "/search-records/{id}/opened-hits", sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, who string) actorRequest {
			search, hits := sweep.ownSearch(t, who)
			return actorRequest{path: map[string]string{"id": search}, body: openedHitOf(hits[0], 1)}
		},
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			var held int
			if err := sweep.database.Pool.QueryRow(t.Context(), `select count(*) from search_opened_hits where search_id = $1::uuid`,
				sent.request.path["id"]).Scan(&held); err != nil {
				t.Fatalf("count the opened hits of %s: %v", sent.request.path["id"], err)
			}
			if held != 1 {
				t.Errorf("search %s holds %d opened hits, want the one the caller opened", sent.request.path["id"], held)
			}
		},
	})
	return writes
}

// resultsOnlyWhy is why a credential that is no CI job's results token is refused a spec check's
// result.
const resultsOnlyWhy = "only a CI job's results token writes the result of a spec check: the route refuses every other credential 403 RESULTS_SCOPE_REQUIRED"

// callerRefusals is the refusal each person caller's write of a route answers with every project
// public, by caller name ("person" for both), then by route, and why: for both, the writes only an
// agent session under a bearer token, a CI job's results token or an administrator makes.
// For the limited member, it also lists refusals required by visibility, member-kind and
// ownership rules. A limited member cannot create a project of their own. A create naming
// another person as owner is a separate case in callerCases.
func callerRefusals() map[string]map[string]callerRefusal {
	person := map[string]callerRefusal{}
	refuse := func(refusals map[string]callerRefusal, status int, why string, routes ...string) {
		for _, route := range routes {
			refusals[route] = callerRefusal{status: status, why: why}
		}
	}
	refuse(person, http.StatusForbidden, "a reply is the answer of the session a delivery reached, under an agent bearer token: the route refuses a person 403 REPLY_FORBIDDEN",
		"POST /api/v1/comments/{id}/reply", "POST /api/v2/comments/{id}/replies", "POST /api/v1/messages/{id}/reply", "POST /api/v2/messages/{id}/replies")
	refuse(person, http.StatusForbidden, "an accept is the turn of the session a direct message reached, under an agent bearer token: the route refuses a person 403 ACCEPT_FORBIDDEN",
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept", "PUT /api/v2/messages/{id}/deliveries/{attempt}/state")
	refuse(person, http.StatusForbidden, "a handoff is written by an agent session under a bearer token, naming itself in actor: the route refuses a person 403 HANDOFF_FORBIDDEN",
		"POST /api/v1/issues/{key}/handoffs/{phase}", "POST /api/v2/issues/{key}/handoffs")
	refuse(person, http.StatusForbidden, "only the project's Legion daemon writes a run's records and plan: the route refuses a person 403 STEP_WRITER",
		"PUT /api/v1/issues/{key}/plans/{id}", "PUT /api/v2/issues/{key}/plans/{id}",
		"PUT /api/v1/issues/{key}/steps/{id}", "PUT /api/v2/issues/{key}/steps/{id}",
		"PUT /api/v1/issues/{key}/steps/{id}/rating", "PUT /api/v2/issues/{key}/steps/{id}/rating",
		"PUT /api/v1/issues/{key}/steps/{id}/experiment", "PUT /api/v2/issues/{key}/steps/{id}/experiment",
		"PUT /api/v1/issues/{key}/steps/{id}/commit-set", "PUT /api/v2/issues/{key}/steps/{id}/commit-set")
	refuse(person, http.StatusForbidden, "only the project's Legion daemon names an issue's role holders: the route refuses a person 403 ROLE_HOLDER_FORBIDDEN",
		"PUT /api/v1/issues/{key}/role-holders", "PUT /api/v2/issues/{key}/role-holder-set", "PUT /api/v2/issues/{key}/role-holder-session-set")
	refuse(person, http.StatusForbidden, resultsOnlyWhy, "POST /api/v1/projects/{key}/results")
	refuse(person, http.StatusForbidden, "only a deployment administrator can manage members: requireAdmin refuses callers outside the admin list 403 ADMIN_REQUIRED",
		"PUT /api/v1/members/{email}", "PUT /api/v2/members/{email}")
	limited := map[string]callerRefusal{}
	refuse(limited, http.StatusNotFound, "a priority belongs to the deployment and to no project her list names, so the visibility rule keeps it from a limited member "+
		"(priority_nodes' policy passes an open viewer alone): her write of one answers as a priority no one wrote",
		"POST /api/v1/priorities", "POST /api/v2/priorities", "PATCH /api/v1/priorities/{id}", "PATCH /api/v2/priorities/{id}",
		"DELETE /api/v1/priorities/{id}", "DELETE /api/v2/priorities/{id}")
	refuse(limited, http.StatusForbidden, "only full members can change access groups: writeAccessGroup refuses limited members 403 FULL_MEMBER_REQUIRED",
		"PUT /api/v1/access-groups/{name}", "PUT /api/v2/access-groups/{name}",
		"DELETE /api/v1/access-groups/{name}", "DELETE /api/v2/access-groups/{name}")
	refuse(limited, http.StatusForbidden, "only a project's owner can change its access: checkProjectAccessOwner refuses a caller who can see the project but does not own it 403 PROJECT_OWNER_REQUIRED",
		"PATCH /api/v1/projects/{key}/access", "PUT /api/v2/projects/{key}/access",
		"PUT /api/v1/projects/{key}/access/people/{email}", "PUT /api/v2/projects/{key}/access/persons/{email}",
		"DELETE /api/v1/projects/{key}/access/people/{email}", "DELETE /api/v2/projects/{key}/access/persons/{email}",
		"PUT /api/v1/projects/{key}/access/groups/{name}", "PUT /api/v2/projects/{key}/access/groups/{name}",
		"DELETE /api/v1/projects/{key}/access/groups/{name}", "DELETE /api/v2/projects/{key}/access/groups/{name}",
		"DELETE /api/v1/projects/{key}/access/tokens/{id}", "DELETE /api/v2/projects/{key}/access/tokens/{id}")
	refuse(limited, http.StatusBadRequest, "without a default assignee the caller would become the owner, but access.OwnerAllowed requires a signed-in full member: createProjectFrom refuses it 400 OWNER_NOT_ALLOWED",
		"POST /api/v1/projects", "POST /api/v2/projects")
	return map[string]map[string]callerRefusal{"person": person, "limited member": limited}
}

// callerCases are the cases of TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller
// beside its routes' own writes: the session sweep's cases (sessionActorCases), made by the session;
// a session's group writes that its own title decides, refused 409
// SESSION_GROUP_NAME_IS_SESSION_TITLE, at both versions of each route, by the session; the
// caller's own search record opened at a rank it does not hold, refused 409 OPENED_HIT_NOT_AT_RANK,
// by every caller; and a project created naming another person its owner, which the full member
// makes and the limited member is refused.
func callerCases() []callerCase {
	session := []writeCaller{sessionCaller}
	var cases []callerCase
	for _, written := range sessionActorCases() {
		cases = append(cases, callerCase{name: written.name, route: written.route, callers: session, write: written.write})
	}
	add := func(name, method, v1, v2 string, callers []writeCaller, write sessionActorWrite, person callerRefusal) {
		cases = append(cases,
			callerCase{name: name, route: method + " /api/v1" + v1, callers: callers, write: write, personRefused: person},
			callerCase{name: name, route: method + " /api/v2" + v2, callers: callers, write: write, personRefused: person})
	}
	// titled gives session its own title, which its comment's event stamps (events_session_title),
	// and puts it in the Delivery page's population, a pull request naming it in a repository of no
	// project, answering a session every viewer of the phase's project sees.
	titled := func(t *testing.T, sweep *actorSweep, session string) string {
		t.Helper()
		sweep.comment(t, sweep.issue(t), session)
		number := sweep.next()
		merged := time.Now()
		if err := delivery.UpsertPullRequest(t.Context(), sweep.database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/sweep-titles", Number: number, Title: "work by " + session,
			URL:    "https://github.com/acme/sweep-titles/pull/" + strconv.Itoa(number),
			Author: "octocat", MergedAt: &merged, CreatedAt: &merged, Sessions: []string{session},
		}); err != nil {
			t.Fatalf("record a pull request naming %s: %v", session, err)
		}
		return sweep.seenSession(t)
	}
	const why = "the session's own title is the group's name and the session is outside the group the write leaves: delivery's refuseTitleClash refuses it 409 SESSION_GROUP_NAME_IS_SESSION_TITLE"
	isTitleRefusal := func(t *testing.T, _ *actorSweep, sent sweepSent) {
		if code := refusalCode(sent.response.Body.Bytes()); code != "SESSION_GROUP_NAME_IS_SESSION_TITLE" {
			t.Errorf("the write was refused %q, want SESSION_GROUP_NAME_IS_SESSION_TITLE", code)
		}
	}
	const groups, groupsV2 = "/delivery/session-groups/{id}", "/session-groups/{id}"
	add("the actor's session takes itself out of a group named its own title", http.MethodPatch, groups, groupsV2, session, sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			other := titled(t, sweep, session)
			id := idOf(t, "the session's group named its title", sweep.as(t, session, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
				"name": sessionTitle(session), "sessions": []string{session, other},
			}, http.StatusCreated))
			return actorRequest{path: map[string]string{"id": id}, body: map[string]any{"remove": []string{session}}}
		},
		refused: http.StatusConflict, why: why,
		stored: func(t *testing.T, sweep *actorSweep, sent sweepSent) {
			isTitleRefusal(t, sweep, sent)
			sweep.holds(t, sent.request.path["id"], sent.session, 1)
		},
	}, callerRefusal{})
	add("the actor's session names a new group its own title, outside it", http.MethodPost, "/delivery/session-groups", "/session-groups", session, sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			return actorRequest{body: map[string]any{"name": sessionTitle(session), "sessions": []string{titled(t, sweep, session)}}}
		},
		refused: http.StatusConflict, why: why, stored: isTitleRefusal,
	}, callerRefusal{})
	add("the actor's session renames alice's group to its own title", http.MethodPatch, groups, groupsV2, session, sessionActorWrite{
		setup: func(t *testing.T, sweep *actorSweep, session string) actorRequest {
			titled(t, sweep, session)
			return actorRequest{path: map[string]string{"id": sweep.group(t)}, body: map[string]any{"name": sessionTitle(session)}}
		},
		refused: http.StatusConflict, why: why, stored: isTitleRefusal,
	}, callerRefusal{})

	const rankWhy = "the caller's own search record holds the hit at rank 1, not 2: storeSearchOpenedHit refuses it 409 OPENED_HIT_NOT_AT_RANK"
	add("the caller's own search with no project filter, its first hit opened at rank 2", http.MethodPost,
		"/search-records/{id}/opened-hits", "/search-records/{id}/opened-hits", nil, sessionActorWrite{
			setup: func(t *testing.T, sweep *actorSweep, who string) actorRequest {
				search, hits := sweep.ownSearch(t, who)
				return actorRequest{path: map[string]string{"id": search}, body: openedHitOf(hits[0], 2)}
			},
			refused: http.StatusConflict, why: rankWhy,
			stored: func(t *testing.T, _ *actorSweep, sent sweepSent) {
				if code := refusalCode(sent.response.Body.Bytes()); code != "OPENED_HIT_NOT_AT_RANK" {
					t.Errorf("the hit was refused %q, want OPENED_HIT_NOT_AT_RANK", code)
				}
			},
		}, callerRefusal{status: http.StatusConflict, why: rankWhy})
	// A project created naming another person its default assignee is that person's
	// (projects_owner_from_default): the full member sees it as every public project, and the
	// limited member does not, as it is outside the list she is kept to.
	namedOwner := sessionActorWrite{setup: func(_ *testing.T, sweep *actorSweep, _ string) actorRequest {
		return actorRequest{body: map[string]any{
			"key": fmt.Sprintf("SWO%d", sweep.next()), "name": "A project alice owns", "default_assignee": "alice",
		}}
	}}
	add("a project created naming alice its default assignee, so its owner", http.MethodPost, "/projects", "/projects",
		[]writeCaller{fullMemberCaller}, namedOwner, callerRefusal{})
	add("a project created naming alice its default assignee, so its owner, which she does not see", http.MethodPost, "/projects", "/projects",
		[]writeCaller{limitedMemberCaller}, namedOwner, callerRefusal{status: http.StatusNotFound,
			why: "the new project is alice's, outside the list a limited member is kept to, so projects' policy refuses its insert, answered as missing"})
	return cases
}
