package proxyrules

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The resources the rows below are about, one target and one other resource of each kind, in the
// form a target names them (Target.Resources): a GitHub repository as owner/name, an Azure
// resource group as its subscription and its name, a Google project id and a Tailscale device id;
// and the tenant an Azure token exchange is made in, which is no resource.
const (
	ghTarget    = "o/a"
	ghOther     = "o/b"
	azSub       = "00000000-0000-4000-8000-000000000001"
	azTarget    = azSub + "/rg-a"
	azOther     = azSub + "/rg-b"
	azTenant    = "00000000-0000-4000-8000-0000000000aa"
	gcTarget    = "p-a"
	gcOther     = "p-b"
	tsTarget    = "d-a"
	tsOther     = "d-b"
	targetValue = "the-real-value"
)

// targetRules binds one name to a kind of each target kind's hosts, with no allow list of the
// kind's or of the profile's, so what the rows read is the target rule alone: with no list, every
// method and path of the kind's hosts is allowed already.
func targetRules() Rules {
	return Rules{
		Kinds: []Kind{
			{Name: "github", Hosts: []string{"api.github.com", "github.com", "uploads.github.com"}},
			{Name: "azure", Hosts: []string{"management.azure.com", "login.microsoftonline.com"}},
			{Name: "google", Hosts: []string{"compute.googleapis.com", "cloudresourcemanager.googleapis.com", "bigquery.googleapis.com", "storage.googleapis.com"}},
			{Name: "tailscale", Hosts: []string{"api.tailscale.com"}},
		},
		Names: []Binding{{Name: "GH", Kind: "github"}, {Name: "AZ", Kind: "azure"}, {Name: "GC", Kind: "google"}, {Name: "TS", Kind: "tailscale"}},
	}
}

// targetSecret is the name targetRules binds behind the kind of each target kind's hosts.
var targetSecret = map[string]string{
	TargetGitHubRepository: "GH", TargetAzureResourceGroup: "AZ", TargetGoogleProject: "GC", TargetTailscaleDevice: "TS",
}

// targetGrant is a grant of the name behind kind's hosts held to target, a target of that kind.
func targetGrant(kind string, resources ...string) Grant {
	return Grant{Secret: targetSecret[kind], Placeholder: "PH", Target: &Target{Kind: kind, Resources: resources}}
}

// targetRequest is a call of method on host and path carrying the grant's placeholder, with the
// path sent as it is decoded.
func targetRequest(method, host, path string) *Request {
	return &Request{ConnectHost: host, ConnectPort: 443, SNI: host, HostHeader: host, Method: method, Path: path, RawPath: path,
		Headers: [][2]string{{"Authorization", "Bearer PH"}}}
}

// targetReason is the decision's answer on a call of method on host and path under g.
func targetReason(g Grant, method, host, path string) string {
	_, why := Decide(targetRules(), g, targetValue, targetRequest(method, host, path))
	return why
}

