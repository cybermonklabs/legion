// going_tools_test.go holds the tool tables (going_tools.go) to the route table: every route a
// person may call is a row of a tool or a route the bar leaves out for a reason, and every write
// tool states how it is undone, the class of change it is and the event its route appends.
package api

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
)

// goingCalledRoutes is, by "<METHOD> <pattern>", the tools whose rows call each route: every row
// of goingWriteTools and goingReadTools, a tool whose spec binds its routes contributing its
// bindings (goingToolRows).
func goingCalledRoutes(t *testing.T) map[string][]string {
	t.Helper()
	specs := make(map[string]contracts.DispatchTool, len(contracts.DispatchTools))
	for _, spec := range contracts.DispatchTools {
		specs[spec.Name] = spec
	}
	called := map[string][]string{}
	add := func(tool string, rows []goingToolRoute) {
		for _, row := range rows {
			name := row.Method + " " + row.Pattern
			if !slices.Contains(called[name], tool) {
				called[name] = append(called[name], tool)
			}
		}
	}
	for tool, entry := range goingWriteTools {
		rows, _ := goingToolRows(specs[tool], entry.Routes, entry.UndoRoutes)
		add(tool, rows)
	}
	for tool, entry := range goingReadTools {
		rows := entry.Routes
		if spec, stated := specs[tool]; stated {
			rows, _ = goingToolRows(spec, entry.Routes, nil)
		}
		add(tool, rows)
	}
	return called
}

// goingExclusionsOf joins route files' exclusions with those each versioned row declares.
// Each call owns its map so controls can remove or replace an exclusion without changing a row.
func goingExclusionsOf(routes []apiRoute) map[string]goingExclusion {
	exclusions := maps.Clone(goingExcludedRoutes)
	for _, route := range routes {
		if route.GoingExcluded != nil {
			exclusions[route.Method+" "+route.Pattern] = *route.GoingExcluded
		}
	}
	return exclusions
}

// goingRouteInventory holds the route table, its test hooks in, to the tool tables: every route
// whose auth class a person's credential passes is a row of a tool or a route
// goingExcludedRoutes names, and never both; every excluded route and every row a tool names is
// a route of the table; every excluded route's reason is one of the eight kinds going_tools.go
// names, which holds of the route (goingExclusionProblem); a route whose declaration states the
// daemon's gate (routeDecl.DaemonWrites) is left out for a daemon gate's reason, and each route
// goingDaemonUngatedRoutes names for goingExcludedDaemonUngated. It fails naming each route that
// breaks one.
//
// The route table's /api/v1 successors identify equivalent /api/v2 mounts, whose existing tools
// and exclusions apply without duplicating the write catalogue. A /api/v2-only route with no
// predecessor must have its own tool or exclusion; API version alone never leaves a route out.
func goingRouteInventory(t *testing.T) {
	t.Helper()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	for _, problem := range goingRouteInventoryProblems(routes, goingCalledRoutes(t), goingExclusionsOf(routes)) {
		t.Error(problem)
	}
}

// goingRouteInventoryProblems lists the inventory failures separately from reporting them, so a
// control can remove a tool or an exclusion and prove the same guard refuses the uncovered route.
func goingRouteInventoryProblems(routes []apiRoute, called map[string][]string, exclusions map[string]goingExclusion) []string {
	var problems []string
	report := func(format string, arguments ...any) {
		problems = append(problems, fmt.Sprintf(format, arguments...))
	}
	predecessors := map[string]bool{}
	for _, route := range routes {
		if route.Version == apiV1 && route.Successor.Method != "" {
			predecessors[route.Successor.Method+" /api/v2"+route.Successor.Pattern] = true
		}
	}
	served := make(map[string]bool, len(routes))
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		served[name] = true
		if route.Version == apiV2 && predecessors[name] && len(called[name]) == 0 {
			if _, excluded := exclusions[name]; !excluded {
				// Its predecessor is checked separately, including whether any tool or
				// permitted exclusion covers it.
				continue
			}
		}
		switch route.Auth {
		case authPublic, authAny, authBearer:
			// A person's credential passes each: a public route needs none, a sign-in or a
			// personal agent token is any credential, and that token is a bearer.
		default:
			report("%s: its auth %q is no class this inventory decides whether a person passes", name, route.Auth)
			continue
		}
		tools := called[name]
		exclusion, excluded := exclusions[name]
		switch {
		case len(tools) == 0 && !excluded:
			report("%s: a person may call it, and no tool calls it and goingExcludedRoutes does not name it", name)
		case len(tools) > 0 && excluded:
			report("%s: %s call it, and goingExcludedRoutes leaves it out (%s)", name, strings.Join(tools, ", "), exclusion)
		}
		if excluded {
			if problem := goingExclusionProblem(route, exclusion); problem != "" {
				report("%s: %s", name, problem)
			}
		}
		if route.DaemonWrites != nil && exclusion.kind != goingExcludedDaemon {
			report("%s: its declaration states DaemonWrites, whose gate refuses every session but the Legion daemon's, and goingExcludedRoutes does not leave it out as a route only the daemon writes (%q): give it goingExcludedDaemon or goingExcludedDaemonRefusing", name, exclusion)
		}
	}
	for name := range exclusions {
		if !served[name] {
			report("goingExcludedRoutes names %s, which is no route of the table", name)
		}
	}
	for _, name := range goingDaemonUngatedRoutes {
		if exclusion := exclusions[name]; exclusion.kind != goingExcludedDaemonUngated {
			report("%s: goingDaemonUngatedRoutes names it, and goingExcludedRoutes gives it %q rather than goingExcludedDaemonUngated", name, exclusion)
		}
	}
	for name, tools := range called {
		if !served[name] {
			report("%s: a row of %s, which is no route of the table", name, strings.Join(tools, ", "))
		}
	}
	return problems
}

