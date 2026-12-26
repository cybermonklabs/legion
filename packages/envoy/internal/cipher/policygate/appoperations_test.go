package policygate

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const boundProfile = "FIRST_APP.app-operations.dispatch"

func operationFixture(t *testing.T, appID string) Inputs {
	t.Helper()
	in := requestFixture(t, "FIRST_APP")
	in.APIAccounts = map[string][]string{"dispatch": {"ns:dispatch", "ns:peer"}}
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: "FIRST_APP", AppID: appID}}
	in.Legacy.Repositories = map[string][]string{"ns:dispatch": {"acme/widgets"}, "ns:peer": {"acme/gadgets"}}
	return in
}

func operationReport(t *testing.T, in Inputs, mutate func(*policyrev.Rows)) Report {
	t.Helper()
	rows := decisionRows(t, in)
	if mutate != nil {
		mutate(&rows)
	}
	report := Report{Sources: map[string]Count{}}
	if err := compareAppOperations(t.Context(), in, decisionSnapshot(t, rows), nil, &report); err != nil {
		t.Fatal(err)
	}
	report.checkCounts()
	return report
}

// operationOutsiders is the gate's own outsider principals for this fixture, and the reads it
// makes about each: a kind a caller can be must be an account the route's caller lookup could
// hold, and a kind it cannot be must be a spelling that lookup refuses. Both answers come from
// the parser BROKER_API_ACCOUNTS is read with, so a change in either blocks the run here too.
func operationOutsiders(t *testing.T, in Inputs) []operationPrincipal {
	t.Helper()
	report := Report{Sources: map[string]Count{}}
	known := map[string]bool{}
	for _, accounts := range in.APIAccounts {
		for _, account := range accounts {
			known[account] = true
		}
	}
	out := appOutsiders(in, decisionRows(t, in), known, &report)
	if len(report.Differences) != 0 || len(report.Unknown) != 0 {
		t.Fatalf("outsiders: %+v, %v", report.Differences, report.Unknown)
	}
	return out
}

func operationOutsider(t *testing.T, in Inputs, kind string) operationPrincipal {
	t.Helper()
	for _, p := range operationOutsiders(t, in) {
		if p.kind == kind {
			return p
		}
	}
	t.Fatalf("no outsider principal of kind %s", kind)
	return operationPrincipal{}
}

// plantAppOperationPermit admits holder on the bound profile. An app-operation request carries no
// Person and no Service entity (cedarpolicy/entities.go), so a principal of any kind stands in a
// policy as the Workload of its holder, which is how a widening for one would be written.
func plantAppOperationPermit(holder string) func(*policyrev.Rows) {
	return func(rows *policyrev.Rows) {
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{
			ID: "control/app-operation-outsider", Effect: "permit", Credentials: []string{"FIRST_APP"},
			Text: `permit (principal == Workload::` + strconv.Quote(holder) + `, action == Action::"app-operation", ` +
				`resource == Profile::"` + boundProfile + `") when { context.decision == "automatic" };`,
		})
	}
}

func TestAppOperationEnumeratesOperationsAndNamedProfiles(t *testing.T) {
	in := operationFixture(t, "321")
	if r := operationReport(t, in, nil); r.ExitCode() != 0 {
		t.Fatalf("operation baseline: %+v", r)
	}
	r := operationReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil })
	seen := map[string]map[string]bool{}
	for _, d := range r.Differences {
		c := d.Case
		if c.Profile != boundProfile || !strings.HasPrefix(d.Before, "allow FIRST_APP") || !strings.HasSuffix(d.After, "none") {
			t.Fatalf("wrong operation decision: %+v", d)
		}
		if seen[c.Principal] == nil {
			seen[c.Principal] = map[string]bool{}
		}
		seen[c.Principal][c.Operation] = true
	}
	for _, a := range []string{"ns:dispatch", "ns:peer"} {
		if len(seen[a]) != 7 || !seen[a][wire.AppOperationGetApp] || !seen[a][wire.AppOperationGetRepositoryInstallation] {
			t.Fatalf("bound operation census = %v", seen)
		}
	}
}

func TestAppOperationChecksFixedRefusals(t *testing.T) {
	in := operationFixture(t, "321")
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"legion-daemond": {Source: "FIRST_APP", AppID: "321"}}
	in.APIAccounts = map[string][]string{"legion-daemond": {"ns:daemon"}}
	r := operationReport(t, in, nil)
	if r.ExitCode() != 0 || r.Sources[appOperationsRoute] != 45 {
		t.Fatalf("fixed refusals disagree or did not run: %+v", r)
	}
}

