package policygate

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const (
	scopedGitHub   = `"github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"},"value":"token"}`
	proxiedProfile = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",` + scopedGitHub + `,"proxy":{"hosts":["api.github.com","uploads.github.com"],"headers":["Authorization"],"allow":[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]}}`
	// unmovedProfile keeps its proxy block in the file: no GitHub App is behind it.
	unmovedProfile = `{"name":"OTHER_TOKEN","proxy":{"hosts":["api.example.com"],"allow":[]}}`
	declaredKinds  = `[{"name":"github","hosts":["api.github.com"],"ways":["mint"],"allow":[{"method":"GET","pathPrefix":"/repos/acme"}]}]`
)

func proxyKindReport(t *testing.T, in Inputs, rows policyrev.Rows) Report {
	t.Helper()
	owner := []policy.Requester{{Holder: "owner-session", Operator: decisionOwner}}
	report, snapshot := Report{Sources: map[string]Count{}}, decisionSnapshot(t, rows)
	if err := compareDecisions(t.Context(), in, snapshot, owner, &report); err != nil {
		t.Fatal(err)
	}
	if err := compareRequests(t.Context(), in, snapshot, owner, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func variantsOf(report Report, gate string) []string {
	var variants []string
	for _, d := range report.Differences {
		if d.Gate == gate {
			variants = append(variants, d.Case.Variant)
		}
	}
	return variants
}

func changePrivateKind(t *testing.T, rows *policyrev.Rows, change func(*proxyrules.Kind)) {
	t.Helper()
	changeProfile(t, rows, decisionRead, func(row *policyrev.ProfileRow) {
		var kind proxyrules.Kind
		if err := json.Unmarshal(row.PrivateKind, &kind); err != nil {
			t.Fatal(err)
		}
		change(&kind)
		var err error
		if row.PrivateKind, err = policyrev.EncodePrivateKind(kind); err != nil {
			t.Fatal(err)
		}
	})
}

// movedFiles is the profiles file after the conversion: with the moved profile's entry still in it,
// gone, and changed for the worse. The converted side must answer alike for all three.
func movedFiles(t *testing.T) map[string]policy.Profiles {
	t.Helper()
	worse := strings.NewReplacer("api.github.com", "api.other.example", "/repos/acme/widgets", "/").Replace(proxiedProfile)
	return map[string]policy.Profiles{
		"entry kept":    policytest.Profiles(t, policytest.ProfilesFile(proxiedProfile, unmovedProfile)),
		"entry removed": policytest.Profiles(t, policytest.ProfilesFile(unmovedProfile)),
		"entry changed": policytest.Profiles(t, policytest.ProfilesFile(worse, unmovedProfile)),
	}
}

func TestGateRebuildsAPrivateKindWithoutItsFileEntry(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(proxiedProfile, unmovedProfile))
	rows := decisionRows(t, in)
	if slices.ContainsFunc(rows.Profiles, func(p policyrev.ProfileRow) bool { return p.Name == "OTHER_TOKEN" }) {
		t.Fatal("the conversion moved a profile no GitHub App is behind")
	}
	secret := in.Set.Secrets[decisionRead]
	today, err := todayRules(in, decisionRead, secret.Proxy, secret.Profile.Allow)
	if err != nil {
		t.Fatal(err)
	}
	profiles, _ := convertedRequestProfiles(rows)
	for name, file := range movedFiles(t) {
		t.Run(name, func(t *testing.T) {
			in.Profiles = file
			if report := proxyKindReport(t, in, rows); report.ExitCode() != 0 || report.Sources["proxy kinds"] != 1 || report.Sources[requestsRoute] == 0 {
				t.Fatalf("exit %d over %v: %+v", report.ExitCode(), report.Sources, report.Differences)
			}
			converted := convertedRules(in, profiles[decisionRead], rows.Credentials[0].Attributes, nil)
			grant := proxyrules.Grant{Secret: decisionRead, Placeholder: "placeholder-1"}
			for _, probe := range []struct {
				name, host, method, path string
				admitted                 bool
			}{
				{"its own path", "api.github.com", "GET", "/repos/acme/widgets/pulls", true},
				{"its other host", "uploads.github.com", "GET", "/repos/acme/widgets", true},
				{"another host", "gist.github.com", "GET", "/repos/acme/widgets", false},
				{"another method", "api.github.com", "POST", "/repos/acme/widgets/pulls", false},
				{"a neighbouring path", "api.github.com", "GET", "/repos/acme/widgets-private", false},
			} {
				request := &proxyrules.Request{
					ConnectHost: probe.host, ConnectPort: 443, SNI: probe.host, HostHeader: probe.host,
					Method: probe.method, Path: probe.path, RawPath: probe.path,
					Headers: [][2]string{{"Authorization", "Bearer placeholder-1"}, {"X-Unlisted", "placeholder-1"}},
				}
				before, after := proxyrules.Rewrite(today, grant, "value-1", request), proxyrules.Rewrite(converted, grant, "value-1", request)
				if (before != nil) != probe.admitted || !reflect.DeepEqual(before, after) {
					t.Errorf("%s: today %+v, converted %+v; want admitted %t on both", probe.name, before, after, probe.admitted)
				}
				if probe.admitted && !reflect.DeepEqual(after.Headers, [][2]string{{"Authorization", "Bearer value-1"}, {"X-Unlisted", "placeholder-1"}}) {
					t.Errorf("%s: headers %v; want the value in Authorization alone", probe.name, after.Headers)
				}
			}
			for secretType, takes := range map[string]bool{policy.TypeGitHubAppKMS: true, policy.TypeAzureLogin: false} {
				if _, ok := policy.WayOf(*converted.Names[0].Inline, secretType); ok != takes {
					t.Errorf("a %s credential goes into a call: %t, want %t", secretType, ok, takes)
				}
			}
		})
	}
}

// TestGateCatchesEachChangedLimitOfAPrivateKind changes one limit of the converted row at a time,
// to more and to less. The names cover every field a kind has.
func TestGateCatchesEachChangedLimitOfAPrivateKind(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(proxiedProfile, unmovedProfile))
	covered := map[string]bool{"name": true} // the row's ProxyKind, which TestGateRefusesARowItCannotRead changes
	for _, tc := range []struct {
		name, field string
		change      func(*proxyrules.Kind)
		unasked     bool // no request case reaches the change, so only the field comparison can see it
	}{
		{name: "a host more", field: "hosts", change: func(k *proxyrules.Kind) { k.Hosts = append(k.Hosts, "gist.github.com") }, unasked: true},
		{name: "a host less", field: "hosts", change: func(k *proxyrules.Kind) { k.Hosts = k.Hosts[:1] }, unasked: true},
		{name: "a header more", field: "headers", change: func(k *proxyrules.Kind) { k.Headers = append(k.Headers, "X-Token") }, unasked: true},
		{name: "no header", field: "headers", change: func(k *proxyrules.Kind) { k.Headers = []string{} }, unasked: true},
		{name: "a way more", field: "ways", change: func(k *proxyrules.Kind) { k.Ways = append(k.Ways, proxyrules.WaySign) }, unasked: true},
		{name: "no minting", field: "ways", change: func(k *proxyrules.Kind) { k.Ways = []string{proxyrules.WaySwap} }, unasked: true},
		{name: "every path", field: "allow", change: func(k *proxyrules.Kind) { k.Allow = nil }},
		{name: "no path", field: "allow", change: func(k *proxyrules.Kind) { k.Allow = []proxyrules.Allow{} }},
		{name: "a path more", field: "allow", change: func(k *proxyrules.Kind) {
			k.Allow = append(k.Allow, proxyrules.Allow{Method: "GET", PathPrefix: "/orgs/acme/hooks"})
		}, unasked: true},
		{name: "a narrower path", field: "allow", change: func(k *proxyrules.Kind) { k.Allow[0].PathPrefix = "/repos/acme/widgets/pulls" }},
		{name: "a variable", field: "variables", change: func(k *proxyrules.Kind) { k.Variables = []string{"TOKEN"} }, unasked: true},
		{name: "another placeholder", field: "placeholder_prefix", change: func(k *proxyrules.Kind) { k.PlaceholderPrefix = "ghp_" }, unasked: true},
		{name: "a cap on grants", field: "max_grant", change: func(k *proxyrules.Kind) { k.MaxGrant = "1h" }, unasked: true},
	} {
		covered[tc.field] = true
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			changePrivateKind(t, &rows, tc.change)
			report := proxyKindReport(t, in, rows)
			if got := variantsOf(report, "decisions"); report.ExitCode() != 1 || !slices.Equal(got, []string{"proxy kind " + tc.field}) {
				t.Fatalf("exit %d, decision differences %v; want %s alone: %+v", report.ExitCode(), got, tc.field, report.Differences)
			}
			if got := variantsOf(report, requestsRoute); (len(got) == 0) != tc.unasked {
				t.Errorf("request cases that see the change: %v; want none: %t", got, tc.unasked)
			}
		})
	}
	for i, kind := 0, reflect.TypeFor[proxyrules.Kind](); i < kind.NumField(); i++ {
		if field, _, _ := strings.Cut(kind.Field(i).Tag.Get("json"), ","); !covered[field] {
			t.Errorf("no case changes a kind's %s", field)
		}
	}
}