// goingDaemonUngatedRoutes is each route goingExcludedRoutes may leave out as only the Legion
// daemon's with no gate of the server's behind it (goingExcludedDaemonUngated): the design-gate
// and gated-step publications, which R12 names as routes only the daemon writes and whose
// declarations name the deployment's daemon as their one writer, and which state no daemon's
// gate, so the server refuses no other caller of them. Every other route left out
// as the daemon's states the gate.
var goingDaemonUngatedRoutes = []string{
	"PUT /api/v1/issues/{key}/design-gates",
	"PUT /api/v1/projects/{key}/gated-steps",
}

// goingExclusionProblem is what is wrong with exclusion, the reason goingExcludedRoutes gives
// route, "" for a reason of one of the eight kinds going_tools.go names that holds of route and
// carries only what its kind names: one of R12's five kinds that hold of no declaration; a daemon
// gate's reason (goingExcludedDaemon, or goingExcludedDaemonRefusing of a code) for a route whose
// declaration states DaemonWrites, whose gate refuses with that code; goingExcludedDaemonUngated
// for a route goingDaemonUngatedRoutes names, which states no gate; a route reached through
// another tool, naming a tool the bar offers - one goingWriteTools or goingReadTools names and
// going.UnofferedTools does not leave out - and why (goingExcludedThrough); and
// goingExcludedNoPerson for a route whose declaration states ResultsScope, the route a CI run's
// results token writes.
func goingExclusionProblem(route apiRoute, exclusion goingExclusion) string {
	switch {
	case exclusion.kind != goingExcludedThroughTool && (exclusion.tool != "" || exclusion.why != ""):
		return fmt.Sprintf("goingExcludedRoutes names a tool (%q) and why it meets the route's need (%q), which only a route reached through another tool names: build it with goingExcludedThrough", exclusion.tool, exclusion.why)
	case exclusion.kind != goingExcludedDaemon && !exclusion.code.IsZero():
		return fmt.Sprintf("goingExcludedRoutes names the code %s, which only a route whose declaration states the daemon's gate names: build it with goingExcludedDaemonRefusing", exclusion.code.V1Name())
	}
	switch exclusion.kind {
	case goingExcludedCredential, goingExcludedAgentToken, goingExcludedSignIn, goingExcludedTestHook, goingExcludedBar:
		return ""
	case goingExcludedDaemonUngated:
		switch {
		case route.DaemonWrites != nil:
			return "goingExcludedRoutes says the server refuses no other caller of it, and its declaration states DaemonWrites, whose gate refuses every session but the Legion daemon's: give it goingExcludedDaemon or goingExcludedDaemonRefusing"
		case !slices.Contains(goingDaemonUngatedRoutes, route.Method+" "+route.Pattern):
			return "goingExcludedRoutes says only the Legion daemon writes it with no gate of the server's, and it is none of the publications goingDaemonUngatedRoutes names: state DaemonWrites in its declaration and give it goingExcludedDaemon, or leave it out for another kind"
		}
		return ""
	case goingExcludedNoPerson:
		if !route.ResultsScope {
			return "goingExcludedRoutes says no person may call it, and its declaration does not state ResultsScope, so a person's credential reaches its handler"
		}
		return ""
	case goingExcludedDaemon:
		switch {
		case route.DaemonWrites == nil && slices.Contains(goingDaemonUngatedRoutes, route.Method+" "+route.Pattern):
			return "goingExcludedRoutes says every other caller of it is refused, and its declaration states no DaemonWrites, so the server refuses no other caller: give it goingExcludedDaemonUngated"
		case route.DaemonWrites == nil:
			return "goingExcludedRoutes says only the Legion daemon writes it and every other caller is refused, and its declaration does not state DaemonWrites, so a person's credential reaches its handler"
		case !exclusion.code.IsZero() && exclusion.code != route.DaemonWrites.code():
			return fmt.Sprintf("goingExcludedRoutes says the daemon's gate refuses every other caller %s, and the gate its declaration states (DaemonWrites) refuses them %s", exclusion.code.V1Name(), route.DaemonWrites.code().V1Name())
		}
		return ""
	case goingExcludedThroughTool:
		_, writes := goingWriteTools[exclusion.tool]
		_, reads := goingReadTools[exclusion.tool]
		_, unoffered := going.UnofferedTools[exclusion.tool]
		switch {
		case strings.TrimSpace(exclusion.why) == "":
			return fmt.Sprintf("goingExcludedRoutes says %q meets its need, and does not say why", exclusion.tool)
		case !writes && !reads:
			return fmt.Sprintf("goingExcludedRoutes says %s meets its need, which neither goingWriteTools nor goingReadTools names", exclusion.tool)
		case unoffered:
			return fmt.Sprintf("goingExcludedRoutes says %s meets its need, which going.UnofferedTools leaves out of the bar", exclusion.tool)
		}
		return ""
	}
	return "goingExcludedRoutes leaves it out for no kind of reason going_tools.go names: give it a kind's constant or constructor"
}