func TestAppOperationChecksConfiguredUnboundAccount(t *testing.T) {
	in := operationFixture(t, "321")
	in.APIAccounts["legion-daemond"] = []string{"ns:unbound"}
	if r := operationReport(t, in, nil); r.ExitCode() != 0 || len(r.ExpectedDifferences) != 0 {
		t.Fatalf("unbound-caller response counted as a policy difference: %+v", r)
	}
	r := operationReport(t, in, func(rows *policyrev.Rows) {
		for i := range rows.Policies {
			p := &rows.Policies[i]
			if strings.Contains(p.Text, `Action::"app-operation"`) {
				p.Text = strings.ReplaceAll(p.Text, `Workload::"ns:dispatch"`, `Workload::"ns:unbound"`)
			}
		}
	})
	if !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Case.Principal == "ns:unbound" && d.Case.Operation == wire.AppOperationGetApp && d.Case.Variant == "outside-account" && strings.HasPrefix(d.After, "allow FIRST_APP")
	}) {
		t.Fatalf("widened unbound account escaped: %+v", r)
	}
}

// Just outside the route stands one principal of each kind the converter can write, and the route
// refuses each where it looks its caller up, before the handler reads a body or a binding. The
// gate still asks the converted policy about each, so a permit naming one is reported rather than
// left behind the refusal that comes first.
func TestAppOperationComparesAnOutsiderOfEachKind(t *testing.T) {
	in := operationFixture(t, "321")
	base := operationReport(t, in, nil)
	if base.ExitCode() != 0 {
		t.Fatalf("baseline: %+v", base)
	}
	if want := Count(len(boot.AccountForms())); base.Sources["app-operations outsider rules"] != want {
		t.Fatalf("outsider workloads cover %d of the %d account forms this build reads: %+v", base.Sources["app-operations outsider rules"], want, base.Sources)
	}
	kinds := map[string]bool{}
	for _, p := range operationOutsiders(t, in) {
		kinds[p.kind] = true
		if base.Sources["app-operations outsiders/"+p.kind] == 0 {
			t.Fatalf("no case compared for an outsider %s: %+v", p.kind, base.Sources)
		}
		widened := operationReport(t, in, plantAppOperationPermit(p.account))
		if widened.ExitCode() != 1 || !slices.ContainsFunc(widened.Differences, func(d Difference) bool {
			return d.Gate == appOperationsRoute && d.Case.Principal == p.account && d.Case.Variant == outsiderVariant(p.kind) &&
				d.Before == "403 ACCOUNT_NOT_LISTED" && strings.HasPrefix(d.After, "allow FIRST_APP")
		}) {
			t.Fatalf("a policy admitting the outsider %s %s went unreported: exit %d, %+v", p.kind, p.account, widened.ExitCode(), widened.Differences)
		}
	}
	for _, kind := range principalKinds {
		if !kinds[kind] {
			t.Fatalf("no outsider principal of kind %s: %v", kind, kinds)
		}
	}
	// The near miss: the same permit for a principal no case compares leaves the run quiet, so
	// each difference above is its outsider's own and not the plant's.
	if quiet := operationReport(t, in, plantAppOperationPermit("policy-gate:named-by-no-case")); quiet.ExitCode() != 0 || len(quiet.Differences) != 0 {
		t.Fatalf("a permit naming no compared principal was reported: %+v", quiet)
	}
}

// A kind the census names and this route compares no case of must fail something. The route's own
// case count cannot show it, since a kind that contributes nothing lowers what the route expects
// and what it counts alike, so the kinds themselves are counted.
func TestAppOperationReportsAKindItComparesNothingOf(t *testing.T) {
	in := operationFixture(t, "321")
	kinds := principalKinds
	t.Cleanup(func() { principalKinds = kinds })
	principalKinds = append(slices.Clone(kinds), "Fleet")
	r := operationReport(t, in, nil)
	if !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Gate == appOperationsRoute && d.Case.Principal == "Fleet" && d.After == "no case compared"
	}) {
		t.Fatalf("a kind with no outsider passed the route: exit %d, %+v", r.ExitCode(), r.Differences)
	}
	if !slices.ContainsFunc(r.Unknown, func(u string) bool { return strings.Contains(u, "Fleet") }) {
		t.Fatalf("the outsider the gate could name none of was not reported as a missing population: %v", r.Unknown)
	}
	principalKinds = kinds
	if quiet := operationReport(t, in, nil); quiet.ExitCode() != 0 {
		t.Fatalf("the kinds the gate does name must pass: %+v", quiet)
	}
}

