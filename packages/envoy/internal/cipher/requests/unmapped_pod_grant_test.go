package requests

import (
	"crypto/ecdsa"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// TestAnUnmappedPersonsPodNamesNoOperatorOnItsGrant: the exemption that lets a grant's operator
// list and end it whatever Dispatch answers (namedOnGrant) reads the person the enrollment that
// holds it acts for (operatorOf), not the operator column alone. dave's pod enrolls while
// BROKER_POD_OPERATORS maps its account to dave, so its row names dave as its operator. The same
// account is also mapped by BROKER_EXCHANGE_ACCOUNTS to the private project PRIV for carol. Once
// the setting drops the account, the pod acts for no person and names PRIV through that entry
// (credentialProjects), and it is granted PRIV_HUMAN, which carol approves. dave is on no list of
// PRIV, so the grant is hidden from him as from any outsider: it is not on his Live grants, and
// his revoke answers as an unknown grant's does and ends nothing. carol, its approver, still lists
// it.
func TestAnUnmappedPersonsPodNamesNoOperatorOnItsGrant(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	dave := personPod{person: "dave@example.com", service: "person-dave", account: "system:serviceaccount:people:dave"}
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: dave.account, Project: privProject, Person: insider}})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	m.Exchange = set
	m.Persons.PodOperators = map[string]string{dave.account: dave.person}
	pod, key := dave.enroll(t, m.Store, "pod-dave-unmapped")
	delete(m.Persons.PodOperators, dave.account)

	req, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "after the setting dropped the account", "PRIV_HUMAN"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(PRIV_HUMAN) from the unmapped pod = %+v, %v; want it pending carol's approval", req, err)
	}
	dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, insider)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision by %s = %+v, %v; want a grant", insider, dec, err)
	}
	grantID := dec.GrantID
	var operator *string
	if err := m.Store.Pool.QueryRow(t.Context(), `select e.operator from grants g join enrollments e on e.id=g.enrollment_id where g.id=$1`, grantID).Scan(&operator); err != nil || deref(operator) != dave.person {
		t.Fatalf("the grant's enrollment names operator %q, %v; want %s, so the row only cannot decide it", deref(operator), err, dave.person)
	}

	listed := func(login string) bool {
		t.Helper()
		grants, err := m.GrantsForApprover(t.Context(), login)
		if err != nil {
			t.Fatalf("GrantsForApprover(%s): %v", login, err)
		}
		return slices.ContainsFunc(grants, func(g ApproverGrant) bool { return g.GrantID == grantID })
	}
	if !listed(insider) {
		t.Errorf("carol, the grant's approver, does not list grant %s", grantID)
	}
	if listed(dave.person) {
		t.Errorf("dave, on no list of PRIV, lists grant %s of the pod that no longer acts for him", grantID)
	}
	if err := m.RevokeByApprover(t.Context(), grantID, dave.person, record.HumanActor(dave.person)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("dave's revoke of grant %s = %v; want the answer an unknown grant gets (pgx.ErrNoRows)", grantID, err)
	}
	var revoked bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, grantID).Scan(&revoked); err != nil || revoked {
		t.Fatalf("grant %s revoked = %v, %v after dave's refused revoke; want it still live", grantID, revoked, err)
	}

	// The control: once BROKER_POD_OPERATORS maps the account to dave again, the pod acts for
	// dave, so the grant names him as its operator and he keeps the exemption, though PRIV does
	// not list him: he lists the grant and ends it.
	m.Persons.PodOperators[dave.account] = dave.person
	if !listed(dave.person) {
		t.Errorf("dave, whose pod the setting maps to him again, does not list grant %s", grantID)
	}
	if err := m.RevokeByApprover(t.Context(), grantID, dave.person, record.HumanActor(dave.person)); err != nil {
		t.Errorf("dave's revoke of grant %s once the setting maps the pod to him again = %v; want it ended", grantID, err)
	}
	requireRevokedBy(t, m, grantID, dave.person)
}

