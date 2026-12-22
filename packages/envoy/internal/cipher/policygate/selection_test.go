package policygate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ghreqtype"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

func TestEveryMaterializedEndpointResolvesToItsOwnRow(t *testing.T) {
	endpoints := ghreqtype.Endpoints()
	if len(endpoints) == 0 {
		t.Fatal("no GitHub endpoints")
	}
	for _, endpoint := range endpoints {
		path := materializeEndpoint(endpoint.Template, "acme", "widgets", "12345")
		got, ok := ghreqtype.Match(endpoint.Method, path)
		if !ok || got.Template != endpoint.Template || !slices.Equal(got.RequestType, endpoint.RequestType) {
			t.Errorf("%s %s materialized as %s: matched %q with %v", endpoint.Method, endpoint.Template, path, got.Template, got.RequestType)
		}
	}
}

func TestMaterializedEndpointRejectsAmbiguousIDSubstitution(t *testing.T) {
	const template = "/repos/{owner}/{repo}/issues/{issue_number}/reactions"
	bad := materializeEndpoint(template, "acme", "widgets", "comments")
	if bad != "/repos/acme/widgets/issues/comments/reactions" {
		t.Fatalf("malformed ID control did not reach the route: %s", bad)
	}
	if got, ok := ghreqtype.Match("GET", bad); ok && got.Template == template {
		t.Fatalf("ambiguous input resolved to %s", got.Template)
	}
}

const (
	selectionOwner    = "selector@example.com"
	selectionAppValue = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
)

var selectionRequester = policy.Requester{Holder: "workload", Operator: selectionOwner}

func selectionFixture(t *testing.T, apps ...string) Inputs {
	t.Helper()
	var stored []memory.Secret
	var entries []string
	values := make(map[string]string, len(apps))
	owners := make(map[string]string, len(apps))
	for _, app := range apps {
		source := policytest.TypeSecret(app, selectionOwner, policy.TierAgent, policy.TypeGitHubAppKMS, selectionAppValue)
		source.Tags[policy.TagGitHubOwners] = "acme other"
		stored = append(stored, source)
		entries = append(entries, `{"name":"`+app+`_READ","source":"`+app+`","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"},"value":"token"}}`)
		values[app] = source.Value
		owners[app] = selectionOwner
	}
	loader := policytest.Loader(memory.New(stored...))
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(entries...))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	applied := loader.ApplyProfiles(raw)
	for _, app := range apps {
		name := app + "_READ"
		decision, err := applied.Evaluate(name, selectionRequester)
		if err != nil || decision.Outcome != policy.Automatic {
			t.Fatalf("legacy fixture does not serve %s automatically: %+v (%v)", name, decision, err)
		}
	}
	return Inputs{
		Inputs: cedarconvert.Inputs{Set: applied, Profiles: loader.Profiles, Sources: raw.Secrets, Values: values, Owners: owners},
		Served: func(name string) bool { return values[name] != "" },
	}
}

