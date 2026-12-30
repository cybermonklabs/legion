package requests

import (
	"crypto/ecdsa"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// rolePodRoster is the roster group of the role namespace the pod below runs in, and rolePodAccount
// the one account every person's pod of that namespace runs as.
const (
	rolePodRoster  = "engineering@example.com"
	rolePodAccount = "system:serviceaccount:engineering:agent-session"
)

// countingRoster is a set of group members (record.Groups) that counts its readings and answers a
// freshness of its own for each: reading i answers fresh[i], and every reading past the last
// answers the last. listed is its one answer about the person's membership, so freshness alone
// changes between the readings of one decision. It refuses any other group or login, since a
// reading of one of those would not be the reading under test.
type countingRoster struct {
	t      *testing.T
	listed bool
	fresh  []bool
	reads  int
}

func (r *countingRoster) Membership(group, login string) (listed, fresh bool) {
	r.t.Helper()
	if group != rolePodRoster || login != fixtureOperator {
		r.t.Fatalf("Membership(%q, %q); want the roster group %q of %s", group, login, rolePodRoster, fixtureOperator)
	}
	fresh = r.fresh[min(r.reads, len(r.fresh)-1)]
	r.reads++
	return r.listed, fresh
}

// rolePod is one person's pod of the role namespace engineering, enrolled for fixtureOperator
// while its roster listed them, with a live grant of AWS_KEY and that grant's proxy password.
type rolePod struct {
	m          *Machine
	roster     *countingRoster
	enrollment string
	principal  SessionPrincipal
	key        *ecdsa.PrivateKey
	grant      string
	password   string
}

// newRolePod enrols the pod, grants it AWS_KEY and releases the grant through the airlock, all
// while one fresh reading of the roster lists its person. Those two decisions, the request and the
// release, read the roster once each, which is the control that the reader below is the one the
// machine asks: a reader it never asked would answer no reading at all. It then sets the roster's
// answers to fresh and resets its count, so a test counts the readings of its own decisions alone.
func newRolePod(t *testing.T, fresh []bool, listed bool) rolePod {
	t.Helper()
	m, _, _, _ := newPlaceholderFixture(t, bound(rule("AWS_KEY", "aws")))
	retag(t, m, policytest.Secret("AWS_KEY", policy.OwnerShared, policy.TierAgent,
		`{"acc`+`ess_key_id":"AKI`+`AONE","sec`+`ret_acc`+`ess_key":"real-secret"}`))
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: "https://central.issuer.example"}}
	roster := &countingRoster{t: t, listed: true, fresh: []bool{true}}
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": rolePodRoster}, Domain: "example.com", Groups: roster,
	}
	pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: rolePodAccount}
	enrollment, key := pod.enroll(t, m.Store, "pod-"+t.Name())
	principal := fixturePrincipal(t, m, enrollment)
	roster.reads = 0
	request, err := m.Create(t.Context(), principal, signRequest(t, m, key, "carried by the airlock", "AWS_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(AWS_KEY) = %+v, %v; want a grant at once", request, err)
	}
	grant := *request.GrantID
	release, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{})
	if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
		t.Fatalf("Values(AWS_KEY) = %+v, %v; want a placeholder release for the pod", release, err)
	}
	if roster.reads != 2 {
		t.Fatalf("the request for AWS_KEY and its release read the roster %d times; want one reading each", roster.reads)
	}
	roster.listed = listed
	principal = fixturePrincipal(t, m, enrollment)
	roster.fresh, roster.reads = fresh, 0
	return rolePod{m: m, roster: roster, enrollment: enrollment, principal: principal, key: key, grant: grant, password: release.Airlock.ProxyPassword}
}

// rolePodDecisions are the decisions of the request machine that read whether the pod's roster
// admits its person: a request for a secret, a proxy connection opened with one of its grant's
// placeholders, and the proxy's read of every grant of its enrollment. Each answers the error of
// the decision, and fails the test where it is answered something other than its own grant. None
// of them verifies a caller's proof: the enroll service does that, outside this package, so the
// readings counted here are the decision's own.
var rolePodDecisions = map[string]func(t *testing.T, p rolePod) error{
	"a request for a secret": func(t *testing.T, p rolePod) error {
		t.Helper()
		request, err := p.m.Create(t.Context(), p.principal, signRequest(t, p.m, p.key, "the pod asks", "AUTO_TOKEN"), "")
		if err == nil && (request.State != "granted" || request.GrantID == nil) {
			t.Fatalf("Create(AUTO_TOKEN) = %+v; want it granted at once to the person the roster lists", request)
		}
		return err
	},
	"an airlock connection": func(t *testing.T, p rolePod) error {
		t.Helper()
		conn, err := p.m.AirlockConnection(t.Context(), p.password)
		if err == nil && conn.GrantID != p.grant {
			t.Fatalf("AirlockConnection = %+v; want the pod's grant %s", conn, p.grant)
		}
		return err
	},
	"the proxy's read of the enrollment's grants": func(t *testing.T, p rolePod) error {
		t.Helper()
		grants, err := p.m.ProxyGrantsOfEnrollment(t.Context(), p.enrollment, "", []string{"AWS_KEY"})
		if err == nil && (len(grants) != 1 || grants[0].GrantID != p.grant) {
			t.Fatalf("ProxyGrantsOfEnrollment = %v; want the pod's grant %s alone", grantIDs(grants), p.grant)
		}
		return err
	},
}

