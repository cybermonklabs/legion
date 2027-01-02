package requests

import (
	"context"
	"crypto/ecdsa"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// fixtureMachineAccount is the Google service account the machine below runs as, and
// fixtureMachineSubject the subject its credential is keyed by (the google provider's MachineSubject for a
// token minted on a Compute Engine instance, which names the instance and the machine's own
// key). Both are placeholders.
const (
	fixtureMachineAccount = "example-fleet@example-project.iam.gserviceaccount.com"
	fixtureMachineKey     = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	fixtureMachineSubject = fixtureMachineAccount + "@example-project/example-zone-a/1000000000000000001#" + fixtureMachineKey
)

// newMachineEnrollment inserts a live session enrollment under a launcher credential with no
// operator, service and the credential subject the exchange gives a machine: the row
// enroll.Service.Create writes for a machine's own session.
func newMachineEnrollment(t *testing.T, m *Machine, service, subject, runtimeID string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	id, key := insertEnrollment(t, m.Store, "session", runtimeID, nil, &service, &subject)
	return id, key
}

// TestAMachinesSessionIsItsFleetsAndNoPersons: the session a machine enrols reads the secrets
// its fleet's service owns and the shared agent-tier ones, and no person's — a person's secret
// is an approval request to that person, never an automatic grant, because the credential the
// exchange minted names no person whatever its fleet's entry says. A machine whose account
// BROKER_VM_SERVICES no longer binds to that service is nobody's, so even its service's secret
// is denied.
func TestAMachinesSessionIsItsFleetsAndNoPersons(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _, _, operator := newFixture(t)
	m.Exchange = fleetPolicy(t, google.GoogleEntry{Account: fixtureMachineAccount, Service: fixtureService})
	retag(t, m, policytest.Secret("SHARED_TOKEN", policy.OwnerShared, policy.TierAgent, "shared-token-v1"))
	machine, machineKey := newMachineEnrollment(t, m, fixtureService, fixtureMachineSubject, "machine-"+t.Name())

	for _, want := range []struct {
		name, secret, state, value string
	}{
		{name: "its fleet's own secret", secret: "SERVICE_KEY", state: "granted", value: "service-v1"},
		{name: "a shared agent-tier secret", secret: "SHARED_TOKEN", state: "granted", value: "shared-token-v1"},
	} {
		t.Run(want.name, func(t *testing.T) {
			granted, err := m.Create(ctx, fixturePrincipal(t, m, machine), signRequest(t, m, machineKey, "need it", want.secret), "")
			if err != nil || granted.State != want.state || granted.GrantID == nil {
				t.Fatalf("Create(a machine's session, %s) = %+v, %v; want %s at once", want.secret, granted, err, want.state)
			}
			if release, err := m.Values(ctx, *granted.GrantID, machine, ReleaseCall{}); err != nil || release.Values[want.secret] != want.value {
				t.Fatalf("Values(%s) = %v, %v; want it released", want.secret, release.Values, err)
			}
		})
	}

	t.Run("a person's agent-tier secret is that person's to approve", func(t *testing.T) {
		asked, err := m.Create(ctx, fixturePrincipal(t, m, machine), signRequest(t, m, machineKey, "need it", "AUTO_TOKEN"), "")
		if err != nil || asked.State != "pending" || asked.GrantID != nil {
			t.Fatalf("Create(a machine's session, AUTO_TOKEN) = %+v, %v; want it pending with no grant: %s owns it and no one has signed in on this machine", asked, err, operator)
		}
	})

	t.Run("an account the setting no longer binds is nobody's", func(t *testing.T) {
		m.Exchange = fleetPolicy(t)
		denied, err := m.Create(ctx, fixturePrincipal(t, m, machine), signRequest(t, m, machineKey, "need it again", "SERVICE_KEY"), "")
		if err != nil || denied.State != "denied" {
			t.Fatalf("Create(a machine whose account is no longer bound, SERVICE_KEY) = %+v, %v; want it denied", denied, err)
		}
	})
}

// The identity provider holds the machine accounts this process started with, and a switch replaces
// the policy without a restart. An account the new policy drops or moves must lose its service, and
// the project its entry names, from the switch on, not at the next restart. PRIV_KEY is shared, so
// the project alone decides it.
//
// Control: read the entry's project without asking which service the policy gives the account, and
// the dropped and the moved machine keep PRIV_KEY.
func TestAMachineLosesItsServiceAtTheSwitch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		next  map[string]string
		state string
	}{
		{"the next policy keeps the account", map[string]string{fixtureMachineAccount: fixtureService}, "granted"},
		{"the next policy drops the account", map[string]string{}, "denied"},
		{"the next policy moves the account", map[string]string{fixtureMachineAccount: "another-service"}, "denied"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			m.Exchange = fleetPolicy(t, google.GoogleEntry{Account: fixtureMachineAccount, Service: fixtureService, Project: privProject, Person: insider})
			machine, key := newMachineEnrollment(t, m, fixtureService, fixtureMachineSubject, "machine-"+t.Name())
			asks := func(when, want string) {
				t.Helper()
				for _, secret := range []string{"SERVICE_KEY", "PRIV_KEY"} {
					answer, err := m.Create(t.Context(), fixturePrincipal(t, m, machine), signRequest(t, m, key, "need it "+when, secret), "")
					if err != nil || answer.State != want {
						t.Fatalf("the machine's request for %s %s = %+v, %v; want %s", secret, when, answer, err, want)
					}
				}
			}
			loader := policytest.Loader(fixtureStore(m))
			loader.Configuration = *m.Policy.Get().Configuration()
			loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, policytest.ProfilesFile()), loader.Configuration.RegisteredServices...)
			loader.Attribution.Machines = row.next
			candidate, err := policy.NewCandidateOn(t.Context(), policytest.Bind(loader, m.Store), m.Clock)
			if err != nil {
				t.Fatalf("load the next policy: %v", err)
			}
			m.Policy.HoldCandidate(t.Context(), candidate, nil)
			asks("before the switch", "granted")
			if err := policytest.ActivateGeneration(t.Context(), loader, m.Store, m.Clock); err != nil {
				t.Fatalf("activate the next policy: %v", err)
			}
			asks("after the switch", row.state)
		})
	}
}

// TestAMachineSubjectReadsBackAsItsAccount guards the one reading the authority above turns on:
// the credential subject the exchange writes is what names the fleet's account.
// If this test fails because it is brittle, delete it.
func TestAMachineSubjectReadsBackAsItsAccount(t *testing.T) {
	t.Parallel()
	want := identity.Subject{Kind: identity.SubjectMachine, Account: identity.Account{Kind: google.Kind, Address: fixtureMachineAccount}, Principal: google.Principal(fixtureMachineAccount)}
	if got := identities(t).ReadSubject(fixtureMachineSubject); got != want {
		t.Fatalf("ReadSubject(%q) = %+v, want %+v", fixtureMachineSubject, got, want)
	}
}