func selectionReport(t *testing.T, in Inputs, mutate func(*policyrev.Rows), principals ...policy.Requester) Report {
	t.Helper()
	change, err := cedarconvert.Convert(in.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(&change.Put)
	}
	snap, err := cedarpolicy.NewSnapshot(1, change.Put)
	if err != nil {
		t.Fatal(err)
	}
	report := Report{Sources: map[string]Count{}}
	if err := compareSelection(t.Context(), in, snap, principals, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestSelectionListsBothAppsButDoesNotCountAMatch(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP", "SECOND_APP")
	report := selectionReport(t, in, nil, selectionRequester, policy.Requester{Holder: "outsider"}, policy.Requester{Holder: "restricted", Restricted: true})
	if len(report.Differences) != 0 || len(report.Multiple) == 0 {
		t.Fatalf("differences=%v, multiple=%d", report.Differences, len(report.Multiple))
	}
	for _, c := range report.Multiple {
		if c.Principal != "workload" || !slices.Equal(c.Apps, []string{"FIRST_APP", "SECOND_APP"}) || c.After != "several" {
			t.Fatalf("ambiguity row = %+v", c)
		}
	}
}

func TestSelectionCatchesARemovedCandidateFloor(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP", "HUMAN_APP")
	raw := in.Sources["HUMAN_APP"]
	raw.Tier = policy.TierHuman
	in.Sources[raw.Name] = raw
	served := in.Set.Secrets["HUMAN_APP_READ"]
	served.Tier = policy.TierHuman
	in.Set.Secrets[served.Name] = served
	report := selectionReport(t, in, func(rows *policyrev.Rows) {
		rows.Policies = slices.DeleteFunc(rows.Policies, func(p policyrev.PolicyRow) bool {
			return p.ID == "converted/HUMAN_APP/floor"
		})
	}, selectionRequester)
	if len(report.Differences) == 0 {
		t.Fatal("removed floor did not grant selection through the other App")
	}
	for _, d := range report.Differences {
		if d.Before != "forbid" || d.After != "FIRST_APP" {
			t.Fatalf("floor control: %+v", d)
		}
	}
	report = selectionReport(t, in, nil, selectionRequester)
	if len(report.Differences) != 0 {
		t.Fatalf("intact candidate floor: %+v", report.Differences)
	}
}

func TestSelectionEnumeratesRESTGraphQLAndRepositoryBoundaries(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	report := selectionReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil }, selectionRequester)
	var rest, query, mutation bool
	for _, d := range report.Differences {
		c := d.Case
		if c.Repository != "acme/widgets" || c.Profile != "FIRST_APP_READ" {
			t.Fatalf("missing policy unexpectedly affects %+v", c)
		}
		switch {
		case c.Request.Method == "GET" && c.Request.Path == "/repos/acme/widgets/pulls":
			rest = true
		case c.Request.GraphQL != nil && c.Request.GraphQL.Type == "query":
			query = true
		case c.Request.GraphQL != nil && c.Request.GraphQL.Type == "mutation":
			mutation = true
		}
	}
	if !rest || !query || !mutation {
		t.Fatalf("missing-policy control: REST=%t query=%t mutation=%t", rest, query, mutation)
	}

	report = selectionReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			p := &rows.Policies[i]
			if strings.Contains(p.ID, "/select/") {
				p.Text = strings.ReplaceAll(p.Text, `context.target.repository == GitHubRepository::"acme/widgets"`, `context.target.repository in GitHubAccount::"acme"`)
				p.Text = strings.ReplaceAll(p.Text, `"pull_requests:read"].containsAll`, `"pull_requests:read", "pull_requests:write"].containsAll`)
			}
		}
	}, selectionRequester)
	var otherRepository, write bool
	for _, d := range report.Differences {
		otherRepository = otherRepository || d.Case.Repository != "acme/widgets" && strings.HasPrefix(d.Case.Repository, "acme/")
		write = write || d.Case.Repository == "acme/widgets" && d.Case.Request.Method == "PATCH" && d.Case.Request.Path == "/repos/acme/widgets/pulls/12345"
	}
	if !otherRepository || !write {
		t.Fatalf("widening control: sibling repository=%t write=%t (%d differences)", otherRepository, write, len(report.Differences))
	}
}

func TestSelectionIgnoresTransportRepositoryCase(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = []string{"acme/Widgets"}

	narrowed := selectionReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil }, selectionRequester)
	if !slices.ContainsFunc(narrowed.Differences, func(d Difference) bool {
		return d.Case.Repository == "acme/widgets" && d.Case.Request.Method == "GET" &&
			d.Case.Request.Path == "/repos/acme/widgets/pulls" && d.Before == "FIRST_APP" && d.After == "none"
	}) {
		t.Errorf("removing the policy must report a lost pull request read: %+v", narrowed.Differences)
	}

	report := selectionReport(t, in, nil, selectionRequester)
	if len(report.Differences) != 0 {
		t.Fatalf("mixed-case repository produced %d differences, first: %+v", len(report.Differences), report.Differences[0])
	}
}

func TestSelectionProbesOutsideMixedCaseTransportRepositoryScope(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = []string{"acme/Outside-Probe"}

	report := selectionReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			p := &rows.Policies[i]
			if strings.Contains(p.ID, "/select/") {
				p.Text = strings.ReplaceAll(p.Text, `GitHubRepository::"acme/outside-probe"`, `GitHubRepository::"acme/outside-probe-1"`)
			}
		}
	}, selectionRequester)
	if !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Case.Repository == "acme/outside-probe-1" && d.Case.Variant == "outside-repository" &&
			d.Before == "none" && d.After == "FIRST_APP"
	}) {
		t.Fatalf("missing grant for the repository outside the profile: %+v", report.Differences)
	}
}

