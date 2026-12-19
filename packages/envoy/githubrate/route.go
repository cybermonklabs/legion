package githubrate

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MintRoute is the route (Route) of an installation token's mint, which the App's JWT signs.
const MintRoute = "POST /app/installations/{id}/access_tokens"

// enterpriseRoot is a GitHub Enterprise Server's REST root, which Route leaves out, as
// rateLimitPaths names it.
const enterpriseRoot = "/api/v3"

// idAfter are the path segments whose next segment Route replaces with {id}: an id, a number, a
// login or a name of the kind the segment names.
var idAfter = map[string]bool{
	"installations": true, "deliveries": true, "pulls": true, "issues": true, "runs": true, "attempts": true,
	"jobs": true, "artifacts": true, "check-runs": true, "check-suites": true, "commits": true, "blobs": true,
	"trees": true, "workflows": true, "statuses": true, "reviews": true, "comments": true, "collaborators": true,
	"users": true, "labels": true, "assignees": true, "events": true, "hooks": true, "releases": true,
	"deployments": true, "environments": true, "milestones": true, "teams": true, "members": true,
}

// refAfter are the path segments after which the rest of the path is a git ref or a range of
// refs, which Route replaces whole with {ref}: a branch name keeps its slashes, so where it ends
// cannot be read, and GET /repos/OWNER/REPO/branches/NAME/protection is the route of
// /branches/{ref}.
var refAfter = map[string]bool{"heads": true, "branches": true, "ref": true, "refs": true, "compare": true}

// Route is the route of a call of method on path, the key under which a Counter remembers the
// window a call's answer named (LastWindow): the method and the path, with a GitHub Enterprise
// Server's /api/v3 root left out and every part that names one item replaced, so the calls of one
// endpoint share one route whatever repository, issue, review, user or branch they name. GitHub
// chooses the window that charges a call by its endpoint. An installation token's mint is
// MintRoute. Under /repos the owner and the repository are {owner} and {repo}; a repository's
// contents path is {path}; the rest of the path after heads, branches, ref, refs or compare is
// {ref}; the segment after one of idAfter is {id}; and any other segment of digits alone, or of 40
// or 64 hexadecimal digits (a commit), is {id}. Query strings and trailing slashes are left out,
// and each escaped segment is canonicalized without turning an escaped slash into a path
// separator.
func Route(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	path = strings.TrimRight(path, "/")
	if rest, ok := strings.CutPrefix(path, enterpriseRoot); ok && (rest == "" || rest[0] == '/') {
		path = rest
	}
	if path == "" {
		path = "/"
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.Contains(part, "%") {
			if decoded, err := url.PathUnescape(part); err == nil {
				parts[i] = url.PathEscape(decoded)
			}
		}
	}
	if method == http.MethodPost && len(parts) == 5 && parts[1] == "app" && parts[2] == "installations" && parts[3] != "" && parts[4] == "access_tokens" {
		return MintRoute
	}
	start := 1
	if len(parts) > 3 && parts[1] == "repos" {
		parts[2], parts[3] = "{owner}", "{repo}"
		start = 4
	}
	for i := start; i < len(parts); i++ {
		if i+1 < len(parts) {
			switch segment := parts[i]; {
			case segment == "contents":
				parts = append(parts[:i+1], "{path}")
				return method + " " + strings.Join(parts, "/")
			case refAfter[segment]:
				parts = append(parts[:i+1], "{ref}")
				return method + " " + strings.Join(parts, "/")
			case idAfter[segment]:
				i++
				parts[i] = "{id}"
				continue
			}
		}
		if isItemID(parts[i]) {
			parts[i] = "{id}"
		}
	}
	return method + " " + strings.Join(parts, "/")
}

// isItemID is whether segment is a number or a commit's hash, 40 or 64 hexadecimal digits.
func isItemID(segment string) bool {
	if segment == "" {
		return false
	}
	digits, hex := true, len(segment) == 40 || len(segment) == 64
	for _, r := range segment {
		digits = digits && r >= '0' && r <= '9'
		hex = hex && (r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F')
	}
	return digits || hex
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
// routes Route cannot fold, and its clearing costs at most one more refused call per route.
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
// X-RateLimit-Resource and its X-RateLimit-Reset. Only an answer to one of installation's
// registered tokens that the Counter counted, naming a resource, a reset, and a used count above 0
// or no requests remaining (a refusal that names no used count among them), names one: an idle
// answer, a 304 and GET /rate_limit leave the route's window as it was, and ok is false for a route
// no such answer has named since the Counter was made or since its memory was last cleared
// (routeMemory). GitHub names the window an endpoint charges only in its answer, so this is all a
// caller can know before its next call of which window that call lands on.
func (c *Counter) LastWindow(installation, route string) (resource string, reset time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	named, ok := c.routes[routeKey{installation: installation, route: route}]
	return named.resource, named.reset, ok
}
