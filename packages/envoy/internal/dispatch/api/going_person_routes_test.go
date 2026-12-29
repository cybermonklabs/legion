package api

// going_person_routes_test.go holds the command bar's operations to the route table at /api/v2:
// every route a person's own credential reaches that writes is bound to an operation the planner
// can propose (goingtools.Writes), or stands in goingPersonRoutesLeftOut with the reason it is
// left out, or stands in goingPersonRoutesNotBuiltYet until its group is built. A route added
// later with none of the three fails here, as does an entry of either list that names no route of
// the table, and a route that is both bound and left out.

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

// goingTestRoutePrefix is the one path a test hook is mounted under. The inventory walks the
// routes a deployment serves, so a test hook is out of it by construction; a hook mounted
// anywhere else is a route of the deployed server and is held to the inventory as any other is.
const goingTestRoutePrefix = "/api/v2/_test/"

// goingLeftOutKind is why a route a person may call carries no operation of the command bar.
type goingLeftOutKind string

const (
	// The kinds of R12's list, which Sami was told and corrected
	// (dispatch://INFRA-1588/comment/d4353e9e-4641-4976-a099-8c1e16a74ce1).
	leftOutCredential       goingLeftOutKind = "a credential Dispatch grants, approves or revokes"
	leftOutAgentToken       goingLeftOutKind = "a personal agent token"
	leftOutSignIn           goingLeftOutKind = "a sign-in of the person's own"
	leftOutMachineLogin     goingLeftOutKind = "a machine login"
	leftOutPushSubscription goingLeftOutKind = "a browser's own push subscription"
	leftOutBar              goingLeftOutKind = "the command bar's own record of its runs"
	leftOutDaemonRecord     goingLeftOutKind = "a record only the Legion daemon writes"
	// The rest, each a route that is no change of a person's for a plan to hold.
	leftOutWritesNothing  goingLeftOutKind = "a read sent as a POST, which changes nothing"
	leftOutOwnersChoice   goingLeftOutKind = "who may see a project, and its members, which is an owner's or an administrator's own decision"
	leftOutThroughAnother goingLeftOutKind = "reached through another operation"
)

var goingLeftOutKinds = []goingLeftOutKind{
	leftOutCredential, leftOutAgentToken, leftOutSignIn, leftOutMachineLogin, leftOutPushSubscription,
	leftOutBar, leftOutDaemonRecord, leftOutWritesNothing, leftOutOwnersChoice, leftOutThroughAnother,
}

// goingLeftOut is one route the command bar leaves out: its kind and, for a route reached through
// another operation, the operation that reaches it.
type goingLeftOut struct {
	kind    goingLeftOutKind
	through string
}

func (left goingLeftOut) String() string {
	if left.through != "" {
		return string(left.kind) + ": " + left.through
	}
	return string(left.kind)
}

// goingPersonRoutesLeftOut is each /api/v2 route a person's own credential reaches that writes and
// that the command bar performs through no operation, with the reason it is left out. The bar does
// anything else the person can (dispatch://INFRA-1588/spec#b-r12).
var goingPersonRoutesLeftOut = map[string]goingLeftOut{
	"DELETE /api/v2/credential-grants/{id}":      {kind: leftOutCredential},
	"PUT /api/v2/credential-requests/{id}/state": {kind: leftOutCredential},

	"POST /api/v2/me/agent-tokens":        {kind: leftOutAgentToken},
	"PATCH /api/v2/me/agent-tokens/{id}":  {kind: leftOutAgentToken},
	"DELETE /api/v2/me/agent-tokens/{id}": {kind: leftOutAgentToken},

	"DELETE /api/v2/me/signins/{id}":   {kind: leftOutSignIn},
	"DELETE /api/v2/me/github-account": {kind: leftOutSignIn},

	"DELETE /api/v2/machine-logins/{id}": {kind: leftOutMachineLogin},
	"POST /api/v2/machine-login-lookups": {kind: leftOutMachineLogin},

	"POST /api/v2/me/push-subscriptions":        {kind: leftOutPushSubscription},
	"DELETE /api/v2/me/push-subscriptions/{id}": {kind: leftOutPushSubscription},

	"POST /api/v2/going-requests":                  {kind: leftOutBar},
	"POST /api/v2/going-runs":                      {kind: leftOutBar},
	"PUT /api/v2/going-requests/{id}/cancellation": {kind: leftOutBar},
	"PUT /api/v2/going-runs/{id}/plan-review":      {kind: leftOutBar},
	"PUT /api/v2/going-runs/{id}/reversal":         {kind: leftOutBar},
	"PUT /api/v2/going-runs/{id}/state":            {kind: leftOutBar},
	"POST /api/v2/search-records/{id}/opened-hits": {kind: leftOutBar},

	"POST /api/v2/issues/{key}/status-writes": {kind: leftOutDaemonRecord},

	"POST /api/v2/delivery-rank":                       {kind: leftOutWritesNothing},
	"POST /api/v2/projects/{key}/delivery-rank":        {kind: leftOutWritesNothing},
	"POST /api/v2/projects/{key}/related-searches":     {kind: leftOutWritesNothing},
	"POST /api/v2/markdown-round-trips":                {kind: leftOutWritesNothing},
	"POST /api/v2/markdown-file-round-trips":           {kind: leftOutWritesNothing},
	"POST /api/v2/issues/{key}/results/dry-run":        {kind: leftOutWritesNothing},
	"POST /api/v2/issues/{key}/result-carries/dry-run": {kind: leftOutWritesNothing},

	"PUT /api/v2/members/{email}":                          {kind: leftOutOwnersChoice},
	"PUT /api/v2/projects/{key}/access":                    {kind: leftOutOwnersChoice},
	"PUT /api/v2/projects/{key}/access/persons/{email}":    {kind: leftOutOwnersChoice},
	"DELETE /api/v2/projects/{key}/access/persons/{email}": {kind: leftOutOwnersChoice},

	"PUT /api/v2/comments/{id}/body": {kind: leftOutThroughAnother, through: "dispatch_edit_comment writes a post's words"},
}