func TestSelectionEnumeratesAppOperationsAndNamedProfiles(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.APIAccounts = map[string][]string{"legion-daemond": {"google:daemon@example.com", "ns:daemon"}, "dispatch": {"ns:dispatch"}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"legion-daemond": {Source: "FIRST_APP", AppID: "321"}, "dispatch": {Source: "FIRST_APP", AppID: "321"}}
	in.Legacy.Repositories = map[string][]string{"google:daemon@example.com": {"acme/widgets", "other/*"}, "ns:dispatch": {"acme/widgets"}}
	baseline := selectionReport(t, in, nil)
	if len(baseline.Differences) != 0 {
		t.Fatalf("equivalent App operations: %+v", baseline.Differences)
	}
	report := selectionReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil })
	repositories := map[string]map[string]bool{}
	named := map[string]map[string]bool{}
	for _, d := range report.Differences {
		c := d.Case
		if c.Repository == "" {
			if c.Profile == "" {
				t.Fatalf("operation with no repository did not go through a named profile: %+v", c)
			}
			if named[c.Principal] == nil {
				named[c.Principal] = map[string]bool{}
			}
			named[c.Principal][c.Operation] = true
		} else {
			if c.Operation != wire.AppOperationGetRepositoryInstallation {
				t.Fatalf("unexpected repository operation: %+v", c)
			}
			if repositories[c.Principal] == nil {
				repositories[c.Principal] = map[string]bool{}
			}
			owner, _, _ := strings.Cut(c.Repository, "/")
			repositories[c.Principal][owner] = true
		}
	}
	if len(named["google:daemon@example.com"]) != 3 || len(named["ns:daemon"]) != 3 || len(named["ns:dispatch"]) != 6 {
		t.Fatalf("missing named cases: %v", named)
	}
	if !repositories["google:daemon@example.com"]["acme"] || !repositories["google:daemon@example.com"]["other"] || len(repositories["ns:daemon"]) != 2 {
		t.Fatalf("missing repository cases: %v", repositories)
	}
}

func TestSelectionChecksFixedAppOperationRefusals(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.APIAccounts = map[string][]string{"legion-daemond": {"ns:daemon"}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"legion-daemond": {Source: "FIRST_APP", AppID: "321"}}
	report := selectionReport(t, in, nil)
	if len(report.Differences) != 0 {
		t.Fatalf("the fixed operation refusals must precede Cedar's permits: %+v", report.Differences)
	}
	// Each account has six known non-repository operations, two repository
	// cases and one unknown operation.
	if got := report.Sources["App operation cases"]; got != 18 {
		t.Fatalf("App operation cases = %d, want 18 across the daemon and outsider", got)
	}
}

func TestSelectionChecksConfiguredUnboundAppOperationAccount(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	const unbound = "ns:unbound-daemon"
	in.APIAccounts = map[string][]string{"dispatch": {"ns:dispatch"}, "legion-daemond": {unbound}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: "FIRST_APP", AppID: "321"}}
	report := selectionReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			p := &rows.Policies[i]
			if strings.Contains(p.ID, "/app-operation") {
				p.Text = strings.ReplaceAll(p.Text, `Workload::"ns:dispatch"`, `Workload::"ns:unbound-daemon"`)
			}
		}
	})
	var repository, named bool
	for _, d := range report.Differences {
		if d.Case.Principal == unbound && d.Case.Variant == "outside-account" && d.After == "FIRST_APP" {
			repository = repository || d.Case.Operation == wire.AppOperationGetRepositoryInstallation && d.Case.Repository == "acme/widgets"
			named = named || d.Case.Operation == wire.AppOperationGetApp && d.Case.Profile == "FIRST_APP.app-operations.dispatch"
		}
	}
	if !repository || !named {
		t.Fatalf("unbound account widening: repository=%t named=%t: %+v", repository, named, report.Differences)
	}
}

func TestSelectionCatchesAppOperationScopeAndAccountWidening(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	const account = "ns:dispatch"
	in.APIAccounts = map[string][]string{"dispatch": {account}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: "FIRST_APP", AppID: "321"}}
	in.Legacy.Repositories = map[string][]string{account: {"acme/widgets"}}
	report := selectionReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			p := &rows.Policies[i]
			if strings.Contains(p.ID, "/app-operation/") {
				p.Text = strings.ReplaceAll(p.Text, `GitHubRepository::"acme/widgets"`, `GitHubAccount::"acme"`)
				p.Text = strings.ReplaceAll(p.Text, "context.target.repository ==", "context.target.repository in")
				p.Text = strings.ReplaceAll(p.Text, `principal == Workload::"ns:dispatch"`, `principal`)
			}
		}
	})
	var sibling, unbound bool
	for _, d := range report.Differences {
		sibling = sibling || d.Case.Principal == account && d.Case.Variant == "outside-repository"
		unbound = unbound || d.Case.Principal != account && d.Case.Variant == "outside-account"
	}
	if !sibling || !unbound {
		t.Fatalf("widened App operations: sibling repository=%t unbound account=%t: %+v", sibling, unbound, report.Differences)
	}
}

