package policygate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/wire"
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
	if r.ExitCode() != 0 || r.Sources[appOperationsRoute] != 18 {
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
	const outsider = "google:policy-gate-outsider@example.invalid"
	widened := operationReport(t, in, func(rows *policyrev.Rows) {
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{
			ID: "control/app-operation-outsider", Effect: "permit", Credentials: []string{"FIRST_APP"},
			Text: `permit (principal == Workload::"` + outsider + `", action == Action::"app-operation", ` +
				`resource == Profile::"` + boundProfile + `") when { context.decision == "automatic" };`,
		})
	})
	if widened.ExitCode() != 1 || !slices.ContainsFunc(widened.Differences, func(d Difference) bool {
		return d.Case.Principal == outsider && strings.HasSuffix(d.Before, "APP_REPOSITORY_NOT_PERMITTED none") &&
			strings.HasPrefix(d.After, "503 APP_BINDING_MISMATCH")
	}) {
		t.Fatalf("Cedar admitting an account the old side refuses went unreported: exit %d, %+v", widened.ExitCode(), widened.Differences)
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
