package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	hiddenAncestorsProject = "HIDE"
	parkedBelowTheHidden   = "Cobalt anchor parked"
)

const hiddenAncestors = 2

var relatedCheckCounts = []string{
	".total", ".completed", ".by_outcome.none", ".by_reason.no_embedder", ".by_search.keywords_only", ".by_source_kind.issue",
	".keyword_ms.count", ".keyword_ms.over_300ms", ".total_ms.count", ".total_ms.over_300ms",
}

var relatedCheckPercentiles = []string{
	".keyword_ms.p50", ".keyword_ms.p95", ".keyword_ms.max", ".total_ms.p50", ".total_ms.p95", ".total_ms.max",
}

// hiddenRowsCounted names the numbers that count hidden rows where the server reads as the
// owner. As the request role each may be lower by no more than hiddenAncestors.
var hiddenRowsCounted = map[string][]string{
	"GET /api/v1/priorities":           {".priorities[].work.by_status.triage"},
	"GET /api/v2/priorities":           {".items[].work.by_status.triage"},
	"GET /api/v2/priorities/{id}/acts": {".total"},
	"GET /api/v2/projects":             {".total"},
	"GET /api/v1/related-checks":       relatedCheckCounts,
	"GET /api/v2/related-check-stats":  relatedCheckCounts,
}

var hiddenRowsMeasured = map[string][]string{
	"GET /api/v1/agents/{session_id}/answers": {".cursor"},
	"GET /api/v1/related-checks":              relatedCheckPercentiles,
	"GET /api/v2/related-check-stats":         relatedCheckPercentiles,
}

func TestV1ReadsKeepValuesBelowAHiddenParentBeforeTheFills(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, false, false)
}

func TestV1ReadsKeepValuesBelowAHiddenParentAfterTheFills(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, true, false)
}

func TestV2ReadsKeepValuesBelowAHiddenParentBeforeTheFills(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, false, true)
}

func TestV2ReadsKeepValuesBelowAHiddenParentAfterTheFills(t *testing.T) {
	t.Parallel()
	compareReadsBelowAHiddenParent(t, true, true)
}

// compareReadsBelowAHiddenParent sends every GET row of /api/v2, or every other one, to two servers
// over one store, one reading as the owner and one as the request role, for a caller who cannot see
// the parent that each visible issue takes its priority and one of its priorities' advances from. The
// answers may differ only where the owner's names the hidden project or is worked out from its rows.
func compareReadsBelowAHiddenParent(t *testing.T, filled, v2 bool) {
	in := func(pattern string) bool { return strings.HasPrefix(pattern, "/api/v2/") == v2 }
	world := newWorldBelowAnotherProject(t, filled)
	pair := newAllPublicPair(t, world)
	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	senders := []driveSend{world.brokerSend("a session's token", world.writer), personalSend("a person's token", world.personalWriter)}
	compare := func(report func(route, path string, got, want any)) (answered int, inherited map[string]bool) {
		inherited = map[string]bool{}
		for _, route := range pair.request.served.routes() {
			name := route.Method + " " + route.Pattern
			drive, driven := drives[name]
			if route.Method != http.MethodGet || !driven || !in(route.Pattern) {
				continue
			}
			for _, sender := range senders {
				target := world.fill(t, drive.target)
				owner := pair.owner.serve(t, sender.request(t, target))
				pair.owner.awaitWork(t)
				request := pair.request.serve(t, sender.request(t, target))
				pair.request.awaitWork(t)
				if owner.Code != request.Code {
					report(name, "the status", request.Code, owner.Code)
					continue
				}
				if owner.Code < http.StatusMultipleChoices {
					answered++
				}
				var got, want any
				if json.Unmarshal(request.Body.Bytes(), &got) != nil || json.Unmarshal(owner.Body.Bytes(), &want) != nil {
					if request.Body.String() != owner.Body.String() {
						report(name, "the text", request.Body.String(), owner.Body.String())
					}
					continue
				}
				if strings.Contains(owner.Body.String(), `"resolved_priority":1`) {
					inherited[name] = true
				}
				if strings.HasSuffix(route.Pattern, "/priorities") && !strings.Contains(owner.Body.String(), parkedBelowTheHidden) {
					t.Errorf("%s holds no parked issue as the owner, so it compared none: %s", name, cutBody(owner.Body.String()))
				}
				for _, member := range drive.volatile {
					dropMember(got, strings.Split(member.path, "."))
					dropMember(want, strings.Split(member.path, "."))
				}
				walkDifferences("", got, want, func(path string, got, want any) { report(name, path, got, want) })
			}
		}
		return answered, inherited
	}

	compare(func(route, path string, got, want any) {
		t.Errorf("while every project is public, %s answers %s = %s, and %s as the owner", route, path, cutBody(jsonOf(got)), cutBody(jsonOf(want)))
	})
	seedExec(t, world.raw, "admit the hidden project's holder", `insert into people (email, member_kind) values ($1, 'full')`, everyProjectsHolder)
	makeProjectPrivateTo(t, world.raw, world.rig.deps.Events, hiddenAncestorsProject, everyProjectsHolder)
	answered, inherited := compare(func(route, path string, got, want any) {
		if namesOnlyTheHidden(got, want) || slices.Contains(hiddenRowsMeasured[route], path) ||
			slices.Contains(hiddenRowsCounted[route], path) && countsOnlyTheHidden(got, want) {
			return
		}
		t.Errorf("%s answers %s = %s as the request role, and %s as the owner", route, path, cutBody(jsonOf(got)), cutBody(jsonOf(want)))
	})
	for _, route := range []string{
		"GET /api/v1/asks/open", "GET /api/v1/inbox", "GET /api/v1/issues", "GET /api/v1/issues/{key}", "GET /api/v1/me/replies",
		"GET /api/v1/projects/{key}/architecture", "GET /api/v2/issues", "GET /api/v2/me/inbox", "GET /api/v2/me/threads",
		"GET /api/v2/projects/{key}/issues", "GET /api/v2/projects/{key}/legion/board",
	} {
		if in(strings.TrimPrefix(route, "GET ")) && !inherited[route] {
			t.Errorf("%s answers no inherited priority as the owner, so it compared none", route)
		}
	}
	t.Logf("%d reads answered, %d routes with an inherited priority", answered, len(inherited))
}