// The determination this route's per-kind cases rest on, read from the serving path: an account is
// a ServiceAccount subject or a Google service account and nothing else, so a person's login and a
// service's name are accounts of no form and BROKER_API_ACCOUNTS can never name them, which is
// where the route refuses a caller of those kinds — before it reads a body or a binding.
func TestAppOperationOutsidersAreSpellingsTheCallerLookupDecides(t *testing.T) {
	in := operationFixture(t, "321")
	for _, p := range operationOutsiders(t, in) {
		_, err := config.ParseAccount("BROKER_API_ACCOUNTS", p.account, p.account)
		if appOperationCallerKinds[p.kind] != (err == nil) {
			t.Fatalf("outsider %s of kind %s: the account parser answered %v, and an App-operation caller of that kind is %t",
				p.account, p.kind, err, appOperationCallerKinds[p.kind])
		}
	}
	// The control, in both directions: the same parser reads the account a listed caller holds,
	// and refuses a person's own address, so the verdicts above are its and not this test's.
	const account, person = "system:serviceaccount:example:worker", "google:ada@example.com"
	if _, err := config.ParseAccount("BROKER_API_ACCOUNTS", account, account); err != nil {
		t.Fatalf("the account parser refused a ServiceAccount subject: %v", err)
	}
	if _, err := config.ParseAccount("BROKER_API_ACCOUNTS", person, person); err == nil {
		t.Fatal("the account parser read a person's own address as an account BROKER_API_ACCOUNTS can name")
	}
}

func TestAppOperationCatchesScopeAndAccountWidening(t *testing.T) {
	in := operationFixture(t, "321")
	for _, tc := range []struct {
		name, repo string
		mutate     func(string) string
	}{
		{"scope", "acme/outside-probe", func(text string) string {
			if strings.Contains(text, `Workload::"ns:dispatch"`) {
				return widenRepository(text, "")
			}
			return text
		}},
		{"account", "acme/gadgets", func(text string) string {
			return widenOperationPrincipal(text, "ns:peer", "ns:dispatch")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := operationReport(t, in, func(rows *policyrev.Rows) {
				for i := range rows.Policies {
					if strings.Contains(rows.Policies[i].Text, `Action::"app-operation"`) {
						rows.Policies[i].Text = tc.mutate(rows.Policies[i].Text)
					}
				}
			})
			if !slices.ContainsFunc(r.Differences, func(d Difference) bool {
				return d.Case.Principal == "ns:dispatch" && d.Case.Repository == tc.repo && strings.HasPrefix(d.After, "allow FIRST_APP")
			}) {
				t.Fatalf("widening escaped: %+v", r)
			}
		})
	}
}

func TestAppOperationPreservesTheBindingMismatch(t *testing.T) {
	in := operationFixture(t, "777")
	r := operationReport(t, in, func(rows *policyrev.Rows) {
		changeProfile(t, rows, boundProfile, func(p *policyrev.ProfileRow) { p.BindingAppID = "321" })
	})
	if len(r.Differences) == 0 {
		t.Fatal("changing the binding ID was not detected")
	}
	// 777 -> 321 changes the App ID the mapping declares, so the mapping is reported as data
	// beside the cases whose signing it changes. Each row is asserted for what it is, and
	// neither stands in for the other.
	bindings := 0
	for _, d := range r.Differences {
		if d.Case.Operation == "binding" {
			bindings++
			if d.Case.Profile != boundProfile || d.Before != "FIRST_APP:777:321" || d.After != "FIRST_APP:321:321" {
				t.Fatalf("misreported mapping: %+v", d)
			}
			continue
		}
		if !strings.Contains(d.Before, "APP_BINDING_MISMATCH") || !strings.HasPrefix(d.After, "allow FIRST_APP") {
			t.Fatalf("misclassified signing failure: %+v", d)
		}
	}
	if bindings != 1 {
		t.Fatalf("the changed mapping was reported %d times, want once", bindings)
	}
	if good := operationReport(t, in, nil); good.ExitCode() != 0 {
		t.Fatalf("intact mismatched binding: %+v", good)
	}
}