// goingPersonRoutesNotBuiltYet is each route a person may call that writes and whose operation is
// still to be built, by the group it belongs to. The test prints it, and it is empty when row 14
// of the gap list is done: a route stays here only while its group waits.
var goingPersonRoutesNotBuiltYet = map[string]string{
	"PATCH /api/v2/artifacts/{id}":                  "documents",
	"DELETE /api/v2/artifacts/{id}":                 "documents",
	"POST /api/v2/artifacts/{id}/restores":          "documents",
	"POST /api/v2/artifacts/{id}/approval-requests": "documents",
	"POST /api/v2/artifacts/{id}/reviews":           "documents",
	"POST /api/v2/artifacts/{id}/plan-reviews":      "documents",
	"POST /api/v2/artifacts/{id}/rebuilds":          "documents",
	"POST /api/v2/artifacts/{id}/versions":          "documents",
	"POST /api/v2/issues/{key}/artifacts":           "documents",
	"POST /api/v2/projects/{key}/artifacts":         "documents",
	"POST /api/v2/agents/{session_id}/artifacts":    "documents",

	"PUT /api/v2/comments/{id}/state":       "suggestions and threads",
	"POST /api/v2/comments/{id}/replies":    "suggestions and threads",
	"PATCH /api/v2/comments/{id}":           "suggestions and threads",
	"DELETE /api/v2/comments/{id}":          "suggestions and threads",
	"POST /api/v2/comments/{id}/deliveries": "suggestions and threads",

	"POST /api/v2/issues/{key}/asks":             "asks",
	"POST /api/v2/artifacts/{id}/asks":           "asks",
	"PATCH /api/v2/asks/{id}":                    "asks",
	"PUT /api/v2/asks/{id}/state":                "asks",
	"POST /api/v2/asks/{id}/rewrites":            "asks",
	"POST /api/v2/asks/{id}/instructed-rewrites": "asks",

	"PATCH /api/v2/me/marks":             "Inbox marks",
	"PATCH /api/v2/me/marks/{kind}/{id}": "Inbox marks",

	"POST /api/v2/priorities":        "priorities",
	"PATCH /api/v2/priorities/{id}":  "priorities",
	"DELETE /api/v2/priorities/{id}": "priorities",

	"POST /api/v2/agents/{session_id}/interrupts": "stop an agent's turn",

	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": "agree with a decision",

	"POST /api/v2/projects":                                             "projects and their settings",
	"PATCH /api/v2/projects/{key}":                                      "projects and their settings",
	"PUT /api/v2/settings/new-issue":                                    "projects and their settings",
	"DELETE /api/v2/settings/new-issue":                                 "projects and their settings",
	"PUT /api/v2/settings/delivery":                                     "projects and their settings",
	"PUT /api/v2/projects/{key}/legion/daemon":                          "projects and their settings",
	"DELETE /api/v2/projects/{key}/legion/daemon":                       "projects and their settings",
	"POST /api/v2/projects/{key}/architecture-syncs":                    "projects and their settings",
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":    "projects and their settings",
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": "projects and their settings",

	"POST /api/v2/issues/{key}/results":        "check results",
	"POST /api/v2/issues/{key}/result-carries": "check results",
	"PUT /api/v2/results/{id}/state":           "check results",
	"POST /api/v2/deploys":                     "check results",

	"POST /api/v2/broadcasts": "a broadcast as one row",

	"POST /api/v2/issues/{key}/lenses":   "the reasoning records",
	"POST /api/v2/definitions":           "the reasoning records",
	"POST /api/v2/issues/{key}/handoffs": "the reasoning records",

	"POST /api/v2/messages/{id}/replies":                   "messages",
	"PATCH /api/v2/messages/{id}":                          "messages",
	"DELETE /api/v2/messages/{id}":                         "messages",
	"POST /api/v2/messages/{id}/deliveries":                "messages",
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state": "messages",

	"DELETE /api/v2/issues/{key}/subscribers/{session_id}":   "follows and subscriptions",
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": "follows and subscriptions",
}

