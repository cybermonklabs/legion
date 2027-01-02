//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
)

const (
	veiledProject = "VEILED"
	keptProject   = "KEPT"
	secretProject = "SECRET"

	lossFullMember    = "loss-full@example.com"
	lossLimitedMember = "loss-limited@example.com"
	lossWorkflow      = "example-org/example-repo/.github/workflows/nightly.yaml@refs/heads/main"
)

type projectLoss struct {
	name         string
	answer       func(jkt string) ciphertoken.Introspection
	listed, lost []string
}

func (loss projectLoss) before(answer ciphertoken.Introspection) ciphertoken.Introspection {
	answer.Projects, answer.IssuedProjects = loss.listed, nil
	return answer
}

func (loss projectLoss) after(answer ciphertoken.Introspection) ciphertoken.Introspection {
	answer.Projects, answer.IssuedProjects = []string{}, loss.listed
	for _, project := range loss.listed {
		if !slices.Contains(loss.lost, project) {
			answer.Projects = append(answer.Projects, project)
		}
	}
	return answer
}

func personsToken(person, scope string) func(string) ciphertoken.Introspection {
	return func(jkt string) ciphertoken.Introspection {
		answer := apitest.LiveNamedToken(jkt)
		answer.Person, answer.ProjectScope = person, scope
		return answer
	}
}

func projectLosses() []projectLoss {
	one, two := []string{veiledProject}, []string{keptProject, veiledProject}
	return []projectLoss{
		{name: "a workflow's named token", listed: one, lost: one, answer: func(jkt string) ciphertoken.Introspection {
			answer := apitest.LiveJobNamedToken(jkt)
			answer.Service = lossWorkflow
			return answer
		}},
		{name: "a cluster account's named token", listed: one, lost: one, answer: apitest.LiveJobNamedToken},
		{name: "a full member's named token", listed: one, lost: one, answer: personsToken(lossFullMember, cipheroauth.ProjectScopeNamed)},
		{name: "a limited member's named token", listed: one, lost: one, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopeNamed)},
		{name: "a full member's person token", listed: one, lost: one, answer: personsToken(lossFullMember, cipheroauth.ProjectScopePerson)},
		{name: "a limited member's person token", listed: one, lost: one, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopePerson)},
		{name: "a limited member's person token that keeps a project", listed: two, lost: one, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopePerson)},
		{name: "a limited member's person token that lost both its projects", listed: two, lost: two, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopePerson)},
	}
}

func lossNamed(t *testing.T, name string) projectLoss {
	t.Helper()
	losses := projectLosses()
	at := slices.IndexFunc(losses, func(loss projectLoss) bool { return loss.name == name })
	if at < 0 {
		t.Fatalf("no loss is named %q", name)
	}
	return losses[at]
}

func (loss projectLoss) of(project string) projectLoss {
	loss.listed, loss.lost = []string{project}, []string{project}
	return loss
}

func seedLossMembers(t *testing.T, database *store.Store, deps core.Deps, public string) {
	t.Helper()
	testserver.SeedMember(t, database, deps, lossFullMember, "full", veiledProject)
	testserver.SeedMember(t, database, deps, lossLimitedMember, "restricted", veiledProject)
	if public != "" {
		testserver.SeedMember(t, database, deps, lossLimitedMember, "restricted", public)
	}
}

type gateAnswer struct {
	status  int
	code    string
	reached bool
}

func (answer gateAnswer) String() string {
	if answer.reached {
		return "the handler"
	}
	return fmt.Sprintf("%d %s", answer.status, answer.code)
}

func refusalCode(response *httptest.ResponseRecorder) string {
	var body struct {
		Code string `json:"code"`
	}
	if response.Code < http.StatusBadRequest || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		return ""
	}
	return body.Code
}

type gateTarget struct {
	name string
	ids  map[string]string
}

type gateWalk struct {
	rig     *testserver.PrivateProjectRig
	table   []core.ApiRouteForTest
	routes  []core.ApiRouteForTest
	targets []gateTarget
}

