// packages/envoy/internal/cipher/proxyrules/target.go
// The target rule (R12): a grant with a target (Grant.Target) carries a call only when the
// resource its target's kind reads from the call's path is the target's own, and the call is on a
// route of that kind whose path fixes every resource it affects (confinedRoutes). It is part of
// Admit, so of the Lean model's check: each function here has a definition of the same name in
// lean/Airlock/Model.lean, and the refusals are compared with it byte for byte.
package proxyrules

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/fold"
)

// The kinds of a target (Target.Kind), record.TargetKinds' four words, spelled here again because
// this package imports nothing of the broker's and the Lean model holds the same words.
const (
	TargetGitHubRepository   = "github-repository"
	TargetAzureResourceGroup = "azure-resource-group"
	TargetGoogleProject      = "google-project"
	TargetTailscaleDevice    = "tailscale-device"
)

// TargetKinds is every kind a target is of, in R12's order.
var TargetKinds = []string{TargetGitHubRepository, TargetAzureResourceGroup, TargetGoogleProject, TargetTailscaleDevice}

// Target is what a grant's calls are held to: the kind of its request's target and each resource
// of that kind the target names, in the form targetResources reads one from a path - a GitHub
// repository as owner/name (each repository of a target of several), an Azure resource group as
// its subscription id, "/" and its name, a Google project id, a Tailscale device id. A target with
// no resource, which GitHub's account form is, carries no call; a kind that is none of the four
// names no resource in any path, so it carries none either.
type Target struct {
	Kind string `json:"kind"`
	// Resources is never nil on the wire: the model reads a list, and JSON null is none.
	Resources []string `json:"resources"`
}

// The words each refusal of the target rule opens with, which the proxy port answers with a code
// of its own (TARGET_NO_RESOURCE for the first, TARGET_MISMATCH for the next two,
// ROUTE_NOT_CONFINED for the last). Each goes on to name what it read: the target's kind; the
// resources the path names; the resource the path names; the method and that resource. So the
// refusal line the proxy writes, which names the grant, names the resource as well.
const (
	ReasonNoResource    = "the path names no resource of the target's kind "
	ReasonTwoResources  = "the path names more than one resource of the target's kind: "
	ReasonOtherResource = "the path names a resource that is not the target's: "
	ReasonNotConfined   = "no confined route of the target's kind holds "
)

// targetFolds reports whether kind compares its resources without regard to case: a GitHub
// repository and an Azure resource group, as GitHub and Azure compare them. The path is then read
// after fold.ASCII, so a route's words and the resources are compared folded too, and a call in
// another case reaches no route a fold would let it slip past (POST .../FORKS is a fork). A Google
// project id and a Tailscale device id are compared as written: Google holds a project id to
// lowercase, and Tailscale compares a device id as it is written.
func targetFolds(kind string) bool {
	return kind == TargetGitHubRepository || kind == TargetAzureResourceGroup
}

// targetResources is every resource of kind the path's segments name, the path split on "/" as
// hasDotSegment splits it and folded where kind folds (targetFolds):
//
//   - github-repository: the repository of /repos/{owner}/{repo}, of the API, and of git's smart
//     HTTP /{owner}/{repo}.git, as owner/repo. Each is read at the start of the path alone, since
//     GitHub routes by that prefix and no route under it selects another repository by its path,
//     while a file's path or a ref under it may hold any word;
//   - azure-resource-group: each resourcegroups segment with one after it, as the subscription
//     two segments before it where the segment between follows a subscriptions segment, "/" and
//     the group: so /subscriptions/{s}/resourceGroups/{rg} names s/rg, and a second group further
//     on is a second resource, read where a resource id nests another;
//   - google-project: each projects segment's next segment;
//   - tailscale-device: each device segment's next segment.
//
// It answers nil for every other kind.
func targetResources(kind string, segs []string) []string {
	switch kind {
	case TargetGitHubRepository:
		return gitHubRepositories(segs)
	case TargetAzureResourceGroup:
		return azureGroups(segs)
	case TargetGoogleProject:
		return markedResources("projects", segs)
	case TargetTailscaleDevice:
		return markedResources("device", segs)
	}
	return nil
}

// gitHubRepositories is targetResources for github-repository.
func gitHubRepositories(segs []string) []string {
	switch {
	case len(segs) >= 4 && segs[0] == "" && segs[1] == "repos":
		return []string{segs[2] + "/" + segs[3]}
	case len(segs) >= 3 && segs[0] == "" && gitSuffixed(segs[2]):
		return []string{segs[1] + "/" + strings.TrimSuffix(segs[2], ".git")}
	}
	return nil
}

// gitSuffixed reports whether a segment is a repository's name and ".git", as git's smart HTTP
// names a repository.
func gitSuffixed(seg string) bool {
	return strings.HasSuffix(seg, ".git") && len(seg) > len(".git")
}

