package policygate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const (
	apiHostOnly = `["api.github.com"]`
	bothHosts   = `["api.github.com","github.com"]`
	anyRepo     = `{"method":"GET","pathPrefix":"/repos"}`
	exactQuery  = `{"method":"POST","pathExact":"/graphql","queryExact":"mode=read"}`
)

var rowOwner = policy.Requester{Holder: "owner-session", Operator: decisionOwner}

// rowFixture is one proxied profile that serves accounts, with these allow rows. With no repositories the
// gate samples one of each account.
func rowFixture(t *testing.T, value, hosts, accounts, repositories string, rows ...string) Inputs {
	t.Helper()
	return rowFixtureOf(t, false, value, hosts, accounts, repositories, rows...)
}

// rowFixtureOf is rowFixture, where own says that the rows are the profile's own beside a kind that the file
// declares. Only such rows may name a host. Otherwise they are the rows of a kind that is the profile's alone.
func rowFixtureOf(t *testing.T, own bool, value, hosts, accounts, repositories string, rows ...string) Inputs {
	t.Helper()
	tags := map[string]string{policy.TagGitHubOwners: "acme elsewhere"}
	if repositories != "" {
		repositories = `,"repositories":` + repositories
	}
	profile := `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","github":{"accounts":` + accounts + repositories + `,"permissions":{"metadata":"read","pull_requests":"read"},"value":"` + value + `"},"proxy":`
	allow := `,"allow":[` + strings.Join(rows, ",") + `]}`
	file := policytest.ProfilesFile(profile + `{"hosts":` + hosts + `,"headers":["Authorization"]` + allow + `}`)
	if own {
		tags[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
		file = policytest.KindsFileOf(`[{"name":"github","hosts":`+hosts+`,"ways":["mint"]}]`, profile+`"github"`+allow)
	}
	in := decisionFixture(t, decisionOwner, policy.TierAgent, tags, file)
	if _, served := in.Set.Secrets[decisionRead]; !served {
		t.Fatal("today's broker refuses the profile of this fixture")
	}
	in.Repositories = func(_ context.Context, _, owner string) (RepositorySample, error) {
		return RepositorySample{Names: []string{owner + "/widgets"}, Total: 1}, nil
	}
	return in
}

// withRows gives the converted profile these allow rows, where the fixture has them: in the kind that is the
// profile's alone, or in the profile's own list.
func withRows(t *testing.T, allow ...string) func(*policyrev.Rows) {
	text := json.RawMessage("[" + strings.Join(allow, ",") + "]")
	return func(rows *policyrev.Rows) {
		i := slices.IndexFunc(rows.Profiles, func(p policyrev.ProfileRow) bool { return p.Name == decisionRead })
		if i < 0 {
			t.Fatalf("no profile %s", decisionRead)
		}
		if rows.Profiles[i].PrivateKind == nil {
			rows.Profiles[i].Allow = text
			return
		}
		changePrivateKind(t, rows, func(k *proxyrules.Kind) {
			k.Allow = nil
			if err := json.Unmarshal(text, &k.Allow); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// forbidRepository is a policy that forbids the use of profile at repository, where also holds too.
func forbidRepository(profile, repository, also string) policyrev.PolicyRow {
	return policyrev.PolicyRow{ID: "control/forbid-repository", Effect: "forbid",
		Text: `forbid (principal, action == Action::"use", resource == Profile::` + strconv.Quote(profile) + `) when { ` +
			`context.target has repository && context.target.repository == GitHubRepository::` + strconv.Quote(repository) + also + ` };`}
}

func forbidOn(repository string) func(*policyrev.Rows) {
	return func(rows *policyrev.Rows) { rows.Policies = append(rows.Policies, forbidRepository(decisionRead, repository, "")) }
}

// wantVariant fails unless a difference of the requests has a variant that ends with words.
func wantVariant(t *testing.T, report Report, words string) {
	t.Helper()
	if report.ExitCode() != 1 || !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Gate == requestsRoute && strings.HasSuffix(d.Case.Variant, words)
	}) {
		t.Fatalf("exit %d, want 1 and a difference of the variant %q: %+v, unknown %q", report.ExitCode(), words, report.Differences, report.Unknown)
	}
}

// TestRequestGateAsksAboutBothRepositoriesOfAnExactQuery: the row admits one query alone, and what forbids
// the second repository of a request shows in each of its two forms.
func TestRequestGateAsksAboutBothRepositoriesOfAnExactQuery(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("rows of the profile's own: %t", own), func(t *testing.T) { exactQueryCases(t, own) })
	}
}

func exactQueryCases(t *testing.T, own bool) {
	in := rowFixtureOf(t, own, "token", apiHostOnly, `["acme"]`, `["acme/gadgets","acme/widgets"]`, anyRepo, exactQuery)
	if untouched := requestGateReport(t, in, nil, rowOwner); untouched.ExitCode() != 0 {
		t.Fatalf("the conversion as it is: %+v, unknown %q", untouched.Differences, untouched.Unknown)
	}
	second := requestGateReport(t, in, forbidOn("acme/widgets"), rowOwner)
	wantVariant(t, second, pairByHeader)
	wantVariant(t, second, pairByGraphQL)
	for _, tc := range []struct{ name, row, variant string }{
		{"the row loses its query", `{"method":"POST","pathExact":"/graphql"}`, "allow[1], another query"},
		{"the row loses its query, asked with none", `{"method":"POST","pathExact":"/graphql"}`, "allow[1], no query"},
		{"the row takes another query", `{"method":"POST","pathExact":"/graphql","queryExact":"mode=write"}`, "allow[1]"},
		{"the row is lost", anyRepo, pairByGraphQL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantVariant(t, requestGateReport(t, in, withRows(t, anyRepo, tc.row), rowOwner), tc.variant)
		})
	}
}