// TestAJudgedGrantAdmitsOnlyItsTargetsResource: under a grant with a target, Admit reads the
// resource the target's kind reads from the path - the repository of /repos/{owner}/{repo}/ and of
// git's /{owner}/{repo}.git/, and the group of /subscriptions/{s}/resourceGroups/{rg}/, each
// without regard to case; the project of the projects/{p} segment; the device of
// /api/v2/device/{id} - and carries a call whose path names the target's resource, and refuses one
// that names none, two or another, naming the resource it read. The rows "o/b" hold the rule to
// the repository and not its account: a target of o/a does not reach o/b.
func TestAJudgedGrantAdmitsOnlyItsTargetsResource(t *testing.T) {
	const (
		get, post = http.MethodGet, http.MethodPost
		api, git  = "api.github.com", "github.com"
		arm       = "management.azure.com"
		compute   = "compute.googleapis.com"
		tailscale = "api.tailscale.com"
	)
	for _, row := range []struct {
		name   string
		grant  Grant
		method string
		host   string
		path   string
		want   string
	}{
		{"github: the target", targetGrant(TargetGitHubRepository, ghTarget), post, api, "/repos/o/a/statuses/5fd1c0a5", ""},
		{"github: the target without regard to case", targetGrant(TargetGitHubRepository, ghTarget), post, api, "/repos/O/A/issues/1/comments", ""},
		{"github: a target's repository named in another case", targetGrant(TargetGitHubRepository, "o/Widgets"), get, api, "/repos/o/widgets", ""},
		{"github: the target over git", targetGrant(TargetGitHubRepository, ghTarget), post, git, "/o/a.git/git-receive-pack", ""},
		{"github: each repository of a target of two", targetGrant(TargetGitHubRepository, ghTarget, "o/c"), get, api, "/repos/o/c/pulls", ""},
		{"github: o/b", targetGrant(TargetGitHubRepository, ghTarget), post, api, "/repos/o/b/statuses/5fd1c0a5", ReasonOtherResource + ghOther},
		{"github: o/b over git", targetGrant(TargetGitHubRepository, ghTarget), post, git, "/o/b.git/git-receive-pack", ReasonOtherResource + ghOther},
		{"github: another account's repository of the name", targetGrant(TargetGitHubRepository, ghTarget), get, api, "/repos/z/a", ReasonOtherResource + "z/a"},
		{"github: none", targetGrant(TargetGitHubRepository, ghTarget), get, api, "/user/repos", ReasonNoResource + TargetGitHubRepository},
		{"github: the account alone", targetGrant(TargetGitHubRepository, ghTarget), get, api, "/repos/o", ReasonNoResource + TargetGitHubRepository},
		{"github: the account form, which names no repository", targetGrant(TargetGitHubRepository), get, api, "/repos/o/a", ReasonOtherResource + ghTarget},

		{"azure: the target", targetGrant(TargetAzureResourceGroup, azTarget), get, arm, "/subscriptions/" + azSub + "/resourceGroups/rg-a", ""},
		{"azure: the target without regard to case", targetGrant(TargetAzureResourceGroup, azTarget), get, arm, "/SUBSCRIPTIONS/" + azSub + "/resourcegroups/RG-A/providers/Microsoft.Compute/virtualMachines/vm", ""},
		{"azure: another", targetGrant(TargetAzureResourceGroup, azTarget), get, arm, "/subscriptions/" + azSub + "/resourceGroups/rg-b", ReasonOtherResource + azOther},
		{"azure: another subscription's group of the name", targetGrant(TargetAzureResourceGroup, azTarget), get, arm, "/subscriptions/s-z/resourceGroups/rg-a", ReasonOtherResource + "s-z/rg-a"},
		{"azure: none", targetGrant(TargetAzureResourceGroup, azTarget), get, arm, "/subscriptions/" + azSub + "/resourcegroups", ReasonNoResource + TargetAzureResourceGroup},
		{"azure: two", targetGrant(TargetAzureResourceGroup, azTarget), get, arm, "/subscriptions/" + azSub + "/resourceGroups/rg-a/providers/x/resourceGroups/rg-b", ReasonTwoResources + azTarget + ", /rg-b"},

		{"google: the target", targetGrant(TargetGoogleProject, gcTarget), get, compute, "/compute/v1/projects/p-a/zones", ""},
		{"google: another", targetGrant(TargetGoogleProject, gcTarget), get, compute, "/compute/v1/projects/p-b/zones", ReasonOtherResource + gcOther},
		{"google: a project id is compared as written", targetGrant(TargetGoogleProject, gcTarget), get, compute, "/compute/v1/projects/P-A/zones", ReasonOtherResource + "P-A"},
		{"google: none", targetGrant(TargetGoogleProject, gcTarget), get, compute, "/compute/v1/zones", ReasonNoResource + TargetGoogleProject},
		{"google: two", targetGrant(TargetGoogleProject, gcTarget), get, compute, "/compute/v1/projects/p-a/global/projects/p-b", ReasonTwoResources + "p-a, p-b"},

		{"tailscale: the target", targetGrant(TargetTailscaleDevice, tsTarget), get, tailscale, "/api/v2/device/d-a", ""},
		{"tailscale: another", targetGrant(TargetTailscaleDevice, tsTarget), get, tailscale, "/api/v2/device/d-b", ReasonOtherResource + tsOther},
		{"tailscale: a device id is compared as written", targetGrant(TargetTailscaleDevice, tsTarget), get, tailscale, "/api/v2/device/D-A", ReasonOtherResource + "D-A"},
		{"tailscale: none", targetGrant(TargetTailscaleDevice, tsTarget), get, tailscale, "/api/v2/tailnet/-/devices", ReasonNoResource + TargetTailscaleDevice},

		{"a kind no target is of", Grant{Secret: "GH", Placeholder: "PH", Target: &Target{Kind: "other", Resources: []string{ghTarget}}}, get, api, "/repos/o/a", ReasonNoResource + "other"},
		{"no target: another repository", Grant{Secret: "GH", Placeholder: "PH"}, get, api, "/repos/o/b", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := targetReason(row.grant, row.method, row.host, row.path); got != row.want {
				t.Errorf("%s %s%s under %+v = %q; want %q", row.method, row.host, row.path, row.grant.Target, got, row.want)
			}
		})
	}
}