// TestARolePodDecisionReadsItsRosterOnce: each decision above reads the roster group exactly once,
// and answers from that one reading. A roster with no fresh read is podperson.ErrRosterUnavailable,
// which the proxy answers 503 and which ends no grant; a fresh read that lists the person is the
// decision the pod asked for. The freshness that follows within the decision changes neither: the
// reading the decision took is its answer. The decision after it reads the roster again, so a
// group that went stale refuses the next decision and one read afresh admits it.
func TestARolePodDecisionReadsItsRosterOnce(t *testing.T) {
	t.Parallel()
	for name, decide := range rolePodDecisions {
		for _, readings := range []struct {
			name  string
			fresh []bool
		}{
			{name: "stale, then fresh", fresh: []bool{false, true}},
			{name: "fresh, then stale", fresh: []bool{true, false}},
			{name: "fresh throughout", fresh: []bool{true}},
			{name: "stale throughout", fresh: []bool{false}},
		} {
			t.Run(name+"/"+readings.name, func(t *testing.T) {
				t.Parallel()
				pod := newRolePod(t, readings.fresh, true)
				for decision := range 2 {
					err := decide(t, pod)
					fresh := readings.fresh[min(decision, len(readings.fresh)-1)]
					switch {
					case fresh && err != nil:
						t.Fatalf("decision %d, whose reading of the roster is fresh: %v; want it answered", decision, err)
					case !fresh && !errors.Is(err, podperson.ErrRosterUnavailable):
						t.Fatalf("decision %d, whose reading of the roster is stale: %v; want podperson.ErrRosterUnavailable", decision, err)
					case !fresh && errors.Is(err, ErrGrantNotLive):
						t.Fatalf("decision %d, whose reading of the roster is stale: %v; want a refusal that ends no grant", decision, err)
					}
					if pod.roster.reads != decision+1 {
						t.Fatalf("after decision %d the roster was read %d times; want one reading per decision", decision, pod.roster.reads)
					}
				}
				requireRolePodGrantLive(t, pod)
			})
		}
	}
}

// TestARolePodTheRosterDropsIsRefusedForGood: a fresh reading that does not list the person is the
// roster's answer about them, so the pod acts for nobody: its airlock refusals are
// errPersonPodActsForNobody and never podperson.ErrRosterUnavailable, which a caller retries, and
// its request is decided as a pod that acts for no person — AUTO_TOKEN is fixtureOperator's
// secret, which such a pod is not granted at once. Each refusal rests on one reading, and leaves
// the grant live for the reading that lists the person again.
// If this test fails because it is brittle, delete it.
func TestARolePodTheRosterDropsIsRefusedForGood(t *testing.T) {
	t.Parallel()
	pod := newRolePod(t, []bool{true}, false)
	if _, err := pod.m.AirlockConnection(t.Context(), pod.password); !errors.Is(err, errPersonPodActsForNobody) || errors.Is(err, podperson.ErrRosterUnavailable) {
		t.Fatalf("AirlockConnection for a person a fresh roster does not list = %v; want the final refusal of a pod that acts for nobody", err)
	}
	if pod.roster.reads != 1 {
		t.Fatalf("the connection read the roster %d times; want one reading", pod.roster.reads)
	}
	grants, err := pod.m.ProxyGrantsOfEnrollment(t.Context(), pod.enrollment, "", []string{"AWS_KEY"})
	if !errors.Is(err, errPersonPodActsForNobody) || errors.Is(err, podperson.ErrRosterUnavailable) || len(grants) != 0 {
		t.Fatalf("ProxyGrantsOfEnrollment for a person a fresh roster does not list = %v, %v; want the final refusal of a pod that acts for nobody", grantIDs(grants), err)
	}
	if pod.roster.reads != 2 {
		t.Fatalf("the two airlock reads read the roster %d times; want one reading each", pod.roster.reads)
	}
	request, err := pod.m.Create(t.Context(), pod.principal, signRequest(t, pod.m, pod.key, "the pod asks", "AUTO_TOKEN"), "")
	if err != nil || request.State == "granted" || request.GrantID != nil {
		t.Fatalf("Create(AUTO_TOKEN) from a pod the roster does not list = %+v, %v; want it refused the grant %s, who owns the secret, is given at once", request, err, fixtureOperator)
	}
	if pod.roster.reads != 3 {
		t.Fatalf("the request read the roster %d times; want one reading", pod.roster.reads)
	}
	requireRolePodGrantLive(t, pod)
}