// TestGateRefusesARowItCannotRead: a row that lost its kind, or holds one that is not its own, is a
// difference in both comparisons, though today's file still holds the kind it lost.
func TestGateRefusesARowItCannotRead(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(proxiedProfile, unmovedProfile))
	for _, tc := range []struct {
		name   string
		change func(*policyrev.Rows)
	}{
		{"the kind is lost", func(rows *policyrev.Rows) {
			changeProfile(t, rows, decisionRead, func(row *policyrev.ProfileRow) { row.PrivateKind = nil })
		}},
		{"the kind and its name are lost", func(rows *policyrev.Rows) {
			changeProfile(t, rows, decisionRead, func(row *policyrev.ProfileRow) { row.PrivateKind, row.ProxyKind = nil, "" })
		}},
		{"the kind is another profile's", func(rows *policyrev.Rows) {
			changePrivateKind(t, rows, func(k *proxyrules.Kind) { k.Name = policyrev.PrivateKindName("OTHER_TOKEN") })
		}},
		{"the App has a proxy tag too", func(rows *policyrev.Rows) {
			rows.Credentials[0].Attributes.Legacy[policy.TagProxy] = "github"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			tc.change(&rows)
			report := proxyKindReport(t, in, rows)
			if got := variantsOf(report, "decisions"); report.ExitCode() != 1 || !slices.Equal(got, []string{"proxy kind"}) {
				t.Fatalf("exit %d, decision differences %v; want the proxy kind alone: %+v", report.ExitCode(), got, report.Differences)
			}
			if len(variantsOf(report, requestsRoute)) == 0 {
				t.Error("no request case saw the difference")
			}
		})
	}
}