func TestAppOperationNoRepositoryAndMismatch(t *testing.T) {
	in := operationFixture(t, "777")
	r := operationReport(t, in, nil)
	if r.ExitCode() != 0 || r.ProfileCases["app-operations/"+boundProfile] == 0 {
		t.Fatalf("app-operation census: %+v", r)
	}
	r = operationReport(t, in, func(rows *policyrev.Rows) {
		changeProfile(t, rows, boundProfile, func(p *policyrev.ProfileRow) { p.BindingAppID = "321" })
	})
	var named, inside bool
	for _, d := range r.Differences {
		if d.Case.Principal != "ns:dispatch" {
			continue
		}
		if d.Case.Operation == wire.AppOperationGetApp && d.Case.Repository == "" && strings.HasPrefix(d.Before, "503 APP_BINDING_MISMATCH") {
			named = true
		}
		if d.Case.Repository == "acme/widgets" && strings.HasPrefix(d.Before, "503 APP_BINDING_MISMATCH") {
			inside = true
		}
		if d.Case.Repository == "acme/gadgets" || d.Case.Repository == "acme/outside-probe" {
			t.Fatalf("signing ran outside the binding scope: %+v", d)
		}
	}
	if !named || !inside {
		t.Fatalf("no mismatch witness for named or scoped operations: %+v", r)
	}
}

// A Cedar evaluation error is the absence of a decision, not a refusal: a policy that fails to
// evaluate on a case the old side already denies must still block the gate, while an ordinary
// refusal of that same case agrees with the old one.
func TestAppOperationEvaluationErrorNeverAgreesWithARefusal(t *testing.T) {
	in := operationFixture(t, "321")
	// acme/outside-probe is the repository probe of each bound account, which the old side
	// refuses for every caller: a difference here cannot come from the denial itself.
	const denied = `context.target has repository && context.target.repository == GitHubRepository::"acme/outside-probe"`
	plant := func(id, when string) func(*policyrev.Rows) {
		return func(rows *policyrev.Rows) {
			rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: id, Effect: "forbid",
				Text: `forbid(principal, action == Action::"app-operation", resource) when { ` + when + ` };`})
		}
	}
	quiet := operationReport(t, in, plant("control/app-operation-forbid", denied))
	if quiet.ExitCode() != 0 || len(quiet.Differences) != 0 {
		t.Fatalf("two refusals of an already-denied case must agree: %+v", quiet)
	}
	r := operationReport(t, in, plant("control/app-operation-fault", denied+" && (9223372036854775807 + 1) == 0"))
	if r.ExitCode() != 1 {
		t.Fatalf("a failing policy on an already-denied case did not block the gate: exit %d, %+v", r.ExitCode(), r)
	}
	if !slices.ContainsFunc(r.Differences, func(d Difference) bool {
		return d.Gate == appOperationsRoute && d.Case.Repository == "acme/outside-probe" &&
			strings.HasSuffix(d.Before, "APP_REPOSITORY_NOT_PERMITTED none") && strings.HasSuffix(d.After, "error")
	}) {
		t.Fatalf("no difference carries the evaluation error: %+v", r.Differences)
	}
}

// Policy admission is the question this gate asks, and a signing failure afterwards does not take
// it back. So a case one side admits and the other refuses by policy is a difference in both
// directions, however the admitted side then failed to sign.
func TestAppOperationComparesAdmissionBeforeSigning(t *testing.T) {
	// The binding names an App ID the deployment does not serve, so every admitted case ends in
	// 503 APP_BINDING_MISMATCH on the side that admitted it.
	in := operationFixture(t, "777")
	if quiet := operationReport(t, in, nil); quiet.ExitCode() != 0 || len(quiet.Differences) != 0 {
		t.Fatalf("an unchanged mismatched binding must stay quiet: %+v", quiet)
	}
	outsider := operationOutsider(t, in, "Workload").account
	widened := operationReport(t, in, plantAppOperationPermit(outsider))
	if widened.ExitCode() != 1 || !slices.ContainsFunc(widened.Differences, func(d Difference) bool {
		return d.Case.Principal == outsider && d.Before == "403 ACCOUNT_NOT_LISTED" &&
			strings.HasPrefix(d.After, "503 APP_BINDING_MISMATCH")
	}) {
		t.Fatalf("Cedar admitting an account the route's caller lookup refuses went unreported: exit %d, %+v", widened.ExitCode(), widened.Differences)
	}
	narrowed := operationReport(t, in, func(rows *policyrev.Rows) { rows.Policies = nil })
	if narrowed.ExitCode() != 1 || !slices.ContainsFunc(narrowed.Differences, func(d Difference) bool {
		return d.Case.Principal == "ns:dispatch" && strings.HasPrefix(d.Before, "503 APP_BINDING_MISMATCH") &&
			strings.HasSuffix(d.After, "APP_REPOSITORY_NOT_PERMITTED none")
	}) {
		t.Fatalf("Cedar refusing a case the old side admits went unreported: exit %d, %+v", narrowed.ExitCode(), narrowed.Differences)
	}
}

