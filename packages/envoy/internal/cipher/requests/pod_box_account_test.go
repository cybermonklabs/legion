// pod_box_account_test.go drives a role's box account, a google-service-account profile whose
// podNamespaces lists the role's namespace, as a deployment serves it to its person pods: granted
// at once to a pod of that namespace that the pod person lookup admitted (podperson.Persons),
// refused to every other session, released to the pod as a placeholder alone, carried by the
// airlock on the hosts of its kind alone, and logged naming the person, the pod and the secret.
package requests

import (
	"context"
	"crypto/ecdsa"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	// boxAccountName is the role's box account: a google-service-account secret engineering's
	// roster group owns at agent tier, served by a profile of its own name whose podNamespaces
	// lists engineering alone.
	boxAccountName = "BOX_ENGINEERING"
	// boxEngineering and boxResearch are the roster groups of the two role namespaces, each of
	// which lists fixtureOperator, so the person's research pod is admitted as their pod too.
	boxEngineering = "engineering@example.com"
	boxResearch    = "research@example.com"
	// boxAccountToken is the access token the box account's minter answers: what the airlock puts
	// into a call, and what no release to the pod may carry.
	boxAccountToken = "ya29.box-engineering-access-token"
	// boxPodIssuer is the person pods' cluster, the one issuer of the rig.
	boxPodIssuer = "https://central.issuer.example"
)

// boxAccountHosts are the hosts the profile's proxy block binds the token to, sorted.
var boxAccountHosts = []string{"*.gke.goog", "*.googleapis.com", "*.pkg.dev", "tunnel.cloudproxy.app"}

// boxAccountFile is the profiles file a deployment of no kinds writes for the box account: its
// tier, its requesters and its podNamespaces, and a proxy block of the four hosts carrying the
// token in Authorization.
const boxAccountFile = `{"profiles": [{"name": "` + boxAccountName + `", "tier": "agent", "requesters": ["group:` + boxEngineering + `"],
  "podNamespaces": ["engineering"],
  "proxy": {"hosts": ["*.googleapis.com", "*.pkg.dev", "*.gke.goog", "tunnel.cloudproxy.app"], "headers": ["Authorization"]}}]}`

// newBoxAccountMachine is a broker serving boxAccountFile: the box account stored as a deployment
// stores it, one directory that both the policy's group rule and the pod person lookup read,
// engineering and research as the role namespaces of boxPodIssuer, samisPod's account mapped by
// BROKER_POD_OPERATORS, and a minter that answers boxAccountToken.
func newBoxAccountMachine(t *testing.T) *Machine {
	t.Helper()
	st := storetest.Open(t)
	local := memory.New(policytest.TypeSecret(boxAccountName, record.GroupPrefix+boxEngineering, policy.TierAgent,
		policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)))
	directory := groupstest.New()
	directory.Set(boxEngineering, fixtureOperator)
	directory.Set(boxResearch, fixtureOperator)
	loader := policytest.Loader(local, fixtureService)
	loader.Profiles = policytest.Profiles(t, boxAccountFile, fixtureService)
	loader.Groups = directory
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("policy.NewCurrent: %v", err)
	}
	if _, served := current.Get().Secrets[boxAccountName]; !served {
		t.Fatalf("the policy does not serve %s: refused %+v", boxAccountName, current.Get().Refused)
	}
	m := &Machine{
		Store:      st,
		Persons:    &enroll.Service{},
		Policy:     current,
		Secrets:    local,
		Groups:     directory,
		PendingTTL: 12 * time.Hour,
		Audience:   testAudience,
		Skew:       time.Minute,
		Replay:     replayer(st),
		Issuers:    []oidc.NamedIssuer{{Name: "central", URL: boxPodIssuer}},
		Minters: map[string]Minter{policy.TypeGoogleServiceAccount: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: boxAccountToken, Expires: time.Now().Add(time.Hour)}, nil
		}},
		AirlockProxyURL: testProxyURL,
		ProxyRoots:      func() string { return testCACertificate },
	}
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": boxEngineering, "research": boxResearch},
		Domain: "example.com", Groups: directory,
	}
	m.Persons.PodOperators = map[string]string{samisPod.account: samisPod.person}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, current)
	m.Chain.Groups = directory
	return m
}

