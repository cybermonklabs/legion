//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	compatibilityRestricted = "compatibility-restricted@example.com"
	compatibilityUnrelated  = "UNRELATED"
	compatibilityAdmitted   = "ADMITTED"
)

type compatibilityWorld struct {
	tour      *routeTour
	server    *rlsServer
	callers   map[string]tourCaller
	unrelated string
}

func newCompatibilityWorld(t *testing.T, requestPool bool) *compatibilityWorld {
	t.Helper()
	tour := newRouteTour(t)
	served := &rlsServer{handler: tour.handler, served: tour.served, database: tour.database}
	if !requestPool {
		deps := tour.served.deps
		deps.Store, deps.System = storetest.RequestAsOwner(t, tour.database), tour.database
		if deps.MergeBot != nil {
			deps.MergeBot = mergebotstore.New(deps.Store.Pool)
		}
		mux := http.NewServeMux()
		baseline := register(mux, t.Context(), deps)
		baseline.readWorkers = &duty.Work{}
		baseline.referencesBound = testReferencesClosureBound
		testcleanup.Add(t, func() { waitBackgroundOf(t, baseline) })
		served = &rlsServer{handler: mux, served: baseline, database: tour.database}
	}
	tour.handler, tour.served = served.handler, served.served
	broker := newBrokerCaller(t)
	const named, person = "a-compatibility-token-naming-a-project", "a-compatibility-token-of-a-person"
	tour.brokerSays(named, liveNamedToken(broker.jkt))
	tour.brokerSays(person, personScopedTokenAnswer(broker.jkt))
	seedMember(t, tour.database, tour.served.deps, compatibilityRestricted, string(model.MemberRestricted), "")
	for _, key := range []string{compatibilityUnrelated, compatibilityAdmitted} {
		created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/projects",
			map[string]string{"key": key, "name": key + " project"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create compatibility project %s: %d %s", key, created.Code, created.Body)
		}
	}
	world := &compatibilityWorld{tour: tour, server: served, callers: map[string]tourCaller{
		"person":             tourPerson("alice"),
		"another-person":     tourPerson("bob"),
		"anonymous":          {},
		"shared-agent":       tourBearer("agent-token"),
		"personal-person":    tourBearer(tour.personToken),
		"personal-scopeless": tourBearer(tour.scopelessToken),
		"broker-named":       {Token: named, Broker: broker},
		"broker-person":      {Token: person, Broker: broker},
		"service-account":    tourBearer(tour.serviceTokens.mint(t, serviceTokenAudience)),
		"restricted-member":  tourPerson(compatibilityRestricted),
	}}
	world.unrelated = world.unrelatedState(t, model.ProjectPublic)
	return world
}

func (world *compatibilityWorld) unrelatedState(t *testing.T, visibility string) string {
	t.Helper()
	var state, gotVisibility string
	var dependents int
	err := world.tour.database.Pool.QueryRow(t.Context(), `
		select (to_jsonb(p) - 'visibility')::text, p.visibility,
			(select count(*) from issues where project_key = p.key) +
			(select count(*) from artifacts where project_key = p.key) +
			(select count(*) from project_access where project_key = p.key) +
			(select count(*) from session_projects where project_key = p.key)
		from projects p where p.key = $1`, compatibilityUnrelated).Scan(&state, &gotVisibility, &dependents)
	if err != nil || gotVisibility != visibility || dependents != 0 {
		t.Fatalf("unrelated project: visibility %q, %d dependents, error %v; want %q and no dependents",
			gotVisibility, dependents, err, visibility)
	}
	if world.unrelated != "" && state != world.unrelated {
		t.Fatalf("the write changed the unrelated project's row: %s; want %s", state, world.unrelated)
	}
	return state
}

