package machine

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

func TestARestrictedMemberCanDenyTheirOwnMachineLogin(t *testing.T) {
	const guest = "guest@outside.example"
	svc := newFixture(t)
	code, err := openLogin(t, svc, signMachineLogin(t, guest, "guest-host", ""))
	if err != nil {
		t.Fatalf("open the login for %s: %v", guest, err)
	}
	ctx := t.Context()
	view, err := svc.LookupByCode(ctx, code)
	if err != nil {
		t.Fatalf("read the login: %v", err)
	}

	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{guest: projectaccess.MemberRestricted})
	dispatch.SetDown(true)
	svc.Enroll.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	state, _, err := svc.ApplyDecision(ctx, view.RecordID, false, guest, code, store.IssuerSubject{}, nil, nil)
	if err != nil || state != "denied" {
		t.Fatalf("deny own login: state %q, error %v; want denied", state, err)
	}
	if n := dispatch.Calls(); n != 0 {
		t.Errorf("deny own login made %d Dispatch requests; want none", n)
	}
}
