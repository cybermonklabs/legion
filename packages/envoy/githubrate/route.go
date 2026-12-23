package githubrate

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MintRoute is the route (Route) of an installation token's mint, which the App's JWT signs.
const MintRoute = "POST /app/installations/{id}/access_tokens"

// enterpriseRoot is a GitHub Enterprise Server's REST root, which Route leaves out, as
// rateLimitPaths names it.
const enterpriseRoot = "/api/v3"

// endpoint is one endpoint Route knows, as its segments below its root: a literal, "{n}" for a
// number, "{id}" for any one segment that names an item (a commit by any ref, a tree-ish, a
// workflow's file name, a login), and a last "{ref}" or "{path}" for the rest of the path, a git
// ref, a range of refs or a file path, which keeps its slashes; and folded, its route below the
// root, the segments joined with each number written {id}, made once.
type endpoint struct {
	segments []string
	folded   string
}

// endpoints is list as endpoint values, each with its folded route.
func endpoints(list [][]string) []endpoint {
	out := make([]endpoint, len(list))
	for i, segments := range list {
		folded := make([]string, len(segments))
		for j, segment := range segments {
			if segment == "{n}" {
				segment = "{id}"
			}
			folded[j] = segment
		}
		out[i] = endpoint{segments: segments, folded: strings.Join(folded, "/")}
	}
	return out
}

// repositoryEndpoints are the endpoints below a repository, /repos/{owner}/{repo} or
// /repositories/{id}, whose items Route folds, and rootEndpoints those below the API's root.
var repositoryEndpoints = endpoints([][]string{
	{}, {"installation"},
	{"issues"}, {"issues", "{n}"}, {"issues", "{n}", "comments"}, {"issues", "{n}", "labels"},
	{"issues", "{n}", "events"}, {"issues", "{n}", "timeline"}, {"issues", "{n}", "assignees"},
	{"issues", "comments"}, {"issues", "comments", "{n}"}, {"issues", "events"}, {"issues", "events", "{n}"},
	{"pulls"}, {"pulls", "{n}"}, {"pulls", "{n}", "reviews"}, {"pulls", "{n}", "reviews", "{n}"},
	{"pulls", "{n}", "reviews", "{n}", "comments"}, {"pulls", "{n}", "reviews", "{n}", "events"},
	{"pulls", "{n}", "reviews", "{n}", "dismissals"}, {"pulls", "{n}", "comments"}, {"pulls", "{n}", "commits"},
	{"pulls", "{n}", "files"}, {"pulls", "{n}", "merge"}, {"pulls", "{n}", "requested_reviewers"},
	{"pulls", "{n}", "update-branch"}, {"pulls", "comments"}, {"pulls", "comments", "{n}"},
	{"commits"}, {"commits", "{id}"}, {"commits", "{id}", "check-runs"}, {"commits", "{id}", "check-suites"},
	{"commits", "{id}", "status"}, {"commits", "{id}", "statuses"}, {"commits", "{id}", "pulls"},
	{"commits", "{id}", "comments"}, {"statuses", "{id}"},
	{"check-runs"}, {"check-runs", "{n}"}, {"check-runs", "{n}", "annotations"},
	{"check-suites"}, {"check-suites", "{n}"}, {"check-suites", "{n}", "check-runs"}, {"check-suites", "{n}", "rerequest"},
	{"collaborators"}, {"collaborators", "{id}"}, {"collaborators", "{id}", "permission"},
	{"git", "ref", "{ref}"}, {"git", "refs"}, {"git", "refs", "{ref}"}, {"git", "matching-refs", "{ref}"},
	{"git", "commits"}, {"git", "commits", "{id}"}, {"git", "trees"}, {"git", "trees", "{id}"},
	{"git", "blobs"}, {"git", "blobs", "{id}"}, {"git", "tags"}, {"git", "tags", "{id}"},
	{"compare", "{ref}"}, {"contents", "{path}"}, {"branches"}, {"rules", "branches", "{ref}"},
	{"actions", "runs"}, {"actions", "runs", "{n}"}, {"actions", "runs", "{n}", "jobs"},
	{"actions", "runs", "{n}", "artifacts"}, {"actions", "runs", "{n}", "logs"}, {"actions", "runs", "{n}", "cancel"},
	{"actions", "runs", "{n}", "force-cancel"}, {"actions", "runs", "{n}", "rerun"},
	{"actions", "runs", "{n}", "rerun-failed-jobs"}, {"actions", "runs", "{n}", "attempts", "{n}"},
	{"actions", "runs", "{n}", "attempts", "{n}", "jobs"}, {"actions", "runs", "{n}", "attempts", "{n}", "logs"},
	{"actions", "jobs", "{n}"}, {"actions", "jobs", "{n}", "logs"}, {"actions", "artifacts"},
	{"actions", "artifacts", "{n}"}, {"actions", "artifacts", "{n}", "zip"}, {"actions", "workflows"},
	{"actions", "workflows", "{id}"}, {"actions", "workflows", "{id}", "runs"}, {"actions", "workflows", "{id}", "dispatches"},
	{"hooks"}, {"hooks", "{n}"}, {"labels"}, {"releases"}, {"releases", "{n}"},
	{"deployments"}, {"deployments", "{n}"}, {"deployments", "{n}", "statuses"}, {"milestones"}, {"milestones", "{n}"},
})

