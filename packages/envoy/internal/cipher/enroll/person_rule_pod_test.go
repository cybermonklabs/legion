// person_rule_pod_test.go drives a person's pod login that a BROKER_POD_PERSON_RULES rule made,
// with no setting naming the pod's account: the pod enrols as its person under a session named
// for the pod and bound to its UID, so a replacement pod of the same name is a new session that
// takes nothing the pod before it held. Its person alone lists and revokes the login.
package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/personrule"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// ruleIssuerName is the cluster the rule names. ruleAdaAccount is ada's account in a role
	// namespace the rule lists; no setting names it.
	ruleIssuerName = "cluster-a"
	ruleAdaAccount = "system:serviceaccount:engineering:person-ada"
	// ruleAdaPod is the name of ada's pod, which a replacement pod of a StatefulSet takes again,
	// and ruleAdaSession the session the broker names for it.
	ruleAdaPod     = "ada-fan-0"
	ruleAdaSession = "engineering/ada-fan-0"
)

// ruleRig is a Service that trusts one named cluster and maps, by one rule of it, person-<name>
// in engineering to <name>@example.com, with no setting naming any account.
type ruleRig struct {
	svc    *Service
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func newRuleRig(t *testing.T, schema personPodSchema) ruleRig {
	t.Helper()
	svc := newService(t)
	if !schema.shared {
		storetest.PerPodLoginSchema(t, svc.Store)
	}
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "rule-cluster-key")
	svc.Issuers = []oidc.NamedIssuer{{Name: ruleIssuerName, URL: issuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{Issuers: svc.Issuers})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	svc.Pod = pods.PodVerifier([]string{testAudience})
	svc.ServiceLogins, svc.ServicesByAccount, svc.PodOperators = nil, nil, nil
	list, err := personrule.Parse(`$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)$=` + ruleIssuerName)
	if err != nil {
		t.Fatal(err)
	}
	svc.PersonRules = personrule.Rules{List: list, Domain: "example.com"}
	return ruleRig{svc: svc, issuer: issuer, key: key}
}

// login issues the credential of a pod-bound token login of ada's account, as
// machine.Service.TokenLogin issues it for a token the rule maps: under the person login service,
// with ada as its operator, recording the rule's issuer. It reads it back as Create sees it.
func (r ruleRig) login(t *testing.T, podUID string) Credential {
	t.Helper()
	ctx := context.Background()
	key := newLoginKey(t)
	expires := time.Now().Add(time.Hour)
	id, err := r.svc.IssueTokenLogin(ctx, TokenLogin{
		Subject: ruleAdaAccount, Service: personrule.LoginService, Host: "engineering/person-ada", PodUID: podUID,
		Operator: adaPerson, Issuer: r.issuer.URL(), TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
	})
	if err != nil {
		t.Fatalf("IssueTokenLogin(%s, pod %q): %v", ruleAdaAccount, podUID, err)
	}
	cred, err := r.svc.CredentialForKey(ctx, id.String(), key.thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", id, err)
	}
	return cred
}

// enroll enrols ada's pod podName of UID podUID under cred, with the pod's own projected token,
// which names the pod and its UID as a kubelet's does.
func (r ruleRig) enroll(t *testing.T, cred Credential, podName, podUID string, session *string) (Enrollment, error) {
	t.Helper()
	claims := r.issuer.Claims(ruleAdaAccount, testAudience)
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatal(err)
	}
	merged["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": podName, "uid": podUID}}
	return r.svc.Create(context.Background(), cred, Enrollment{
		Kind: "pod", RuntimeID: podUID, Thumbprint: "tp-" + podUID + "-" + cred.ID.String(),
		PodToken: r.issuer.Mint(t, r.key, merged), SessionID: session,
	})
}

// sessionOf is the session name enrollment records, "" for none.
func (r ruleRig) sessionOf(t *testing.T, enrollment uuid.UUID) string {
	t.Helper()
	var session *string
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select session_id from enrollments where id=$1`, enrollment).Scan(&session); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollment, err)
	}
	return textOf(session)
}

// holder is the enrollment grant hangs off.
func (r ruleRig) holder(t *testing.T, grant uuid.UUID) uuid.UUID {
	t.Helper()
	var on uuid.UUID
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select enrollment_id from grants where id=$1`, grant).Scan(&on); err != nil {
		t.Fatalf("read grant %s: %v", grant, err)
	}
	return on
}

// lapse ends enrollment as the sweep ends one whose pod stopped renewing: what a pod that is gone
// leaves. An enrollment of a session that holds a live grant is left dormant, holding it.
func (r ruleRig) lapse(t *testing.T, enrollment uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.svc.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 hour' where id=$1`, enrollment); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.EndLapsed(ctx); err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
	var dormant bool
	if err := r.svc.Store.Pool.QueryRow(ctx, `select dormant_since is not null from enrollments where id=$1`, enrollment).Scan(&dormant); err != nil || !dormant {
		t.Fatalf("enrollment %s after its lease lapsed: dormant %v, %v; want it dormant, holding its grant for the next enrolment of its session", enrollment, dormant, err)
	}
}