// goingPersonRefused is each caller kind whose gate refuses every credential of a person's own, a
// sign-in and a personal agent token alike, with what it admits instead. A kind named here is no
// route of a person's, so the inventory passes over it. A kind named by neither this table nor
// goingPersonReaches fails the inventory, so a kind added later is classed before it is served.
var goingPersonRefused = map[callerKind]string{
	callerLegionDaemon:            "only the issue's Legion daemon session",
	callerRoleHolderDaemon:        "only the issue's Legion daemon session",
	callerNoticeDaemon:            "only the project's Legion daemon session",
	callerProjectDaemon:           "only the project's Legion daemon on its broker token",
	callerStepWriter:              "only the issue's Legion daemon session",
	callerReportDaemon:            "only the run's Legion daemon",
	callerReportSession:           "only the session the run reports for",
	callerResultsToken:            "only a CI job's results token",
	callerProvenSession:           "only the parent architect's proven session",
	callerBoxSession:              "only a session's own box sign-in token",
	callerSessionMoveConsumer:     "only a listed service account",
	callerPrivacyStore:            "only a listed privacy store",
	callerProjectController:       "only the project's registered Legion controller",
	callerAccessAccount:           "only a listed service account",
	callerProjectRepositoryReader: "only a listed service account",
	callerServiceAlone:            "only a service account that names no person",
	callerExclusionRosterReader:   "only the project's read-only broker service",
	callerPageOrBrokerToken:       "only a document page's token or a broker token",
}

// goingPersonReaches is each caller kind a person's own credential satisfies: a sign-in, or a
// personal agent token holding the person and approve scopes.
var goingPersonReaches = []callerKind{
	callerNone, callerSignedIn, callerBearer, callerBrowser, callerBrowserSignIn,
	callerPerson, callerPersonApprove, callerThePerson, callerPersonalCredential,
	callerSignInPerson, callerSignInApprove, callerAdmin, callerAdminApprove,
	callerSettings, callerSettingsOrController, callerOwnSession, callerAuthor,
	callerFollower, callerSubscriptionRemover, callerUnscoped, callerIssueCreator,
}

// goingPersonOperations is, by "<METHOD> <pattern>", the operations whose rows write each route.
func goingPersonOperations() map[string][]string {
	bound := map[string][]string{}
	for _, tool := range goingtools.Writes() {
		for _, row := range tool.Routes {
			name := row.Method + " " + row.Pattern
			if !slices.Contains(bound[name], tool.Spec.Name) {
				bound[name] = append(bound[name], tool.Spec.Name)
			}
		}
	}
	for name := range bound {
		sort.Strings(bound[name])
	}
	return bound
}

// goingPersonWrites is each /api/v2 route of routes that writes, by "<METHOD> <pattern>".
func goingPersonWrites(routes []apiRoute) map[string]apiRoute {
	writes := map[string]apiRoute{}
	for _, route := range routes {
		if route.Version == apiV2 && route.Method != http.MethodGet {
			writes[route.Method+" "+route.Pattern] = route
		}
	}
	return writes
}

func goingRoutePath(name string) string { return name[strings.Index(name, " ")+1:] }