var rootEndpoints = endpoints([][]string{
	{"users", "{id}"}, {"users", "{id}", "installation"},
	{"app", "installations", "{n}"}, {"app", "installations", "{n}", "access_tokens"},
	{"app", "hook", "deliveries", "{n}"}, {"app", "hook", "deliveries", "{n}", "attempts"},
})

// branchEndpoints are the endpoints of one branch beside the branch itself, each the segments that
// end its path after /branches/{branch}: a branch name keeps its slashes, so Route leaves a path
// whose last segments are one of these as it is rather than read a branch's protection as the
// branch, and folds every other path below /branches as the branch, {ref}. The segments are
// compared whole and unescaped, so a branch named release%2Fprotection is a branch.
var branchEndpoints = [][]string{
	{"protection"}, {"protection", "required_status_checks"}, {"protection", "required_status_checks", "contexts"},
	{"protection", "enforce_admins"}, {"protection", "required_pull_request_reviews"}, {"protection", "required_signatures"},
	{"protection", "restrictions"}, {"protection", "restrictions", "apps"}, {"protection", "restrictions", "teams"},
	{"protection", "restrictions", "users"}, {"rename"},
}

// Route is the route of a call of method on escapedPath, the key under which a Counter remembers
// the window a call's answer named (LastWindow) and a Dispatch process decides which window's hold
// stops a call: the method and the path, with the query and a GitHub Enterprise Server's /api/v3
// root left out. The path of an endpoint Route knows (repositoryEndpoints, rootEndpoints,
// branchEndpoints), with or without a trailing slash, has each part that names one item replaced,
// so the calls of that endpoint share one route whatever repository, number, commit, user or
// branch they name: the owner and the repository are {owner} and {repo} (a repository by its id is
// /repositories/{id}), a number or an item named by any segment is {id}, a git ref or a range of
// refs is {ref}, and a file path is {path}. Every other segment is the endpoint's own, so
// /issues/events is not /issues/{id}, and a branch's protection is not the branch. Literal segments
// are compared unescaped, and an escaped slash stays inside its segment. An installation token's
// mint is MintRoute. Any other path is its route as it came, the query and /api/v3 aside: Route
// does not guess which of an unknown endpoint's segments name items.
func Route(method, escapedPath string) string {
	path, _, _ := strings.Cut(escapedPath, "?")
	if rest, ok := strings.CutPrefix(path, enterpriseRoot); ok && (rest == "" || rest[0] == '/') {
		path = rest
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 && parts[0] == "" {
		parts = parts[:0]
	}
	for i, part := range parts {
		if strings.IndexByte(part, '%') >= 0 {
			if decoded, err := url.PathUnescape(part); err == nil {
				parts[i] = decoded
			}
		}
	}
	if method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[1] == "installations" && isNumber(parts[2]) && parts[3] == "access_tokens" {
		return MintRoute
	}
	var prefix string
	var below []string
	switch {
	case len(parts) >= 3 && parts[0] == "repos" && parts[1] != "" && parts[2] != "":
		prefix, below = "/repos/{owner}/{repo}", parts[3:]
	case len(parts) >= 2 && parts[0] == "repositories" && isNumber(parts[1]):
		prefix, below = "/repositories/{id}", parts[2:]
	default:
		if folded, ok := match(rootEndpoints, parts); ok {
			return method + " /" + folded
		}
		return method + " " + path
	}
	if len(below) >= 2 && below[0] == "branches" {
		name := below[1:]
		for _, end := range branchEndpoints {
			if len(name) > len(end) && slices.Equal(name[len(name)-len(end):], end) {
				return method + " " + path
			}
		}
		return method + " " + prefix + "/branches/{ref}"
	}
	if folded, ok := match(repositoryEndpoints, below); ok {
		if folded == "" {
			return method + " " + prefix
		}
		return method + " " + prefix + "/" + folded
	}
	return method + " " + path
}

// match is the folded route of the first of endpoints that parts, a path's unescaped segments
// below its root, matches (Route), and false where none does.
func match(endpoints []endpoint, parts []string) (string, bool) {
	for _, e := range endpoints {
		if e.matches(parts) {
			return e.folded, true
		}
	}
	return "", false
}

// matches is whether parts are a call of e: each literal equal, each {n} a number, each {id} a
// segment that is not empty, and a last {ref} or {path} at least one more segment.
func (e endpoint) matches(parts []string) bool {
	for i, segment := range e.segments {
		if segment == "{ref}" || segment == "{path}" {
			return i == len(e.segments)-1 && len(parts) > i && parts[i] != ""
		}
		if i >= len(parts) || parts[i] == "" {
			return false
		}
		switch segment {
		case "{n}":
			if !isNumber(parts[i]) {
				return false
			}
		case "{id}":
		default:
			if parts[i] != segment {
				return false
			}
		}
	}
	return len(parts) == len(e.segments)
}

// isNumber is whether segment is digits alone: an issue's, a pull request's or a run's number, or
// an id.
func isNumber(segment string) bool {
	if segment == "" {
		return false
	}
	for _, r := range segment {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type routeKeyCtx struct{}

// WithRoute marks ctx's calls as calls of route (Route), the route of the first request of a call
// that may follow redirects: the Counter credits the window a call's final answer names to that
// route (LastWindow), the route a caller checks before its next call, rather than to the path of
// the hop that answered.
func WithRoute(ctx context.Context, route string) context.Context {
	return context.WithValue(ctx, routeKeyCtx{}, route)
}

// routeOf is the route of a call: the one its context names (WithRoute), else request's own.
func routeOf(request *http.Request) string {
	if route, _ := request.Context().Value(routeKeyCtx{}).(string); route != "" {
		return route
	}
	return Route(request.Method, request.URL.EscapedPath())
}

// NamedWindow is the window GitHub's answer names in header: its X-RateLimit-Resource, a name of
// lower-case letters, digits, '_' and '-', and its X-RateLimit-Reset, a positive epoch second as
// strconv writes it. ok is false where either is absent or malformed, so each part it answers can
// stand as one segment of a key: no "/", no sign, no leading zero, no value a time cannot carry.
func NamedWindow(header http.Header) (resource string, reset time.Time, ok bool) {
	resource = header.Get("X-RateLimit-Resource")
	if resource == "" || len(resource) > 64 {
		return "", time.Time{}, false
	}
	for _, r := range resource {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return "", time.Time{}, false
		}
	}
	value := header.Get("X-RateLimit-Reset")
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != value {
		return "", time.Time{}, false
	}
	reset = time.Unix(seconds, 0).UTC()
	if reset.Unix() != seconds {
		return "", time.Time{}, false
	}
	return resource, reset, true
}

// isRedirect is whether an answer of status with header is a redirect a client follows: GitHub's
// answer to a renamed or moved repository's path, whose window the hop it leads to names, not
// this hop.
func isRedirect(status int, header http.Header) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return header.Get("Location") != ""
	default:
		return false
	}
}