// routePath is the path of rt that names resource, a resource of its kind in a target's form: each
// word of rt's path, with each word that opens with "{}" filled with the next "/"-separated part
// of the resource and the rest of the word after it, and one segment more for a route that holds
// the paths under it. It answers false when the parts and the words that take them do not meet,
// which is a route whose path does not fix every part of its kind's resource.
func routePath(rt route, resource string) (string, bool) {
	parts := strings.Split(resource, "/")
	var b strings.Builder
	for _, word := range rt.Path {
		b.WriteString("/")
		if rest, ok := strings.CutPrefix(word, "{}"); ok {
			if len(parts) == 0 {
				return "", false
			}
			b.WriteString(parts[0] + rest)
			parts = parts[1:]
			continue
		}
		b.WriteString(word)
	}
	if rt.Under {
		b.WriteString("/x")
	}
	return b.String(), len(parts) == 0
}

// noResourcePath is the path of rt, a route whose path names no resource (route.NoResource): each
// word of rt's path, with each word that opens with "{}" filled with a tenant's id and the rest of
// the word after it, and one segment more for a route that holds the paths under it.
func noResourcePath(rt route) string {
	var b strings.Builder
	for _, word := range rt.Path {
		b.WriteString("/")
		if rest, ok := strings.CutPrefix(word, "{}"); ok {
			word = azTenant + rest
		}
		b.WriteString(word)
	}
	if rt.Under {
		b.WriteString("/x")
	}
	return b.String()
}

