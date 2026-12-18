package requests

import (
	"context"
	"crypto/ecdsa"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// TestAUserDataReleaseMintsForTheSessionsPerson: a userdata secret shared at agent tier with the
// operator and another person on its list is granted at once to each one's own session, and each
// release hands the minter the person that session acts for, lowercased as the policy compares a
// login, so each token is that person's own. A service's pod acts for no person: the list does
// not name it, so its request is denied before any grant, and the minter is asked nothing for it.
func TestAUserDataReleaseMintsForTheSessionsPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, operatorSession, operatorKey, _ := newFixture(t)
	secret := policytest.TypeSecret("USER_DATA", policy.OwnerShared, policy.TierAgent, policy.TypeUserData, policytest.TypeValue(policy.TypeUserData))
	secret.Tags[policy.TagRequesters] = fixtureOperator + " " + otherPerson
	retag(t, m, secret)
	var mu sync.Mutex
	var asked []string
	m.Minters = map[string]Minter{policy.TypeUserData: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, req.Person)
		return secrets.Minted{Value: "token-of-" + req.Person}, nil
	}}

	// The other person's machine login carries their address as they signed in, in mixed case.
	otherSession, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new("Alice@Example.com"), nil)
	for _, who := range []struct {
		name, enrollment, person string
		key                      *ecdsa.PrivateKey
	}{
		{"the operator's session", operatorSession, fixtureOperator, operatorKey},
		{"another person's session", otherSession, otherPerson, otherKey},
	} {
		req, err := m.Create(ctx, who.enrollment, signRequest(t, m, who.key, "read my user data", "USER_DATA"), "")
		if err != nil || req.State != "granted" || req.GrantID == nil {
			t.Fatalf("Create(%s, USER_DATA) = %+v, %v; want an automatic grant", who.name, req, err)
		}
		release, err := m.Values(ctx, *req.GrantID, who.enrollment, ReleaseCall{})
		if err != nil || release.Values["USER_DATA"] != "token-of-"+who.person {
			t.Fatalf("Values(%s) = %v, %v; want the token of %s", who.name, release.Values, err, who.person)
		}
	}
	if len(asked) != 2 || asked[0] != fixtureOperator || asked[1] != otherPerson {
		t.Fatalf("the minter was asked for %q, want the operator and then the other person, each lowercased", asked)
	}

	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
	req, err := m.Create(ctx, pod, signRequest(t, m, podKey, "read user data", "USER_DATA"), "")
	if err != nil || req.State != "denied" || req.GrantID != nil {
		t.Fatalf("Create(a service's pod, USER_DATA) = %+v, %v; want it denied with no grant", req, err)
	}
	if want := "USER_DATA: " + policy.ReasonRequesterNotListed; req.Detail == nil || *req.Detail != want {
		t.Fatalf("the pod's denial reads %v, want %q", req.Detail, want)
	}
	if len(asked) != 2 {
		t.Fatalf("the minter was asked %d times after the pod's request, want still 2", len(asked))
	}
}