// TestAnUnmappedPersonsPodsFormerPersonNeitherListsNorRevokesAnothersGrant: the public project
// TEAM does not hide the grant from dave, but the pod no longer acts for him and he did not approve
// it, so his list omits it. Revocation by id still reads operatorOf in its transaction: dave's
// revoke is refused ErrNotApprover, leaving the grant live and withholding nothing. Its approver
// still lists and ends it.
func TestAnUnmappedPersonsPodsFormerPersonNeitherListsNorRevokesAnothersGrant(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	dave := personPod{person: "dave@example.com", service: "person-dave", account: "system:serviceaccount:people:dave"}
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: dave.account, Project: teamProject, Person: insider}})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	m.Exchange = set
	m.Persons.PodOperators = map[string]string{dave.account: dave.person}
	pod, key := dave.enroll(t, m.Store, "pod-dave-visible")
	delete(m.Persons.PodOperators, dave.account)

	req, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "deploy the billing service", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) from the unmapped pod = %+v, %v; want it pending its owner's approval", req, err)
	}
	dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision by %s = %+v, %v; want a grant", fixtureOperator, dec, err)
	}
	grantID := dec.GrantID
	grants, err := m.GrantsForApprover(t.Context(), dave.person)
	if err != nil || len(grants) != 0 {
		t.Fatalf("GrantsForApprover(%s) = %+v, %v; want no grant, including another person's approved grant %s on the formerly mapped pod", dave.person, grants, err, grantID)
	}
	if listed := approverGrants(t, m, fixtureOperator); !slices.Equal(listed, []string{grantID}) {
		t.Fatalf("GrantsForApprover(%s) = %v; want only the grant %s they approved on the formerly mapped pod", fixtureOperator, listed, grantID)
	}
	if err := m.RevokeByApprover(t.Context(), grantID, dave.person, record.HumanActor(dave.person)); !errors.Is(err, ErrNotApprover) {
		t.Errorf("dave's revoke of grant %s, which he may see but neither approved nor holds as operator = %v; want ErrNotApprover", grantID, err)
	}
	requireGrantLive(t, m, grantID)
	var withheld int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from withheld_secrets where enrollment_id=$1`, pod).Scan(&withheld); err != nil || withheld != 0 {
		t.Errorf("names withheld from the pod = %d, %v; want none", withheld, err)
	}
	if err := m.RevokeByApprover(t.Context(), grantID, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Errorf("the approver's revoke of grant %s = %v; want it ended", grantID, err)
	}
	requireRevokedBy(t, m, grantID, fixtureOperator)
}

// TestAPodsAutomaticGrantIsListedOnlyToItsCurrentPerson: an automatic grant names no approver,
// so only a current-session relationship lists it. A service pod and a formerly mapped person's
// pod act for nobody and appear on nobody's list, even for members of their private project.
// A mapped person's pod appears only on its person's list. Each pod names its project through
// BROKER_EXCHANGE_ACCOUNTS.
func TestAPodsAutomaticGrantIsListedOnlyToItsCurrentPerson(t *testing.T) {
	t.Parallel()
	const dave = "dave@example.com"
	everyone := []string{dave, fixtureOperator, insider, otherPerson, outsider}
	for _, c := range []struct {
		name            string
		pod             string
		project, secret string
		mapped          bool
		wantListedTo    []string
	}{
		{name: "a service's pod, of PRIV", pod: "service", project: privProject, secret: "PRIV_KEY"},
		{name: "an unmapped person's pod, of PRIV", pod: "person", project: privProject, secret: "PRIV_KEY"},
		{name: "a mapped person's pod, of public TEAM", pod: "person", project: teamProject, secret: "SLACK_TOKEN", mapped: true, wantListedTo: []string{dave}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			var pod string
			var key *ecdsa.PrivateKey
			if c.pod == "person" {
				p := personPod{person: dave, service: "person-dave", account: "system:serviceaccount:people:dave"}
				set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: p.account, Project: c.project, Person: insider}})
				if err != nil {
					t.Fatal(err)
				}
				m.Exchange = set
				m.Persons.PodOperators = map[string]string{p.account: p.person}
				pod, key = p.enroll(t, m.Store, "pod-dave-"+c.secret)
				if !c.mapped {
					delete(m.Persons.PodOperators, p.account)
				}
			} else {
				set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: fixtureSubject, Project: c.project, Person: insider}})
				if err != nil {
					t.Fatal(err)
				}
				m.Exchange = set
				pod, key = newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-svc-"+c.secret)
			}
			_, grantID := grantOf(t, m, pod, key, "use the pod's secret", c.secret)
			for _, who := range everyone {
				var want []string
				if slices.Contains(c.wantListedTo, who) {
					want = []string{grantID}
				}
				if listed := approverGrants(t, m, who); !slices.Equal(listed, want) {
					t.Errorf("GrantsForApprover(%s) = %v; want %v for %s grant %s", who, listed, want, c.secret, grantID)
				}
			}
		})
	}
}
