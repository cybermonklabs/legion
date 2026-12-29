package api

// going_person_reads_test.go holds the command bar's reads to the route table at /api/v2: every
// route a person's own credential reaches that reads is bound to a read of the catalogue
// (goingtools.AgentReads), or stands in goingPersonReadsLeftOut with the reason it is left out, or
// stands in goingPersonReadsNotBuiltYet until its group is built. A route added later with none of
// the three fails here, as does an entry of either list that names no route of the table, a route
// that is both bound and left out, and a read of the catalogue whose route the table does not
// serve. It is the promise going_person_routes_test.go makes for writes, made for reads.

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// goingReadLeftOutKind is why a route a person may read carries no read of the command bar.
type goingReadLeftOutKind string

const (
	// The kinds of R12's list of what the bar's tools leave out.
	readLeftOutCredential goingReadLeftOutKind = "a credential Dispatch grants, approves or revokes"
	readLeftOutAgentToken goingReadLeftOutKind = "a personal agent token"
	readLeftOutSignIn     goingReadLeftOutKind = "a sign-in of the person's own"
	readLeftOutBar        goingReadLeftOutKind = "the command bar's own record of its runs"
	// The rest, each a read a call of the agent cannot carry or cannot use.
	readLeftOutStream         goingReadLeftOutKind = "a stream or a socket, which one call cannot hold open"
	readLeftOutBytes          goingReadLeftOutKind = "the bytes of a file, which a call's answer does not carry"
	readLeftOutPage           goingReadLeftOutKind = "a view only the page draws"
	readLeftOutTable          goingReadLeftOutKind = "a description of the route table, not a record of Dispatch"
	readLeftOutThroughAnother goingReadLeftOutKind = "reached through another read"
)

var goingReadLeftOutKinds = []goingReadLeftOutKind{
	readLeftOutCredential, readLeftOutAgentToken, readLeftOutSignIn, readLeftOutBar,
	readLeftOutStream, readLeftOutBytes, readLeftOutPage, readLeftOutTable, readLeftOutThroughAnother,
}

// goingReadLeftOut is one route the command bar leaves out: its kind and, for a route reached
// through another read, the read that reaches it.
type goingReadLeftOut struct {
	kind    goingReadLeftOutKind
	through string
}

func (left goingReadLeftOut) String() string {
	if left.through != "" {
		return string(left.kind) + ": " + left.through
	}
	return string(left.kind)
}

// goingPersonReadsLeftOut is each /api/v2 route a person's own credential reaches that reads and
// that the command bar makes through no read of its catalogue, with the reason it is left out.
var goingPersonReadsLeftOut = map[string]goingReadLeftOut{
	"GET /api/v2":                    {kind: readLeftOutTable},
	"GET /api/v2/openapi":            {kind: readLeftOutTable},
	"GET /api/v2/block-schema":       {kind: readLeftOutTable},
	"GET /api/v2/source-maps/{file}": {kind: readLeftOutTable},

	"GET /api/v2/asks/{id}/rewrites/stream":  {kind: readLeftOutStream},
	"GET /api/v2/definitions/{id}/stream":    {kind: readLeftOutStream},
	"GET /api/v2/going-requests/{id}/stream": {kind: readLeftOutStream},

	"GET /api/v2/artifacts/{id}/versions/{number}": {kind: readLeftOutBytes},

	"GET /api/v2/credential-grants":   {kind: readLeftOutCredential},
	"GET /api/v2/credential-requests": {kind: readLeftOutCredential},
	"GET /api/v2/me/agent-tokens":     {kind: readLeftOutAgentToken},
	"GET /api/v2/me/signins":          {kind: readLeftOutSignIn},
	"GET /api/v2/machine-logins":      {kind: readLeftOutSignIn},

	"GET /api/v2/going-runs/{id}":        {kind: readLeftOutBar},
	"GET /api/v2/going-runs/{id}/events": {kind: readLeftOutBar},
	"GET /api/v2/going-runs/{id}/plan":   {kind: readLeftOutBar},
}