// The deliberate boundaries of that comparison, at the answers themselves.
func TestCompareAgreesOnRefusalsOfTheSameStage(t *testing.T) {
	for _, tc := range []struct {
		name           string
		before, after  routeAnswer
		wantDifference bool
	}{
		{"both admitted, each unable to sign for its own reason",
			signingAnswer("FIRST_APP", "777", ""), signingAnswer("FIRST_APP", "777", "321"), false},
		{"both refused by policy, for different reasons",
			routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none"), routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "forbid"), false},
		{"an unserved profile beside a policy refusal, neither admitted",
			routeRefusal(503, "APP_SOURCE_UNSERVED", ""), routeRefusal(403, "GITHUB_REQUEST_NOT_ALLOWED", "none"), false},
		{"admitted but unable to sign, beside a policy refusal",
			routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none"), signingAnswer("FIRST_APP", "777", "321"), true},
		{"both admitted and both signed with the same App",
			signingAnswer("FIRST_APP", "321", "321"), signingAnswer("FIRST_APP", "321", "321"), false},
		// The one pair stageNotAsked exists to quiet: the conversion owed this credential no
		// profile, so the converted side asked no policy and the legacy admission contradicts
		// nothing.
		{"admitted but unable to sign, beside a converted side never asked",
			signingAnswer("FIRST_APP", "777", ""), routeAnswer{status: 403, code: "APP_REPOSITORY_NOT_PERMITTED", reason: "none", stage: stageNotAsked}, false},
		// Only the converted side can carry the stage. A legacy side carrying it must not agree
		// with whatever stands beside it, so the predicate is no wider than its one producer.
		{"a legacy side marked never asked, beside a policy refusal",
			routeAnswer{status: 503, code: "APP_SOURCE_UNSERVED", stage: stageNotAsked}, routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := Report{}
			report.compare(appOperationsRoute, Case{}, tc.before, tc.after, false)
			if got := len(report.Differences) == 1; got != tc.wantDifference {
				t.Fatalf("difference = %t, want %t: %+v", got, tc.wantDifference, report.Differences)
			}
		})
	}
}

// The App-operation binding is configured data: the credential, the App ID the mapping declares
// and the App ID that credential is. No case comparison can see a change in the declared one,
// because signingAnswer's refusals carry neither field — with the mapping declaring 777, the
// conversion declaring 888 and the credential being 321, both sides answer the same
// 503 APP_BINDING_MISMATCH. So the mapping is compared before the cases, as data, whatever a
// request could sign.
func TestAppOperationComparesEachConfiguredBindingAsData(t *testing.T) {
	in := operationFixture(t, "777")
	if quiet := operationReport(t, in, nil); quiet.ExitCode() != 0 || len(quiet.Differences) != 0 {
		t.Fatalf("an unchanged mapping must stay quiet: %+v", quiet)
	}
	changed := operationReport(t, in, func(rows *policyrev.Rows) {
		changeProfile(t, rows, boundProfile, func(p *policyrev.ProfileRow) { p.BindingAppID = "888" })
	})
	if changed.ExitCode() != 1 || !slices.ContainsFunc(changed.Differences, func(d Difference) bool {
		return d.Case.Operation == "binding" && d.Case.Profile == boundProfile && d.Case.Principal == "" &&
			d.Before == "FIRST_APP:777:321" && d.After == "FIRST_APP:888:321"
	}) {
		t.Fatalf("a changed declared App ID went unreported: exit %d, %+v", changed.ExitCode(), changed.Differences)
	}
}

// A converted App-operation profile that no mapping configures is the same fact's other value: a
// binding that exists only after conversion. A source the conversion moved shows as the pair of
// rows, the configured mapping with no converted binding beside the converted profile with no
// configured mapping; the gate draws no correspondence between them.
func TestAppOperationReportsABindingNoMappingConfigures(t *testing.T) {
	in := operationFixture(t, "777")
	rows := decisionRows(t, in)
	in.Legacy.AppOperations = nil
	report := Report{Sources: map[string]Count{}}
	if err := compareAppOperations(t.Context(), in, decisionSnapshot(t, rows), nil, &report); err != nil {
		t.Fatal(err)
	}
	if report.ExitCode() != 1 || !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Case.Operation == "binding" && d.Case.Profile == boundProfile &&
			d.Before == "no configured mapping" && d.After == "FIRST_APP:777:321"
	}) {
		t.Fatalf("a converted binding no mapping configures went unreported: exit %d, %+v", report.ExitCode(), report.Differences)
	}
}