// TestEveryPersonRouteHasATool: a route a person may call is one a run can read or write
// through, or one the bar leaves out by name and reason, so a route added later with no tool
// fails here.
func TestEveryPersonRouteHasATool(t *testing.T) {
	t.Parallel()
	goingRouteInventory(t)
	called := goingCalledRoutes(t)
	t.Logf("%d routes a tool calls, %d excluded", len(called), len(goingExclusionsOf((&server{deps: Deps{TestHooksEnabled: true}}).routes())))
}

// TestThePersonRouteInventoryRefusesAnUncoveredV2Read removes each distinct /api/v2 read's
// tool coverage, without changing the routes: the inventory must name the uncovered read.
func TestThePersonRouteInventoryRefusesAnUncoveredV2Read(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	for _, route := range []string{
		"GET /api/v2/merge-bot/shadow",
		"GET /api/v2/merge-bot/groups",
		"GET /api/v2/openapi",
		"GET /api/v2/artifacts/{id}/versions",
		"GET /api/v2/comments/{id}/body",
		"GET /api/v2/issues/{key}/role-holder-session-set",
		"GET /api/v2/issues/{key}/steps",
		"GET /api/v2/legion/admission-blocks",
		"GET /api/v2/lens-kinds",
		"GET /api/v2/projects/{key}/issues",
		"GET /api/v2/repositories/{owner}/{repo}/forward-merge",
		"GET /api/v2/source-maps/{file}",
		"GET /api/v2/events/pages",
	} {
		t.Run(route, func(t *testing.T) {
			called := goingCalledRoutes(t)
			if len(called[route]) == 0 {
				t.Fatalf("%s has no tool before the control removes it", route)
			}
			delete(called, route)
			problems := goingRouteInventoryProblems(routes, called, goingExclusionsOf(routes))
			if !slices.Contains(problems, route+": a person may call it, and no tool calls it and goingExcludedRoutes does not name it") {
				t.Fatalf("removing %s's coverage did not fail its inventory: %v", route, problems)
			}
		})
	}
}