func TestRequestGateFindsAnExactRowThatBecameAPrefix(t *testing.T) {
	for _, own := range []bool{false, true} {
		in := rowFixtureOf(t, own, "token", apiHostOnly, `["acme"]`, `["acme/widgets"]`, `{"method":"GET","pathExact":"/repos/acme/widgets"}`)
		if untouched := requestGateReport(t, in, nil, rowOwner); untouched.ExitCode() != 0 {
			t.Fatalf("rows of the profile's own %t: the conversion as it is: %+v, unknown %q", own, untouched.Differences, untouched.Unknown)
		}
		wantVariant(t, requestGateReport(t, in, withRows(t, `{"method":"GET","pathPrefix":"/repos/acme/widgets"}`), rowOwner), "allow[0], a path below it")
	}
}

// A row that no compared request can use stops the run: nothing says that the converted side holds it.
func TestRequestGateIsUnknownForARowItCannotAsk(t *testing.T) {
	for _, tc := range []struct {
		name, hosts, row, want string
	}{
		{"a kind that binds another host", `["api.example.com"]`, anyRepo, "none can meet allow[0]"},
		{"a path that today's rules refuse", apiHostOnly, `{"method":"GET","pathPrefix":"/repos/acme//widgets"}`, "today's rules refuse the one that allow[0] is for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := requestGateReport(t, rowFixture(t, "token", tc.hosts, `["acme"]`, `["acme/widgets"]`, tc.row), nil, rowOwner)
			if report.ExitCode() != 3 || !slices.ContainsFunc(report.Unknown, func(u string) bool { return strings.Contains(u, tc.want) }) {
				t.Fatalf("exit %d, unknown %q; want 3 and %q", report.ExitCode(), report.Unknown, tc.want)
			}
		})
	}
}