// An App the legacy policy refuses converts to a credential row alone, whatever the reason for
// the refusal, while the deployment can still configure an App-operation binding for it. That
// absent profile is no difference: the gate files the credential, and its reason decides where.
func TestAppOperationBindingOfAnUnservedAppIsAnExpectedOmission(t *testing.T) {
	const app = "FIRST_APP"
	for _, tc := range []struct {
		reason string
		filed  func(Report) bool
	}{
		{"owner-tag-missing", func(r Report) bool {
			return slices.ContainsFunc(r.Unserved, func(c Case) bool { return c.Credential == app && c.Before == "owner-tag-missing" })
		}},
		{policy.ReasonPendingValue, func(r Report) bool {
			return slices.Contains(r.Unknown, "GitHub App "+app+": "+policy.ReasonPendingValue)
		}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			in := operationFixture(t, "321")
			in.Set = policy.NewSet(nil)
			in.Unserved = map[string]string{app: tc.reason}
			delete(in.AppIDs, app)
			in.Served = func(string) bool { return false }
			report, err := Run(t.Context(), in, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Differences) != 0 || report.ProfileCases[appOperationsRoute+"/"+boundProfile] == 0 || !tc.filed(report) {
				t.Fatalf("exit %d, cases %v, differences %+v, unserved %+v, unknown %v", report.ExitCode(), report.ProfileCases, report.Differences, report.Unserved, report.Unknown)
			}
		})
	}
}

// Only the row the conversion promised excuses the omission. A credential row that is missing,
// carries an App ID, is served, or was never classified leaves the absent binding a difference.
func TestOnlyACredentialOnlyRowExcusesAnOmittedBinding(t *testing.T) {
	const app = "FIRST_APP"
	unserved := Inputs{Served: func(string) bool { return false }}
	unserved.Unserved = map[string]string{app: "owner-tag-missing"}
	served, unclassified := unserved, unserved
	served.Served = func(string) bool { return true }
	unclassified.Unserved = nil
	row := policyrev.CredentialRow{Name: app, Attributes: policyrev.CredentialAttributes{Kind: policy.TypeGitHubApp}}
	withID := row
	withID.Attributes.AppID = "321"
	for _, tc := range []struct {
		name string
		in   Inputs
		row  policyrev.CredentialRow
		want bool
	}{
		{"promised", unserved, row, true},
		{"missing row", unserved, policyrev.CredentialRow{}, false},
		{"App ID present", unserved, withID, false},
		{"served", served, row, false},
		{"not classified", unclassified, row, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			excused := isCredentialOnly(tc.in, tc.row)
			report := Report{}
			configuredBinding(tc.in, config.AppOperationBinding{Source: app, AppID: "321"}, boundProfile, policyrev.ProfileRow{}, nil, excused, &report)
			if excused != tc.want || (len(report.Differences) == 0) != tc.want {
				t.Fatalf("excused %t, want %t: %+v", excused, tc.want, report.Differences)
			}
		})
	}
}

