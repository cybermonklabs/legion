package policygate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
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
	for _, d := range r.Differences {
		if !strings.Contains(d.Before, "APP_BINDING_MISMATCH") || !strings.HasPrefix(d.After, "allow FIRST_APP") {
			t.Fatalf("misclassified signing failure: %+v", d)
		}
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