// TestRequestGateNamesARowOfAnUnservedAccount: a row is left out only where the account alone refuses it,
// on both sides and on every host. Then the report names it, without its path.
func TestRequestGateNamesARowOfAnUnservedAccount(t *testing.T) {
	const (
		served    = `{"method":"GET","pathPrefix":"/repos/acme/widgets"}`
		unserved  = `{"method":"GET","pathPrefix":"/repos/elsewhere/tools"}`
		gitShaped = `{"method":"GET","pathPrefix":"/elsewhere/tools.git"}`
		gitBound  = `{"method":"GET","host":"github.com","pathPrefix":"/elsewhere/tools.git"}`
	)
	accounts := func(names ...string) func(*policyrev.Rows) {
		return func(rows *policyrev.Rows) {
			changeScope(t, rows, decisionRead, func(g *policy.GitHubBlock) { g.Accounts = names })
		}
	}
	for _, tc := range []struct {
		name, value, hosts, accounts string
		rows                         []string
		own                          bool // rowFixtureOf
		change                       func(*policyrev.Rows)
		exit                         int
		unreachable                  []int
		variant                      string
	}{
		{name: "left out and named", value: "installations", rows: []string{served, unserved}, unreachable: []int{1}},
		{name: "its served sibling is asked", value: "installations", rows: []string{served, unserved}, change: forbidOn("acme/widgets"), exit: 1, unreachable: []int{1}, variant: "allow[0]"},
		{name: "the converted side serves the account", value: "installations", rows: []string{served, unserved}, change: accounts("acme", "elsewhere"), exit: 1, variant: "allow[1]"},
		{name: "today's side serves the account", value: "installations", accounts: `["acme","elsewhere"]`, rows: []string{served, unserved}, change: accounts("acme"), exit: 1, variant: "allow[1]"},
		{name: "the converted rules lost the row", value: "installations", rows: []string{served, unserved}, change: withRows(t, served), exit: 3},
		{name: "no other row", value: "installations", rows: []string{unserved}, exit: 3, unreachable: []int{0}},
		{name: "a git path is asked on the API host", value: "installations", hosts: bothHosts, rows: []string{served, gitShaped}},
		{name: "a git path is asked on the API host, and forbidden", value: "installations", hosts: bothHosts, rows: []string{served, gitShaped}, change: forbidOn("acme/widgets"), exit: 1, variant: "allow[1]"},
		{name: "a git path on the git host alone", value: "installations", hosts: bothHosts, own: true, rows: []string{served, gitBound}, unreachable: []int{1}},
		{name: "a grant of one token is asked", value: "token", rows: []string{served, unserved}},
		{name: "a grant of one token is asked, and forbidden", value: "token", rows: []string{served, unserved}, change: forbidOn("elsewhere/tools"), exit: 1, variant: "allow[1]"},
		{name: "a path with no repository is asked", value: "installations", rows: []string{served, `{"method":"GET","pathPrefix":"/repos/elsewhere"}`}, change: forbidOn("acme/widgets"), exit: 1, variant: "allow[1]"},
		{name: "a path that ends with a slash is asked", value: "installations", rows: []string{served, `{"method":"GET","pathPrefix":"/repos/elsewhere/"}`}, change: forbidOn("acme/widgets"), exit: 1, variant: "allow[1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hosts, listed := tc.hosts, tc.accounts
			if hosts == "" {
				hosts = apiHostOnly
			}
			if listed == "" {
				listed = `["acme"]`
			}
			report := requestGateReport(t, rowFixtureOf(t, tc.own, tc.value, hosts, listed, "", tc.rows...), tc.change, rowOwner)
			var named []int
			for _, row := range report.UnreachableRows {
				if row.Profile != decisionRead || row.Reason == "" || strings.Contains(row.Reason, "elsewhere") {
					t.Errorf("the row is named as %+v", row)
				}
				named = append(named, row.Row)
			}
			if report.ExitCode() != tc.exit || !slices.Equal(named, tc.unreachable) {
				t.Fatalf("exit %d and rows %v left out, want %d and %v; differences %+v, unknown %q", report.ExitCode(), named, tc.exit, tc.unreachable, report.Differences, report.Unknown)
			}
			if tc.variant != "" {
				wantVariant(t, report, tc.variant)
			}
		})
	}
}

// One repository of two is not evidence for the other.
func TestCedarQuestionsWantEachRepository(t *testing.T) {
	var q cedarQuestions
	for _, tc := range []struct {
		asked, named []string
		want         bool
	}{
		{nil, []string{"acme/widgets"}, false},
		{[]string{"acme/widgets"}, []string{"acme/widgets", "acme/gadgets"}, false},
		{[]string{"acme/widgets", "acme/gadgets"}, []string{"Acme/Gadgets", "acme/widgets"}, true},
		{[]string{"acme/widgets"}, nil, false},
		{[]string{""}, nil, true},
	} {
		for _, repository := range tc.asked {
			q.add(repository)
		}
		if got := q.take(tc.named); got != tc.want {
			t.Errorf("asked about %q, a request for %q: reached %t, want %t", tc.asked, tc.named, got, tc.want)
		}
	}
}

// TestRequestGateAsksWithEachKindOfGrant: a person's grant can meet a forbid that the grant of today's
// settings does not.
func TestRequestGateAsksWithEachKindOfGrant(t *testing.T) {
	for _, tc := range []struct {
		name, tier, asks string
		tags             map[string]string
		variant          string
	}{
		{"where the judge decides today", policy.TierHuman, bob, map[string]string{policy.TagJudge: "600"}, "without a judge "},
		{"where the App is served at once today", policy.TierAgent, decisionOwner, nil, "withheld "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, tc.tier, tc.tags, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
			in.JudgeEnabled = true
			asks := policy.Requester{Person: true, Operator: tc.asks}
			if untouched := requestGateReport(t, in, nil, asks); untouched.ExitCode() != 0 {
				t.Fatalf("the conversion as it is: %+v, unknown %q", untouched.Differences, untouched.Unknown)
			}
			report := requestGateReport(t, in, func(rows *policyrev.Rows) {
				rows.Policies = append(rows.Policies, forbidRepository(decisionRead, "acme/widgets", ` && context.decision == "person"`))
			}, asks)
			if report.ExitCode() != 1 || !slices.ContainsFunc(report.Differences, func(d Difference) bool { return strings.HasPrefix(d.Case.Variant, tc.variant) }) {
				t.Fatalf("no difference of a variant %q: %+v", tc.variant, report.Differences)
			}
		})
	}
}