// azureGroups is targetResources for azure-resource-group.
func azureGroups(segs []string) []string {
	var named []string
	for i, seg := range segs {
		if seg != "resourcegroups" || i+1 >= len(segs) {
			continue
		}
		subscription := ""
		if i >= 2 && segs[i-2] == "subscriptions" {
			subscription = segs[i-1]
		}
		named = append(named, subscription+"/"+segs[i+1])
	}
	return named
}

// markedResources is the segment after each segment that is marker.
func markedResources(marker string, segs []string) []string {
	var named []string
	for i, seg := range segs {
		if seg == marker && i+1 < len(segs) {
			named = append(named, segs[i+1])
		}
	}
	return named
}

// route is one route of a target kind's confinedRoutes or unconfinedRoutes: the one host it is on,
// the methods it takes, and its path, one word for each segment after the leading "/". A word that
// opens with "{}" stands for a segment of the resource, any segment that ends with the rest of the
// word and is longer than it ("{}" any segment that is not empty, "{}.git" a repository's name
// and ".git"); every other word is a segment it equals. A route that is Under holds every path
// below its own too. A route that is NoResource is one whose path names no resource of its kind,
// since a call on it reaches none: its "{}" words stand for segments that are no resource (the
// tenant of a token endpoint), and a call on it is carried only where its path names no resource
// of the kind at all.
type route struct {
	Host       string
	Methods    []string
	Path       []string
	Under      bool
	NoResource bool
}

// The methods of the routes below: every method a call under a repository is made with, git's
// three, and the reads.
var (
	everyMethod = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}
	gitMethods  = []string{"GET", "HEAD", "POST"}
	readMethods = []string{"GET", "HEAD"}
)

// confinedRoutes is, for each target kind, the closed list of routes whose path fixes every
// resource a call on it affects: a call under a grant with a target is carried only on one of
// them (and on none of its kind's unconfinedRoutes). Each is the plan's "The confined routes":
//
//   - github-repository: any call under /repos/{owner}/{repo} on the API host, and git's smart
//     HTTP under /{owner}/{repo}.git on github.com;
//   - azure-resource-group: GET and HEAD on /subscriptions/{s}/resourceGroups/{rg} and under it on
//     management.azure.com; and the kind's own token exchange, POST /{tenant}/oauth2/v2.0/token
//     and /{tenant}/oauth2/token at Microsoft's token authority, login.microsoftonline.com, a
//     route that names no resource (NoResource), since the exchange reaches none: the proxy makes
//     it itself with the real federated token, held to the tenant and the application the name's
//     own document names (proxy's azureBound), and answers the command a placeholder of the
//     access token, so every Resource Manager call the command then makes is held to the group;
//   - google-project: GET and HEAD under a project of Compute Engine and of BigQuery, and on the
//     project itself in Resource Manager;
//   - tailscale-device: GET on a device and on its routes, and DELETE on a device.
//
// The routes of the three kinds beyond GitHub's are reads, and a device's own DELETE, which
// affects that device alone: a PUT, PATCH, POST or DELETE under a group or a project can name
// another group's or another project's resources in its body (a NIC on another group's subnet, a
// Compute insert's network or image in another project, BigQuery's jobs.insert and the
// destinationTable it writes), which no semantic check reads, so its path does not fix every
// resource it affects.
//
// What no route holds is refused: GraphQL, batch routes, every other host of the kind, routes that
// name no resource (GitHub's /repositories/{id}, /user, /orgs, /search, /gists, /app and
// /installation; a subscription's or a tailnet's own routes), and a route that names the resource
// in its query or its body. A route a consumer needs beyond these comes with a semantic check of
// its own, in a change of its own.
var confinedRoutes = map[string][]route{
	TargetGitHubRepository: {
		{Host: "api.github.com", Methods: everyMethod, Path: []string{"repos", "{}", "{}"}, Under: true},
		{Host: "github.com", Methods: gitMethods, Path: []string{"{}", "{}.git"}, Under: true},
	},
	TargetAzureResourceGroup: {
		{Host: "management.azure.com", Methods: readMethods, Path: []string{"subscriptions", "{}", "resourcegroups", "{}"}, Under: true},
		{Host: "login.microsoftonline.com", Methods: []string{"POST"}, Path: []string{"{}", "oauth2", "v2.0", "token"}, NoResource: true},
		{Host: "login.microsoftonline.com", Methods: []string{"POST"}, Path: []string{"{}", "oauth2", "token"}, NoResource: true},
	},
	TargetGoogleProject: {
		{Host: "compute.googleapis.com", Methods: readMethods, Path: []string{"compute", "v1", "projects", "{}"}, Under: true},
		{Host: "cloudresourcemanager.googleapis.com", Methods: readMethods, Path: []string{"v1", "projects", "{}"}},
		{Host: "bigquery.googleapis.com", Methods: readMethods, Path: []string{"bigquery", "v2", "projects", "{}"}, Under: true},
	},
	TargetTailscaleDevice: {
		{Host: "api.tailscale.com", Methods: []string{"GET", "DELETE"}, Path: []string{"api", "v2", "device", "{}"}},
		{Host: "api.tailscale.com", Methods: []string{"GET"}, Path: []string{"api", "v2", "device", "{}", "routes"}},
	},
}

