package policygate

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	requestOwner    = "requester@example.com"
	requestAppValue = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
)

var requestPrincipal = policy.Requester{Holder: "workload", Operator: requestOwner}

func requestFixture(t *testing.T, apps ...string) Inputs {
	t.Helper()
	var stored []memory.Secret
	var entries []string
	appIDs, owners := map[string]string{}, map[string]string{}
	for _, app := range apps {
		source := policytest.TypeSecret(app, requestOwner, policy.TierAgent, policy.TypeGitHubAppKMS, requestAppValue)
		source.Tags[policy.TagGitHubOwners] = "acme other"
		stored = append(stored, source)
		entries = append(entries, `{"name":"`+app+`_READ","source":"`+app+`","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"},"value":"token"}}`)
		appIDs[app], owners[app] = "321", requestOwner
	}
	loader := policytest.Loader(memory.New(stored...))
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(entries...))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return Inputs{Inputs: cedarconvert.Inputs{Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles, Sources: raw.Secrets, AppIDs: appIDs, Owners: owners}, Served: func(name string) bool { return appIDs[name] != "" }}
}

func requestGateReport(t *testing.T, in Inputs, mutate func(*policyrev.Rows), principals ...policy.Requester) Report {
	t.Helper()
	rows := decisionRows(t, in)
	if mutate != nil {
		mutate(&rows)
	}
	report := Report{Sources: map[string]Count{}}
	if err := compareRequests(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil {
		t.Fatal(err)
	}
	report.checkCounts()
	return report
}

func changeProfile(t *testing.T, rows *policyrev.Rows, name string, change func(*policyrev.ProfileRow)) {
	t.Helper()
	i := slices.IndexFunc(rows.Profiles, func(p policyrev.ProfileRow) bool { return p.Name == name })
	if i < 0 {
		t.Fatalf("no profile %s", name)
	}
	change(&rows.Profiles[i])
}

func changeScope(t *testing.T, rows *policyrev.Rows, name string, change func(*policy.GitHubBlock)) {
	t.Helper()
	changeProfile(t, rows, name, func(profile *policyrev.ProfileRow) {
		var block policy.GitHubBlock
		if err := json.Unmarshal(profile.GitHub, &block); err != nil {
			t.Fatal(err)
		}
		change(&block)
		var err error
		profile.GitHub, err = json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestRequestGateIgnoresRepositoryCase(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = []string{"ACME/WidGets"}
	report := requestGateReport(t, in, func(rows *policyrev.Rows) {
		changeScope(t, rows, "FIRST_APP_READ", func(g *policy.GitHubBlock) { g.Repositories = []string{"acme/widgets"} })
	}, requestPrincipal)
	if report.ExitCode() != 0 || report.Sources[requestsRoute] != 12 {
		t.Fatalf("case-equivalent fixture: %+v", report)
	}
}

func TestRequestGateProbesOutsideMixedCaseRepositoryScope(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = []string{"acme/WidGets"}
	report := requestGateReport(t, in, func(rows *policyrev.Rows) {
		changeScope(t, rows, "FIRST_APP_READ", func(g *policy.GitHubBlock) { g.Repositories = append(g.Repositories, "acme/outside-probe") })
	}, requestPrincipal)
	if !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Case.Profile == "FIRST_APP_READ" && strings.Contains(d.After, "acme/outside-probe") && !strings.Contains(d.Before, "acme/outside-probe")
	}) {
		t.Fatalf("widened recorded scope survived: %+v", report.Differences)
	}
}

func TestRequestGateUsesLiveRepositoriesForUnscopedProfile(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = nil
	calls := 0
	in.Repositories = func(_ context.Context, app, owner string) (RepositorySample, error) {
		calls++
		if app != "FIRST_APP" || owner != "acme" {
			t.Errorf("bad sample for %s on %s", app, owner)
		}
		return RepositorySample{Names: []string{"acme/widgets", "acme/gadgets"}, Total: 2}, nil
	}
	r := requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 0 || calls != 1 || r.Sources[requestsRoute] != 14 {
		t.Fatalf("live census: calls %d report %+v", calls, r)
	}
	in.Repositories = func(context.Context, string, string) (RepositorySample, error) {
		return RepositorySample{}, errors.New("sample unavailable")
	}
	r = requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 3 || len(r.Unknown) == 0 || !strings.Contains(r.Unknown[0], "sample unavailable") {
		t.Fatalf("missing live evidence: %+v", r)
	}
}

func TestRequestGateDoesNotCompareValueRefusedApps(t *testing.T) {
	in := requestFixture(t, "FIRST_APP", "SECOND_APP")
	in.Served = func(name string) bool { return name == "FIRST_APP" }
	r := requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 0 || r.ProfileCases["requests/SECOND_APP_READ"] != 0 || r.ProfileCases["requests/FIRST_APP_READ"] != 12 {
		t.Fatalf("value-refused profile entered request evidence: %+v", r)
	}
}

func TestRequestGateComparesAllowAppScope(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	s := in.Set.Secrets["FIRST_APP_READ"]
	s.Proxy = "github"
	in.Profiles = policytest.Profiles(t, policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]}]`))
	s.Profile.Allow = []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/"}}
	in.Set.Secrets[s.Name] = s
	if r := requestGateReport(t, in, nil, requestPrincipal); r.ExitCode() != 0 {
		t.Fatalf("equivalent fixture: %+v", r)
	}
	for _, tc := range []struct {
		name   string
		change func(*policyrev.Rows)
		want   string
	}{
		{"permissions", func(rows *policyrev.Rows) {
			changeScope(t, rows, s.Name, func(g *policy.GitHubBlock) { g.Permissions["pull_requests"] = "write" })
		}, `"pull_requests":"write"`},
		{"App", func(rows *policyrev.Rows) { rows.Credentials[0].Attributes.AppID = "999" }, "app 999"},
		{"allow", func(rows *policyrev.Rows) {
			changeProfile(t, rows, s.Name, func(p *policyrev.ProfileRow) { p.Allow = json.RawMessage(`[]`) })
		}, "not allowed by the profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := requestGateReport(t, in, tc.change, requestPrincipal)
			if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool { return d.Case.Variant == "repository" && strings.Contains(d.After, tc.want) }) {
				t.Fatalf("fault %s did not change a recorded case: %+v", tc.name, r)
			}
		})
	}
}

// The gate builds its request cases for the host the stack serves, so that a proxied profile's
// cases reach a decision instead of stopping at its kind's host check. A local stack binds a
// stand-in host, and until Inputs.RequestHost existed the cases always named api.github.com: on
// such a stack every case of such a profile answered 403 AIRLOCK_NOT_ALLOWED on both sides, which
// agrees without either side deciding anything. The empty value is the production default and
// must keep naming api.github.com.
func TestRequestGateBuildsItsCasesForTheServedHost(t *testing.T) {
	const stand = "api.github.test"
	fixture := func(t *testing.T, host string) Inputs {
		t.Helper()
		in := requestFixture(t, "FIRST_APP")
		s := in.Set.Secrets["FIRST_APP_READ"]
		s.Proxy = "github"
		in.Profiles = policytest.Profiles(t, policytest.KindsFileOf(`[{"name":"github","hosts":["`+stand+`"],"ways":["mint"]}]`))
		s.Profile.Allow = []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/"}}
		in.Set.Secrets[s.Name] = s
		in.RequestHost = host
		return in
	}
	// The kind binds the stand-in alone, so the default host is refused by the rules before
	// either side reads a policy: both answers are the same refusal and the gate reports none.
	blind := requestGateReport(t, fixture(t, ""), nil, requestPrincipal)
	if blind.ExitCode() != 0 || len(blind.Differences) != 0 {
		t.Fatalf("the default host against a stand-in kind: %+v", blind)
	}
	// With the served host the same cases are admitted, so a converted fault has somewhere to
	// show. Without this, reverting the host would change nothing any case observes.
	served := fixture(t, stand)
	if r := requestGateReport(t, served, nil, requestPrincipal); r.ExitCode() != 0 || len(r.Differences) != 0 {
		t.Fatalf("the served host, equivalent fixture: %+v", r)
	}
	r := requestGateReport(t, served, func(rows *policyrev.Rows) {
		changeProfile(t, rows, "FIRST_APP_READ", func(p *policyrev.ProfileRow) { p.Allow = json.RawMessage(`[]`) })
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Case.Variant == "repository" && d.Case.Request.Host == stand && strings.Contains(d.After, "not allowed by the profile")
	}) {
		t.Fatalf("a converted fault on the served host went unreported: %+v", r)
	}
	// The same fault with the default host is invisible, which is the whole finding.
	if blindFault := requestGateReport(t, fixture(t, ""), func(rows *policyrev.Rows) {
		changeProfile(t, rows, "FIRST_APP_READ", func(p *policyrev.ProfileRow) { p.Allow = json.RawMessage(`[]`) })
	}, requestPrincipal); blindFault.ExitCode() != 0 || len(blindFault.Differences) != 0 {
		t.Fatalf("the default host saw a fault it cannot reach: %+v", blindFault)
	}
}

func TestRequestGateOwnerOnlyRoute(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	r := requestGateReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			if rows.Policies[i].Effect == "permit" && strings.Contains(rows.Policies[i].Text, `Action::"use"`) {
				rows.Policies[i].Text = requireTargetRepository(rows.Policies[i].Text, "")
			}
		}
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Case.Variant == "owner-only" && d.Case.Request.Path == "/orgs/acme/actions/runners" && strings.HasSuffix(d.After, "none")
	}) {
		t.Fatalf("owner-only fault escaped: %+v", r)
	}
}

func TestRequestGateTwoAccountsRequest(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	profile := requestProfile{name: "FIRST_APP_READ", source: "FIRST_APP", appID: "321", scope: in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub}
	r := Report{Sources: map[string]Count{}}
	cases := requestCases(t.Context(), in, profile, nil, &r)
	i := slices.IndexFunc(cases, func(c requestCase) bool { return c.variant == "mixed-accounts" })
	if i < 0 {
		t.Fatal("no two-account witness")
	}
	snap := decisionSnapshot(t, decisionRows(t, in))
	witness := cases[i]
	witness.variant = "renamed-for-report"
	old := todayProxyAdmits(profile, witness)
	new := newProxyAdmits(profile, witness, snap, requestPrincipal, nil, ghrequest.Grant{Name: profile.name, Kind: policy.Automatic})
	want := routeRefusal(400, "GITHUB_ACCOUNTS_MIXED", "")
	if old.status != want.status || old.code != want.code || new.status != want.status || new.code != want.code {
		t.Fatalf("two-account decisions: %s versus %s", old, new)
	}
	witness.headers = nil
	if got := todayProxyAdmits(profile, witness); got.status != 200 {
		t.Fatalf("without the repository header: %s, want allow", got)
	}
	witness.headers = [][2]string{{proxyrules.CipherRepositoryHeader, "ACME/other"}}
	if got := todayProxyAdmits(profile, witness); got.status != 200 {
		t.Fatalf("same-account repository header: %s, want allow", got)
	}
}

func TestRequestGatePreConversionGrant(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	if r := requestGateReport(t, in, nil, requestPrincipal); r.ExitCode() != 0 || r.ProfileCases["requests/FIRST_APP_READ"] != 12 {
		t.Fatalf("missing release replay or request cases: %+v", r)
	}
	r := requestGateReport(t, in, func(rows *policyrev.Rows) {
		rows.Policies = slices.DeleteFunc(rows.Policies, func(row policyrev.PolicyRow) bool {
			return row.Effect == "permit" && strings.Contains(row.Text, `Action::"use"`)
		})
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool { return d.Case.Variant == "pre-conversion-grant" }) {
		t.Fatalf("lost pre-conversion release escaped: %+v", r)
	}
	in.skipLegacyRelease = true
	r = requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 3 || !slices.Contains(r.Unknown, "legacy release answer for pre-conversion grant FIRST_APP_READ") {
		t.Fatalf("skipped release escaped: %+v", r)
	}
}

func TestRequestGateAppValueProfile(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Value = "app"
	r := requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 0 || r.Sources[requestsRoute] != 2 {
		t.Fatalf("App JWT profile was not sampled: %+v", r)
	}
}

func TestRequestGateReadsMinterAsk(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Repositories = []string{"acme/widgets", "acme/gadgets"}
	r := requestGateReport(t, in, func(rows *policyrev.Rows) {
		changeScope(t, rows, "FIRST_APP_READ", func(g *policy.GitHubBlock) { g.Repositories = []string{"acme/widgets"} })
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return strings.HasPrefix(d.Before, "allow") && strings.HasPrefix(d.After, "allow") && strings.Contains(d.Before, "acme/gadgets") && !strings.Contains(d.After, "acme/gadgets")
	}) {
		t.Fatalf("changed minter ask escaped: %+v", r)
	}
}

func TestGateCountsAndEmptyPopulation(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	r := requestGateReport(t, in, nil, requestPrincipal)
	if r.ExpectedCases["requests"] != 12 || r.ProfileCases["requests/FIRST_APP_READ"] != 12 {
		t.Fatalf("request census: %+v", r)
	}
	empty := requestFixture(t)
	for _, controls := range []bool{false, true} {
		x, err := Run(t.Context(), empty, controls)
		if err != nil || x.ExitCode() != 3 || !slices.Contains(x.Unknown, "GitHub profiles and access words") || x.Sources[requestsRoute] != 0 {
			t.Fatalf("empty production populated by fixture (%t): %+v %v", controls, x, err)
		}
	}
}

func TestR6ExceptionsListed(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	r := requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 0 || len(r.ExpectedDifferences) != 2 || !strings.HasSuffix(r.ExpectedDifferences[0].Case.Request.Path, "pulls%5C1") || !strings.Contains(r.ExpectedDifferences[0].After, "invalid-request") {
		t.Fatalf("path exception: %+v", r)
	}
	r = requestGateReport(t, in, func(rows *policyrev.Rows) {
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "refuse-readable", Effect: "forbid", Text: `forbid (principal, action == Action::"use", resource == Profile::"FIRST_APP_READ") when { context.target has path && context.target.path like "*/pulls/1" };`})
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool { return d.Case.Variant == "readable-path" }) {
		t.Fatalf("readable path fault escaped: %+v", r)
	}
}

func TestGateCountsExpectedCasesBeforeSending(t *testing.T) {
	in := requestFixture(t, "FIRST_APP", "SECOND_APP")
	in.omitRequestCase = func(c Case) bool { return c.Profile == "FIRST_APP_READ" && c.Variant == "repository" }
	r := requestGateReport(t, in, nil, requestPrincipal)
	if r.ExitCode() != 1 || r.ExpectedCases["requests/FIRST_APP_READ"] != 12 || r.ProfileCases["requests/FIRST_APP_READ"] != 10 {
		t.Fatalf("omitted request escaped the census: %+v", r)
	}
	in.omitRequestCase = nil
	r = requestGateReport(t, in, func(rows *policyrev.Rows) {
		rows.Profiles = slices.DeleteFunc(rows.Profiles, func(p policyrev.ProfileRow) bool { return p.Name == "FIRST_APP_READ" })
	}, requestPrincipal)
	if r.ExitCode() != 1 || r.ExpectedCases["requests/FIRST_APP_READ"] != 12 || r.ProfileCases["requests/FIRST_APP_READ"] != 0 {
		t.Fatalf("omitted profile escaped the census: %+v", r)
	}
}

func TestRequestGateNewSideInstallationOrPermissionFault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(mintAsk) mintAsk
	}{
		{"installation", func(m mintAsk) mintAsk { m.Installation = "other"; return m }},
		{"permission", func(m mintAsk) mintAsk {
			m.Scope.Permissions = map[string]string{"metadata": "read", "pull_requests": "write"}
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := requestFixture(t, "FIRST_APP")
			in.changeMint = tc.change
			r := requestGateReport(t, in, nil, requestPrincipal)
			if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool {
				return d.Case.Variant == "repository" && strings.HasPrefix(d.Before, "allow") && strings.HasPrefix(d.After, "allow")
			}) {
				t.Fatalf("mint fault escaped: %+v", r)
			}
		})
	}
}

func TestRequestGateCappedProfileUsesAdmittedGrant(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	const profile = "FIRST_APP_READ"
	secret := in.Set.Secrets[profile]
	secret.MaxGrant = time.Hour
	in.Set.Secrets[profile] = secret
	if r := requestGateReport(t, in, nil, requestPrincipal); r.ExitCode() != 0 || r.ProfileCases["requests/"+profile] != 12 {
		t.Fatalf("capped grant should supply all cases: exit %d, cases %v, unknown %v", r.ExitCode(), r.ProfileCases, r.Unknown)
	}

	r := requestGateReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			row := &rows.Policies[i]
			if strings.Contains(row.Text, `resource == Profile::"`+profile+`"`) {
				row.Text = strings.ReplaceAll(row.Text, `"3600s"`, `"1800s"`)
			}
		}
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Gate == requestsRoute && d.Case.Profile == profile && d.Case.Variant == "repository" &&
			strings.HasPrefix(d.Before, "allow ") && strings.Contains(d.After, "GITHUB_REQUEST_NOT_ALLOWED")
	}) {
		t.Fatalf("a lower converted cap should block an admitted request: %+v", r)
	}
}

// The request route consults Cedar only where the converted profile admits the case, so a legacy
// refusal can stand beside a Cedar answer. A Cedar evaluation error is not an answer: it must
// block the gate, while an ordinary refusal on each side still agrees.
func TestRequestGateEvaluationErrorNeverAgreesWithALegacyRefusal(t *testing.T) {
	gate := func(t *testing.T, text string) Report {
		t.Helper()
		in := requestFixture(t, "FIRST_APP")
		rows := decisionRows(t, in)
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/request-case", Effect: "forbid", Text: text})
		// Only the legacy profile loses its account, after the conversion has read it: today's
		// proxy then refuses every case on the old side while the converted profile admits it
		// and asks Cedar.
		in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub.Accounts = nil
		report := Report{Sources: map[string]Count{}}
		if err := compareRequests(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{requestPrincipal}, &report); err != nil {
			t.Fatal(err)
		}
		report.checkCounts()
		return report
	}
	quiet := gate(t, `forbid(principal, action == Action::"use", resource) when { context.target has path };`)
	if quiet.ExitCode() != 0 || len(quiet.Differences) != 0 {
		t.Fatalf("a legacy refusal and a Cedar refusal of the same case must agree: %+v", quiet)
	}
	r := gate(t, `forbid(principal, action == Action::"use", resource) when { context.target has path && (9223372036854775807 + 1) == 0 };`)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Gate == requestsRoute && strings.HasSuffix(d.After, "GITHUB_REQUEST_NOT_ALLOWED error") &&
			strings.Contains(d.Before, "GITHUB_REPOSITORY_NOT_SERVED")
	}) {
		t.Fatalf("a failing policy behind a legacy refusal did not block the gate: exit %d, %+v", r.ExitCode(), r)
	}
}
