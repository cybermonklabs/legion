package raw

// System is a system whose output a recorded window is read from.
type System string

const (
	// Dispatch is Dispatch's API, which the collector reads by GET.
	Dispatch System = "dispatch"
	// GitHub is GitHub's REST API, which the collector reads by GET, and its GraphQL endpoint,
	// which it sends a POST of a query alone.
	GitHub System = "github"
	// DaemonLog is the daemon's log lines, which the collector reads from an export's files.
	DaemonLog System = "daemon-log"
	// LauncherLog is the lines of the launchers of the project's issue pods, which the collector
	// reads from an export's files.
	LauncherLog System = "launcher-log"
)

// The methods of the Dispatch and GitHub routes: GET for every route, and POST for GitHub's
// GraphQL endpoint alone, whose body the collector holds to a query before it sends it.
const (
	MethodGet  = "GET"
	MethodPost = "POST"
)

// Route is one read of the raw input of a window. For Dispatch and GitHub, Method is the HTTP
// method the collector sends and Pattern the route's path with the query the collector sends,
// each value it fills in written in braces. For a log, Method is empty and Pattern is the msg of
// a line kind the reader keeps, or, where Prefix, the start every msg of the kind shares.
type Route struct {
	System  System
	Method  string
	Pattern string
	Prefix  bool
}

// Routes is every route the collector reads and every log line kind the reader keeps, the one
// table that names them: the collector's own reads are held to it, and so is the shape each
// parser reads. Each has a file under testdata/captured that holds it, read once from the real
// system or, for a recorded fact, written from the answers observed: a route GitHub refuses with
// every credential the collection holds, the history of a ruleset, is held by its refusal
// (ParseRefusal). Pod teardown, replacement and absence lines that no captured file held are
// represented by files written from the releases' own log calls.
//
// Every Dispatch and GitHub route is a GET but one: the POST of a GraphQL query to GitHub's
// /graphql, which the collector refuses to send where its body holds a mutation or a
// subscription.
var Routes = routes()

// httpRoutes is the Dispatch and GitHub part of Routes.
var httpRoutes = []Route{
	{System: Dispatch, Method: MethodGet, Pattern: "/api/v1/issues?project={project}&limit={limit}&offset={offset}"},
	{System: Dispatch, Method: MethodGet, Pattern: "/api/v1/issues/{key}"},
	{System: Dispatch, Method: MethodGet, Pattern: "/api/v1/issues/{key}/events?limit={limit}&after={seq}"},
	{System: Dispatch, Method: MethodGet, Pattern: "/api/v1/events/log?after={id}&limit={limit}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/commits?sha={branch}&since={time}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/commits/{sha}/pulls"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/pulls/{number}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/issues/{number}/timeline"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/actions/runs?event=merge_group&created={range}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/actions/runs?event=pull_request&created={range}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/rules/branches/{branch}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/rulesets/{id}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/rulesets/{id}/history"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/rulesets/{id}/history/{version}"},
	// The recorded facts: the pull requests of the week, their GraphQL facts, each head's check
	// runs and statuses, and, with an owner's admin read token, the rulesets, branch protection,
	// grants and audit log a reconstruction rests on.
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/pulls?state=all&sort=updated&direction=desc"},
	{System: GitHub, Method: MethodPost, Pattern: "/graphql"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/commits/{sha}/statuses"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/rulesets?includes_parents=true"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}/rulesets/{id}"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/branches/{branch}/protection"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/collaborators?affiliation=direct"},
	{System: GitHub, Method: MethodGet, Pattern: "/repos/{owner}/{repo}/teams"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}/teams/{slug}"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}/teams/{slug}/members"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}/members?role={role}"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}/installations"},
	{System: GitHub, Method: MethodGet, Pattern: "/orgs/{owner}/audit-log?phrase={phrase}&order=asc"},
}

// routes is httpRoutes, then each daemon log line kind the reader keeps (logKinds), then the
// launcher's memory guard lines.
func routes() []Route {
	table := append([]Route(nil), httpRoutes...)
	for _, kind := range logKinds {
		table = append(table, Route{System: DaemonLog, Pattern: kind.msg, Prefix: kind.prefix})
	}
	return append(table, Route{System: LauncherLog, Pattern: memoryGuardPrefix, Prefix: true})
}