func newWorldBelowAnotherProject(t *testing.T, filled bool) *driveWorld {
	t.Helper()
	world := newDriveWorld(t)
	handler := world.rig.handler
	createTestProject(t, handler, hiddenAncestorsProject)
	create := func(project, title string, more map[string]any) string {
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, more)
		return createAdvancingIssue(t, handler, body, "alice").Key
	}
	top := create(hiddenAncestorsProject, "Amber bridge above", map[string]any{"priority": 1, "advances": []string{world.values["priority"]}})
	parent := create(hiddenAncestorsProject, "Violet harbor between", map[string]any{"parent": top})
	boarded := create(driveProject, "Quartz lantern boarded", nil)
	createTestPriority(t, handler, map[string]any{"id": "parked-goal", "title": "The parked issue's own goal"}, "alice")
	parked := create(driveProject, parkedBelowTheHidden, map[string]any{"advances": []string{"parked-goal"}})
	moveTestIssue(t, handler, parked, "backlog", "alice")
	seedExec(t, world.raw, "give every visible root the hidden parent", `update issues set parent_key = $1 where parent_key is null and project_key <> $2`, parent, hiddenAncestorsProject)
	seedExec(t, world.raw, "leave no visible issue a priority of its own", `update issues set priority = null where project_key <> $1`, hiddenAncestorsProject)
	now := time.Now().UTC()
	seedLegionObservation(t, world.raw, driveProject, boarded, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	seedLegionRead(t, world.raw, driveProject, now, "")
	architecture := decodeBody[model.ArchitectureTree](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+driveProject+"/architecture", nil, "alice"))
	if len(architecture.Components) == 0 {
		t.Fatal("the seeded project has no component to attach an issue to")
	}
	requireTaken(t, "attach a component", patchComponents(t, handler, boarded, map[string]any{"mode": "explicit", "ids": []string{architecture.Components[0].ID}}), http.StatusOK)
	if filled {
		fillPriorityMembers(t, world.raw)
		fillIssueResolved(t, world.raw)
	}
	return world
}

// walkDifferences reports each place where two decoded answers differ, with array places left out. Where got's array is the
// shorter one, it is compared with what want's holds beside the elements that name the hidden project.
func walkDifferences(path string, got, want any, report func(path string, got, want any)) {
	switch wanted := want.(type) {
	case map[string]any:
		if have, ok := got.(map[string]any); ok {
			keys := maps.Clone(wanted)
			maps.Copy(keys, have)
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				walkDifferences(path+"."+key, have[key], wanted[key], report)
			}
			return
		}
	case []any:
		have, ok := got.([]any)
		if ok && len(have) < len(wanted) {
			wanted = slices.DeleteFunc(slices.Clone(wanted), namesTheHidden)
		}
		if ok && len(have) == len(wanted) {
			for index := range wanted {
				walkDifferences(path+"[]", have[index], wanted[index], report)
			}
			return
		}
	}
	if jsonOf(got) != jsonOf(want) {
		report(path, got, want)
	}
}