// TestThePersonRouteInventoryRefusesAMissingV2Exclusion removes each /api/v2-only write's
// exclusion: the comment body's PUT, reached through dispatch_edit_comment, and the daemon-only
// role-holder publication. The inventory must name each uncovered route, and the daemon route's
// DaemonWrites gate again; a through-tool reason in place of the daemon's fails that gate too.
func TestThePersonRouteInventoryRefusesAMissingV2Exclusion(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	called := goingCalledRoutes(t)
	const daemonRoute = "PUT /api/v2/issues/{key}/role-holder-session-set"
	daemonProblem := func(exclusion goingExclusion) string {
		return fmt.Sprintf("%s: its declaration states DaemonWrites, whose gate refuses every session but the Legion daemon's, and goingExcludedRoutes does not leave it out as a route only the daemon writes (%q): give it goingExcludedDaemon or goingExcludedDaemonRefusing", daemonRoute, exclusion)
	}
	for _, route := range []string{"PUT /api/v2/comments/{id}/body", daemonRoute} {
		t.Run(route, func(t *testing.T) {
			exclusions := goingExclusionsOf(routes)
			if _, held := exclusions[route]; !held {
				t.Fatalf("goingExcludedRoutes does not name %s before the control removes it", route)
			}
			delete(exclusions, route)
			problems := goingRouteInventoryProblems(routes, called, exclusions)
			want := []string{route + ": a person may call it, and no tool calls it and goingExcludedRoutes does not name it"}
			if route == daemonRoute {
				want = append(want, daemonProblem(goingExclusion{}))
			}
			for _, problem := range want {
				if !slices.Contains(problems, problem) {
					t.Errorf("removing %s's exclusion did not report %q: %v", route, problem, problems)
				}
			}
		})
	}
	t.Run("a through-tool reason for the daemon route", func(t *testing.T) {
		exclusions := goingExclusionsOf(routes)
		exclusions[daemonRoute] = goingExcludedThrough("dispatch_read_role_holder_sessions", "reads the published set")
		if problems := goingRouteInventoryProblems(routes, called, exclusions); !slices.Contains(problems, daemonProblem(exclusions[daemonRoute])) {
			t.Fatalf("a through-tool reason for the daemon-only publication did not fail its gate: %v", problems)
		}
	})
}