func newGateWalk(t *testing.T, version core.ApiVersionForTest) *gateWalk {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	walk := &gateWalk{rig: rig, table: append(testserver.ServedRoutes(rig.Served), testserver.MadeUpRoutes()...)}
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool { return route.Version == version })
	for _, route := range core.RoutesAndEntries(walk.table) {
		switch route.Version {
		case version:
			if !testserver.MadeUp(route) {
				visits.Add(route)
			}
			walk.routes = append(walk.routes, route)
		case core.ApiV1, core.ApiV2:
		default:
			t.Fatalf("%s %s is of version %d, which no test walks", route.Method, route.Pattern, route.Version)
		}
	}
	for _, project := range []string{veiledProject, keptProject, secretProject} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	for _, project := range []string{apitest.BrokerTestProject, veiledProject, keptProject, secretProject, ""} {
		target := gateTarget{name: project, ids: map[string]string{}}
		for _, kind := range sweepKinds {
			switch {
			case project != "":
				target.ids[kind] = rig.SweepMake(t, project, kind)[0]
			case kind == "issues":
				target.ids[kind] = apitest.MissingIssue
			case kind == "projects":
				target.ids[kind] = apitest.MissingProject
			default:
				target.ids[kind] = uuid.NewString()
			}
		}
		if project == "" {
			target.name = "nothing"
		}
		walk.targets = append(walk.targets, target)
	}
	seedLossMembers(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, lossLimitedMember, "restricted", keptProject)
	for _, project := range []string{veiledProject, keptProject, secretProject} {
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, project)
	}
	return walk
}

func (walk *gateWalk) each(t *testing.T, visit func(route core.ApiRouteForTest, target gateTarget, send func(token string) gateAnswer)) {
	t.Helper()
	for _, route := range walk.routes {
		chain := testserver.ChainOf(t, walk.rig.Served, walk.table, route, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Reached", "yes")
			w.WriteHeader(http.StatusNoContent)
		})
		kind := sweepKind(route.Pattern)
		targets := walk.targets
		if kind == "" {
			targets = []gateTarget{{name: "no object"}}
		}
		for _, target := range targets {
			path := route.Pattern
			if kind != "" {
				path = sweepPath(path, target.ids[kind])
			}
			asked := testserver.AtPublicAddress(t, walk.table, route, testserver.ReadOnlyProbePath(path), testserver.RouteProbePayload(route))
			visit(route, target, func(token string) gateAnswer {
				request := walk.rig.Caller.Presenting(t, asked.Method, asked.Target, token, asked.Body)
				request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
				response := httptest.NewRecorder()
				chain.ServeHTTP(response, request)
				return gateAnswer{status: response.Code, code: refusalCode(response), reached: response.Header().Get("Reached") != ""}
			})
		}
	}
}

func TestALostProjectOpensNoV1RouteForAWorkflow(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a workflow's named token"))
}

func TestALostProjectOpensNoV2RouteForAWorkflow(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a workflow's named token"))
}

func TestALostProjectOpensNoV1RouteForAClusterAccount(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a cluster account's named token"))
}

func TestALostProjectOpensNoV2RouteForAClusterAccount(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a cluster account's named token"))
}

func TestALostProjectOpensNoV1RouteForAFullMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a full member's named token"))
}

func TestALostProjectOpensNoV2RouteForAFullMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a full member's named token"))
}

func TestALostProjectOpensNoV1RouteForALimitedMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's named token"))
}

func TestALostProjectOpensNoV2RouteForALimitedMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's named token"))
}

func TestALostProjectOpensNoV1RouteForAFullMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a full member's person token"))
}

func TestALostProjectOpensNoV2RouteForAFullMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a full member's person token"))
}

func TestALostProjectOpensNoV1RouteForALimitedMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's person token"))
}

func TestALostProjectOpensNoV2RouteForALimitedMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's person token"))
}

func TestALostProjectOpensNoV1RouteForALimitedMemberWhoKeepsAProject(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's person token that keeps a project"))
}

func TestALostProjectOpensNoV2RouteForALimitedMemberWhoKeepsAProject(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's person token that keeps a project"))
}

func TestALostProjectOpensNoV1RouteForALimitedMemberWhoLostBothProjects(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's person token that lost both its projects"))
}

func TestALostProjectOpensNoV2RouteForALimitedMemberWhoLostBothProjects(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's person token that lost both its projects"))
}