func jsonOf(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

func namesTheHidden(value any) bool {
	return strings.Contains(jsonOf(value), `"`+hiddenAncestorsProject)
}

func namesOnlyTheHidden(got, want any) bool {
	if node, isNode := want.(map[string]any); isNode && got == nil {
		want = node["id"]
	}
	named, ok := want.(string)
	return ok && strings.HasPrefix(named, hiddenAncestorsProject) && !strings.Contains(jsonOf(got), hiddenAncestorsProject)
}

func countsOnlyTheHidden(got, want any) bool {
	have, haveNumber := got.(float64)
	wanted, wantedNumber := want.(float64)
	return haveNumber && wantedNumber && have <= wanted && wanted-have <= hiddenAncestors
}

func seedLaunchPad(t *testing.T, database *store.Store, project string, snapshot int) {
	t.Helper()
	seedExec(t, database, "the architecture source of "+project, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values ($1, 1, 'example/launch', 'main', 1, '{"kind":"system","id":"test"}')`, project)
	seedExec(t, database, "the architecture snapshot of "+project, `insert into architecture_snapshots (id, project_key, commit, files) values ($2, $1, 'c1', '{}')`, project, snapshot)
	seedExec(t, database, "the component of "+project, `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values ($1, 'pad', 'The launch pad', '', null, $2, 1)`, project, snapshot)
}

// TestPriorityActsLeaveOutOnlyTheActOfAHiddenIssue holds the acts and their count exactly, where
// compareReadsBelowAHiddenParent lets the count be lower by any number up to hiddenAncestors.
func TestPriorityActsLeaveOutOnlyTheActOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const goal = "open-launch"
	createTestPriority(t, rig.handler, map[string]any{"id": goal, "title": "The open launch"}, brokerTestPerson)
	advancing := map[string]any{"advances": []string{goal}}
	shown := rig.issue(t, brokerTestProject, "Advances the launch in the open", advancing)
	hidden := rig.issue(t, privateTestProject, "Advances the launch in private", advancing)
	read := func(login string) page[displaymodel.PriorityAct] {
		t.Helper()
		answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/priorities/"+goal+"/acts", nil, login)
		requireTaken(t, "read the acts as "+login, answer, http.StatusOK)
		return decodeBody[page[displaymodel.PriorityAct]](t, answer)
	}
	public := read(unlistedPerson)
	rig.makePrivate(t)
	inside, outside := read(brokerTestPerson), read(unlistedPerson)
	of := func(issue string) func(displaymodel.PriorityAct) bool {
		return func(act displaymodel.PriorityAct) bool { return act.Issue == issue }
	}
	left := slices.DeleteFunc(slices.Clone(inside.Items), of(hidden))
	if jsonOf(inside) != jsonOf(public) || inside.Total != len(inside.Items) || len(left) != inside.Total-1 || !slices.ContainsFunc(left, of(shown)) {
		t.Fatalf("a member of the private project reads %s, want the acts of every issue as while it was public: %s", jsonOf(inside), jsonOf(public))
	}
	if jsonOf(outside.Items) != jsonOf(left) || outside.Total != len(left) {
		t.Errorf("an outsider reads %s, want the %d acts without the one of %s: %s", jsonOf(outside), len(left), hidden, jsonOf(left))
	}
	if answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+hidden, nil, unlistedPerson); answer.Code != http.StatusNotFound {
		t.Errorf("the outsider reads the issue of the act left out: status=%d body=%s", answer.Code, answer.Body)
	}
}

// TestTheArchitectureTreeNamesNoHiddenParent looks for the hidden parent's key itself, since a comparison of two answers
// (compareReadsBelowAHiddenParent) passes a key that both of them name.
func TestTheArchitectureTreeNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	parent := rig.issue(t, privateTestProject, "The hidden launch", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Below the launch", map[string]any{"parent": parent})
	seedLaunchPad(t, rig.database, brokerTestProject, 904)
	requireTaken(t, "attach the child", patchComponents(t, rig.handler, child, map[string]any{"mode": "explicit", "ids": []string{"pad"}}), http.StatusOK)
	require := func(when, login string, named bool) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/projects/"+brokerTestProject+"/architecture", nil, login)
			requireTaken(t, "read the tree", answer, http.StatusOK)
			body := answer.Body.String()
			if !strings.Contains(body, `"`+child+`"`) || !strings.Contains(body, `"resolved_priority":1`) {
				t.Errorf("%s: %s of %s holds no %s with the priority it inherits: %s", when, version, login, child, body)
			}
			if strings.Contains(body, parent) != named {
				t.Errorf("%s: %s of %s names the parent %s: %t, want %t: %s", when, version, login, parent, !named, named, body)
			}
		}
	}
	require("every project is public", "bob", true)
	rig.makePrivate(t)
	require("the parent is hidden", "bob", false)
	require("the parent is hidden from others", brokerTestPerson, true)
}

func TestInboxMarksFollowAPriorityFromAHiddenParent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
	seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	seedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
	inherits := seedUnreadThread(t, mounted.handler, "/api/v1/issues/PUB-1/comments", "Inherits P1?")
	plain := seedUnreadThread(t, mounted.handler, "/api/v1/issues/PUB-2/comments", "No priority?")
	makeProjectPrivateTo(t, database, mounted.served.deps.Events, "PRIV", "bob")

	taken := func() map[string]string {
		t.Helper()
		states := map[string]string{}
		for thread, name := range map[string]string{inherits: "inherited P1", plain: "no priority"} {
			_, unread := threadMark(t, database, "alice", thread)
			states[name] = fmt.Sprintf("read %t, dismissed %t", !unread, threadDismissal(t, database, "alice", thread) != nil)
		}
		return states
	}
	const untouched = "read false, dismissed false"
	for _, step := range []struct {
		filter string
		want   map[string]string
	}{
		{"none", map[string]string{"inherited P1": untouched, "no priority": "read true, dismissed true"}},
		{"P1", map[string]string{"inherited P1": "read true, dismissed true", "no priority": "read true, dismissed true"}},
	} {
		narrowed := map[string]any{"priority": []string{step.filter}}
		marked := markedThrough(t, mounted.handler, "alice", time.Now(), narrowed)
		dismissed := dismissThrough(t, mounted.handler, "alice", time.Now(), narrowed)
		if got := taken(); !maps.Equal(got, step.want) || marked != 1 || dismissed != 1 {
			t.Errorf("filter %s marked %d and dismissed %d threads and left %v, want one of each and %v", step.filter, marked, dismissed, got, step.want)
		}
	}
}

func TestHistoryRootEndsBelowAHiddenParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Hidden parent", nil)
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": hidden, "assignee": unlistedPerson, "spec": "# Child\n"})
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{"question": "Which root?"}, brokerTestPerson)
	requireTaken(t, "ask on the child", asked, http.StatusCreated)
	requireTaken(t, "answer the ask", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+decodeBody[model.Ask](t, asked).ID+"/answer", map[string]any{"text": "This one."}, unlistedPerson), http.StatusOK)
	seedExec(t, rig.database, "record a parent owner's review", `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		select id, 1, 'approved', 'parent_owner', '{"kind":"session","id":"planner"}', 1 from artifacts where issue_key = $1 and is_primary`, child)

	requireRoots := func(stage, root string, found map[string]int) {
		t.Helper()
		for _, path := range []string{"/api/v1/me/answers", "/api/v1/me/reviews"} {
			for filter, want := range maps.All(found) {
				listed := dispatchRequest(t, rig.handler, http.MethodGet, path+filter, nil, unlistedPerson)
				requireTaken(t, stage+": GET "+path+filter, listed, http.StatusOK)
				rows := decodeBody[struct {
					Rows []struct {
						Root string `json:"root"`
					} `json:"rows"`
				}](t, listed).Rows
				if len(rows) != want || want == 1 && rows[0].Root != root {
					t.Errorf("%s: GET %s%s answers rows %+v, want %s with root %s", stage, path, filter, rows, strconv.Itoa(want), root)
				}
			}
		}
	}
	requireRoots("while public", hidden, map[string]int{"": 1, "?root=" + hidden: 1, "?root=" + child: 1})
	rig.makePrivate(t)
	requireRoots("once private", child, map[string]int{"": 1, "?root=" + hidden: 0, "?root=" + child: 1})
}

func TestThePlanOfAnIssueEndsAtAHiddenDescendant(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	above := rig.issue(t, brokerTestProject, "Visible above", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden between", map[string]any{"parent": above})
	below := rig.issue(t, brokerTestProject, "Visible below", map[string]any{"parent": hidden})
	createIssueDocument(t, rig.handler, below, "plan.md", ":::plan_task{#below-task}\nWork below the hidden issue.\n:::\n")
	rig.makePrivate(t)
	for person, holds := range map[string]bool{unlistedPerson: false, brokerTestPerson: true} {
		plan := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+above+"/tree?view=plan", nil, person)
		requireTaken(t, "read the plan as "+person, plan, http.StatusOK)
		for _, name := range []string{hidden, below, "below-task"} {
			if strings.Contains(plan.Body.String(), name) != holds {
				t.Errorf("the plan %s reads names %s: %t, want %t: %s", person, name, !holds, holds, plan.Body)
			}
		}
	}
}