// goingPersonRouteProblems lists the inventory's failures separately from reporting them, so a
// control can take one operation or one exclusion away and prove the same guard names the route it
// uncovered.
func goingPersonRouteProblems(routes []apiRoute, bound map[string][]string, leftOut map[string]goingLeftOut, notBuilt map[string]string) []string {
	var problems []string
	report := func(format string, arguments ...any) {
		problems = append(problems, fmt.Sprintf(format, arguments...))
	}
	writes := goingPersonWrites(routes)
	reached := 0
	for _, name := range slices.Sorted(maps.Keys(writes)) {
		kind := writes[name].Caller.Kind
		admits, excuse := slices.Contains(goingPersonReaches, kind), goingPersonRefused[kind]
		switch {
		case admits && excuse != "":
			report("%s: its caller rule %s is named both as one a person satisfies and as one that refuses a person (%s)", name, kind, excuse)
			continue
		case !admits && excuse == "":
			report("%s: its caller rule %s is in neither goingPersonReaches nor goingPersonRefused, so this inventory does not decide whether a person may call it", name, kind)
			continue
		case !admits:
			continue
		}
		reached++
		tools, left := bound[name], leftOut[name]
		group, waiting := notBuilt[name]
		excluded := left.kind != ""
		switch {
		case len(tools) == 0 && !excluded && !waiting:
			report("%s: a person may call it, and it has no operation, goingPersonRoutesLeftOut does not name it and goingPersonRoutesNotBuiltYet does not name it", name)
		case len(tools) > 0 && excluded:
			report("%s: %s writes it, and goingPersonRoutesLeftOut leaves it out (%s)", name, strings.Join(tools, ", "), left)
		case len(tools) > 0 && waiting:
			report("%s: %s writes it, and goingPersonRoutesNotBuiltYet still waits for its %s group: take it out of that list", name, strings.Join(tools, ", "), group)
		case excluded && waiting:
			report("%s: goingPersonRoutesLeftOut leaves it out (%s) and goingPersonRoutesNotBuiltYet waits for its %s group", name, left, group)
		}
		switch {
		case excluded && !slices.Contains(goingLeftOutKinds, left.kind):
			report("%s: goingPersonRoutesLeftOut gives it %q, which is no kind this file names", name, left.kind)
		case left.kind == leftOutThroughAnother && strings.TrimSpace(left.through) == "":
			report("%s: goingPersonRoutesLeftOut says another operation reaches it, and names none", name)
		case left.kind != leftOutThroughAnother && left.through != "":
			report("%s: goingPersonRoutesLeftOut names an operation (%q), which only a route reached through another operation names", name, left.through)
		}
		if waiting && strings.TrimSpace(group) == "" {
			report("%s: goingPersonRoutesNotBuiltYet names no group it waits for", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(leftOut)) {
		if _, served := writes[name]; !served {
			report("goingPersonRoutesLeftOut names %s, which is no /api/v2 write of the route table", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(notBuilt)) {
		if _, served := writes[name]; !served {
			report("goingPersonRoutesNotBuiltYet names %s, which is no /api/v2 write of the route table", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bound)) {
		_, served := writes[name]
		if !served && strings.HasPrefix(goingRoutePath(name), "/api/v2/") {
			report("%s: %s writes it, and it is no /api/v2 write of the route table", name, strings.Join(bound[name], ", "))
		}
	}
	if reached == 0 {
		report("UNKNOWN: the walk read %d /api/v2 writes and found none a person may call, so it held nothing to the operations: read the composition it was given", len(writes))
	}
	return problems
}

// everyPersonRouteHasATool is TestEveryPersonRouteHasATool's walk over the routes a deployment
// serves, with the routes a test hook adds beside them.
func everyPersonRouteHasATool(t *testing.T, served, hooked []apiRoute) {
	t.Helper()
	bound := goingPersonOperations()
	for _, problem := range goingPersonRouteProblems(served, bound, goingPersonRoutesLeftOut, goingPersonRoutesNotBuiltYet) {
		t.Error(problem)
	}
	deployed := goingPersonWrites(served)
	for name := range goingPersonWrites(hooked) {
		if _, serves := deployed[name]; !serves && !strings.HasPrefix(goingRoutePath(name), goingTestRoutePrefix) {
			t.Errorf("%s: a test hook writes it, and it is mounted outside %s, so a deployment serves it with no operation and no exclusion", name, goingTestRoutePrefix)
		}
	}
	t.Logf("%d /api/v2 writes of the deployed server; %d routes carry an operation, %d are left out, %d wait for their group",
		len(deployed), len(bound), len(goingPersonRoutesLeftOut), len(goingPersonRoutesNotBuiltYet))
	t.Log("left out:\n" + goingLeftOutReport())
	t.Log("not built yet:\n" + goingNotBuiltReport())
}

func goingLeftOutReport() string {
	lines := make([]string, 0, len(goingPersonRoutesLeftOut))
	for _, name := range slices.Sorted(maps.Keys(goingPersonRoutesLeftOut)) {
		lines = append(lines, "  "+name+": "+goingPersonRoutesLeftOut[name].String())
	}
	return strings.Join(lines, "\n")
}

func goingNotBuiltReport() string {
	if len(goingPersonRoutesNotBuiltYet) == 0 {
		return "  (empty: every route a person may call has its operation or its reason)"
	}
	byGroup := map[string][]string{}
	for name, group := range goingPersonRoutesNotBuiltYet {
		byGroup[group] = append(byGroup[group], name)
	}
	var lines []string
	for _, group := range slices.Sorted(maps.Keys(byGroup)) {
		sort.Strings(byGroup[group])
		lines = append(lines, "  "+group+": "+strings.Join(byGroup[group], ", "))
	}
	return strings.Join(lines, "\n")
}

// personRouteInventoryControls breaks the inventory on purpose, one fault at a time, and holds it
// to naming each: a bound route whose operation is taken away, a left-out route whose reason is
// taken away, a waiting route taken off its list, a route that is bound and left out at once, a
// route in both lists, an entry naming no route of the table, a through-another reason naming no
// operation, and a walk that enumerated nothing.
func personRouteInventoryControls(t *testing.T, routes []apiRoute) {
	t.Helper()
	const claim = "PUT /api/v2/issues/{key}/claim"
	const signIn = "DELETE /api/v2/me/signins/{id}"
	const marks = "PATCH /api/v2/me/marks"
	walk := func(bound map[string][]string, leftOut map[string]goingLeftOut, notBuilt map[string]string) []string {
		return goingPersonRouteProblems(routes, bound, leftOut, notBuilt)
	}
	held := func(t *testing.T, problems []string, want string) {
		t.Helper()
		if !slices.Contains(problems, want) {
			t.Fatalf("the inventory reported %v, want %q", problems, want)
		}
	}
	quiet := func(t *testing.T) {
		t.Helper()
		if problems := walk(goingPersonOperations(), goingPersonRoutesLeftOut, goingPersonRoutesNotBuiltYet); len(problems) != 0 {
			t.Fatalf("the inventory reports %v before the control changes anything", problems)
		}
	}

	t.Run("an operation taken away", func(t *testing.T) {
		quiet(t)
		bound := maps.Clone(goingPersonOperations())
		if len(bound[claim]) == 0 {
			t.Fatalf("%s carries no operation before the control takes one away", claim)
		}
		delete(bound, claim)
		held(t, walk(bound, goingPersonRoutesLeftOut, goingPersonRoutesNotBuiltYet),
			claim+": a person may call it, and it has no operation, goingPersonRoutesLeftOut does not name it and goingPersonRoutesNotBuiltYet does not name it")
	})

	t.Run("a reason taken away", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonRoutesLeftOut)
		if _, named := leftOut[signIn]; !named {
			t.Fatalf("goingPersonRoutesLeftOut does not name %s before the control takes it away", signIn)
		}
		delete(leftOut, signIn)
		held(t, walk(goingPersonOperations(), leftOut, goingPersonRoutesNotBuiltYet),
			signIn+": a person may call it, and it has no operation, goingPersonRoutesLeftOut does not name it and goingPersonRoutesNotBuiltYet does not name it")
	})

	t.Run("a waiting route taken off its list", func(t *testing.T) {
		notBuilt := maps.Clone(goingPersonRoutesNotBuiltYet)
		if _, named := notBuilt[marks]; !named {
			t.Fatalf("goingPersonRoutesNotBuiltYet does not name %s before the control takes it away", marks)
		}
		delete(notBuilt, marks)
		held(t, walk(goingPersonOperations(), goingPersonRoutesLeftOut, notBuilt),
			marks+": a person may call it, and it has no operation, goingPersonRoutesLeftOut does not name it and goingPersonRoutesNotBuiltYet does not name it")
	})

	t.Run("bound and left out at once", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonRoutesLeftOut)
		leftOut[claim] = goingLeftOut{kind: leftOutBar}
		held(t, walk(goingPersonOperations(), leftOut, goingPersonRoutesNotBuiltYet),
			claim+": dispatch_claim writes it, and goingPersonRoutesLeftOut leaves it out ("+string(leftOutBar)+")")
	})

	t.Run("bound and still waiting for its group", func(t *testing.T) {
		notBuilt := maps.Clone(goingPersonRoutesNotBuiltYet)
		notBuilt[claim] = "documents"
		held(t, walk(goingPersonOperations(), goingPersonRoutesLeftOut, notBuilt),
			claim+": dispatch_claim writes it, and goingPersonRoutesNotBuiltYet still waits for its documents group: take it out of that list")
	})

	t.Run("in both lists", func(t *testing.T) {
		notBuilt := maps.Clone(goingPersonRoutesNotBuiltYet)
		notBuilt[signIn] = "documents"
		held(t, walk(goingPersonOperations(), goingPersonRoutesLeftOut, notBuilt),
			signIn+": goingPersonRoutesLeftOut leaves it out ("+string(leftOutSignIn)+") and goingPersonRoutesNotBuiltYet waits for its documents group")
	})

	t.Run("an entry naming no route of the table", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonRoutesLeftOut)
		leftOut["POST /api/v2/dragons"] = goingLeftOut{kind: leftOutBar}
		held(t, walk(goingPersonOperations(), leftOut, goingPersonRoutesNotBuiltYet),
			"goingPersonRoutesLeftOut names POST /api/v2/dragons, which is no /api/v2 write of the route table")
		notBuilt := maps.Clone(goingPersonRoutesNotBuiltYet)
		notBuilt["POST /api/v2/dragons"] = "documents"
		held(t, walk(goingPersonOperations(), goingPersonRoutesLeftOut, notBuilt),
			"goingPersonRoutesNotBuiltYet names POST /api/v2/dragons, which is no /api/v2 write of the route table")
	})

	t.Run("an operation whose row names no route of the table", func(t *testing.T) {
		bound := maps.Clone(goingPersonOperations())
		bound["POST /api/v2/dragons"] = []string{"dispatch_dragon"}
		held(t, walk(bound, goingPersonRoutesLeftOut, goingPersonRoutesNotBuiltYet),
			"POST /api/v2/dragons: dispatch_dragon writes it, and it is no /api/v2 write of the route table")
	})

	t.Run("a through-another reason naming no operation", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonRoutesLeftOut)
		leftOut[signIn] = goingLeftOut{kind: leftOutThroughAnother}
		held(t, walk(goingPersonOperations(), leftOut, goingPersonRoutesNotBuiltYet),
			signIn+": goingPersonRoutesLeftOut says another operation reaches it, and names none")
	})

	t.Run("a reason of no kind this file names", func(t *testing.T) {
		leftOut := maps.Clone(goingPersonRoutesLeftOut)
		leftOut[signIn] = goingLeftOut{kind: "because I say so"}
		held(t, walk(goingPersonOperations(), leftOut, goingPersonRoutesNotBuiltYet),
			signIn+`: goingPersonRoutesLeftOut gives it "because I say so", which is no kind this file names`)
	})

	t.Run("a walk that enumerated nothing", func(t *testing.T) {
		problems := goingPersonRouteProblems(nil, goingPersonOperations(), nil, nil)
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
			if route.Version == apiV2 && route.Method+" "+route.Pattern == claim {
				changed[index].Caller, picked = callerRule{Kind: unnamed}, true
			}
		}
		if !picked {
			t.Fatalf("%s is no route of the table, so the control changed no caller rule", claim)
		}
		problems := goingPersonRouteProblems(changed, goingPersonOperations(), goingPersonRoutesLeftOut, goingPersonRoutesNotBuiltYet)
		if !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.HasPrefix(problem, claim+": its caller rule ") && strings.Contains(problem, "in neither goingPersonReaches nor goingPersonRefused")
		}) {
			t.Fatalf("a route whose caller rule neither table names reported %v", problems)
		}
	})
}

// EveryPersonRouteHasATool is TestEveryPersonRouteHasATool's walk.
func EveryPersonRouteHasATool(t *testing.T, served, hooked []Route) {
	everyPersonRouteHasATool(t, composedRoutes(served, nil), composedRoutes(hooked, nil))
}

// PersonRouteInventoryControls is TestThePersonRouteInventorySaysWhatItCannotSee's controls.
func PersonRouteInventoryControls(t *testing.T, served []Route) {
	personRouteInventoryControls(t, composedRoutes(served, nil))
}