// routeKey is one route (Route) of one installation, and routeWindow the window the last answer on
// it named: its X-RateLimit-Resource and its X-RateLimit-Reset.
type routeKey struct{ installation, route string }

type routeWindow struct {
	resource string
	reset    time.Time
}

// routeMemory bounds the routes a Counter remembers: a new route past it clears the memory. Route
// names a route by its endpoint, so a process calls a few hundred of them; the bound is for the
// paths Route leaves exact, and its clearing costs at most one more refused call per route.
const routeMemory = 4096

// noteRoute remembers that the last answer on key named window. A new key that would take the
// memory past routeMemory clears it first. The caller holds c.mu.
func (c *Counter) noteRoute(key routeKey, named routeWindow) {
	if _, known := c.routes[key]; !known && len(c.routes) >= routeMemory {
		clear(c.routes)
	}
	c.routes[key] = named
}

// LastWindow is the window the last answer on route (Route) of installation named: its
// X-RateLimit-Resource and its X-RateLimit-Reset. Only the final answer of a call to one of
// installation's registered tokens that the Counter counted names one, where it names a window
// (NamedWindow) and a used count above 0 with no secondary limit, or is GitHub's primary refusal
// (ClassifyLimit), with or without a used count: an idle answer, a redirect's hop, a secondary limit,
// an answer whose body was not read whole (Incomplete), a 304 and GET /rate_limit leave the route's
// window as it was, and ok is false for a route no such answer
// has named since the Counter was made or since its memory was last cleared (routeMemory). A
// call's final answer is credited to the route of its first request (WithRoute). GitHub names the
// window an endpoint charges only in its answer, so this is all a caller can know before its next
// call of which window that call lands on.
func (c *Counter) LastWindow(installation, route string) (resource string, reset time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	named, ok := c.routes[routeKey{installation: installation, route: route}]
	return named.resource, named.reset, ok
}

