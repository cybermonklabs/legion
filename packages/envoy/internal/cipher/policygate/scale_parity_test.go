package policygate

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghselect"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func TestTransportWorkersPreserveSerialSelection(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP", "SECOND_APP")
	change, err := cedarconvert.Convert(in.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := cedarpolicy.NewSnapshot(1, change.Put)
	if err != nil {
		t.Fatal(err)
	}
	var principals []policy.Requester
	for i := range 35 {
		p := selectionRequester
		p.Holder = fmt.Sprintf("recorded:%d", i)
		p.Restricted = i%3 == 0
		if i%3 == 1 {
			p.Operator = "outside@example.invalid"
		}
		principals = append(principals, p)
	}
	evaluate := func(req ghselect.Request, principal policy.Requester) selectionAnswer {
		return selectionResult(ghselect.Decide(snapshot, principal, nil, req))
	}
	actual, serial := make([]selectionAnswer, len(principals)), make([]selectionAnswer, len(principals))
	parallelBatch, closeWorkers := transportWorkers(principals, actual, 3, evaluate)
	defer closeWorkers()
	serialBatch, _ := transportWorkers(principals, serial, 1, evaluate)
	for _, repo := range []string{"widgets", "outsider"} {
		r := ghselect.Request{Host: "api.github.com", Method: "GET", Path: "/repos/acme/" + repo + "/pulls", Repositories: []string{"acme/" + repo}, Resolved: true}
		serialBatch(r)
		parallelBatch(r)
		if !reflect.DeepEqual(actual, serial) {
			t.Fatalf("%s: parallel results differ from the serial comparison", repo)
		}
		if repo == "widgets" && (len(serial[2].apps) != 2 || len(serial[0].apps) != 0 || len(serial[1].apps) != 0) {
			t.Fatalf("mixed fixture did not give distinct cases: %+v", serial[:3])
		}
	}
}

func TestGatePrincipalDeduplicationPreservesWorkloadIdentity(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP")
	in.Principals = []policy.Requester{
		{Person: true, Holder: "person-copy-a", Operator: selectionOwner},
		{Person: true, Holder: "person-copy-b", Operator: selectionOwner},
		{Holder: "workload-a", Operator: selectionOwner},
		{Holder: "workload-b", Operator: selectionOwner},
	}
	report, err := Run(t.Context(), in, false)
	if err != nil || report.ExitCode() != 0 {
		t.Fatalf("principal fixture exit %d: %v", report.ExitCode(), err)
	}
	change, err := cedarconvert.Convert(in.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	principals := gatePrincipals(t.Context(), in, change.Put, &report)
	for _, tc := range []struct {
		holder  string
		present bool
	}{
		{"person-copy-a", true}, {"person-copy-b", false}, {"workload-a", true}, {"workload-b", true},
	} {
		if got := slices.ContainsFunc(principals, func(p policy.Requester) bool { return p.Holder == tc.holder }); got != tc.present {
			t.Errorf("principal %s: present = %t, want %t", tc.holder, got, tc.present)
		}
	}
}

func TestScopedPermissionControlMatchesFullComparison(t *testing.T) {
	in := selectionFixture(t, "FIRST_APP", "SECOND_APP")
	principals := []policy.Requester{selectionRequester, {Holder: "outsider"}, {Holder: "restricted", Restricted: true}}
	baseline := selectionReport(t, in, nil, principals...)
	if len(baseline.Differences) != 0 || len(baseline.Multiple) == 0 {
		t.Fatalf("fixture needs competing Apps without a difference: %+v", baseline.Sources)
	}
	widen := func(rows *policyrev.Rows) {
		for i, row := range rows.Policies {
			if len(row.Credentials) == 1 && row.Credentials[0] == "FIRST_APP" && strings.Contains(row.ID, "/select/") {
				if text := raisePermission(row.Text, ""); text != row.Text {
					rows.Policies[i].Text = text
					return
				}
			}
		}
		t.Fatal("no selection permission to raise")
	}
	full := selectionReport(t, in, widen, principals...)
	in.controlCredential, in.controlSelection = "FIRST_APP", policy.ActionUse
	scoped := selectionReport(t, in, widen, principals...)
	if len(full.Differences) == 0 || !reflect.DeepEqual(scoped.Differences, full.Differences) {
		t.Fatalf("scoped diff (%d differences) does not match full diff (%d differences)", len(scoped.Differences), len(full.Differences))
	}
	if scoped.Sources["GitHub transport cases"] >= full.Sources["GitHub transport cases"] {
		t.Fatalf("scoped pass did not reduce cases: %d >= %d", scoped.Sources["GitHub transport cases"], full.Sources["GitHub transport cases"])
	}
}
