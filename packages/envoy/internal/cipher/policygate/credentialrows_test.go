package policygate

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestGateCatchesEachChangedFieldOfAnAppsRow changes one field of the converted App's row at a
// time. The names cover every field the row has.
func TestGateCatchesEachChangedFieldOfAnAppsRow(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProject: "PRIVATE"}, policytest.ProfilesFile(decisionProfile))
	compare := func(t *testing.T, change func(*policyrev.CredentialRow)) Report {
		t.Helper()
		rows := decisionRows(t, in)
		if change != nil {
			change(&rows.Credentials[0])
		}
		report := Report{Sources: map[string]Count{}}
		if err := compareCredentialRows(t.Context(), in, decisionSnapshot(t, rows), nil, &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	if report := compare(t, nil); len(report.Differences) != 0 || report.Sources["credential rows"] != 1 {
		t.Fatalf("baseline over %v: %+v", report.Sources, report.Differences)
	}
	// Every row of this conversion is of one kind, and compareAuthorityDecisions compares the owner.
	covered := map[string]bool{"kind": true, "owner": true}
	for field, change := range map[string]func(*policyrev.CredentialRow){
		"store_id":         func(r *policyrev.CredentialRow) { r.StoreID = "another-app" },
		"tier":             func(r *policyrev.CredentialRow) { r.Attributes.Tier = policy.TierHuman },
		"admin":            func(r *policyrev.CredentialRow) { r.Attributes.Admin = true },
		"project":          func(r *policyrev.CredentialRow) { r.Attributes.Project = "" },
		"project_channels": func(r *policyrev.CredentialRow) { r.Attributes.ProjectChannels = policy.ProjectChannelsSlack },
		"proxied":          func(r *policyrev.CredentialRow) { r.Attributes.Proxied = true },
		"accounts":         func(r *policyrev.CredentialRow) { r.Attributes.Accounts = []string{"acme", "other"} },
		"app_id":           func(r *policyrev.CredentialRow) { r.Attributes.AppID = "999" },
		"legacy": func(r *policyrev.CredentialRow) {
			r.Attributes.Legacy[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
		},
	} {
		covered[field] = true
		t.Run(field, func(t *testing.T) {
			report := compare(t, change)
			if got := variantsOf(report, "decisions"); report.ExitCode() != 1 || !slices.Equal(got, []string{"credential " + field}) {
				t.Fatalf("exit %d, differences %v; a changed field of the App's row is no difference, want credential %s alone", report.ExitCode(), got, field)
			}
		})
	}
	attributes := reflect.TypeFor[policyrev.CredentialAttributes]()
	for i := range attributes.NumField() {
		if field, _, _ := strings.Cut(attributes.Field(i).Tag.Get("json"), ","); !covered[field] {
			t.Errorf("no case changes an App's %s", field)
		}
	}
}