// goingEventType is the shape of an event type (model.Event.Type): a noun and a verb, each lower
// case words joined by underscores, such as issue.updated or settings.repo_project.updated.
var goingEventType = regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)+$`)

// TestEveryWriteToolNamesItsUndoKindClassAndEvent: each write tool states one of the four undos,
// one of the classes, and its event, an event type or goingNoEvent for a route that appends none;
// a reverse undoes through routes of the table.
func TestEveryWriteToolNamesItsUndoKindClassAndEvent(t *testing.T) {
	t.Parallel()
	mutating := mutatingRoutes((&server{}).routes(), apiV1)
	specs := make(map[string]contracts.DispatchTool, len(contracts.DispatchTools))
	for _, spec := range contracts.DispatchTools {
		specs[spec.Name] = spec
	}
	names := make([]string, 0, len(goingWriteTools))
	for name := range goingWriteTools {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tool := goingWriteTools[name]
		switch tool.Undo {
		case goingUndoReverse, goingUndoWriteBack, goingUndoCloseCreated, goingUndoNotUndone:
		default:
			t.Errorf("%s names no undo kind of the four (%q)", name, tool.Undo)
		}
		if !slices.Contains(goingWriteClasses, tool.Class) {
			t.Errorf("%s names no class of %v (%q)", name, goingWriteClasses, tool.Class)
		}
		if tool.Event != goingNoEvent && !goingEventType.MatchString(tool.Event) {
			t.Errorf("%s names no event (%q): name the event type its route appends, or goingNoEvent", name, tool.Event)
		}
		if tool.Undo != goingUndoReverse {
			continue
		}
		rows, _ := goingToolRows(specs[name], tool.Routes, tool.UndoRoutes)
		if len(rows) == 0 {
			t.Errorf("%s is reversed, and names no row", name)
		}
		for _, row := range rows {
			if len(row.UndoRoutes) == 0 {
				t.Errorf("%s: %s %s is reversed through no route", name, row.Method, row.Pattern)
			}
			for _, reverse := range row.UndoRoutes {
				if !mutating[reverse] {
					t.Errorf("%s is reversed through %s, which is no route of the table", name, reverse)
				}
			}
		}
	}
}

// TestABoundToolCallsTheRouteItsSpecBinds: a tool whose spec binds its routes is called through
// that binding with no translation written for it - a write fills its path and sends its body
// arguments as a JSON body, and a read sends its query arguments, a list as one parameter per
// item - and a version that is a number fills its path as an argument that is a text does.
func TestABoundToolCallsTheRouteItsSpecBinds(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}

	t.Run("a write", func(t *testing.T) {
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		arguments := map[string]any{"document": "01234567-0000-4000-8000-000000000001", "name": "design.md"}
		if _, err := caller.Do(context.Background(), "dispatch_rename_document", arguments); err != nil {
			t.Fatalf("rename a document: %v", err)
		}
		sent := doer.requests[0]
		body, _ := io.ReadAll(sent.Body)
		if sent.Method != http.MethodPatch || sent.URL.Path != "/api/v1/artifacts/01234567-0000-4000-8000-000000000001" || string(body) != `{"name":"design.md"}` {
			t.Fatalf("the caller sent %s %s %s", sent.Method, sent.URL.Path, body)
		}
	})

	t.Run("a read", func(t *testing.T) {
		var spec contracts.DispatchTool
		for _, tool := range contracts.DispatchTools {
			if tool.Name == "dispatch_find_related" {
				spec = tool
			}
		}
		rows, bound := goingToolRows(spec, goingReadTools["dispatch_find_related"].Routes, nil)
		if !bound || len(rows) != 1 {
			t.Fatalf("dispatch_find_related's rows are %v", rows)
		}
		arguments := map[string]any{"project": "DSP", "title": "Renamed issues", "exclude_issues": []any{"DSP-1", "DSP-2"}, "keywords_only": true}
		call, err := rows[0].Translate(context.Background(), goingReader{}, goingCallInput{arguments: arguments, path: map[string]string{"key": "DSP"}})
		if err != nil {
			t.Fatalf("translate the read: %v", err)
		}
		requests, err := call.requests(GoingRoute{Method: rows[0].Method, Pattern: rows[0].Pattern})
		if err != nil {
			t.Fatalf("build the read: %v", err)
		}
		read := requests[0]
		want := url.Values{"title": {"Renamed issues"}, "exclude_issues": {"DSP-1", "DSP-2"}, "keywords_only": {"true"}}
		if read.method != http.MethodGet || read.path != "/api/v1/projects/DSP/related" || read.query.Encode() != want.Encode() || read.body != nil {
			t.Fatalf("the read is %s %s?%s with body %q", read.method, read.path, read.query.Encode(), read.body)
		}
	})

	t.Run("a number fills a path", func(t *testing.T) {
		action, _ := catalogue.Lookup("dispatch_review")
		_, values, chosen := chooseGoingRoute(action, map[string]any{"issue": "DSP-1", "version": float64(3), "verdict": "approved"}, "")
		if !chosen || values["number"] != "3" {
			t.Fatalf("a review of version 3 chose %v with %v", chosen, values)
		}
	})
}

// TestGoingToolReadRouteIsTheRowTheServerPicks: GoingReadRoute names the row a read tool's call
// reads, as the server picks it, with nothing sent: dispatch_read by what its reference names (a
// block's, written as a dispatch:// reference or a dashboard URL under the server's own address,
// reads the reference graph), a bound read by its spec's binding; and it names none for a call the
// server refuses before it picks a row, a write tool, and a tool the server has not.
func TestGoingToolReadRouteIsTheRowTheServerPicks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, tool string
		arguments  map[string]any
		route      string
	}{
		{"a block's reference", "dispatch_read", map[string]any{"ref": "dispatch://DSP-1/spec#b-x"}, "GET /api/v1/references"},
		{"a block's dashboard URL", "dispatch_read", map[string]any{"ref": testServerURL + "/issues/DSP-1/spec#b-x"}, "GET /api/v1/references"},
		{"an issue's reference", "dispatch_read", map[string]any{"ref": "dispatch://DSP-1"}, "GET /api/v1/issues/{key}"},
		{"an issue", "dispatch_read", map[string]any{"issue": "DSP-1"}, "GET /api/v1/issues/{key}"},
		{"an issue's references", "dispatch_read_issue_references", map[string]any{"issue": "DSP-1"}, "GET /api/v1/issues/{key}/references"},
		{"a document's references", "dispatch_read_document_references", map[string]any{"document": "0190c7d2-1111-7222-8333-444444444444"},
			"GET /api/v1/artifacts/{id}/references"},
		{"a search", "dispatch_search", map[string]any{"query": "quernstone"}, "GET /api/v1/search"},
		{"a v2-only shadow read", "dispatch_merge_bot_shadow", map[string]any{"repo": shadowRepo, "day": "2026-12-06"}, "GET /api/v2/merge-bot/shadow"},
		{"a v2-only groups read", "dispatch_read_merge_bot_groups", map[string]any{"repo": shadowRepo, "day": "2026-12-06"}, "GET /api/v2/merge-bot/groups"},
		{"the v2 OpenAPI document", "dispatch_read_openapi", map[string]any{}, "GET /api/v2/openapi"},
		{"a read that names nothing", "dispatch_read", map[string]any{}, ""},
		{"a bound read missing its path's argument", "dispatch_read_issue_references", map[string]any{}, ""},
		{"a write", "dispatch_comment", map[string]any{"issue": "DSP-1", "body": "hi"}, ""},
		{"no tool of the server", "summon_dragon", map[string]any{}, ""},
	} {
		route, ok := GoingReadRoute(test.tool, test.arguments, testOrigins)
		if route != test.route || ok != (test.route != "") {
			t.Errorf("%s: %s %v reads %q (%v), want %q", test.name, test.tool, test.arguments, route, ok, test.route)
		}
	}
}