// unconfinedRoutes is, for each target kind, the routes under one of its confinedRoutes that the
// rule refuses although their path names the resource: each a call whose effect the path does not
// fix. GitHub's fork (a repository in another account), transfer, generate (a repository made from
// a template, in another account) and the two dispatches (runs of workflows that the path does not
// name); Azure's deployments, whose template names any group, and the two moves, whose body names
// the group the resources go to. Each holds the paths under it too, so a trailing slash is no way
// past it.
var unconfinedRoutes = map[string][]route{
	TargetGitHubRepository: {
		{Host: "api.github.com", Methods: []string{"POST"}, Path: []string{"repos", "{}", "{}", "forks"}, Under: true},
		{Host: "api.github.com", Methods: []string{"POST"}, Path: []string{"repos", "{}", "{}", "transfer"}, Under: true},
		{Host: "api.github.com", Methods: []string{"POST"}, Path: []string{"repos", "{}", "{}", "generate"}, Under: true},
		{Host: "api.github.com", Methods: []string{"POST"}, Path: []string{"repos", "{}", "{}", "dispatches"}, Under: true},
		{Host: "api.github.com", Methods: []string{"POST"}, Path: []string{"repos", "{}", "{}", "actions", "workflows", "{}", "dispatches"}, Under: true},
	},
	TargetAzureResourceGroup: {
		{Host: "management.azure.com", Methods: everyMethod, Path: []string{"subscriptions", "{}", "resourcegroups", "{}", "providers", "microsoft.resources", "deployments"}, Under: true},
		{Host: "management.azure.com", Methods: everyMethod, Path: []string{"subscriptions", "{}", "resourcegroups", "{}", "moveresources"}, Under: true},
		{Host: "management.azure.com", Methods: everyMethod, Path: []string{"subscriptions", "{}", "resourcegroups", "{}", "validatemoveresources"}, Under: true},
	},
}

// segmentOK reports whether one segment of a path is one a route's word holds (route).
func segmentOK(word, seg string) bool {
	if suffix, ok := strings.CutPrefix(word, "{}"); ok {
		return strings.HasSuffix(seg, suffix) && len(seg) > len(suffix)
	}
	return seg == word
}

// routeOK reports whether a call of method to host whose path's segments are segs is on rt: the
// route's host, one of its methods, and a path that opens with "/" and whose segments its words
// hold, one for one, with any more below them only where rt is Under.
func routeOK(rt route, method, host string, segs []string) bool {
	if len(segs) == 0 || segs[0] != "" || rt.Host != host || !slices.Contains(rt.Methods, method) {
		return false
	}
	rest := segs[1:]
	if len(rest) < len(rt.Path) || (!rt.Under && len(rest) != len(rt.Path)) {
		return false
	}
	for i, word := range rt.Path {
		if !segmentOK(word, rest[i]) {
			return false
		}
	}
	return true
}

// confined reports whether a call is on one of kind's confinedRoutes whose NoResource is
// noResource, and on none of its unconfinedRoutes: a call whose path names one resource is held to
// the routes that fix it, and one whose path names none to the routes that reach none.
func confined(kind, method, host string, segs []string, noResource bool) bool {
	on := func(rt route) bool { return routeOK(rt, method, host, segs) }
	return slices.ContainsFunc(confinedRoutes[kind], func(rt route) bool { return rt.NoResource == noResource && on(rt) }) &&
		!slices.ContainsFunc(unconfinedRoutes[kind], on)
}

// targetRefusal is the target rule's answer on r under target t: "" for a call whose path names
// exactly one resource of t's kind, one of t's, on a route of its kind that confines it, and for a
// call whose path names none on a route of its kind that reaches none (route.NoResource); else the
// refusal, which opens with one of the Reason words and names what the path named. The path is read
// as the command's decoded path (Request.Path), folded where the kind folds; the resources of t are
// folded alike.
func targetRefusal(t Target, r *Request) string {
	folds := targetFolds(t.Kind)
	path := r.Path
	if folds {
		path = fold.ASCII(path)
	}
	segs := strings.Split(path, "/")
	named := targetResources(t.Kind, segs)
	switch {
	case len(named) == 0 && confined(t.Kind, r.Method, r.ConnectHost, segs, true):
		return ""
	case len(named) == 0:
		return ReasonNoResource + t.Kind
	case len(named) > 1:
		return ReasonTwoResources + strings.Join(named, ", ")
	case !slices.ContainsFunc(t.Resources, func(resource string) bool {
		if folds {
			resource = fold.ASCII(resource)
		}
		return resource == named[0]
	}):
		return ReasonOtherResource + named[0]
	case !confined(t.Kind, r.Method, r.ConnectHost, segs, false):
		return ReasonNotConfined + r.Method + " on " + named[0]
	}
	return ""
}

// targetWhy is the target rule's refusal of r under g: "" for a grant with no target.
func targetWhy(g Grant, r *Request) string {
	if g.Target == nil {
		return ""
	}
	return targetRefusal(*g.Target, r)
}