// TestARequestWhoseRosterMovedSinceItsAuthenticationIsRetried: Create decides a request on the
// principal authentication normalized (SessionPrincipal), from one roster reading, and its own
// decision reads the roster again. Where the two readings name different people — the person was
// listed at authentication and a fresh reading drops them, or the other way about — the request is
// refused podperson.ErrRosterUnavailable, which the pod sends again and authenticates afresh, and
// writes no request: it is decided on neither reading alone.
//
// Control: delete requesterFor's comparison of the principal's person with the decision's reading;
// both rows write a request, the first decided as the person the roster no longer lists (AUTO_TOKEN
// granted at once) and the second as a pod that acts for nobody (AUTO_TOKEN pending).
func TestARequestWhoseRosterMovedSinceItsAuthenticationIsRetried(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		authenticated, decision bool
	}{
		{"listed at authentication, dropped at the decision", true, false},
		{"dropped at authentication, listed at the decision", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pod := newRolePod(t, []bool{true}, row.authenticated)
			var before int
			if err := pod.m.Store.Pool.QueryRow(t.Context(), `select count(*) from requests where enrollment_id=$1`, pod.enrollment).Scan(&before); err != nil {
				t.Fatal(err)
			}
			pod.roster.listed = row.decision
			request, err := pod.m.Create(t.Context(), pod.principal, signRequest(t, pod.m, pod.key, "the pod asks", "AUTO_TOKEN"), "")
			if !errors.Is(err, podperson.ErrRosterUnavailable) {
				t.Fatalf("Create(AUTO_TOKEN) after the roster moved = %+v, %v; want podperson.ErrRosterUnavailable", request, err)
			}
			var after int
			if err := pod.m.Store.Pool.QueryRow(t.Context(), `select count(*) from requests where enrollment_id=$1`, pod.enrollment).Scan(&after); err != nil || after != before {
				t.Fatalf("requests of the pod after the refusal = %d, %v; want %d, none written", after, err, before)
			}
			requireRolePodGrantLive(t, pod)
		})
	}
}

// requireGrantLive fails the test where the pod's grant was revoked: no reading of a roster ends a
// grant of a person's pod, so every refusal above is one the next reading can undo.
func requireRolePodGrantLive(t *testing.T, pod rolePod) {
	t.Helper()
	var revoked bool
	if err := pod.m.Store.Pool.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, pod.grant).Scan(&revoked); err != nil || revoked {
		t.Fatalf("grant %s revoked = %t, %v; want it left live by every refusal the roster earned", pod.grant, revoked, err)
	}
}

// TestARolePodsDirectReleaseIsRefusedAsTheAirlockRefusesIt: once the pod's own reading of its
// roster no longer admits its person, a release the pod asks for itself (Values) of a secret it was
// granted, PLAIN_TOKEN, is refused as the airlock refuses its connection: a fresh reading that does
// not list the person is errPersonPodActsForNobody, and a reading that is not fresh is
// podperson.ErrRosterUnavailable. The grant stays live, and a fresh reading that lists the person
// again releases it.
func TestARolePodsDirectReleaseIsRefusedAsTheAirlockRefusesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		fresh, listed bool
		want          error
	}{
		{"a fresh roster that drops the person", true, false, errPersonPodActsForNobody},
		{"a roster with no fresh read", false, true, podperson.ErrRosterUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pod := newRolePod(t, []bool{true}, true)
			retag(t, pod.m, policytest.Secret("PLAIN_TOKEN", policy.OwnerShared, policy.TierAgent, "plain-real-value"))
			request, err := pod.m.Create(t.Context(), pod.principal, signRequest(t, pod.m, pod.key, "direct", "PLAIN_TOKEN"), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(PLAIN_TOKEN) = %+v, %v; want a grant at once", request, err)
			}
			pod.roster.fresh, pod.roster.listed = []bool{row.fresh}, row.listed
			if _, err := pod.m.AirlockConnection(t.Context(), pod.password); !errors.Is(err, row.want) {
				t.Fatalf("AirlockConnection = %v; want %v", err, row.want)
			}
			if release, err := pod.m.Values(t.Context(), *request.GrantID, pod.enrollment, ReleaseCall{}); !errors.Is(err, row.want) {
				t.Fatalf("Values(PLAIN_TOKEN) = %v, %v; want %v, as the airlock refuses", release.Values, err, row.want)
			}
			requireRolePodGrantLive(t, pod)
			pod.roster.fresh, pod.roster.listed = []bool{true}, true
			if _, err := pod.m.Values(t.Context(), *request.GrantID, pod.enrollment, ReleaseCall{}); err != nil {
				t.Fatalf("Values(PLAIN_TOKEN) once a fresh reading lists the person again: %v; want it released", err)
			}
		})
	}
}