func walkTheRoutesAfterALoss(t *testing.T, version core.ApiVersionForTest, loss projectLoss) {
	t.Helper()
	walk := newGateWalk(t, version)
	deployments, projects := 0, 0
	for _, route := range walk.routes {
		switch route.Scope {
		case core.ScopeDeploymentForTest:
			deployments++
		case core.ScopeProjectForTest:
			projects++
		}
	}
	if deployments == 0 || projects == 0 {
		t.Fatalf("the table holds %d writes of the deployment and %d of a project, so the walk proves nothing", deployments, projects)
	}
	const held, lost = "before-the-loss", "after-the-loss"
	walk.rig.Broker.Says(held, loss.before(loss.answer(walk.rig.Caller.Jkt)))
	walk.rig.Broker.Says(lost, loss.after(loss.answer(walk.rig.Caller.Jkt)))
	reached, refused := 0, 0
	walk.each(t, func(route core.ApiRouteForTest, target gateTarget, send func(string) gateAnswer) {
		before, after := send(held), send(lost)
		if before.reached {
			reached++
		} else {
			refused++
		}
		ofTheLost := slices.Contains(loss.lost, target.name)
		if after == before || ofTheLost && !after.reached {
			return
		}
		t.Errorf("%s: %s %s at %s: %s before the loss and %s after it", loss.name, route.Method, route.Pattern, target.name, before, after)
	})
	if reached == 0 || refused == 0 {
		t.Fatalf("before the loss %d requests of %s reached a handler and %d were refused, so the walk proves nothing", reached, loss.name, refused)
	}
	t.Logf("before the loss %d requests of %s reached a handler and %d were refused", reached, loss.name, refused)
}

func TestAnAccountThatNeverNamedAProjectIsHeldToNoneOnV1(t *testing.T) {
	t.Parallel()
	holdATokenWithoutAProjectToNone(t, newGateWalk(t, core.ApiV1), apitest.PersonlessAccountToken)
}

func TestAnAccountThatNeverNamedAProjectIsHeldToNoneOnV2(t *testing.T) {
	t.Parallel()
	holdATokenWithoutAProjectToNone(t, newGateWalk(t, core.ApiV2), apitest.PersonlessAccountToken)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part1(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV1)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part2(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV1)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part1(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV2)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part2(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV2)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part3(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV2)
}

func personsTokenWalkTests(version core.ApiVersionForTest) []func(*testing.T) {
	if version == core.ApiV1 {
		return []func(*testing.T){
			TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part1,
			TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part2,
		}
	}
	return []func(*testing.T){
		TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part1,
		TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part2,
		TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part3,
	}
}

func holdAPersonsTokenWithoutAProjectToNone(t *testing.T, version core.ApiVersionForTest) {
	t.Helper()
	tests := personsTokenWalkTests(version)
	part := testPartOf(t, len(tests), tests)
	walk := newGateWalk(t, version)
	share := make([]core.ApiRouteForTest, 0, len(walk.routes)/len(tests)+1)
	for at := part; at < len(walk.routes); at += len(tests) {
		share = append(share, walk.routes[at])
	}
	walk.routes = share
	holdATokenWithoutAProjectToNone(t, walk, personsToken(lossFullMember, cipheroauth.ProjectScopeNamed))
}

func holdATokenWithoutAProjectToNone(t *testing.T, walk *gateWalk, token func(jkt string) ciphertoken.Introspection) {
	t.Helper()
	const never = "a-token-that-never-named-a-project"
	answer := token(walk.rig.Caller.Jkt)
	answer.Projects = nil
	walk.rig.Broker.Says(never, answer)
	held := func(answer gateAnswer) bool {
		return answer.code == apicode.ProjectScope.V1Name() || answer.code == apicode.ProjectScopeDeployment.V1Name()
	}
	bound, deployments := 0, 0
	walk.each(t, func(route core.ApiRouteForTest, target gateTarget, send func(string) gateAnswer) {
		if held(send(apitest.ScopedToken)) {
			bound++
		}
		answer := send(never)
		if held(answer) {
			t.Errorf("%s %s at %s answers a token that never named a project %s", route.Method, route.Pattern, target.name, answer)
		}
		if answer.reached && route.Scope == core.ScopeDeploymentForTest {
			deployments++
		}
	})
	if bound == 0 || deployments == 0 {
		t.Fatalf("a token of one project was held to it %d times, and %d writes of the deployment were allowed, so the walk proves nothing", bound, deployments)
	}
	t.Logf("a token of one project was held to it %d times; %d writes of the deployment were allowed", bound, deployments)
}