func (world *compatibilityWorld) makeUnrelatedPrivate(t *testing.T) {
	t.Helper()
	world.unrelatedState(t, model.ProjectPublic)
	accessWrite(t, world.tour.database, "make the unrelated compatibility project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, world.tour.served.deps.Events, compatibilityUnrelated,
			model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	seedExec(t, world.tour.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	world.unrelated = ""
	world.unrelated = world.unrelatedState(t, model.ProjectPrivate)
}

func (world *compatibilityWorld) authorizeSession(t *testing.T, session string) {
	t.Helper()
	seedExec(t, world.tour.database, "place the addressed session in the admitted project",
		`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, session, compatibilityAdmitted)
	seedExec(t, world.tour.database, "tie the addressed session to its person",
		`insert into session_owners (session_id, login) values ($1, 'bob') on conflict do nothing`, session)
}

func (world *compatibilityWorld) projects(t *testing.T, private bool) []string {
	t.Helper()
	visibility := model.ProjectPublic
	if private {
		visibility = model.ProjectPrivate
	}
	world.unrelatedState(t, visibility)
	rows, err := world.tour.database.Pool.Query(t.Context(), `
		select key, visibility from projects where key <> $1 order by key collate "C"`, compatibilityUnrelated)
	if err != nil {
		t.Fatalf("read the compatibility target projects: %v", err)
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var key, visibility string
		if err := rows.Scan(&key, &visibility); err != nil {
			t.Fatalf("read a compatibility target project: %v", err)
		}
		if visibility != model.ProjectPublic {
			t.Fatalf("target fixture project %s is %q, want public", key, visibility)
		}
		projects = append(projects, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the compatibility target projects: %v", err)
	}
	if !slices.Contains(projects, compatibilityAdmitted) {
		t.Fatal("the compatibility fixture has no admitted control project")
	}
	return projects
}

func (world *compatibilityWorld) restrictedCaller(t *testing.T, projects []string, sessions bool) tourCaller {
	t.Helper()
	if len(projects) == 0 || sessions && len(projects) > maxTokenProjects {
		t.Fatalf("the current compatibility targets name %d projects, want at least one and at most %d for a session credential", len(projects), maxTokenProjects)
	}
	seedExec(t, world.tour.database, "remove the restricted member's previous compatibility targets", `
		delete from project_access where principal_kind = 'person' and principal = $1
			and not (project_key = any($2::text[]))`, compatibilityRestricted, projects)
	seedExec(t, world.tour.database, "grant the restricted member the compatibility targets", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select key, 'person', $2, '{"kind":"user","id":"alice"}'::jsonb
		from projects where key = any($1::text[])
		on conflict do nothing`, projects, compatibilityRestricted)
	if kind, err := access.MemberKind(t.Context(), world.tour.database.Pool, compatibilityRestricted); err != nil || kind != model.MemberRestricted {
		t.Fatalf("the restricted caller's member kind is %q (%v), want restricted", kind, err)
	}
	if !sessions {
		return world.callers["restricted-member"]
	}
	return tourBearer(world.mintListedToken(t, compatibilityRestricted, projects))
}

func (world *compatibilityWorld) mintListedToken(t *testing.T, owner string, projects []string) string {
	t.Helper()
	return mintListedToken(t, world.tour.database, owner, projects)
}

func mintListedToken(t *testing.T, database *store.Store, owner string, projects []string, scopes ...string) string {
	t.Helper()
	plaintext, hash := newAgentToken()
	seedExec(t, database, "mint "+owner+"'s project-listed credential", `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes, projects, last_used_at)
		values ($1, 'compatibility session', $2, $3, coalesce($5::text[], '{}'), $4, now() + interval '1 hour')`,
		owner, hash[:], plaintext[len(PersonalAgentTokenPrefix):len(PersonalAgentTokenPrefix)+agentTokenPrefixLength], projects, scopes)
	return plaintext
}

func (world *compatibilityWorld) requireRestrictedViewer(t *testing.T, route apiRoute, sent tourRequest, projects []string, private, sessions bool) {
	t.Helper()
	actor, _, err := world.tour.served.optionalActor(world.tour.request(t, route, sent, ""))
	if err != nil {
		t.Fatalf("resolve the restricted request's actual credential: %v", err)
	}
	var preparing bool
	if err := world.tour.database.Pool.QueryRow(t.Context(), `
		select exists (select from project_privacy_preparations open where open.state = 'preparing'
			and not exists (select from project_privacy_preparations later where later.project_key = open.project_key and later.revision > open.revision))`).Scan(&preparing); err != nil {
		t.Fatalf("read whether a project is being made private: %v", err)
	}
	private = private || preparing
	viewer, err := access.Resolve(t.Context(), world.tour.database.Pool, actor)
	if err != nil || !viewer.Restricted || viewer.Open || viewer.Person != compatibilityRestricted ||
		viewer.AnyPrivate != private || !slices.Equal(viewer.Sees, projects) {
		t.Fatalf("the restricted request resolves to %+v (%v), want exactly the admitted projects %v, private=%t",
			viewer, err, projects, private)
	}
	var granted []string
	rows, err := world.tour.database.Pool.Query(t.Context(), `
		select project_key from project_access where principal_kind = 'person' and principal = $1 order by project_key collate "C"`,
		compatibilityRestricted)
	if err != nil {
		t.Fatalf("read the restricted member's explicit grants: %v", err)
	}
	granted, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(granted, projects) {
		t.Fatalf("the restricted member has grants %v (%v), want %v", granted, err, projects)
	}
	if sessions && (actor.Owner == nil || *actor.Owner != compatibilityRestricted || actor.Credential == nil ||
		actor.Credential.Holds(model.ScopePerson) || !slices.Equal(actor.Credential.Projects, projects)) {
		t.Fatalf("the body-named session's actual credential is %+v, want a non-person credential owned by the restricted member listing %v", actor, projects)
	}
}

func (world *compatibilityWorld) requireFixtureBehavior(t *testing.T, private, sessions bool) {
	t.Helper()
	created := dispatchRequest(t, world.tour.handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": compatibilityAdmitted, "title": "An admitted compatibility control"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the admitted control issue: %d %s", created.Code, created.Body)
	}
	key := decodeBody[tourIssue](t, created).Key
	projects := world.projects(t, private)
	route := world.tour.requireMounted(t, http.MethodPatch, "/issues/{key}")
	sent := tourRequest{Path: map[string]string{"key": key}, Body: map[string]any{"title": "The restricted caller wrote this"},
		As: world.restrictedCaller(t, projects, sessions)}
	if sessions {
		sent = compatibilitySessionRequest(t, world.tour, route, sent, sent.As)
	}
	world.requireRestrictedViewer(t, route, sent, projects, private, sessions)
	response := world.server.serve(t, world.tour.request(t, route, sent, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("the admitted restricted write answers %d %s, want 200", response.Code, response.Body)
	}
	var title, actorKind, actorID string
	err := world.tour.database.Pool.QueryRow(t.Context(), `
		select i.title, e.actor->>'kind', e.actor->>'id'
		from issues i join lateral (
			select actor from events where issue_key = i.key and type = 'issue.updated' order by id desc limit 1
		) e on true where i.key = $1`, key).Scan(&title, &actorKind, &actorID)
	wantKind, wantID := "user", compatibilityRestricted
	if sessions {
		wantKind, wantID = "session", sessionActor()["id"].(string)
	}
	if err != nil || title != "The restricted caller wrote this" || actorKind != wantKind || actorID != wantID {
		t.Fatalf("the admitted write stored title %q by %s/%s (%v), want the new title by %s/%s",
			title, actorKind, actorID, err, wantKind, wantID)
	}
	settings := world.tour.requireMounted(t, http.MethodPatch, "/projects/{key}")
	refused := tourRequest{Path: map[string]string{"key": compatibilityAdmitted},
		Body: map[string]any{"gated_steps": []string{"spec"}}, As: sent.As}
	if sessions {
		refused = compatibilitySessionRequest(t, world.tour, settings, refused, refused.As)
	}
	before := world.tour.eventCount(t, "", "project.updated")
	response = world.server.serve(t, world.tour.request(t, settings, refused, ""))
	if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != apicode.RestrictedMember.Name() {
		t.Fatalf("the restricted settings write answers %d %s, want 403 RESTRICTED_MEMBER", response.Code, response.Body)
	}
	var steps []string
	if err := world.tour.database.Pool.QueryRow(t.Context(), `select gated_steps from projects where key = $1`, compatibilityAdmitted).Scan(&steps); err != nil || len(steps) != 0 || world.tour.eventCount(t, "", "project.updated") != before {
		t.Fatalf("the refused settings write changed the setting or its events: steps %v (%v)", steps, err)
	}
	world.projects(t, private)
}

func requireCompatibleAnswer(t *testing.T, route apiRoute, baseline, request *httptest.ResponseRecorder) {
	t.Helper()
	if request.Code != baseline.Code {
		t.Fatalf("the request pool answers %d %s, and the owner pool %d %s",
			request.Code, cutBody(request.Body.String()), baseline.Code, cutBody(baseline.Body.String()))
	}
	if got, want := compatibilityAnswer(t, route, request), compatibilityAnswer(t, route, baseline); got != want {
		t.Fatalf("the request pool answers %d\n%s\nand the owner pool\n%s", request.Code, fromTheDifference(got, want), fromTheDifference(want, got))
	}
}

func fromTheDifference(body, other string) string {
	at := 0
	for at < min(len(body), len(other)) && body[at] == other[at] {
		at++
	}
	return cutBody(body[max(0, at-200):])
}

func compatibilityFamily(pattern string) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(pattern, "/api/v1"), "/api/v2")
	family, _, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	switch family {
	case "issues", "artifacts", "asks", "comments", "messages", "projects", "agents", "me":
		return family
	}
	return "other"
}

