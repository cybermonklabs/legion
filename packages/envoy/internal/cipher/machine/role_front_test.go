package machine

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/rolefront"
)

func TestUnderAnEnforcingFrontAPersonsPodLogsInOnlyWithItsRolesHeader(t *testing.T) {
	svc, _, _ := podPersonFixture(t)
	now := time.Now()
	svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{Subject: podAccount, PodUID: podUID, Issuer: podIssuer, IssuedAt: now, Expiry: now.Add(10 * time.Minute)}}
	front, err := rolefront.Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	read := func(values ...string) context.Context {
		h := http.Header{}
		for _, value := range values {
			h.Add(rolefront.SubjectRolesHeader, value)
		}
		return identity.WithFrontRoles(context.Background(), identity.ReadFrontRoles(front, h, rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader))
	}
	verified, err := svc.VerifyServiceToken(read(""), podToken(podAccount))
	if err != nil || verified.Person != adaPerson || verified.Service != podperson.LoginService {
		t.Fatalf("VerifyServiceToken(ada's pod, an empty roles header) = %+v, %v; want ada's pod under %s", verified, err, podperson.LoginService)
	}
	for _, c := range []struct {
		what   string
		values []string
		want   error
	}{
		{what: "no roles header", want: rolefront.ErrMissing},
		{what: "the roles header twice", values: []string{"", ""}, want: rolefront.ErrRepeated},
		{what: "an entry that is no group address", values: []string{"not an address"}, want: rolefront.ErrMalformed},
	} {
		if _, err := svc.VerifyServiceToken(read(c.values...), podToken(podAccount)); !errors.Is(err, identity.ErrRoleRefused) || !errors.Is(err, c.want) {
			t.Errorf("VerifyServiceToken(ada's pod, %s) = %v, want %v before the roster is asked: the front sets an empty header", c.what, err, c.want)
		}
	}
}
