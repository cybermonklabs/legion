package policygate

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func TestRequestWorkersPreserveSerialDecisions(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	change, err := cedarconvert.Convert(in.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := cedarpolicy.NewSnapshot(1, change.Put)
	if err != nil {
		t.Fatal(err)
	}
	var grants []requestGrant
	for i := range 35 {
		p := requestPrincipal
		p.Holder = fmt.Sprintf("recorded:%d", i)
		p.Restricted = i%3 == 0
		if i%3 == 1 {
			p.Operator = "outside@example.invalid"
		}
		grants = append(grants, requestGrant{p, ghrequest.Grant{Name: "FIRST_APP_READ", Kind: policy.Automatic}})
	}
	p := requestProfile{name: "FIRST_APP_READ", source: "FIRST_APP", appID: "321", scope: in.Set.Secrets["FIRST_APP_READ"].Profile.GitHub}
	evaluate := func(c requestCase, g requestGrant) routeAnswer {
		return newProxyAdmits(p, c, snapshot, g.principal, nil, g.grant, ghrequest.Decider{})
	}
	actual, serial := make([]routeAnswer, len(grants)), make([]routeAnswer, len(grants))
	parallelBatch, closeWorkers := requestWorkers(grants, actual, 3, evaluate)
	defer closeWorkers()
	serialBatch, _ := requestWorkers(grants, serial, 1, evaluate)
	for _, repo := range []string{"widgets", "outsider"} {
		c := requestCase{req: ghrequest.Request{APIHost: true, Host: "api.github.com", Method: "GET", Path: "/repos/acme/" + repo + "/pulls", Repositories: []string{"acme/" + repo}}, account: "acme"}
		serialBatch(c)
		parallelBatch(c)
		if !reflect.DeepEqual(actual, serial) {
			t.Fatalf("%s: parallel results differ", repo)
		}
		if serial[2].status != 200 || serial[0].status == 200 || serial[1].status == 200 {
			t.Fatalf("non-distinct fixture: %+v", serial[:3])
		}
	}
}

func TestGatePrincipalDeduplicationPreservesWorkloadIdentity(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	in.Principals = []policy.Requester{
		{Person: true, Holder: "person-copy-a", Operator: requestOwner},
		{Person: true, Holder: "person-copy-b", Operator: requestOwner},
		{Holder: "workload-a", Operator: requestOwner},
		{Holder: "workload-b", Operator: requestOwner},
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
		{"person:" + requestOwner, true}, {"person-copy-a", false}, {"person-copy-b", false}, {"workload-a", true}, {"workload-b", true},
	} {
		if got := slices.ContainsFunc(principals, func(p policy.Requester) bool { return p.Holder == tc.holder }); got != tc.present {
			t.Errorf("principal %s: present = %t, want %t", tc.holder, got, tc.present)
		}
	}
}
