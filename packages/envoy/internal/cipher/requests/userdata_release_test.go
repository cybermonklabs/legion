package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAUserDataReleaseMintsForTheSessionsPerson: a userdata secret shared at agent tier with the
// operator and another person on its list is granted at once to each one's own session, and each
// release hands the minter the person that session acts for, lowercased as the policy compares a
// login, so each token is that person's own. A service's pod acts for no person: the list does
// not name it, so its request is denied before any grant, and the minter is asked nothing for it.
func TestAUserDataReleaseMintsForTheSessionsPerson(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	m, operatorSession, operatorKey, _ := newFixture(t)
	secret := policytest.TypeSecret("USER_DATA", policy.OwnerShared, policy.TierAgent, policy.TypeUserData, policytest.TypeValue(policy.TypeUserData))
	secret.Tags[policy.TagRequesters] = fixtureOperator + " " + otherPerson
	retag(t, m, secret)
	var mu sync.Mutex
	var asked []string
	m.Minters = map[string]TypeMinter{policy.TypeUserData: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, req.Person)
		return secrets.Minted{Value: "token-of-" + req.Person}, nil
	}}}

	// The other person's machine login carries their address as they signed in, in mixed case.
	otherSession, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new("Alice@Example.com"), nil)
	for _, who := range []struct {
		name, enrollment, person string
		key                      *ecdsa.PrivateKey
	}{
		{"the operator's session", operatorSession, fixtureOperator, operatorKey},
		{"another person's session", otherSession, otherPerson, otherKey},
	} {
		req, err := m.Create(ctx, fixturePrincipal(t, m, who.enrollment), signRequest(t, m, who.key, "read my user data", "USER_DATA"), "")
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

	noPerson, noPersonKey := newEnrollment(t, m.Store, "session", "machine-"+t.Name(), nil, nil)
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
	for _, who := range []struct {
		name, enrollment string
		key              *ecdsa.PrivateKey
	}{
		{"a machine session with no person", noPerson, noPersonKey},
		{"a service's pod", pod, podKey},
	} {
		req, err := m.Create(ctx, fixturePrincipal(t, m, who.enrollment), signRequest(t, m, who.key, "read user data", "USER_DATA"), "")
		if err != nil || req.State != "denied" || req.GrantID != nil {
			t.Fatalf("Create(%s, USER_DATA) = %+v, %v; want it denied with no grant", who.name, req, err)
		}
		if want := "USER_DATA: " + policy.ReasonRequesterNotListed; req.Detail == nil || *req.Detail != want {
			t.Fatalf("the denial reads %v, want %q", req.Detail, want)
		}
		if len(asked) != 2 {
			t.Fatalf("the minter was asked %d times after %s's request, want still 2", len(asked), who.name)
		}
	}
}

func TestUserDataReleasesKeepTheMappedPodsPerson(t *testing.T) {
	t.Parallel()
	for _, proxy := range []bool{false, true} {
		for _, change := range []string{"removed", "reassigned"} {
			name := "session/" + change
			if proxy {
				name = "proxy/" + change
			}
			t.Run(name, func(t *testing.T) {
				m, pod, key := newPersonPodFixture(t)
				secret := policytest.TypeSecret("USER_DATA", policy.OwnerShared, policy.TierAgent, policy.TypeUserData, policytest.TypeValue(policy.TypeUserData))
				secret.Tags[policy.TagRequesters] = fixtureOperator + " " + otherPerson
				if proxy {
					secret = policytest.Proxied(secret, "gcp")
				}
				retag(t, m, secret)
				if proxy {
					rollProfiles(t, m, policytest.KindsFile())
				}
				asked := 0
				m.Minters = map[string]TypeMinter{policy.TypeUserData: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					asked++
					if req.Person != fixtureOperator {
						t.Errorf("the minter received person %q, want %q", req.Person, fixtureOperator)
					}
					return secrets.Minted{Value: "token-of-" + req.Person}, nil
				}}}
				_, grantID := grantOf(t, m, pod, key, "read my user data", "USER_DATA")
				release := func() (string, error) {
					if proxy {
						values, _, err := m.AirlockValues(testwait.Context(t), grantID)
						return values["USER_DATA"].Slots[SlotValue], err
					}
					got, err := m.Values(testwait.Context(t), grantID, pod, ReleaseCall{})
					return got.Values["USER_DATA"], err
				}
				if token, err := release(); err != nil || token != "token-of-"+fixtureOperator {
					t.Fatalf("release before the mapping changes = %q, %v; want the original person's token", token, err)
				}
				switch change {
				case "removed":
					delete(m.Persons.PodOperators, samisPod.account)
				case "reassigned":
					m.Persons.PodOperators[samisPod.account] = otherPerson
				}
				if token, err := release(); token != "" || !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("release after the mapping is %s = %q, %v; want nothing and ErrGrantNotLive", change, token, err)
				}
				if asked != 1 {
					t.Fatalf("the minter was called %d times, want only the original release", asked)
				}
			})
		}
	}
}