// TestEachConfinedRouteFixesItsResource walks confinedRoutes: each route of each kind names, in
// its own path, every part of the kind's resource, so the path fixes the resource a call on it
// affects; a call of each of its methods on its host whose path names the target's resource is
// carried, and the same call naming another resource of the kind is refused as one that names
// another. A route that names no resource (route.NoResource), the azure-resource-group kind's
// token exchange at Microsoft's token authority, fixes every resource it affects, which is none:
// its path names no resource of the kind, and a call of each of its methods on it is carried under
// the target. Every kind a target is of has routes, and no route is one of its kind's
// unconfinedRoutes.
func TestEachConfinedRouteFixesItsResource(t *testing.T) {
	other := map[string][2]string{
		TargetGitHubRepository:   {ghTarget, ghOther},
		TargetAzureResourceGroup: {azTarget, azOther},
		TargetGoogleProject:      {gcTarget, gcOther},
		TargetTailscaleDevice:    {tsTarget, tsOther},
	}
	unconfined := func(kind, method, host, path string) bool {
		segs := strings.Split(path, "/")
		return slices.ContainsFunc(unconfinedRoutes[kind], func(u route) bool { return routeOK(u, method, host, segs) })
	}
	for _, kind := range TargetKinds {
		routes := confinedRoutes[kind]
		if len(routes) == 0 {
			t.Errorf("confinedRoutes holds no route of %s", kind)
		}
		pair := other[kind]
		for _, rt := range routes {
			if len(rt.Methods) == 0 {
				t.Errorf("%s route %s %v takes no method", kind, rt.Host, rt.Path)
			}
			if rt.NoResource {
				on := noResourcePath(rt)
				if named := targetResources(kind, strings.Split(on, "/")); len(named) != 0 {
					t.Errorf("%s route %s %v reaches no resource, and its path %s names %v", kind, rt.Host, rt.Path, on, named)
				}
				for _, method := range rt.Methods {
					if why := targetReason(targetGrant(kind, pair[0]), method, rt.Host, on); why != "" {
						t.Errorf("%s %s%s on its confined route that reaches no resource = %q; want it carried", method, rt.Host, on, why)
					}
					if unconfined(kind, method, rt.Host, on) {
						t.Errorf("%s %s%s is both a confined route and one under it the rule refuses", method, rt.Host, on)
					}
				}
				continue
			}
			on, fixed := routePath(rt, pair[0])
			if !fixed {
				t.Errorf("%s route %s %v does not name every part of the resource %s", kind, rt.Host, rt.Path, pair[0])
				continue
			}
			off, _ := routePath(rt, pair[1])
			for _, method := range rt.Methods {
				g := targetGrant(kind, pair[0])
				if why := targetReason(g, method, rt.Host, on); why != "" {
					t.Errorf("%s %s%s on its confined route = %q; want it carried", method, rt.Host, on, why)
				}
				if why, want := targetReason(g, method, rt.Host, off), ReasonOtherResource+pair[1]; why != want {
					t.Errorf("%s %s%s, another resource on that route, = %q; want %q", method, rt.Host, off, why, want)
				}
				if unconfined(kind, method, rt.Host, on) {
					t.Errorf("%s %s%s is both a confined route and one under it the rule refuses", method, rt.Host, on)
				}
			}
		}
	}
	for kind := range confinedRoutes {
		if !slices.Contains(TargetKinds, kind) {
			t.Errorf("confinedRoutes holds routes of %q, which is no target kind", kind)
		}
	}
	// The azure-resource-group kind's own token exchange, at both of Microsoft's token paths, is one
	// of its routes that reach no resource, so a judged grant of the kind gets its access token.
	for _, path := range []string{"/" + azTenant + "/oauth2/v2.0/token", "/" + azTenant + "/oauth2/token"} {
		if why := targetReason(targetGrant(TargetAzureResourceGroup, azTarget), http.MethodPost, "login.microsoftonline.com", path); why != "" {
			t.Errorf("the token exchange POST login.microsoftonline.com%s under a target of %s = %q; want it carried", path, TargetAzureResourceGroup, why)
		}
	}
}