// TestGateReadsADeclaredKindFromTheFile: a kind the file declares stays there, whether the profile
// names it or its App's tag does, and the profile's own allow is never folded into it.
func TestGateReadsADeclaredKindFromTheFile(t *testing.T) {
	const own = `,"allow":[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]}`
	for _, tc := range []struct {
		name, profile string
		tags          map[string]string
	}{
		{"named by the profile", `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",` + scopedGitHub + `,"proxy":"github"` + own, map[string]string{policy.TagProxyNarrowed: policy.ProxyNarrowedTrue}},
		{"named by the App's tag", `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",` + scopedGitHub + own, map[string]string{policy.TagProxy: "github", policy.TagProxyNarrowed: policy.ProxyNarrowedTrue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, policy.TierAgent, tc.tags, policytest.KindsFileOf(declaredKinds, tc.profile))
			rows := decisionRows(t, in)
			profiles, _ := convertedRequestProfiles(rows)
			row := profiles[decisionRead]
			if row.ProxyKind != "github" || row.PrivateKind != nil || string(row.Allow) != `[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]` {
				t.Fatalf("row = %+v (kind %s, allow %s); want the kind's name and the profile's own allow alone", row, row.PrivateKind, row.Allow)
			}
			in.Profiles = policytest.Profiles(t, policytest.KindsFileOf(declaredKinds))
			if report := proxyKindReport(t, in, rows); report.ExitCode() != 0 || report.Sources["proxy kinds"] != 1 {
				t.Fatalf("exit %d over %v with the entry gone: %+v", report.ExitCode(), report.Sources, report.Differences)
			}
			in.Profiles = policytest.Profiles(t, policytest.ProfilesFile(unmovedProfile))
			if got := variantsOf(proxyKindReport(t, in, rows), "decisions"); !slices.Equal(got, []string{"proxy kind"}) {
				t.Fatalf("decision differences %v with the declaration gone; want the proxy kind", got)
			}
		})
	}
}