// The refusal itself, driven through the route. This rig binds no App-operations executor, so a
// request that reached the handler answers 503 APP_OPERATIONS_UNBOUND: a 403 ACCOUNT_NOT_LISTED
// is the caller lookup refusing first, before the body, the caller's operation table and the
// binding. It wires no service login and no machine login either, and still answers, because the
// route reads nothing but the accounts BROKER_API_ACCOUNTS names. The listed caller at the end is
// the control that answers the other way: it reaches the handler, so a 403 above is this route's
// own refusal of that caller and not a rig that refuses everything.
func TestAppOperationRouteRefusesAnOutsiderOfEachKindBeforeItsBinding(t *testing.T) {
	const audience = "policy-gate-app-operations"
	const listedAccount = "system:serviceaccount:example-ns:example-dispatch"
	// The account a service runs as, which is the credential a service presents to any route.
	const serviceAccount = "system:serviceaccount:example-ns:example-service"
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "policy-gate-pod-key")
	pods, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: cluster.URL()}}, WaitArm: testwait.BoundArm(t)})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	directory := oidctest.New(t)
	directoryKey := directory.PublishKey(t, "policy-gate-google-key")
	keys, err := oidc.NewKeys(t.Context(), directory.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	machines, err := google.New(google.Config{Issuer: directory.URL(), Keys: keys, Audience: audience})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	dispatch, known := api.AccountFor("dispatch")
	if !known {
		t.Fatal("this broker knows no caller named dispatch")
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	api.Register(mux, api.Deps{
		PublicURL:   server.URL,
		APIAccounts: map[identity.Account]api.Account{{Kind: kubernetes.Kind, Address: listedAccount}: dispatch},
		Callers:     []identity.CallerVerifier{pods.CallerVerifier([]string{audience}), machines.CallerVerifier([]string{audience})},
		Proof:       &proof.Verifier{Skew: time.Minute},
	})
	// A Kubernetes caller's account is the subject its token names; a Google caller's is the
	// verified email, which is how a person's own token would reach this route.
	podToken := func(subject string) string {
		claims := cluster.Claims(subject, audience)
		claims["iat"], claims["exp"] = time.Now().Add(-time.Second).Unix(), time.Now().Add(time.Hour).Unix()
		return cluster.Mint(t, clusterKey, claims)
	}
	googleToken := func(address string) string {
		claims := directory.Claims("sub-"+address, audience)
		claims["iat"], claims["exp"] = time.Now().Add(-time.Second).Unix(), time.Now().Add(time.Hour).Unix()
		claims["email"], claims["email_verified"] = address, true
		return directory.Mint(t, directoryKey, claims)
	}
	ask := func(token string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/github/app-operations",
			strings.NewReader(`{"operation":"`+wire.AppOperationGetApp+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		answered, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("POST /v1/github/app-operations: %v", err)
		}
		defer answered.Body.Close()
		body, err := io.ReadAll(answered.Body)
		if err != nil {
			t.Fatal(err)
		}
		return answered.StatusCode, string(body)
	}
	type caller struct{ kind, what, token string }
	var callers []caller
	for _, p := range operationOutsiders(t, operationFixture(t, "321")) {
		switch p.kind {
		case "Person":
			// The gate's person in no group, presenting the credential a person holds.
			callers = append(callers, caller{p.kind, "a person's own Google identity token", googleToken(strings.TrimPrefix(p.account, "person:"))})
		case "Service":
			callers = append(callers, caller{p.kind, "the token of the account a service runs as", podToken(serviceAccount)})
		default:
			if address, tagged := strings.CutPrefix(p.account, "google:"); tagged {
				callers = append(callers, caller{p.kind, "a Google identity token for " + address, googleToken(address)})
				continue
			}
			callers = append(callers, caller{p.kind, "a ServiceAccount token for " + p.account, podToken(p.account)})
		}
	}
	kinds := map[string]bool{}
	for _, c := range callers {
		kinds[c.kind] = true
		status, body := ask(c.token)
		if status != http.StatusForbidden || !strings.Contains(body, "ACCOUNT_NOT_LISTED") {
			t.Fatalf("%s: %s answered %d %s, want 403 ACCOUNT_NOT_LISTED before the binding", c.kind, c.what, status, body)
		}
	}
	for _, kind := range principalKinds {
		if !kinds[kind] {
			t.Fatalf("no outsider of kind %s reached the route: %v", kind, kinds)
		}
	}
	if status, body := ask(podToken(listedAccount)); status != http.StatusServiceUnavailable || !strings.Contains(body, "APP_OPERATIONS_UNBOUND") {
		t.Fatalf("the listed caller answered %d %s, want the handler's 503 APP_OPERATIONS_UNBOUND", status, body)
	}
}