// TestARulePodEnrolsUnderASessionNamedForItsPod: the rule's pod login enrols its own pod as ada,
// under the session the broker names for the pod, <namespace>/<pod name>. A session the pod
// states for itself is refused, as every pod enrolling itself is: only the broker names it.
func TestARulePodEnrolsUnderASessionNamedForItsPod(t *testing.T) {
	for _, schema := range personPodSchemas() {
		t.Run(schema.name, func(t *testing.T) {
			r := newRuleRig(t, schema)
			cred := r.login(t, "pod-uid-fan-one")
			if _, err := r.enroll(t, cred, ruleAdaPod, "pod-uid-fan-one", str("a-name-of-its-own")); !errors.Is(err, ErrPodSelfEnrollNoSession) {
				t.Fatalf("Create(ada's pod stating a session) = %v, want ErrPodSelfEnrollNoSession", err)
			}
			enr, err := r.enroll(t, cred, ruleAdaPod, "pod-uid-fan-one", nil)
			if err != nil {
				t.Fatalf("Create(ada's pod) = %v, want it enrolled as ada", err)
			}
			if textOf(enr.Operator) != adaPerson || textOf(enr.Subject) != ruleAdaAccount {
				t.Fatalf("Create(ada's pod) = operator %s, subject %s; want %s and %s", textOf(enr.Operator), textOf(enr.Subject), adaPerson, ruleAdaAccount)
			}
			if got := r.sessionOf(t, enr.ID); got != ruleAdaSession {
				t.Fatalf("ada's pod enrolled under session %q, want %q, named for the pod", got, ruleAdaSession)
			}
		})
	}
}

// TestAReplacementRulePodIsANewSession: a replacement pod of the same name, with a new UID, enrols
// under the same session name and takes none of the grants the pod before it held. The control:
// the first pod, under its own UID, enrolling again takes them back, so what keeps them from the
// replacement is the UID the session is bound to, and not some other difference of the rows.
func TestAReplacementRulePodIsANewSession(t *testing.T) {
	for _, schema := range personPodSchemas() {
		t.Run(schema.name, func(t *testing.T) {
			r := newRuleRig(t, schema)
			first, err := r.enroll(t, r.login(t, "pod-uid-fan-one"), ruleAdaPod, "pod-uid-fan-one", nil)
			if err != nil {
				t.Fatalf("Create(ada's first pod) = %v", err)
			}
			grant := insertLiveGrant(t, r.svc, first.ID)
			r.lapse(t, first.ID)

			replacement, err := r.enroll(t, r.login(t, "pod-uid-fan-two"), ruleAdaPod, "pod-uid-fan-two", nil)
			if err != nil {
				t.Fatalf("Create(ada's replacement pod) = %v", err)
			}
			if got := r.sessionOf(t, replacement.ID); got != ruleAdaSession {
				t.Fatalf("the replacement pod enrolled under session %q, want %q", got, ruleAdaSession)
			}
			if on := r.holder(t, grant); on != first.ID {
				t.Fatalf("grant %s hangs off %s after the replacement pod enrolled, want the first pod's enrollment %s: a pod of a new UID is a new session", grant, on, first.ID)
			}

			again, err := r.enroll(t, r.login(t, "pod-uid-fan-one"), ruleAdaPod, "pod-uid-fan-one", nil)
			if err != nil {
				t.Fatalf("Create(ada's first pod again) = %v", err)
			}
			if on := r.holder(t, grant); on != again.ID {
				t.Fatalf("grant %s hangs off %s after the first pod enrolled again, want its new enrollment %s: the session bound to that UID carries its grant", grant, on, again.ID)
			}
		})
	}
}

// TestARulePodLoginIsItsPersonsAlone: the rule's pod login is ada's own machine login, listed to
// her and to nobody else, with her as its person, and revoked by her alone. Once the rule no
// longer maps the account, it is no person's: it is listed as a service's login is.
func TestARulePodLoginIsItsPersonsAlone(t *testing.T) {
	r := newRuleRig(t, shippedPersonPodSchema)
	ctx := context.Background()
	cred := r.login(t, "pod-uid-fan-one")

	own, err := r.svc.OwnLiveCredentials(ctx, adaPerson)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(own, func(c LiveCredential) bool { return c.ID == cred.ID })
	if at < 0 || textOf(own[at].Person) != adaPerson {
		t.Fatalf("OwnLiveCredentials(%s) = %+v, want login %s listed with ada as its person", adaPerson, own, cred.ID)
	}
	for _, list := range []func(context.Context, string) ([]LiveCredential, error){r.svc.OwnLiveCredentials, r.svc.LiveCredentials} {
		theirs, err := list(ctx, gracePerson)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(theirs, func(c LiveCredential) bool { return c.ID == cred.ID }) {
			t.Fatalf("grace's list %+v holds ada's pod login %s", theirs, cred.ID)
		}
	}
	if err := r.svc.RevokeCredential(ctx, cred.ID.String(), gracePerson, "human:"+gracePerson); !errors.Is(err, ErrNotApprover) {
		t.Fatalf("RevokeCredential(ada's pod login, by grace) = %v, want ErrNotApprover", err)
	}
	if err := r.svc.RevokeCredential(ctx, cred.ID.String(), adaPerson, "human:"+adaPerson); err != nil {
		t.Fatalf("RevokeCredential(ada's pod login, by ada) = %v, want it revoked", err)
	}

	r.svc.PersonRules = personrule.Rules{}
	other := r.login(t, "pod-uid-fan-two")
	theirs, err := r.svc.LiveCredentials(ctx, gracePerson)
	if err != nil {
		t.Fatal(err)
	}
	if at := slices.IndexFunc(theirs, func(c LiveCredential) bool { return c.ID == other.ID }); at < 0 || theirs[at].Person != nil {
		t.Fatalf("grace's list with no rule = %+v, want login %s listed with no person, as any service's login is", theirs, other.ID)
	}
}