// TestGateReadsTheOrderAndTheBodyOfAllowRows: no request case sends a body, so only the comparison
// of the rows themselves sees a change in what they ask of one. The two rows have different path
// prefixes, by which a kind's scope is sorted, and both match a commit status.
func TestGateReadsTheOrderAndTheBodyOfAllowRows(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+
		`,"proxy":{"hosts":["api.github.com"],"headers":["Authorization"],"allow":[{"method":"POST","pathPrefix":"/repos/","operation":"`+proxyrules.OperationQuery+
		`"},{"method":"POST","pathPrefix":"`+proxyrules.LegionFullSuiteStatusPrefix+`","operation":"`+proxyrules.OperationLegionFullSuiteStatus+`"}]}}`))
	for _, tc := range []struct {
		name   string
		change func(*proxyrules.Kind)
		want   []string
	}{
		{"as converted", func(*proxyrules.Kind) {}, nil},
		{"in another order", func(k *proxyrules.Kind) { slices.Reverse(k.Allow) }, []string{"proxy kind allow"}},
		{"one asks for any body", func(k *proxyrules.Kind) { k.Allow[0].Operation = "" }, []string{"proxy kind allow"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			changePrivateKind(t, &rows, tc.change)
			report := proxyKindReport(t, in, rows)
			if got := variantsOf(report, "decisions"); !slices.Equal(got, tc.want) {
				t.Fatalf("differences %v; the order or the body of the allow rows was not compared, want %v: %+v", got, tc.want, report.Differences)
			}
		})
	}
}