// enrolRolePod enrols a pod of namespace's agent-session account, labelled for fixtureOperator, as the
// pod person lookup admits one, and answers its enrollment, its key and its UID.
func enrolRolePod(t *testing.T, m *Machine, namespace string) (string, *ecdsa.PrivateKey, string) {
	t.Helper()
	uid := namespace + "-pod-" + uuid.NewString()
	pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:" + namespace + ":" + podperson.SessionAccount}
	enr, key := pod.enrollAs(t, m.Store, uid, boxPodIssuer)
	return enr, key, uid
}

// askForBoxAccount signs a request for the box account as enrollment enr, for the hour its
// max-grant allows.
func askForBoxAccount(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) Request {
	t.Helper()
	req, err := m.Create(t.Context(), enr, signRequestFor(t, m, key, anHour, boxAccountName), "")
	if err != nil {
		t.Fatalf("Create(%s): %v", boxAccountName, err)
	}
	return req
}

// TestAnEngineeringPodIsGrantedTheBoxAccountAndNoOtherSessionIs: the box account is granted at
// once, with no approval, to fixtureOperator's pod of engineering, which the pod person lookup
// admitted. It is denied pod-namespace-not-listed, with no grant and nothing pending, to every
// other session of the same person: their research pod, which research's roster admits as theirs;
// their box session; and their pod of an account BROKER_POD_OPERATORS maps, which the lookup did
// not admit. A machine's own session, which acts for nobody, is denied the same way.
func TestAnEngineeringPodIsGrantedTheBoxAccountAndNoOtherSessionIs(t *testing.T) {
	t.Parallel()
	m := newBoxAccountMachine(t)
	pod, key, _ := enrolRolePod(t, m, "engineering")
	if granted := askForBoxAccount(t, m, pod, key); granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("%s from fixtureOperator's engineering pod = %+v; want it granted at once", boxAccountName, granted)
	}

	research, researchKey, _ := enrolRolePod(t, m, "research")
	box, boxKey := newEnrollment(t, m.Store, "session", "box-"+uuid.NewString(), new(fixtureOperator), nil)
	mapped, mappedKey := samisPod.enroll(t, m.Store, "pod-mapped-"+uuid.NewString())
	machine, machineKey := newEnrollment(t, m.Store, "session", "vm-"+uuid.NewString(), nil, new("machine:example-fleet/vm-1"))
	const want = boxAccountName + ": " + policy.ReasonPodNamespaceNotListed
	for _, row := range []struct {
		name string
		enr  string
		key  *ecdsa.PrivateKey
	}{
		{"fixtureOperator's research pod", research, researchKey},
		{"fixtureOperator's box session", box, boxKey},
		{"fixtureOperator's pod of an account BROKER_POD_OPERATORS maps", mapped, mappedKey},
		{"a machine's own session", machine, machineKey},
	} {
		denied := askForBoxAccount(t, m, row.enr, row.key)
		if denied.State != "denied" || denied.GrantID != nil || denied.RecordID != nil || denied.Detail == nil || *denied.Detail != want {
			t.Errorf("%s from %s = %+v; want it denied %q with no grant and no card", boxAccountName, row.name, denied, want)
		}
	}
}

