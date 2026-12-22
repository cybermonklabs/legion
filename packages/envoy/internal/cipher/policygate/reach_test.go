package policygate

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const decisionAccount = "google:fixture@example.iam.gserviceaccount.com"

func bindDecisionAppOperation(in *Inputs) {
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{decisionService: {Source: decisionApp, AppID: "123456"}}
	in.APIAccounts = map[string][]string{decisionService: {decisionAccount}}
	in.Legacy.Repositories = map[string][]string{decisionAccount: {"acme/widgets"}}
}

func TestReachEqualsTodaysAutomaticSet(t *testing.T) {
	stored := policytest.TypeSecret(decisionApp, decisionOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	stored.Tags[policy.TagGitHubOwners] = "acme"
	file := policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]}]`,
		`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","proxy":"github","github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"app"}}`)
	in := decisionFixtureFrom(t, stored, file)
	owner := policy.Requester{Person: true, Operator: decisionOwner}
	account := policy.Requester{Holder: decisionAccount}
	outsider := policy.Requester{Holder: "unknown"}
	restricted := policy.Requester{Holder: decisionAccount, Restricted: true}
	if d, err := in.Set.Evaluate(decisionRead, owner); err != nil || d.Outcome != policy.Automatic {
		t.Fatalf("legacy does not admit value-app fixture: %+v (%v)", d, err)
	}
	bindDecisionAppOperation(&in)
	rows := decisionRows(t, in)
	principals := []policy.Requester{owner, account, outsider, restricted}
	var report Report
	if err := compareReach(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil || len(report.Differences) != 0 {
		t.Fatalf("baseline: differences %+v (%v)", report.Differences, err)
	}
	rows.Policies = slices.DeleteFunc(rows.Policies, func(p policyrev.PolicyRow) bool {
		return p.ID == "converted/EXAMPLE_APP/app-operation/example-service/1" || p.ID == "converted/EXAMPLE_APP/app-operation-named/example-service/1"
	})
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/unseen", Effect: "permit", Text: `permit (principal == Workload::"unknown", action == Action::"use", resource == Credential::"EXAMPLE_APP") when { context.decision == "automatic" };`})
	if err := compareReach(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Differences) != 2 {
		t.Fatalf("want one lost bound App and one gained outsider App, got %+v", report.Differences)
	}
	if report.Differences[0].Case.Credential != decisionApp || report.Differences[1].Case.Credential != decisionApp || report.Differences[0].Before == report.Differences[1].Before {
		t.Fatalf("not opposing reach differences for %s: %+v", decisionApp, report.Differences)
	}
}

func TestValueRefusedCredentialUnservedOnBothSides(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile))
	in.Legacy.FieldSecrets = []string{decisionApp}
	in.Legacy.FieldRequesters = []string{decisionService}
	bindDecisionAppOperation(&in)
	rows := decisionRows(t, in)
	if len(rows.Credentials) != 1 || rows.Credentials[0].Name != decisionApp {
		t.Fatalf("KMS App did not convert: %+v", rows.Credentials)
	}
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/unserved", Effect: "permit", Text: `permit (principal, action == Action::"use", resource == Credential::"EXAMPLE_APP") when { context.decision == "automatic" };`})
	principals := []policy.Requester{{Holder: "anonymous"}, {Holder: decisionAccount}, {Holder: "service", Service: decisionService}}
	snapshot := decisionSnapshot(t, rows)
	var report Report
	if err := compareReach(t.Context(), in, snapshot, principals, &report); err != nil || len(report.Differences) == 0 {
		t.Fatalf("the control must be visible while the credential is served: %+v (%v)", report.Differences, err)
	}
	in.Served = func(string) bool { return false }
	report = Report{}
	if err := compareReach(t.Context(), in, snapshot, principals, &report); err != nil {
		t.Fatal(err)
	}
	if err := compareDecisions(t.Context(), in, snapshot, principals, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Differences) != 0 {
		t.Fatalf("unserved KMS App leaked into the gates: %+v", report.Differences)
	}
}