// TestGateCatchesEachChangedFieldOfAProfilesRow fails when a row gains a field that no case here changes,
// since the gate may then compare it with nothing.
func TestGateCatchesEachChangedFieldOfAProfilesRow(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(proxiedProfile))
	in.Served = func(string) bool { return true }
	owner := []policy.Requester{{Holder: "owner-session", Operator: decisionOwner}}
	differences := func(t *testing.T, change func(*policyrev.ProfileRow)) Report {
		t.Helper()
		rows := decisionRows(t, in)
		other := rows.Credentials[0]
		other.Name = "OTHER_APP"
		rows.Credentials = append(rows.Credentials, other)
		changeProfile(t, &rows, rows.Profiles[0].Name, change)
		var report Report
		if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), owner, &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	if report := differences(t, func(*policyrev.ProfileRow) {}); len(report.Differences) != 0 {
		t.Fatalf("the row as converted differs: %+v", report.Differences)
	}
	// The name is the row's key (TestRunMakesTheChecksNoDecisionShows adds one). The conversion's own record of the
	// fingerprint decides no request: it is what live grants are held to, and
	// TestConversionKeepsEveryLiveGrantsFingerprint weighs it.
	covered := map[string]bool{"name": true, "converted_digest": true, "converted_content": true}
	for field, tc := range map[string]struct {
		change func(*policyrev.ProfileRow)
		want   string // the variant of the difference
	}{
		"credential":     {func(row *policyrev.ProfileRow) { row.Credential = "OTHER_APP" }, ""},
		"github":         {func(row *policyrev.ProfileRow) { row.GitHub = json.RawMessage("null") }, "github scope"},
		"allow":          {func(row *policyrev.ProfileRow) { row.Allow = json.RawMessage("[]") }, "proxy allow"},
		"proxy_kind":     {func(row *policyrev.ProfileRow) { row.ProxyKind = "github" }, "proxy kind"},
		"private_kind":   {func(row *policyrev.ProfileRow) { row.PrivateKind = nil }, "proxy kind"},
		"tier":           {func(row *policyrev.ProfileRow) { row.Tier = policy.TierHuman }, "tier"},
		"binding_app_id": {func(row *policyrev.ProfileRow) { row.BindingAppID = "999" }, "binding"},
	} {
		covered[field] = true
		t.Run(field, func(t *testing.T) {
			report := differences(t, tc.change)
			if got := variantsOf(report, "decisions"); report.ExitCode() != 1 || !slices.Contains(got, tc.want) {
				t.Fatalf("exit %d, differences %q; a changed field of a profile's row is no difference, want %q", report.ExitCode(), got, tc.want)
			}
		})
	}
	row := reflect.TypeFor[policyrev.ProfileRow]()
	for i := range row.NumField() {
		if field, _, _ := strings.Cut(row.Field(i).Tag.Get("json"), ","); !covered[field] {
			t.Errorf("no case changes a profile row's %s", field)
		}
	}
}

// TestGateComparesTheRowOfARefusedEntry: today's broker refuses this entry for an account its App
// does not list. Its row still carries the limits it would be served under once that is mended.
func TestGateComparesTheRowOfARefusedEntry(t *testing.T) {
	const refused = `{"name":"EXAMPLE_REFUSED","source":"EXAMPLE_APP","tier":"human","github":{"accounts":["elsewhere"],"permissions":{"metadata":"read"}},"proxy":{"hosts":["api.github.com"],"headers":["Authorization"]}}`
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile, refused))
	if _, served := in.Set.Secrets["EXAMPLE_REFUSED"]; served {
		t.Fatal("the fixture serves the entry it means to refuse")
	}
	owner := []policy.Requester{{Holder: "owner-session", Operator: decisionOwner}}
	for _, tc := range []struct {
		name   string
		change func(*policyrev.ProfileRow)
		want   []string
	}{
		{"as converted", func(*policyrev.ProfileRow) {}, nil},
		{"its kind is lost", func(row *policyrev.ProfileRow) { row.PrivateKind = nil }, []string{"proxy kind"}},
		{"its tier is lost", func(row *policyrev.ProfileRow) { row.Tier = "" }, []string{"tier"}},
		{"its scope is lost", func(row *policyrev.ProfileRow) { row.GitHub = json.RawMessage("null") }, []string{"github scope"}},
		{"its own allow is another", func(row *policyrev.ProfileRow) { row.Allow = json.RawMessage("[]") }, []string{"proxy allow"}},
		{"its App is another", func(row *policyrev.ProfileRow) { row.Credential = "OTHER_APP" }, []string{"credential"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			other := rows.Credentials[0]
			other.Name = "OTHER_APP"
			rows.Credentials = append(rows.Credentials, other)
			changeProfile(t, &rows, "EXAMPLE_REFUSED", tc.change)
			in := in
			in.Served = func(string) bool { return true }
			var report Report
			if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), owner, &report); err != nil {
				t.Fatal(err)
			}
			if got := variantsOf(report, "decisions"); !slices.Equal(got, tc.want) {
				t.Fatalf("differences %v; want %v for the refused entry's row: %+v", got, tc.want, report.Differences)
			}
		})
	}
}
