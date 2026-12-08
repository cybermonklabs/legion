package requests

import (
	"crypto/ecdsa"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// TestAPersonsGrantListHoldsOnlyTheGrantsThatPersonApprovedOrHolds writes each kind of grant
// through the machine and compares two full members' exact grant-id sets. Personal and group
// approvals, including the judge's personal approval, and current sessions establish a
// relationship. Anyone-approved service grants and automatic grants of sessions that act for
// nobody establish none. Former pod operators keep only grants they or their groups approved;
// revoked and expired grants never appear. Empty and sentinel logins receive nothing.
func TestAPersonsGrantListHoldsOnlyTheGrantsThatPersonApprovedOrHolds(t *testing.T) {
	t.Parallel()
	m, own, ownKey := newJudgeFixture(t)
	retag(t, m,
		policytest.Secret("A_KEY", fixtureOperator, policy.TierHuman, "a-v1"),
		policytest.Secret("GROUP_KEY", approversForm, policy.TierHuman, "group-v1"),
		policytest.Secret("BOTH_GROUP_KEY", record.GroupPrefix+"both@example.com", policy.TierHuman, "both-v1"))
	withSharedToken(t, m)
	directory := withGroupApprovers(t, m, fixtureOperator)
	directory.Set("both@example.com", fixtureOperator, otherPerson)
	stand := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"INFRA": publicTeam,
	}, map[string]string{fixtureOperator: projectaccess.MemberFull, otherPerson: projectaccess.MemberFull})
	m.Projects = projectaccess.New(stand.URL, stand.Account, nil)

	service := func(kind string) (string, *ecdsa.PrivateKey) {
		t.Helper()
		return newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, kind+"-"+t.Name())
	}
	// Each id keeps its kind in diagnostics, so restoring either removed SQL arm identifies
	// the actual newly exposed grant rather than merely changing a count.
	kinds := map[string]string{}
	var wantA, wantB []string
	remember := func(id, kind string, a, b bool) {
		t.Helper()
		if _, exists := kinds[id]; exists {
			t.Fatalf("%s reused grant %s (%s); each kind must have its own grant", kind, id, kinds[id])
		}
		kinds[id] = kind
		if a {
			wantA = append(wantA, id)
		}
		if b {
			wantB = append(wantB, id)
		}
	}

	pod, key := service("approved-by-A")
	_, approvedA := approvedGrant(t, m, testAudience, pod, key, fixtureOperator, "A_KEY")
	remember(approvedA, "approved by A on a session of neither person", true, false)
	pod, key = service("group-A")
	_, groupA := approvedGrant(t, m, testAudience, pod, key, fixtureOperator, "GROUP_KEY")
	remember(groupA, "approved by a group listing only A", true, false)
	pod, key = service("group-both")
	_, both := approvedGrant(t, m, testAudience, pod, key, fixtureOperator, "BOTH_GROUP_KEY")
	remember(both, "approved by a group listing A and B", true, true)
	pod, key = service("judged-for-A")
	judgedA := judgedGrant(t, m, pod, key, 600, "DEEL_API_KEY")
	requireGrantApprover(t, m, judgedA, fixtureOperator)
	remember(judgedA, "judged for A under the key's policy", true, false)
	_, automaticA := grantOf(t, m, own, ownKey, "A's own work", "AUTO_TOKEN")
	remember(automaticA, "automatic on A's current session", true, false)

	pod, key = service("judged-anyone")
	anyone := judgedGrant(t, m, pod, key, 600, "SHARED_KEY")
	requireGrantApprover(t, m, anyone, record.AnyoneApprover)
	remember(anyone, "anyone-approved judged shared grant on a service pod", false, false)
	if release, err := m.Values(t.Context(), anyone, pod, ReleaseCall{}); err != nil || releasedValue(release, "SHARED_KEY") == "" {
		t.Fatalf("the holder of anyone-approved grant %s releases %+v, %v; want its shared secret", anyone, release, err)
	}
	pod, key = service("automatic-service")
	_, automaticService := grantOf(t, m, pod, key, "service work", "SERVICE_KEY")
	remember(automaticService, "automatic on a service pod with no operator", false, false)
	if release, err := m.Values(t.Context(), automaticService, pod, ReleaseCall{}); err != nil || releasedValue(release, "SERVICE_KEY") == "" {
		t.Fatalf("the holder of automatic service grant %s releases %+v, %v; want its service secret", automaticService, release, err)
	}

	m.PodOperators = map[string]string{samisPod.account: samisPod.person}
	formerPod, formerKey := samisPod.enroll(t, m.Store, "formerly-mapped-"+t.Name())
	_, formerAuto := grantOf(t, m, formerPod, formerKey, "shared work before the mapping is removed", sharedToken)
	_, formerApproved := approvedGrant(t, m, testAudience, formerPod, formerKey, fixtureOperator, "A_KEY")
	_, formerGroup := approvedGrant(t, m, testAudience, formerPod, formerKey, fixtureOperator, "GROUP_KEY")
	delete(m.PodOperators, samisPod.account)
	remember(formerAuto, "automatic on A's formerly mapped person pod", false, false)
	remember(formerApproved, "approved by A on A's formerly mapped person pod", true, false)
	remember(formerGroup, "approved by A's group on A's formerly mapped person pod", true, false)

	pod, key = service("approved-by-B")
	_, approvedB := approvedGrant(t, m, testAudience, pod, key, otherPerson, "ALICE_KEY")
	remember(approvedB, "approved by B on a service session", false, true)
	_, heldByA := approvedGrant(t, m, testAudience, own, ownKey, otherPerson, "ALICE_KEY")
	remember(heldByA, "approved by B but held on A's current session", true, true)

	pod, key = service("revoked")
	_, revoked := approvedGrant(t, m, testAudience, pod, key, fixtureOperator, "A_KEY")
	if err := m.RevokeByApprover(t.Context(), revoked, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("revoke A's grant %s: %v", revoked, err)
	}
	remember(revoked, "revoked grant approved by A", false, false)
	pod, key = service("expired")
	expiredRequest, err := m.Create(t.Context(), pod, signRequestFor(t, m, key, 120, "A_KEY"), "")
	if err != nil {
		t.Fatalf("create the grant to expire: %v", err)
	}
	expired := approveAsPerson(t, m, expiredRequest)
	age(t, m, expired, 24*time.Hour)
	remember(expired, "expired grant approved by A", false, false)

	for _, who := range []struct {
		login string
		want  []string
	}{{fixtureOperator, wantA}, {otherPerson, wantB}, {"", nil}, {record.AnyoneApprover, nil}} {
		got := approverGrants(t, m, who.login)
		slices.Sort(got)
		slices.Sort(who.want)
		var missing, unexpected []string
		for _, id := range got {
			if !slices.Contains(who.want, id) {
				unexpected = append(unexpected, fmt.Sprintf("%s (%s)", id, kinds[id]))
			}
		}
		for _, id := range who.want {
			if !slices.Contains(got, id) {
				missing = append(missing, fmt.Sprintf("%s (%s)", id, kinds[id]))
			}
		}
		if !slices.Equal(got, who.want) {
			t.Errorf("GrantsForApprover(%q): unexpected %v; missing %v; got ids %v, want ids %v", who.login, unexpected, missing, got, who.want)
		}
	}
}
