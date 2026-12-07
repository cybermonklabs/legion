package raw

// System is a system whose output a recorded window is read from.
type System string

const (
	// Dispatch is Dispatch's API, which the collector reads by GET.
	Dispatch System = "dispatch"
	// GitHub is GitHub's REST API, which the collector reads by GET.
	GitHub System = "github"
	// DaemonLog is the daemon's log lines, which the collector reads from an export's files.
	DaemonLog System = "daemon-log"
	// LauncherLog is the lines of the launchers of the project's issue pods, which the collector
	// reads from an export's files.
	LauncherLog System = "launcher-log"
)

// Route is one read of the raw input of a window. For Dispatch and GitHub, Pattern is the route's
// path with the query the collector sends, each value it fills in written in braces, and a value
// it sends one of several of written as those values joined by "|": the page sizes a capacity
// listing is read at, the largest first, a smaller one where GitHub keeps refusing a page of the
// larger. For a log, Pattern is the msg of a line kind the reader keeps, or, where Prefix, the
// start every msg of the kind shares.
type Route struct {
	System  System
	Pattern string
	Prefix  bool
}

// Routes is every route the collector reads and every log line kind the reader keeps, the one
// table that names them: the collector's own reads are held to it, and so is the shape each
// parser reads. Each has a file under testdata/captured that holds it, read once from the real
// system: a route GitHub refuses with every credential the collection holds, the history of a
// ruleset, is held by its refusal (ParseRefusal). Pod teardown, replacement and absence lines
// that no captured file held are represented by files written from the releases' own log calls.
var Routes = routes()

// httpRoutes is the Dispatch and GitHub part of Routes.
var httpRoutes = []Route{
	{System: Dispatch, Pattern: "/api/v1/issues?project={project}&limit={limit}&offset={offset}"},
	{System: Dispatch, Pattern: "/api/v1/issues/{key}"},
	{System: Dispatch, Pattern: "/api/v1/issues/{key}/events?limit={limit}&after={seq}"},
	{System: Dispatch, Pattern: "/api/v1/events/log?after={id}&limit={limit}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/commits?sha={branch}&since={time}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/commits/{sha}/pulls"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/pulls/{number}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/issues/{number}/timeline"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/runs?event=merge_group&created={range}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/runs?event=pull_request&created={range}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/pulls?state=all&base={branch}&sort=updated&direction=desc&per_page=100"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/pulls?state=all&sort=created&direction=asc&per_page=100"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/runs?created={range}&per_page=100"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/runs/{run_id}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/runs/{run_id}/jobs?filter=all&per_page=100|50|25"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/activity?ref={ref}&per_page=100|50|25"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all&per_page=100|50|25"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/pulls/{number}/commits?per_page=100|50|25"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/workflows?per_page=100|50|25"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/collaborators/{login}/permission"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/contents/{path}?ref={sha}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/actions/jobs/{job_id}/logs"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/check-runs/{check_run_id}/annotations?per_page=100"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/rules/branches/{branch}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/rulesets/{id}"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/rulesets/{id}/history"},
	{System: GitHub, Pattern: "/repos/{owner}/{repo}/rulesets/{id}/history/{version}"},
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