// TestAnUnconfinedOperationIsRefused: under a grant with a target, a call no route of its kind's
// confinedRoutes holds is refused, whatever resource its body or its query names, since no
// semantic check reads either: GraphQL, a batch route, BigQuery's jobs.insert, whose body names its
// destinationTable, a route whose query selects the resource, GitHub's repositories by id, and the
// writes under a repository whose effect its path does not fix (forks, transfer, generate and the
// dispatches), with Azure's, Google's and Tailscale's own. The confined routes of the three kinds
// beyond GitHub's are reads (and a device's own DELETE), so a write under an Azure group, under a
// Google project and on a Tailscale device is refused; and the Azure token exchange is carried at
// its token authority alone, by POST on the token endpoint's own path. A call that names no
// resource is refused as such; one that names the target's on a route the list does not hold, as
// not confined.
func TestAnUnconfinedOperationIsRefused(t *testing.T) {
	const (
		get, post, put = http.MethodGet, http.MethodPost, http.MethodPut
		api            = "api.github.com"
		arm            = "management.azure.com"
		login          = "login.microsoftonline.com"
		token          = "/" + azTenant + "/oauth2/v2.0/token"
		rg             = "/subscriptions/" + azSub + "/resourceGroups/rg-a"
		bq             = "bigquery.googleapis.com"
		tailscale      = "api.tailscale.com"
	)
	gh := targetGrant(TargetGitHubRepository, ghTarget)
	az := targetGrant(TargetAzureResourceGroup, azTarget)
	gc := targetGrant(TargetGoogleProject, gcTarget)
	ts := targetGrant(TargetTailscaleDevice, tsTarget)
	for _, row := range []struct {
		name               string
		grant              Grant
		method, host, path string
		want               string
	}{
		{"POST /graphql", gh, post, api, "/graphql", ReasonNoResource + TargetGitHubRepository},
		{"a batch route", az, post, arm, "/batch", ReasonNoResource + TargetAzureResourceGroup},
		{"BigQuery jobs.insert", gc, post, bq, "/bigquery/v2/projects/p-a/jobs", ReasonNotConfined + post + " on " + gcTarget},
		{"a query-selected route", az, get, arm, "/subscriptions/" + azSub + "/resources", ReasonNoResource + TargetAzureResourceGroup},
		{"a search the query names the repository of", gh, get, api, "/search/issues", ReasonNoResource + TargetGitHubRepository},
		{"/repositories/{id}/...", gh, get, api, "/repositories/1296269/issues", ReasonNoResource + TargetGitHubRepository},
		{"forks", gh, post, api, "/repos/o/a/forks", ReasonNotConfined + post + " on " + ghTarget},
		{"forks with a trailing slash", gh, post, api, "/repos/o/a/forks/", ReasonNotConfined + post + " on " + ghTarget},
		{"forks in another case", gh, post, api, "/repos/o/a/FORKS", ReasonNotConfined + post + " on " + ghTarget},
		{"transfer", gh, post, api, "/repos/o/a/transfer", ReasonNotConfined + post + " on " + ghTarget},
		{"generate", gh, post, api, "/repos/o/a/generate", ReasonNotConfined + post + " on " + ghTarget},
		{"dispatches", gh, post, api, "/repos/o/a/dispatches", ReasonNotConfined + post + " on " + ghTarget},
		{"a workflow's dispatches", gh, post, api, "/repos/o/a/actions/workflows/7/dispatches", ReasonNotConfined + post + " on " + ghTarget},
		{"a method no route takes", gh, "PROPFIND", api, "/repos/o/a", ReasonNotConfined + "PROPFIND on " + ghTarget},
		{"an upload host's route under the repository", gh, post, "uploads.github.com", "/repos/o/a/releases/1/assets", ReasonNotConfined + post + " on " + ghTarget},
		{"azure: a write under the group", az, put, arm, rg + "/providers/Microsoft.Network/networkInterfaces/nic", ReasonNotConfined + put + " on " + azTarget},
		{"azure: a GET of the token endpoint", az, get, login, token, ReasonNoResource + TargetAzureResourceGroup},
		{"azure: a path under the token endpoint", az, post, login, token + "/x", ReasonNoResource + TargetAzureResourceGroup},
		{"azure: a token exchange at the Resource Manager", az, post, arm, token, ReasonNoResource + TargetAzureResourceGroup},
		{"azure: a deployment", az, get, arm, rg + "/providers/Microsoft.Resources/deployments/d", ReasonNotConfined + get + " on " + azTarget},
		{"azure: moveResources", az, get, arm, rg + "/moveResources", ReasonNotConfined + get + " on " + azTarget},
		{"azure: validateMoveResources", az, get, arm, rg + "/validateMoveResources", ReasonNotConfined + get + " on " + azTarget},
		{"google: projects/-", gc, get, "compute.googleapis.com", "/compute/v1/projects/-/zones", ReasonOtherResource + "-"},
		{"google: a project number", gc, get, "cloudresourcemanager.googleapis.com", "/v1/projects/415104041262", ReasonOtherResource + "415104041262"},
		{"google: another Google host", gc, get, "storage.googleapis.com", "/storage/v1/b?project=p-a", ReasonNoResource + TargetGoogleProject},
		{"google: another Google host that names the project", gc, get, "storage.googleapis.com", "/v1/projects/p-a/buckets", ReasonNotConfined + get + " on " + gcTarget},
		{"google: a write under the project", gc, post, "compute.googleapis.com", "/compute/v1/projects/p-a/zones/z/instances", ReasonNotConfined + post + " on " + gcTarget},
		{"tailscale: a write on the device", ts, post, tailscale, "/api/v2/device/d-a", ReasonNotConfined + post + " on " + tsTarget},
		{"tailscale: tags", ts, post, tailscale, "/api/v2/device/d-a/tags", ReasonNotConfined + post + " on " + tsTarget},
		{"tailscale: authorized", ts, post, tailscale, "/api/v2/device/d-a/authorized", ReasonNotConfined + post + " on " + tsTarget},
		{"tailscale: POST routes", ts, post, tailscale, "/api/v2/device/d-a/routes", ReasonNotConfined + post + " on " + tsTarget},
		{"tailscale: key", ts, post, tailscale, "/api/v2/device/d-a/key", ReasonNotConfined + post + " on " + tsTarget},
		{"tailscale: the tailnet", ts, get, tailscale, "/api/v2/tailnet/-/keys", ReasonNoResource + TargetTailscaleDevice},
	} {
		t.Run(row.name, func(t *testing.T) {
			path, query, _ := strings.Cut(row.path, "?")
			r := targetRequest(row.method, row.host, path)
			r.Query = query
			if _, why := Decide(targetRules(), row.grant, targetValue, r); why != row.want {
				t.Errorf("%s %s%s = %q; want %q", row.method, row.host, row.path, why, row.want)
			}
			if _, why := Decide(targetRules(), Grant{Secret: row.grant.Secret, Placeholder: "PH"}, targetValue, r); why != "" {
				t.Errorf("%s %s%s under a grant with no target = %q; want it carried, as the target is what refuses it", row.method, row.host, row.path, why)
			}
		})
	}
}