type compatibilityDrive struct {
	route  apiRoute
	name   string
	setup  func(*testing.T, *routeTour) tourRequest
	status int
}

func compatibilityBody(t *testing.T, body any) map[string]any {
	t.Helper()
	members := map[string]any{}
	if body == nil {
		return members
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the drive's body: %v", err)
	}
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("the drive's body is no JSON object: %v", err)
	}
	if members == nil {
		members = map[string]any{}
	}
	return members
}

func compatibilityLegacyMatch(route apiRoute, step tourStep) bool {
	if route.Successor.Method != step.Method || route.Successor.Pattern != step.Pattern {
		return false
	}
	path := strings.TrimPrefix(route.Pattern, "/api/v1")
	switch path {
	case "/asks/{id}/answer":
		return step.Name == "answered"
	case "/asks/{id}/decline":
		return step.Name == "declined"
	case "/asks/{id}/resolve":
		return step.Name == "resolved" || step.Name == "retracted"
	case "/asks/{id}/asked-of":
		return step.Name == "a hand-on"
	case "/comments/{id}/accept":
		return step.Name == "accepted"
	case "/comments/{id}/reject":
		return step.Name == "rejected"
	case "/comments/{id}/resolve":
		return step.Name == "resolved"
	case "/comments/{id}/reopen":
		return step.Name == "open"
	case "/credential-requests/{id}/approve":
		return step.Name == ""
	case "/credential-requests/{id}/deny":
		return step.Name == "denied"
	case "/credential-requests/{id}/dismiss":
		return step.Name == "dismissed"
	case "/me/agents/{session_id}/state":
		return step.Name == "agent"
	case "/me/asks/{id}/snooze":
		return step.Name == "ask"
	case "/me/documents/{id}/read":
		return step.Name == "document"
	case "/me/issues/{key}/state":
		return step.Name == "issue"
	case "/me/threads/{id}/read":
		return step.Name == "thread"
	case "/me/inbox/read":
		return step.Name == "the narrowing read"
	case "/me/inbox/dismiss":
		return step.Name == "the narrowing dismissed"
	case "/projects/{key}/default-assignee":
		return step.Name == ""
	case "/projects/{key}/default-repository":
		return step.Name == "its default repository"
	case "/projects/{key}/gated-steps":
		return step.Name == ""
	case "/projects/{key}/proven-sessions":
		if route.Method == http.MethodDelete {
			return step.Name == "its proven-sessions setting off, by a person"
		}
		return step.Name == "its proven-sessions setting on, by a person"
	case "/issues/{key}/design-gates":
		return step.Name == "its design gates alone"
	case "/projects/{key}/architecture-source/sync", "/projects/{key}/architecture-sources/sync", "/projects/{key}/architecture-sources/{owner}/{repo}/sync":
		return step.Name == ""
	case "/issues/{key}/status-change":
		return false
	}
	return true
}

func compatibilityLegacyRequest(t *testing.T, route apiRoute, sent tourRequest) tourRequest {
	t.Helper()
	sent.Path = maps.Clone(sent.Path)
	for target, value := range route.Successor.Path {
		if strings.HasPrefix(value, "{") {
			sent.Path[strings.Trim(value, "{}")] = sent.Path[target]
		}
	}
	body := compatibilityBody(t, sent.Body)
	path := strings.TrimPrefix(route.Pattern, "/api/v1")
	switch path {
	case "/asks/{id}/answer", "/credential-requests/{id}/approve", "/credential-requests/{id}/deny", "/credential-requests/{id}/dismiss", "/messages/{id}/deliveries/{attempt}/accept":
		delete(body, "state")
	case "/credential-grants/{id}/revoke", "/machine-logins/{id}/revoke", "/signins/{id}/revoke":
		sent.Body = nil
		return sent
	case "/results/{id}/retract":
		delete(body, "state")
	case "/asks/{id}/decline":
		body["note"] = body["reason"]
		delete(body, "reason")
		delete(body, "state")
	case "/asks/{id}/resolve":
		body["kind"] = body["state"]
		delete(body, "state")
	case "/comments/{id}/accept", "/comments/{id}/reject", "/comments/{id}/resolve", "/comments/{id}/reopen":
		delete(body, "state")
	case "/issues/{key}/handoffs/{phase}":
		sent.Path["phase"], _ = body["phase"].(string)
		delete(body, "phase")
	case "/projects/{key}/default-assignee":
		body = map[string]any{"assignee": body["default_assignee"]}
	case "/projects/{key}/default-repository":
		body = map[string]any{"repo": body["default_repository"]}
	case "/projects/{key}/gated-steps":
		body = map[string]any{"steps": body["gated_steps"]}
	case "/projects/{key}/proven-sessions":
		if route.Method == http.MethodDelete {
			sent.Body = nil
			return sent
		}
		body = map[string]any{}
	case "/issues/{key}/design-gates":
		body = map[string]any{"gates": body["design_gates"]}
	case "/issues/{key}/status-change":
		delete(body, "write_id")
	case "/me/documents/{id}/read":
		body["version"] = body["read_version"]
		delete(body, "read_version")
	case "/me/inbox/read", "/me/inbox/dismiss":
		set, _ := body["set"].(map[string]any)
		body = map[string]any{}
		for name, value := range set {
			if name == "dismissed_through" {
				name = "dismiss_through"
			}
			body[name] = value
		}
	case "/projects/{key}/architecture-source/sync", "/projects/{key}/architecture-sources/sync", "/projects/{key}/architecture-sources/{owner}/{repo}/sync":
		if repos, ok := body["repos"].([]any); ok && len(repos) > 0 {
			sent.Path["owner"], sent.Path["repo"], _ = strings.Cut(repos[0].(string), "/")
		} else if repos, ok := body["repos"].([]string); ok && len(repos) > 0 {
			sent.Path["owner"], sent.Path["repo"], _ = strings.Cut(repos[0], "/")
		}
		body = map[string]any{}
	}
	sent.Body = body
	return sent
}

func compatibilityStepSetup(t *testing.T, step tourStep) func(*testing.T, *routeTour) tourRequest {
	t.Helper()
	if step.SetupIsolated != nil {
		switch step.Method + " " + step.Pattern {
		case "PUT /going-runs/{id}/plan-review":
			return compatibilityCommandRun(false)
		case "PUT /going-runs/{id}/reversal":
			return compatibilityCommandRun(true)
		default:
			t.Fatalf("%s has no compatibility setup for its isolated tour", step.name())
		}
	}
	if step.Setup == nil {
		t.Fatalf("%s has no compatibility setup", step.name())
	}
	return step.Setup
}