// MatchesWindow is whether a hold recorded on installation's window named by resource and reset
// (a refusal's X-RateLimit-Resource and X-RateLimit-Reset) is the window route last answered on
// (LastWindow), so the hold stops route's next call. The resources must be the same. The same
// reset is the same window. Otherwise both resets must lie within ResetDrift of one live window's
// first reset, each nearer to it than to any other window's: GitHub's reset can drift by seconds
// between two answers of one window, and two answers each within ResetDrift of the other can be on
// two windows whose first resets lie six minutes apart, so both are matched to one fixed first
// reset, which no drift moves. A reset as near to two windows' first resets is no match, and
// neither is a reset that has passed, the hold's or the route's: its window has left the live
// ones, and the nearest first reset left is another window's, though GitHub's wait can outlast
// that reset. A route no answer named is no match either: a call this Counter cannot place on the
// held window is sent, and GitHub's own refusal, if it comes, teaches its route.
func (c *Counter) MatchesWindow(installation, route, resource string, reset time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	named, ok := c.routes[routeKey{installation: installation, route: route}]
	if !ok || named.resource != resource || reset.IsZero() {
		return false
	}
	if named.reset.Equal(reset) {
		return true
	}
	now := c.now()
	if !reset.After(now) || !named.reset.After(now) {
		return false
	}
	live := c.live(counterKey{installation: installation, counter: resource}, now)
	window, unique := anchor(live, named.reset)
	if window == nil || !unique {
		return false
	}
	held, unique := anchor(live, reset)
	return unique && held == window
}