// TestTheBoxAccountReachesAnEngineeringPodAsAPlaceholderOnItsKindsHostsAlone: a release of the
// pod's grant hands the pod no value of the box account, only a placeholder bound to the four hosts
// of its proxy block; the airlock's rules bind the name to those hosts, in Authorization, and to no
// other; and what the airlock reads for the grant, which it swaps in for the placeholder on those
// hosts, is the minted token.
func TestTheBoxAccountReachesAnEngineeringPodAsAPlaceholderOnItsKindsHostsAlone(t *testing.T) {
	t.Parallel()
	m := newBoxAccountMachine(t)
	pod, key, _ := enrolRolePod(t, m, "engineering")
	granted := askForBoxAccount(t, m, pod, key)
	if granted.GrantID == nil {
		t.Fatalf("%s from the engineering pod = %+v; want it granted", boxAccountName, granted)
	}
	release, err := m.Values(t.Context(), *granted.GrantID, pod, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values: %v", err)
	}
	holdsNothingOf(t, release, boxAccountToken)
	if _, released := release.Values[boxAccountName]; released {
		t.Fatalf("the release's values = %v; want no value of %s", release.Values, boxAccountName)
	}
	if release.Airlock == nil {
		t.Fatalf("the release carries no airlock; want %s held back as a placeholder", boxAccountName)
	}
	held, ok := release.Airlock.Names[boxAccountName]
	if !ok {
		t.Fatalf("the release's airlock names %v; want %s", release.Airlock.Names, boxAccountName)
	}
	wellFormed(t, "the placeholder of "+boxAccountName, held.Value)
	if hosts := slices.Sorted(slices.Values(held.Hosts)); !slices.Equal(hosts, boxAccountHosts) {
		t.Errorf("the release binds %s to %v; want %v", boxAccountName, hosts, boxAccountHosts)
	}

	rules := m.AirlockRules()
	i := slices.IndexFunc(rules.Names, func(b proxyrules.Binding) bool { return b.Name == boxAccountName })
	if i < 0 {
		t.Fatalf("the airlock's rules bind %v; want %s", rules.Names, boxAccountName)
	}
	kind := rules.Kind(rules.Names[i].Kind)
	if kind == nil {
		t.Fatalf("the airlock's rules hold no kind %q for %s", rules.Names[i].Kind, boxAccountName)
	}
	if hosts := slices.Sorted(slices.Values(kind.Hosts)); !slices.Equal(hosts, boxAccountHosts) {
		t.Errorf("the kind of %s binds %v; want %v", boxAccountName, hosts, boxAccountHosts)
	}
	if headers := kind.HeaderNames(); len(headers) != 1 || !strings.EqualFold(headers[0], "authorization") {
		t.Errorf("the kind of %s carries it in %v; want Authorization alone", boxAccountName, headers)
	}

	values, _, err := m.AirlockValues(t.Context(), *granted.GrantID)
	if err != nil {
		t.Fatalf("AirlockValues: %v", err)
	}
	if got := values[boxAccountName].Slots[SlotValue]; got != boxAccountToken {
		t.Fatalf("the airlock reads %s's value as %q; want the minted token", boxAccountName, got)
	}
}

// TestTheBoxAccountsGrantLineNamesThePersonThePodAndTheSecret: the grant-log line of the pod's
// grant names the person the pod acts for, the pod by its UID, and the box account with its
// decision.
func TestTheBoxAccountsGrantLineNamesThePersonThePodAndTheSecret(t *testing.T) {
	t.Parallel()
	m := newBoxAccountMachine(t)
	capture := captureRecords(m)
	pod, key, uid := enrolRolePod(t, m, "engineering")
	granted := askForBoxAccount(t, m, pod, key)
	if granted.GrantID == nil {
		t.Fatalf("%s from the engineering pod = %+v; want it granted", boxAccountName, granted)
	}
	line := lineFor(t, loggedLines(t, capture, store.GrantLogMessage), "request.created", granted.ID)
	if person := line.attrs["person"]; person != fixtureOperator {
		t.Errorf("the grant line's person = %v; want %s", person, fixtureOperator)
	}
	if session, _ := line.attrs["session"].(store.GrantLogSession); session.Kind != "pod" || session.RuntimeID != uid {
		t.Errorf("the grant line's session = %+v; want the pod %s", line.attrs["session"], uid)
	}
	want := []store.GrantLogSecret{{Name: boxAccountName, Decision: policy.Automatic}}
	if secrets, _ := line.attrs["secrets"].([]store.GrantLogSecret); !slices.Equal(secrets, want) || line.attrs["state"] != "granted" {
		t.Errorf("the grant line's secrets = %v and state %v; want %v granted", line.attrs["secrets"], line.attrs["state"], want)
	}
}