func compatibilityDrives(t *testing.T) map[string][]compatibilityDrive {
	t.Helper()
	steps := tourSteps()
	families := map[string][]compatibilityDrive{}
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		family := compatibilityFamily(route.Pattern)
		var drives []compatibilityDrive
		if setup := compatibilityExtraSetup(route); setup != nil {
			families[family] = append(families[family], compatibilityDrive{route: route, name: name, setup: setup, status: route.Shape.Status})
			continue
		}
		for _, step := range steps {
			if step.Method == http.MethodGet {
				continue
			}
			if route.Version == apiV1 && route.Pattern == "/api/v1/asks/{id}" && step.Name == "a hand-on" {
				continue
			}
			direct := step.Method == route.Method && versionPrefix(route.Version)+step.Pattern == route.Pattern
			legacy := route.Version == apiV1 && !direct && compatibilityLegacyMatch(route, step)
			if !direct && !legacy {
				continue
			}
			setup := compatibilityStepSetup(t, step)
			drive := compatibilityDrive{route: route, name: name, setup: setup, status: step.Status}
			if step.Name != "" {
				drive.name += ": " + step.Name
			}
			if route.Version == apiV1 && step.Status >= 200 && step.Status < 300 &&
				!slices.ContainsFunc(route.Shape.Also, func(answer routeAnswer) bool { return answer.Status == step.Status }) {
				drive.status = route.Shape.Status
			}
			if legacy {
				drive.setup = func(t *testing.T, tour *routeTour) tourRequest {
					return compatibilityLegacyRequest(t, route, setup(t, tour))
				}
			}
			switch strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2") {
			case "/projects/{key}/architecture-source/sync", "/projects/{key}/architecture-sources/sync", "/projects/{key}/architecture-sources/{owner}/{repo}/sync", "/projects/{key}/architecture-syncs":
				setup := drive.setup
				drive.setup = func(t *testing.T, tour *routeTour) tourRequest {
					sent := setup(t, tour)
					base := "/repos/" + sent.Path["owner"] + "/" + sent.Path["repo"]
					tour.github.answer(http.MethodGet, base, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"default_branch": "main"}))
					tour.github.answer(http.MethodGet, base+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/vnd.github.sha")
						if _, err := fmt.Fprint(w, shaOne); err != nil {
							t.Errorf("encode the architecture source's head: %v", err)
						}
					})
					tour.github.answer(http.MethodGet, base+"/git/trees/"+shaOne+":.dispatch",
						compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"sha": shaArch, "truncated": false, "tree": []any{}}))
					return sent
				}
			}
			drives = append(drives, drive)
		}
		if len(drives) == 0 {
			t.Errorf("%s has no successful write drive", name)
		}
		families[family] = append(families[family], drives...)
	}
	return families
}