// TestAJudgedGrantTakesTheListedPathRules: a grant with a target is held to the path rules a kind or
// a profile with an allow list is held to (Admit's listed), so an empty segment, an encoded slash, a
// backslash, a parameter on a dot segment and a double encoding are refused under it, on a kind and
// a profile with no allow list; the same calls under a grant of the same name with no target are
// carried, since with no list every path is allowed already.
func TestAJudgedGrantTakesTheListedPathRules(t *testing.T) {
	for _, row := range []struct {
		name, path, rawPath, want string
	}{
		{"an empty segment", "/repos/o/a//contents", "/repos/o/a//contents", "path has an empty segment"},
		{"an encoded slash", "/repos/o/a/contents/x/y", "/repos/o/a/contents/x%2Fy", "path has an encoded slash"},
		{"a backslash", `/repos/o/a/contents/x\y`, "/repos/o/a/contents/x%5Cy", "path has a backslash"},
		{"a parameter on a dot segment", "/repos/o/a/..;/b/x", "/repos/o/a/..;/b/x", "path has a parameter on a dot segment"},
		{"a double encoding", "/repos/o/a/%2e%2e/b", "/repos/o/a/%252e%252e/b", "path has a double-encoded character"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := targetRequest(http.MethodGet, "api.github.com", row.path)
			r.RawPath = row.rawPath
			if _, why := Decide(targetRules(), targetGrant(TargetGitHubRepository, ghTarget), targetValue, r); why != row.want {
				t.Errorf("under a target = %q; want %q", why, row.want)
			}
			if _, why := Decide(targetRules(), Grant{Secret: "GH", Placeholder: "PH"}, targetValue, r); why != "" {
				t.Errorf("with no target = %q; want it carried", why)
			}
		})
	}
}