func TestSelectionUsesLiveRepositoriesForUnscopedTransport(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = nil
	report := selectionReport(t, in, nil, selectionRequester)
	if len(report.Unknown) != 1 || !strings.Contains(report.Unknown[0], "FIRST_APP on acme") {
		t.Fatalf("missing repository reader: UNKNOWN=%v", report.Unknown)
	}
	in.Repositories = func(_ context.Context, credential, owner string) (RepositorySample, error) {
		if credential != "FIRST_APP" || owner != "acme" {
			t.Fatalf("asked for %s on %s", credential, owner)
		}
		return RepositorySample{Names: []string{"acme/repo-b", "acme/repo-a", "acme/repo-a"}, Total: 2}, nil
	}
	report = selectionReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil }, selectionRequester)
	repos := map[string]bool{}
	for _, d := range report.Differences {
		repos[d.Case.Repository] = true
	}
	if len(report.Unknown) != 0 || len(repos) != 2 || !repos["acme/repo-a"] || !repos["acme/repo-b"] {
		t.Fatalf("live repository cases=%v, UNKNOWN=%v", repos, report.Unknown)
	}
}

func TestSelectionCatchesProxyBoundaryWidening(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.Profiles = policytest.Profiles(t, policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com","github.com"],"ways":["mint"],"allow":[{"method":"GET","pathPrefix":"/repos/"}]}]`))
	s := in.Set.Secrets["FIRST_APP_READ"]
	s.Proxy = "github"
	s.Profile.Allow = []proxyrules.Allow{{Host: "api.github.com", Method: "GET", PathPrefix: "/repos/acme/widgets/pulls/12345/reviews"}}
	in.Set.Secrets[s.Name] = s
	report := selectionReport(t, in, withoutSelectionProxyRules(t), selectionRequester)
	found := map[string]bool{}
	for _, d := range report.Differences {
		found[d.Case.Variant] = true
	}
	for _, want := range []string{"outside-kind-host", "outside-kind-method", "outside-profile-host", "outside-profile-path"} {
		if !found[want] {
			t.Errorf("missing %s difference (variants: %v)", want, found)
		}
	}
}

func TestSelectionTestsConcreteProxyRuleWitnesses(t *testing.T) {
	const inside = "/repos/acme/widgets/pulls/67890"
	for _, target := range []struct {
		method, path string
		permissions  ghreqtype.RequestType
	}{
		{"GET", inside, ghreqtype.RequestType{"contents:read", "pull_requests:read"}},
		{"GET", inside + "1", ghreqtype.RequestType{"contents:read", "pull_requests:read"}},
		{"PATCH", inside, ghreqtype.RequestType{"pull_requests:write"}},
	} {
		got, ok := ghreqtype.Of(target.method, target.path)
		if !ok || !slices.Equal(got, target.permissions) {
			t.Fatalf("%s %s needs %v, fixture expects %v", target.method, target.path, got, target.permissions)
		}
	}
	for _, layer := range []string{"kind", "profile"} {
		t.Run(layer, func(t *testing.T) {
			in := selectionFixture(t, "FIRST_APP")
			kindAllow := `[{"method":"GET","pathPrefix":"` + inside + `"}]`
			s := in.Set.Secrets["FIRST_APP_READ"]
			s.Proxy = "github"
			s.Profile.GitHub.Permissions["contents"] = "read"
			s.Profile.GitHub.Permissions["pull_requests"] = "write"
			if layer == "profile" {
				kindAllow = `[{"method":"GET","pathPrefix":"/repos/"},{"method":"PATCH","pathPrefix":"/repos/"}]`
				s.Profile.Allow = []proxyrules.Allow{{Method: "GET", PathPrefix: inside}}
			}
			in.Profiles = policytest.Profiles(t, policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"],"allow":`+kindAllow+`}]`))
			in.Set.Secrets[s.Name] = s

			baseline := selectionReport(t, in, nil, selectionRequester)
			if len(baseline.Differences) != 0 {
				t.Fatalf("intact %s rules: %+v", layer, baseline.Differences)
			}
			narrowed := selectionReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil }, selectionRequester)
			if !slices.ContainsFunc(narrowed.Differences, func(d Difference) bool {
				return d.Case.Request.Method == "GET" && d.Case.Request.Path == inside && d.Before == "FIRST_APP"
			}) {
				t.Fatalf("missing allowed concrete request %s: %+v", inside, narrowed.Differences)
			}

			widened := selectionReport(t, in, withoutSelectionProxyRules(t), selectionRequester)
			for _, want := range []struct{ method, path, boundary string }{
				{"GET", inside + "1", "path"},
				{"PATCH", inside, "method"},
			} {
				if !slices.ContainsFunc(widened.Differences, func(d Difference) bool {
					return d.Case.Request.Method == want.method && d.Case.Request.Path == want.path &&
						d.Case.Variant == "outside-"+layer+"-"+want.boundary && d.After == "FIRST_APP"
				}) {
					t.Errorf("missing %s %s outside %s %s", want.method, want.path, layer, want.boundary)
				}
			}
		})
	}
}