func compatibilityExtraSetup(route apiRoute) func(*testing.T, *routeTour) tourRequest {
	switch route.Method + " " + route.Pattern {
	case premortemConvertRoute:
		return compatibilityPremortemRequest
	case "POST /api/v2/issues/{key}/notice-comments":
		return compatibilityNoticeRequest
	}
	if setup := compatibilityLegacyExtraSetup(route); setup != nil {
		return setup
	}
	if route.Version != apiV1 {
		return nil
	}
	path := strings.TrimPrefix(route.Pattern, "/api/v1")
	switch path {
	case "/issues/{key}/status-change":
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, Body: map[string]any{"status": "todo"}, As: tourPerson("alice")}
		}
	case "/issues/{key}/artifacts/{slug}/edits", "/projects/{key}/artifacts/{slug}/edits", "/issues/{key}/artifacts/{slug}/versions", "/projects/{key}/artifacts/{slug}/versions":
		return func(t *testing.T, tour *routeTour) tourRequest {
			key := tour.project(t)
			owner := "/api/v1/projects/" + key
			if strings.HasPrefix(path, "/issues/") {
				key = tour.issue(t).Key
				owner = "/api/v1/issues/" + key
			}
			document := uploadDocument(t, tour.handler, owner, "compatibility.md", "# Compatibility\n\nThe saved text.\n").Artifact
			awaitSettled(t, tour.database, document.ID)
			body := map[string]any{"summary": "The saved version."}
			if strings.HasSuffix(path, "/edits") {
				body = map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Another paragraph."}}}
			}
			return tourRequest{Path: map[string]string{"key": key, "slug": document.Slug}, Body: body, As: tourPerson("alice")}
		}
	case "/artifacts/{id}/versions/{number}/reviews":
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			return tourRequest{Path: map[string]string{"id": issue.Document, "number": fmt.Sprint(tour.latestVersion(t, issue.Document))}, Body: map[string]any{"state": "approved"}, As: tourPerson("alice")}
		}
	case "/artifacts/{id}/blocks/{block_id}/keep":
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			block, sum := tour.decision(t, issue)
			var document string
			if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and slug = 'choices-md'`, issue.Key).Scan(&document); err != nil {
				t.Fatalf("read the decision document: %v", err)
			}
			return tourRequest{Path: map[string]string{"id": document, "block_id": block}, Body: map[string]any{"text_sha256": sum}, As: tourPerson("alice")}
		}
	case "/asks/{id}/agreement":
		return func(t *testing.T, tour *routeTour) tourRequest {
			id := tour.ask(t, tour.issue(t))
			answer := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "The agreed answer.", "expected_edited_at": nil}, "alice")
			if answer.Code != http.StatusOK {
				t.Fatalf("seed the answer: %d %s", answer.Code, answer.Body)
			}
			events := answerEventIDsOf(t, tour.database, id)
			if len(events) == 0 {
				t.Fatal("the answered ask holds no answer event")
			}
			return tourRequest{Path: map[string]string{"id": id}, Body: map[string]any{"answer_event_id": events[len(events)-1], "agreed": true}, As: tourPerson("alice")}
		}
	case "/comments/{id}/followers/{session_id}":
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.comment(t, tour.issue(t)), "session_id": tourSession}, As: tourPerson("alice")}
		}
	case "/me/asks/{id}/snooze":
		if route.Method != http.MethodDelete {
			return nil
		}
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))}, As: tourPerson("alice")}
		}
	case "/me/inbox/read-by-type", "/me/inbox/dismiss-by-type":
		return func(t *testing.T, tour *routeTour) tourRequest {
			tour.comment(t, tour.issue(t))
			body := map[string]any{"type": []string{"comment"}, "read_through": time.Now().UTC().Format(time.RFC3339Nano)}
			if strings.Contains(path, "dismiss") {
				body["dismiss_through"] = body["read_through"]
				delete(body, "read_through")
			}
			return tourRequest{Body: body, As: tourPerson("alice")}
		}
	case "/issues/{key}/constraints":
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, Body: map[string]any{"standard": "RFC 9110", "reference": "HTTP semantics"}, As: tourPerson("alice")}
		}
	case "/projects/{key}/spec-sources/{owner}/{repo}":
		return func(t *testing.T, tour *routeTour) tourRequest {
			key, repo := tour.project(t), tour.architectureRepo(t)
			owner, name, _ := strings.Cut(repo, "/")
			body := map[string]any{"branch": "main"}
			if route.Method == http.MethodDelete {
				saved := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/spec-sources/"+repo, body, "alice")
				if saved.Code != http.StatusOK {
					t.Fatalf("seed the spec source: %d %s", saved.Code, saved.Body)
				}
				body = nil
			}
			return tourRequest{Path: map[string]string{"key": key, "owner": owner, "repo": name}, Body: body, As: tourPerson("alice")}
		}
	}
	return nil
}

func compatibilityNoticeRequest(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	issue, blocker := tour.issue(t), tour.issue(t)
	sent := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), map[string]any{
		"body":  "Blocked by " + blocker.Key + " and " + compatibilityUnrelated + "-1.\n\n<!-- legion-outbox:7 -->",
		"actor": map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
	})
	sent.Path = map[string]string{"key": issue.Key}
	return sent
}

func compatibilityHasActor(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return false
	}
	for index := range typ.NumField() {
		field := typ.Field(index)
		if strings.Split(field.Tag.Get("json"), ",")[0] == "actor" || field.Anonymous && compatibilityHasActor(field.Type) {
			return true
		}
	}
	return false
}

func compatibilitySessionRequest(t *testing.T, tour *routeTour, route apiRoute, sent tourRequest, caller tourCaller) tourRequest {
	t.Helper()
	actor := sessionActor()
	if session := sent.Path["session_id"]; session != "" {
		actor = map[string]any{"kind": "session", "id": session}
	}
	if caller.Broker != nil {
		proven, told := tour.brokerAnswer(caller.Token)
		if !told {
			t.Fatalf("the broker proves no session for the caller of %s %s", route.Method, route.Pattern)
		}
		actor = map[string]any{"kind": "session", "id": proven.Session}
	}
	if upload, ok := sent.Body.(tourUpload); ok {
		upload.Fields = maps.Clone(upload.Fields)
		if upload.Fields == nil {
			upload.Fields = map[string]string{}
		}
		encoded, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		upload.Fields["actor"] = string(encoded)
		sent.Body = upload
		return sent
	}
	shape := route.shape().Request
	if route.Body.Type != nil {
		shape = route.Body.Type
	}
	accepts := compatibilityHasActor(reflect.TypeOf(shape))
	for _, arm := range route.Body.Arms {
		accepts = accepts || compatibilityHasActor(reflect.TypeOf(arm))
	}
	if !accepts {
		return sent
	}
	body := compatibilityBody(t, sent.Body)
	if existing, named := body["actor"]; !named || existing == nil || caller.Broker != nil {
		body["actor"] = actor
	}
	sent.Body = body
	return sent
}

var compatibilityPartCounts = map[string][2]int{
	"agents":    {1, 1},
	"artifacts": {18, 9},
	"asks":      {8, 4},
	"comments":  {8, 4},
	"issues":    {36, 18},
	"me":        {10, 6},
	"messages":  {4, 2},
	"projects":  {4, 2},
	"other":     {6, 4},
}

var compatibilityPrefixes = [2]string{
	"TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller",
	"TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic",
}

func compatibilityPartName(mode int, family string, part int) string {
	return compatibilityPrefixes[mode] + strings.ToUpper(family[:1]) + family[1:] + fmt.Sprint(part)
}

func compatibilityPartitions(t *testing.T, families map[string][]compatibilityDrive) map[string][]compatibilityDrive {
	t.Helper()
	if !slices.Equal(slices.Sorted(maps.Keys(families)), slices.Sorted(maps.Keys(compatibilityPartCounts))) {
		t.Fatalf("write drive families %v differ from the partitioned families %v",
			slices.Sorted(maps.Keys(families)), slices.Sorted(maps.Keys(compatibilityPartCounts)))
	}
	source, err := parser.ParseFile(token.NewFileSet(), "rls_write_compatibility_test.go", nil, 0)
	if err != nil {
		t.Fatalf("read the write matrix's entry functions: %v", err)
	}
	partitions := map[string][]compatibilityDrive{}
	assigned := map[string]map[string]int{}
	for family, drives := range families {
		names := map[string]bool{}
		for _, drive := range drives {
			if names[drive.name] {
				t.Fatalf("%s has duplicate write drive %q", family, drive.name)
			}
			names[drive.name] = true
		}
		for mode, parts := range compatibilityPartCounts[family] {
			if parts < 1 || parts > len(drives) {
				t.Fatalf("%s mode %d has %d drives for %d parts", family, mode, len(drives), parts)
			}
			assigned[fmt.Sprint(mode)+"/"+family] = map[string]int{}
		}
	}
	for _, declaration := range source.Decls {
		entry, ok := declaration.(*ast.FuncDecl)
		if !ok || entry.Recv != nil {
			continue
		}
		mode := -1
		for candidate, prefix := range compatibilityPrefixes {
			if strings.HasPrefix(entry.Name.Name, prefix) {
				mode = candidate
			}
		}
		if mode == -1 {
			continue
		}
		if entry.Body == nil || len(entry.Body.List) != 1 {
			t.Fatalf("%s must call compatibilityRun once with its literal mode, family and part", entry.Name.Name)
		}
		statement, ok := entry.Body.List[0].(*ast.ExprStmt)
		if !ok {
			t.Fatalf("%s has no partition call", entry.Name.Name)
		}
		call, ok := statement.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 4 {
			t.Fatalf("%s has no four-argument partition call", entry.Name.Name)
		}
		run, runOK := call.Fun.(*ast.Ident)
		caller, callerOK := call.Args[0].(*ast.Ident)
		sessions, sessionsOK := call.Args[1].(*ast.Ident)
		familyLiteral, familyOK := call.Args[2].(*ast.BasicLit)
		partLiteral, partOK := call.Args[3].(*ast.BasicLit)
		if !runOK || run.Name != "compatibilityRun" || !callerOK || caller.Name != "t" ||
			!sessionsOK || sessions.Name != []string{"false", "true"}[mode] ||
			!familyOK || familyLiteral.Kind != token.STRING || !partOK || partLiteral.Kind != token.INT {
			t.Fatalf("%s must call compatibilityRun(t, sessions, family, part) with literal partition arguments", entry.Name.Name)
		}
		family, err := strconv.Unquote(familyLiteral.Value)
		if err != nil {
			t.Fatalf("%s names no family: %v", entry.Name.Name, err)
		}
		counts, exists := compatibilityPartCounts[family]
		if !exists {
			t.Fatalf("%s names unpartitioned family %q", entry.Name.Name, family)
		}
		part, err := strconv.Atoi(partLiteral.Value)
		if err != nil || part < 1 || part > counts[mode] {
			t.Fatalf("%s names invalid part %s of %s mode %d", entry.Name.Name, partLiteral.Value, family, mode)
		}
		if want := compatibilityPartName(mode, family, part); entry.Name.Name != want {
			t.Fatalf("%s duplicates or misnames partition %s", entry.Name.Name, want)
		}
		for index, drive := range families[family] {
			if index%counts[mode] == part-1 {
				partitions[entry.Name.Name] = append(partitions[entry.Name.Name], drive)
				assigned[fmt.Sprint(mode)+"/"+family][drive.name]++
			}
		}
		if len(partitions[entry.Name.Name]) == 0 {
			t.Fatalf("%s has no write drives", entry.Name.Name)
		}
	}
	for family, drives := range families {
		for mode, parts := range compatibilityPartCounts[family] {
			for part := 1; part <= parts; part++ {
				if name := compatibilityPartName(mode, family, part); len(partitions[name]) == 0 {
					t.Fatalf("%s has no entry function or no write drives", name)
				}
			}
			for _, drive := range drives {
				if count := assigned[fmt.Sprint(mode)+"/"+family][drive.name]; count != 1 {
					t.Fatalf("%s mode %d write drive %q belongs to %d entry functions, want exactly one", family, mode, drive.name, count)
				}
			}
		}
	}
	return partitions
}

func TestEveryWriteCompatibilityDriveHasExactlyOnePartPerMode(t *testing.T) {
	t.Parallel()
	compatibilityPartitions(t, compatibilityDrives(t))
	listed, err := parser.ParseFile(token.NewFileSet(), "rls_listed_writes_test.go", nil, 0)
	if err != nil {
		t.Fatalf("read the listed writes' entry functions: %v", err)
	}
	parts := 0
	for _, declaration := range listed.Decls {
		if entry, ok := declaration.(*ast.FuncDecl); ok && strings.HasPrefix(entry.Name.Name, listedWritePrefix) {
			parts++
		}
	}
	if parts != listedWriteParts {
		t.Errorf("the listed writes have %d entry functions for %d parts", parts, listedWriteParts)
	}
}

func (world *compatibilityWorld) serve(t *testing.T, route apiRoute, sent tourRequest) *httptest.ResponseRecorder {
	t.Helper()
	if sent.As.Cookie != nil {
		restore := compatibilityCommandSignIn(world.tour)
		defer restore()
	}
	return world.server.serve(t, world.tour.request(t, route, sent, ""))
}

func compatibilityRun(t *testing.T, sessions bool, family string, part int) {
	t.Helper()
	t.Parallel()
	counts, exists := compatibilityPartCounts[family]
	if !exists {
		t.Fatalf("write family %q has no partition counts", family)
	}
	mode := 0
	if sessions {
		mode = 1
	}
	if part < 1 || part > counts[mode] {
		t.Fatalf("write family %s mode %d has no part %d", family, mode, part)
	}
	partitions := compatibilityPartitions(t, compatibilityDrives(t))
	name := compatibilityPartName(mode, family, part)
	if t.Name() != name {
		t.Fatalf("entry %s runs partition %s", t.Name(), name)
	}
	drives := partitions[name]
	if len(drives) == 0 {
		t.Fatalf("%s has no write drives", name)
	}
	callers := []string{"as-the-drive", "person", "another-person", "anonymous", "shared-agent", "personal-person", "personal-scopeless", "broker-named", "broker-person", "service-account", "restricted-member"}
	if sessions {
		callers = []string{"as-the-drive", "shared-agent", "personal-scopeless", "broker-named", "broker-person", "restricted-member"}
	}
	for _, private := range []bool{false, true} {
		phase := "all-public"
		if private {
			phase = "unrelated-project-private"
		}
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			baseline, request := newCompatibilityWorld(t, false), newCompatibilityWorld(t, true)
			worlds := []*compatibilityWorld{baseline, request}
			for _, world := range worlds {
				if private {
					world.makeUnrelatedPrivate(t)
				}
				world.requireFixtureBehavior(t, private, sessions)
			}
			var restrictedWorlds []*compatibilityWorld
			restricted := func() []*compatibilityWorld {
				if restrictedWorlds == nil {
					restrictedWorlds = []*compatibilityWorld{newCompatibilityWorld(t, false), newCompatibilityWorld(t, true)}
					for _, world := range restrictedWorlds {
						if private {
							world.makeUnrelatedPrivate(t)
						}
					}
				}
				return restrictedWorlds
			}
			counted := map[string]int{}
			for _, drive := range drives {
				t.Run(drive.name, func(t *testing.T) {
					for _, caller := range callers {
						t.Run(caller, func(t *testing.T) {
							answers := [2]*httptest.ResponseRecorder{}
							fixtureProjects := [2][]string{}
							callerWorlds := worlds
							if caller == "restricted-member" {
								callerWorlds = restricted()
							}
							for index, world := range callerWorlds {
								var previousProjects []string
								if caller == "restricted-member" {
									previousProjects = world.projects(t, private)
								}
								sent := drive.setup(t, world.tour)
								if private {
									session := sent.Path["session_id"]
									switch drive.route.Pattern {
									case "/api/v1/messages/{id}/deliveries/{attempt}/accept", "/api/v2/messages/{id}/deliveries/{attempt}/state":
										actor, _ := compatibilityBody(t, sent.Body)["actor"].(map[string]any)
										session, _ = actor["id"].(string)
									}
									if session != "" {
										world.authorizeSession(t, session)
									}
								}
								fixtureProjects[index] = world.projects(t, private)
								route := drive.route
								if caller == "restricted-member" {
									fixtureProjects[index] = slices.DeleteFunc(fixtureProjects[index], func(project string) bool {
										if fixture := world.tour.compatibilityPremortem; fixture != nil &&
											route.Method+" "+route.Pattern == premortemConvertRoute && project == fixture.project {
											return false
										}
										return project != compatibilityAdmitted && slices.Contains(previousProjects, project)
									})
									sent.As = world.restrictedCaller(t, fixtureProjects[index], sessions)
								} else if caller != "as-the-drive" {
									sent.As = world.callers[caller]
								}
								var sessionExpected compatibilitySessionExpected
								if sessions {
									original := sent.As
									if sent.As.Login != "" || sent.As.Token == "" {
										sent.As = world.callers["shared-agent"]
									}
									if caller == "as-the-drive" && (original.Login != "" || original.Token == "") {
										sent.As = compatibilityProvenSessionCaller(t, world.tour, route, sent)
									}
									sent = compatibilitySessionRequest(t, world.tour, route, sent, sent.As)
									sessionExpected = world.prepareSessionDrive(t, drive, &sent, original, caller)
								}
								if caller == "restricted-member" {
									world.requireRestrictedViewer(t, route, sent, fixtureProjects[index], private, sessions)
								}
								world.server.awaitWork(t)
								compatibilityRequirePremortemInputs(t, world.tour, route)
								answers[index] = world.serve(t, route, sent)
								world.server.awaitWork(t)
								compatibilityRequirePremortemInputs(t, world.tour, route)
								if sessions {
									world.requireSessionOutcome(t, drive, sessionExpected, answers[index])
								}
								world.projects(t, private)
							}
							if !slices.Equal(fixtureProjects[0], fixtureProjects[1]) {
								t.Fatalf("owner/request target fixture projects differ: %v / %v", fixtureProjects[0], fixtureProjects[1])
							}
							if !sessions && caller == "as-the-drive" && answers[0].Code != drive.status {
								t.Fatalf("the owner pool answers %d %s, want the drive's %d", answers[0].Code, cutBody(answers[0].Body.String()), drive.status)
							}
							for index, answer := range answers {
								if answer.Code == http.StatusInternalServerError {
									t.Fatalf("pool %d failed rather than exercising compatibility: %s", index, answer.Body)
								}
							}
							if caller == "restricted-member" && (drive.route.Sight == sightProjectSettings ||
								(drive.route.Sight == sightOpenOnly || drive.route.Sight == sightUntilPrivate) &&
									(!sessions || len(callerRuleScopes(drive.route.Caller)) == 0)) {
								if answers[0].Code != http.StatusForbidden || gateRefusalOf(answers[0]).Code != apicode.RestrictedMember.Name() {
									t.Fatalf("the restricted drive answers %d %s, want 403 RESTRICTED_MEMBER", answers[0].Code, answers[0].Body)
								}
							}
							if caller == "restricted-member" && drive.route.Method == http.MethodPatch &&
								(drive.route.Pattern == "/api/v1/issues/{key}" || drive.route.Pattern == "/api/v2/issues/{key}") &&
								drive.name == drive.route.Method+" "+drive.route.Pattern && answers[0].Code != drive.status {
								t.Fatalf("the restricted member's admitted issue edit answers %d %s, want %d",
									answers[0].Code, answers[0].Body, drive.status)
							}
							requireCompatibleAnswer(t, drive.route, answers[0], answers[1])
							if answers[0].Code >= 200 && answers[0].Code < 300 {
								counted["successful pairs"]++
							} else {
								counted["refused pairs"]++
							}
						})
					}
				})
			}
			t.Logf("%s part %d/%d, %s: %d driven route cases, %d successful pairs, %d refused pairs",
				family, part, counts[mode], phase, len(drives), counted["successful pairs"], counted["refused pairs"])
		})
	}
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAgents1(t *testing.T) {
	compatibilityRun(t, false, "agents", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts1(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts2(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts3(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts4(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts5(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 5)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts6(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 6)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks1(t *testing.T) {
	compatibilityRun(t, false, "asks", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks2(t *testing.T) {
	compatibilityRun(t, false, "asks", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks3(t *testing.T) {
	compatibilityRun(t, false, "asks", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks4(t *testing.T) {
	compatibilityRun(t, false, "asks", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments1(t *testing.T) {
	compatibilityRun(t, false, "comments", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments2(t *testing.T) {
	compatibilityRun(t, false, "comments", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments3(t *testing.T) {
	compatibilityRun(t, false, "comments", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments4(t *testing.T) {
	compatibilityRun(t, false, "comments", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues1(t *testing.T) {
	compatibilityRun(t, false, "issues", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues2(t *testing.T) {
	compatibilityRun(t, false, "issues", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues3(t *testing.T) {
	compatibilityRun(t, false, "issues", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues4(t *testing.T) {
	compatibilityRun(t, false, "issues", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues5(t *testing.T) {
	compatibilityRun(t, false, "issues", 5)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues6(t *testing.T) {
	compatibilityRun(t, false, "issues", 6)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues7(t *testing.T) {
	compatibilityRun(t, false, "issues", 7)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues8(t *testing.T) {
	compatibilityRun(t, false, "issues", 8)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe1(t *testing.T) {
	compatibilityRun(t, false, "me", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe2(t *testing.T) {
	compatibilityRun(t, false, "me", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe3(t *testing.T) {
	compatibilityRun(t, false, "me", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMessages1(t *testing.T) {
	compatibilityRun(t, false, "messages", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMessages2(t *testing.T) {
	compatibilityRun(t, false, "messages", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerProjects1(t *testing.T) {
	compatibilityRun(t, false, "projects", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerProjects2(t *testing.T) {
	compatibilityRun(t, false, "projects", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerOther1(t *testing.T) {
	compatibilityRun(t, false, "other", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerOther2(t *testing.T) {
	compatibilityRun(t, false, "other", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicAgents1(t *testing.T) {
	compatibilityRun(t, true, "agents", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts1(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts2(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts3(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 3)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicAsks1(t *testing.T) {
	compatibilityRun(t, true, "asks", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicAsks2(t *testing.T) {
	compatibilityRun(t, true, "asks", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicComments1(t *testing.T) {
	compatibilityRun(t, true, "comments", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicComments2(t *testing.T) {
	compatibilityRun(t, true, "comments", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues1(t *testing.T) {
	compatibilityRun(t, true, "issues", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues2(t *testing.T) {
	compatibilityRun(t, true, "issues", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues3(t *testing.T) {
	compatibilityRun(t, true, "issues", 3)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues4(t *testing.T) {
	compatibilityRun(t, true, "issues", 4)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMe1(t *testing.T) {
	compatibilityRun(t, true, "me", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMe2(t *testing.T) {
	compatibilityRun(t, true, "me", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMessages1(t *testing.T) {
	compatibilityRun(t, true, "messages", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicProjects1(t *testing.T) {
	compatibilityRun(t, true, "projects", 1)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicOther1(t *testing.T) {
	compatibilityRun(t, true, "other", 1)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts7(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 7)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts8(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 8)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts9(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 9)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts10(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 10)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts11(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 11)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts12(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 12)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts13(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 13)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts14(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 14)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts15(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 15)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts16(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 16)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts17(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 17)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerArtifacts18(t *testing.T) {
	compatibilityRun(t, false, "artifacts", 18)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks5(t *testing.T) {
	compatibilityRun(t, false, "asks", 5)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks6(t *testing.T) {
	compatibilityRun(t, false, "asks", 6)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks7(t *testing.T) {
	compatibilityRun(t, false, "asks", 7)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerAsks8(t *testing.T) {
	compatibilityRun(t, false, "asks", 8)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments5(t *testing.T) {
	compatibilityRun(t, false, "comments", 5)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments6(t *testing.T) {
	compatibilityRun(t, false, "comments", 6)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments7(t *testing.T) {
	compatibilityRun(t, false, "comments", 7)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerComments8(t *testing.T) {
	compatibilityRun(t, false, "comments", 8)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues9(t *testing.T) {
	compatibilityRun(t, false, "issues", 9)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues10(t *testing.T) {
	compatibilityRun(t, false, "issues", 10)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues11(t *testing.T) {
	compatibilityRun(t, false, "issues", 11)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues12(t *testing.T) {
	compatibilityRun(t, false, "issues", 12)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues13(t *testing.T) {
	compatibilityRun(t, false, "issues", 13)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues14(t *testing.T) {
	compatibilityRun(t, false, "issues", 14)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues15(t *testing.T) {
	compatibilityRun(t, false, "issues", 15)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues16(t *testing.T) {
	compatibilityRun(t, false, "issues", 16)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues17(t *testing.T) {
	compatibilityRun(t, false, "issues", 17)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues18(t *testing.T) {
	compatibilityRun(t, false, "issues", 18)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues19(t *testing.T) {
	compatibilityRun(t, false, "issues", 19)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues20(t *testing.T) {
	compatibilityRun(t, false, "issues", 20)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues21(t *testing.T) {
	compatibilityRun(t, false, "issues", 21)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues22(t *testing.T) {
	compatibilityRun(t, false, "issues", 22)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues23(t *testing.T) {
	compatibilityRun(t, false, "issues", 23)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues24(t *testing.T) {
	compatibilityRun(t, false, "issues", 24)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe4(t *testing.T) {
	compatibilityRun(t, false, "me", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe5(t *testing.T) {
	compatibilityRun(t, false, "me", 5)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe6(t *testing.T) {
	compatibilityRun(t, false, "me", 6)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMessages3(t *testing.T) {
	compatibilityRun(t, false, "messages", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMessages4(t *testing.T) {
	compatibilityRun(t, false, "messages", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerProjects3(t *testing.T) {
	compatibilityRun(t, false, "projects", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerProjects4(t *testing.T) {
	compatibilityRun(t, false, "projects", 4)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerOther3(t *testing.T) {
	compatibilityRun(t, false, "other", 3)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerOther4(t *testing.T) {
	compatibilityRun(t, false, "other", 4)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts4(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 4)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts5(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 5)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts6(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 6)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts7(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 7)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts8(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 8)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicArtifacts9(t *testing.T) {
	compatibilityRun(t, true, "artifacts", 9)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicAsks3(t *testing.T) {
	compatibilityRun(t, true, "asks", 3)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicAsks4(t *testing.T) {
	compatibilityRun(t, true, "asks", 4)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicComments3(t *testing.T) {
	compatibilityRun(t, true, "comments", 3)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicComments4(t *testing.T) {
	compatibilityRun(t, true, "comments", 4)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues5(t *testing.T) {
	compatibilityRun(t, true, "issues", 5)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues6(t *testing.T) {
	compatibilityRun(t, true, "issues", 6)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues7(t *testing.T) {
	compatibilityRun(t, true, "issues", 7)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues8(t *testing.T) {
	compatibilityRun(t, true, "issues", 8)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues9(t *testing.T) {
	compatibilityRun(t, true, "issues", 9)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues10(t *testing.T) {
	compatibilityRun(t, true, "issues", 10)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues11(t *testing.T) {
	compatibilityRun(t, true, "issues", 11)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues12(t *testing.T) {
	compatibilityRun(t, true, "issues", 12)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMe3(t *testing.T) {
	compatibilityRun(t, true, "me", 3)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMe4(t *testing.T) {
	compatibilityRun(t, true, "me", 4)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMessages2(t *testing.T) {
	compatibilityRun(t, true, "messages", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicProjects2(t *testing.T) {
	compatibilityRun(t, true, "projects", 2)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicOther2(t *testing.T) {
	compatibilityRun(t, true, "other", 2)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues25(t *testing.T) {
	compatibilityRun(t, false, "issues", 25)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues26(t *testing.T) {
	compatibilityRun(t, false, "issues", 26)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues27(t *testing.T) {
	compatibilityRun(t, false, "issues", 27)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues28(t *testing.T) {
	compatibilityRun(t, false, "issues", 28)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues29(t *testing.T) {
	compatibilityRun(t, false, "issues", 29)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues30(t *testing.T) {
	compatibilityRun(t, false, "issues", 30)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues31(t *testing.T) {
	compatibilityRun(t, false, "issues", 31)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues32(t *testing.T) {
	compatibilityRun(t, false, "issues", 32)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues33(t *testing.T) {
	compatibilityRun(t, false, "issues", 33)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues34(t *testing.T) {
	compatibilityRun(t, false, "issues", 34)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues35(t *testing.T) {
	compatibilityRun(t, false, "issues", 35)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerIssues36(t *testing.T) {
	compatibilityRun(t, false, "issues", 36)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues13(t *testing.T) {
	compatibilityRun(t, true, "issues", 13)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues14(t *testing.T) {
	compatibilityRun(t, true, "issues", 14)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues15(t *testing.T) {
	compatibilityRun(t, true, "issues", 15)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues16(t *testing.T) {
	compatibilityRun(t, true, "issues", 16)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues17(t *testing.T) {
	compatibilityRun(t, true, "issues", 17)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicIssues18(t *testing.T) {
	compatibilityRun(t, true, "issues", 18)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe7(t *testing.T) {
	compatibilityRun(t, false, "me", 7)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe8(t *testing.T) {
	compatibilityRun(t, false, "me", 8)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe9(t *testing.T) {
	compatibilityRun(t, false, "me", 9)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe10(t *testing.T) {
	compatibilityRun(t, false, "me", 10)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMe5(t *testing.T) {
	compatibilityRun(t, true, "me", 5)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicMe6(t *testing.T) {
	compatibilityRun(t, true, "me", 6)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerOther5(t *testing.T) {
	compatibilityRun(t, false, "other", 5)
}

func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerOther6(t *testing.T) {
	compatibilityRun(t, false, "other", 6)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicOther3(t *testing.T) {
	compatibilityRun(t, true, "other", 3)
}

func TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublicOther4(t *testing.T) {
	compatibilityRun(t, true, "other", 4)
}