// goingPersonReadsNotBuiltYet is each route a person may read whose read is still to be built, by
// the group it belongs to. The test prints it, and it is empty when every read a person makes has
// its tool.
var goingPersonReadsNotBuiltYet = map[string]string{}

// goingPersonReadBindings is, by "<METHOD> <pattern>", the reads of the catalogue that reach each
// route.
func goingPersonReadBindings() map[string][]string {
	bound := map[string][]string{}
	for _, read := range goingtools.AgentReads() {
		for _, route := range read.Routes {
			name := route.Method + " " + route.Pattern
			if !slices.Contains(bound[name], read.Name) {
				bound[name] = append(bound[name], read.Name)
			}
		}
	}
	for name := range bound {
		sort.Strings(bound[name])
	}
	return bound
}

// goingPersonReads is each /api/v2 route of routes that reads, by "<METHOD> <pattern>".
func goingPersonReads(routes []apiRoute) map[string]apiRoute {
	reads := map[string]apiRoute{}
	for _, route := range routes {
		if route.Version == apiV2 && route.Method == http.MethodGet {
			reads[route.Method+" "+route.Pattern] = route
		}
	}
	return reads
}

// goingPersonReadProblems lists the inventory's failures separately from reporting them, so a
// control can take one read or one exclusion away and prove the same guard names the route it
// uncovered.
func goingPersonReadProblems(routes []apiRoute, bound map[string][]string, leftOut map[string]goingReadLeftOut, notBuilt map[string]string) []string {
	var problems []string
	report := func(format string, arguments ...any) {
		problems = append(problems, fmt.Sprintf(format, arguments...))
	}
	reads := goingPersonReads(routes)
	reached := 0
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		kind := reads[name].Caller.Kind
		admits, excuse := slices.Contains(goingPersonReaches, kind), goingPersonRefused[kind]
		switch {
		case admits && excuse != "":
			report("%s: its caller rule %s is named both as one a person satisfies and as one that refuses a person (%s)", name, kind, excuse)
			continue
		case !admits && excuse == "":
			report("%s: its caller rule %s is in neither goingPersonReaches nor goingPersonRefused, so this inventory does not decide whether a person may read it", name, kind)
			continue
		case !admits:
			continue
		}
		reached++
		names, left := bound[name], leftOut[name]
		group, waiting := notBuilt[name]
		excluded := left.kind != ""
		switch {
		case len(names) == 0 && !excluded && !waiting:
			report("%s: a person may read it, and no read of the catalogue reaches it, goingPersonReadsLeftOut does not name it and goingPersonReadsNotBuiltYet does not name it", name)
		case len(names) > 0 && excluded:
			report("%s: %s reads it, and goingPersonReadsLeftOut leaves it out (%s)", name, strings.Join(names, ", "), left)
		case len(names) > 0 && waiting:
			report("%s: %s reads it, and goingPersonReadsNotBuiltYet still waits for its %s group: take it out of that list", name, strings.Join(names, ", "), group)
		case excluded && waiting:
			report("%s: goingPersonReadsLeftOut leaves it out (%s) and goingPersonReadsNotBuiltYet waits for its %s group", name, left, group)
		}
		switch {
		case excluded && !slices.Contains(goingReadLeftOutKinds, left.kind):
			report("%s: goingPersonReadsLeftOut gives it %q, which is no kind this file names", name, left.kind)
		case left.kind == readLeftOutThroughAnother && strings.TrimSpace(left.through) == "":
			report("%s: goingPersonReadsLeftOut says another read reaches it, and names none", name)
		case left.kind != readLeftOutThroughAnother && left.through != "":
			report("%s: goingPersonReadsLeftOut names a read (%q), which only a route reached through another read names", name, left.through)
		}
		if waiting && strings.TrimSpace(group) == "" {
			report("%s: goingPersonReadsNotBuiltYet names no group it waits for", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(leftOut)) {
		if _, served := reads[name]; !served {
			report("goingPersonReadsLeftOut names %s, which is no /api/v2 read of the route table", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(notBuilt)) {
		if _, served := reads[name]; !served {
			report("goingPersonReadsNotBuiltYet names %s, which is no /api/v2 read of the route table", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bound)) {
		_, served := reads[name]
		if !served && strings.HasPrefix(goingRoutePath(name), "/api/v2/") {
			report("%s: %s reads it, and it is no /api/v2 read of the route table", name, strings.Join(bound[name], ", "))
		}
	}
	if reached == 0 {
		report("UNKNOWN: the walk read %d /api/v2 reads and found none a person may make, so it held nothing to the catalogue: read the composition it was given", len(reads))
	}
	return problems
}

// everyPersonReadHasATool is TestEveryPersonReadHasATool's walk over the routes a deployment
// serves, with the routes a test hook adds beside them.
func everyPersonReadHasATool(t *testing.T, served, hooked []apiRoute) {
	t.Helper()
	bound := goingPersonReadBindings()
	for _, problem := range goingPersonReadProblems(served, bound, goingPersonReadsLeftOut, goingPersonReadsNotBuiltYet) {
		t.Error(problem)
	}
	deployed := goingPersonReads(served)
	for name := range goingPersonReads(hooked) {
		if _, serves := deployed[name]; !serves && !strings.HasPrefix(goingRoutePath(name), goingTestRoutePrefix) {
			t.Errorf("%s: a test hook reads it, and it is mounted outside %s, so a deployment serves it with no read and no exclusion", name, goingTestRoutePrefix)
		}
	}
	mounted := map[string]bool{}
	for _, route := range served {
		mounted[route.Method+" "+route.Pattern] = true
	}
	for _, pattern := range goingtools.AgentReadPatterns() {
		if !mounted[http.MethodGet+" "+pattern] {
			t.Errorf("the read catalogue reaches %s, and the composed table serves no GET of it", pattern)
		}
	}
	t.Logf("%d /api/v2 reads of the deployed server; %d routes carry a read, %d are left out, %d wait for their group",
		len(deployed), len(bound), len(goingPersonReadsLeftOut), len(goingPersonReadsNotBuiltYet))
	t.Log("left out:\n" + goingReadLeftOutReport())
	t.Log("not built yet:\n" + goingReadNotBuiltReport())
}

func goingReadLeftOutReport() string {
	lines := make([]string, 0, len(goingPersonReadsLeftOut))
	for _, name := range slices.Sorted(maps.Keys(goingPersonReadsLeftOut)) {
		lines = append(lines, "  "+name+": "+goingPersonReadsLeftOut[name].String())
	}
	return strings.Join(lines, "\n")
}

func goingReadNotBuiltReport() string {
	if len(goingPersonReadsNotBuiltYet) == 0 {
		return "  (empty: every route a person may read has its read or its reason)"
	}
	byGroup := map[string][]string{}
	for name, group := range goingPersonReadsNotBuiltYet {
		byGroup[group] = append(byGroup[group], name)
	}
	var lines []string
	for _, group := range slices.Sorted(maps.Keys(byGroup)) {
		sort.Strings(byGroup[group])
		lines = append(lines, "  "+group+": "+strings.Join(byGroup[group], ", "))
	}
	return strings.Join(lines, "\n")
}

// personReadInventoryControls breaks the inventory on purpose, one fault at a time, and holds it
// to naming each: a bound route whose read is taken away, a left-out route whose reason is taken
// away, a waiting route taken off its list, a route that is bound and left out at once, a route in
// both lists, an entry naming no route of the table, a through-another reason naming no read, a
// reason of no kind the file names, a walk that enumerated nothing, and a caller rule in neither
// table.
func personReadInventoryControls(t *testing.T, routes []apiRoute) {
	t.Helper()
	const issue = "GET /api/v2/issues/{key}"
	walk := func(bound map[string][]string, leftOut map[string]goingReadLeftOut, notBuilt map[string]string) []string {
		return goingPersonReadProblems(routes, bound, leftOut, notBuilt)
	}
	held := func(t *testing.T, problems []string, want string) {
		t.Helper()
		if !slices.Contains(problems, want) {
			t.Fatalf("the inventory reported %v, want %q", problems, want)
		}
	}
	unbound := func(name string) string {
		return name + ": a person may read it, and no read of the catalogue reaches it, goingPersonReadsLeftOut does not name it and goingPersonReadsNotBuiltYet does not name it"
	}
	quiet := func(t *testing.T) {
		t.Helper()
		if problems := walk(goingPersonReadBindings(), goingPersonReadsLeftOut, goingPersonReadsNotBuiltYet); len(problems) != 0 {
			t.Fatalf("the inventory reports %v before the control changes anything", problems)
		}
	}
	someLeftOut := func(t *testing.T) string {
		t.Helper()
		for _, name := range slices.Sorted(maps.Keys(goingPersonReadsLeftOut)) {
			return name
		}
		t.Fatal("goingPersonReadsLeftOut is empty, so no control of it can run")
		return ""
	}
	someWaiting := func(t *testing.T) string {
		t.Helper()
		for _, name := range slices.Sorted(maps.Keys(goingPersonReadsNotBuiltYet)) {
			return name
		}
		return someLeftOut(t)
	}

	t.Run("a read taken away", func(t *testing.T) {
		quiet(t)
		bound := maps.Clone(goingPersonReadBindings())
		if len(bound[issue]) == 0 {
			t.Fatalf("%s carries no read before the control takes one away", issue)
		}
		delete(bound, issue)
		held(t, walk(bound, goingPersonReadsLeftOut, goingPersonReadsNotBuiltYet), unbound(issue))
	})

	t.Run("a reason taken away", func(t *testing.T) {
		name := someLeftOut(t)
		leftOut := maps.Clone(goingPersonReadsLeftOut)
		delete(leftOut, name)
		held(t, walk(goingPersonReadBindings(), leftOut, goingPersonReadsNotBuiltYet), unbound(name))
	})

	t.Run("a waiting route taken off its list", func(t *testing.T) {
		name := someWaiting(t)
		leftOut := maps.Clone(goingPersonReadsLeftOut)
		delete(leftOut, name)
		notBuilt := map[string]string{name: "documents"}
		if problems := walk(goingPersonReadBindings(), leftOut, notBuilt); len(problems) != 0 {
			t.Fatalf("a route named only by goingPersonReadsNotBuiltYet reported %v, want no problem", problems)
		}
		held(t, walk(goingPersonReadBindings(), leftOut, nil), unbound(name))
	})

	t.Run("bound and left out at once", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonReadsLeftOut)
		leftOut[issue] = goingReadLeftOut{kind: readLeftOutBar}
		held(t, walk(goingPersonReadBindings(), leftOut, goingPersonReadsNotBuiltYet),
			issue+": "+strings.Join(goingPersonReadBindings()[issue], ", ")+" reads it, and goingPersonReadsLeftOut leaves it out ("+string(readLeftOutBar)+")")
	})

	t.Run("bound and still waiting for its group", func(t *testing.T) {
		notBuilt := maps.Clone(goingPersonReadsNotBuiltYet)
		notBuilt[issue] = "documents"
		held(t, walk(goingPersonReadBindings(), goingPersonReadsLeftOut, notBuilt),
			issue+": "+strings.Join(goingPersonReadBindings()[issue], ", ")+" reads it, and goingPersonReadsNotBuiltYet still waits for its documents group: take it out of that list")
	})

	t.Run("in both lists", func(t *testing.T) {
		name := someLeftOut(t)
		notBuilt := maps.Clone(goingPersonReadsNotBuiltYet)
		notBuilt[name] = "documents"
		held(t, walk(goingPersonReadBindings(), goingPersonReadsLeftOut, notBuilt),
			name+": goingPersonReadsLeftOut leaves it out ("+goingPersonReadsLeftOut[name].String()+") and goingPersonReadsNotBuiltYet waits for its documents group")
	})

	t.Run("an entry naming no route of the table", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonReadsLeftOut)
		leftOut["GET /api/v2/dragons"] = goingReadLeftOut{kind: readLeftOutBar}
		held(t, walk(goingPersonReadBindings(), leftOut, goingPersonReadsNotBuiltYet),
			"goingPersonReadsLeftOut names GET /api/v2/dragons, which is no /api/v2 read of the route table")
		notBuilt := maps.Clone(goingPersonReadsNotBuiltYet)
		notBuilt["GET /api/v2/dragons"] = "documents"
		held(t, walk(goingPersonReadBindings(), goingPersonReadsLeftOut, notBuilt),
			"goingPersonReadsNotBuiltYet names GET /api/v2/dragons, which is no /api/v2 read of the route table")
	})

	t.Run("a read of the catalogue naming no route of the table", func(t *testing.T) {
		bound := maps.Clone(goingPersonReadBindings())
		bound["GET /api/v2/dragons"] = []string{"read_dragons"}
		held(t, walk(bound, goingPersonReadsLeftOut, goingPersonReadsNotBuiltYet),
			"GET /api/v2/dragons: read_dragons reads it, and it is no /api/v2 read of the route table")
	})

	t.Run("a through-another reason naming no read", func(t *testing.T) {
		name := someLeftOut(t)
		leftOut := maps.Clone(goingPersonReadsLeftOut)
		leftOut[name] = goingReadLeftOut{kind: readLeftOutThroughAnother}
		held(t, walk(goingPersonReadBindings(), leftOut, goingPersonReadsNotBuiltYet),
			name+": goingPersonReadsLeftOut says another read reaches it, and names none")
	})

	t.Run("a reason of no kind this file names", func(t *testing.T) {
		name := someLeftOut(t)
		leftOut := maps.Clone(goingPersonReadsLeftOut)
		leftOut[name] = goingReadLeftOut{kind: "because I say so"}
		held(t, walk(goingPersonReadBindings(), leftOut, goingPersonReadsNotBuiltYet),
			name+`: goingPersonReadsLeftOut gives it "because I say so", which is no kind this file names`)
	})

	t.Run("a walk that enumerated nothing", func(t *testing.T) {
		problems := goingPersonReadProblems(nil, goingPersonReadBindings(), nil, nil)
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, "UNKNOWN: the walk read 0 ") }) {
			t.Fatalf("a walk over no route reported %v, want it to say it enumerated nothing", problems)
		}
	})

	t.Run("a caller rule in neither table", func(t *testing.T) {
		// A number past every kind route_callers.go declares, so the rule is one no table names.
		const unnamed = callerKind(200)
		if unnamed.facts().name != "" {
			t.Fatalf("callerKind(%d) is %s, a kind route_callers.go declares, so the control names a declared rule", unnamed, unnamed)
		}
		changed, picked := slices.Clone(routes), false
		for index, route := range changed {
			if route.Version == apiV2 && route.Method+" "+route.Pattern == issue {
				changed[index].Caller, picked = callerRule{Kind: unnamed}, true
			}
		}
		if !picked {
			t.Fatalf("%s is no route of the table, so the control changed no caller rule", issue)
		}
		problems := goingPersonReadProblems(changed, goingPersonReadBindings(), goingPersonReadsLeftOut, goingPersonReadsNotBuiltYet)
		if !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.HasPrefix(problem, issue+": its caller rule ") && strings.Contains(problem, "in neither goingPersonReaches nor goingPersonRefused")
		}) {
			t.Fatalf("a route whose caller rule neither table names reported %v", problems)
		}
	})
}

// EveryPersonReadHasATool is TestEveryPersonReadHasATool's walk.
func EveryPersonReadHasATool(t *testing.T, served, hooked []Route) {
	everyPersonReadHasATool(t, composedRoutes(served, nil), composedRoutes(hooked, nil))
}

// PersonReadInventoryControls is TestThePersonReadInventorySaysWhatItCannotSee's controls.
func PersonReadInventoryControls(t *testing.T, served []Route) {
	personReadInventoryControls(t, composedRoutes(served, nil))
}