func TestSelectionTestsProxyNeighborBeforeStaticSuffix(t *testing.T) {
	const inside = "/repos/acme/widgets/pulls/67890/reviews"
	const outside = "/repos/acme/widgets/pulls/67891/reviews"
	for _, path := range []string{inside, outside} {
		endpoint, ok := ghreqtype.Match("GET", path)
		if !ok || endpoint.Template != "/repos/{owner}/{repo}/pulls/{pull_number}/reviews" ||
			!slices.Equal(endpoint.RequestType, ghreqtype.RequestType{"pull_requests:read"}) {
			t.Fatalf("GET %s matched %+v, want the read-only pull request reviews endpoint", path, endpoint)
		}
	}
	in := selectionFixture(t, "FIRST_APP")
	in.Profiles = policytest.Profiles(t, policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"],"allow":[{"method":"GET","pathPrefix":"`+inside+`"}]}]`))
	s := in.Set.Secrets["FIRST_APP_READ"]
	s.Proxy = "github"
	in.Set.Secrets[s.Name] = s
	if baseline := selectionReport(t, in, nil, selectionRequester); len(baseline.Differences) != 0 {
		t.Fatalf("intact proxy rules: %+v", baseline.Differences)
	}
	widened := selectionReport(t, in, func(rows *policyrev.Rows) {
		for _, p := range rows.Policies {
			if strings.Contains(p.ID, "/select/") && strings.Contains(p.Text, inside) {
				p.ID += "/wider"
				p.Text = strings.ReplaceAll(p.Text, inside, outside)
				rows.Policies = append(rows.Policies, p)
			}
		}
	}, selectionRequester)
	if !slices.ContainsFunc(widened.Differences, func(d Difference) bool {
		return d.Case.Request.Method == "GET" && d.Case.Request.Path == outside &&
			d.Case.Variant == "outside-kind-path" && d.Before == "none" && d.After == "FIRST_APP"
	}) {
		t.Fatalf("missing widening for GET %s: %+v", outside, widened.Differences)
	}
}

func withoutSelectionProxyRules(t *testing.T) func(*policyrev.Rows) {
	t.Helper()
	return func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			p := &rows.Policies[i]
			if !strings.Contains(p.ID, "/select/") {
				continue
			}
			start := strings.Index(p.Text, " && (context.target has host")
			if start < 0 {
				t.Fatal("selection permit has no proxy rules")
			}
			p.Text = p.Text[:start] + " };"
		}
	}
}

func TestSelectionPreservesTheBindingMismatch(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.APIAccounts = map[string][]string{"dispatch": {"ns:dispatch"}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: "FIRST_APP", AppID: "777"}}
	report := selectionReport(t, in, func(rows *policyrev.Rows) {
		rows.Profiles = slices.DeleteFunc(rows.Profiles, func(p policyrev.ProfileRow) bool {
			return p.Name == "FIRST_APP.app-operations.dispatch.mismatch"
		})
	})
	if len(report.Differences) == 0 {
		t.Fatal("missing mismatch marker was not reported")
	}
	for _, difference := range report.Differences {
		if difference.Before != "binding-mismatch" || difference.After != "none" {
			t.Fatalf("wrong refusal comparison: %+v", difference)
		}
	}
	report = selectionReport(t, in, nil)
	if len(report.Differences) != 0 {
		t.Fatalf("intact mismatch marker: %+v", report.Differences)
	}
}

func TestSelectionDoesNotCompareValueRefusedApps(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.Served = func(string) bool { return false }
	in.APIAccounts = map[string][]string{"dispatch": {"ns:dispatch"}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: "FIRST_APP", AppID: "321"}}
	report := selectionReport(t, in, nil, selectionRequester)
	if len(report.Differences) != 0 || len(report.Multiple) != 0 {
		t.Fatalf("unserved App was considered: %+v", report)
	}
}
