// pod_person_login_test.go drives VerifyServiceToken and TokenLogin for a person's pod of a role
// namespace (podperson), with no setting naming its account: the cluster says whose pod it is, by
// its owner label, and the roster of its namespace says whether that person may act. Such a pod
// logs in under the one login service podperson.LoginService, with its owner as the credential's
// operator.
package machine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	// podIssuer is the cluster person pods run on, and podOtherIssuer another cluster the broker
	// trusts, whose namespaces of the same names are other namespaces.
	podIssuer      = "central"
	podOtherIssuer = "elsewhere"
	// podAccount is the one account every person's pod of engineering runs as.
	podAccount = "system:serviceaccount:engineering:agent-session"
	podUID     = "pod-uid-ada-agent"
	podName    = "ada-agent-0"
)

// podPersonFixture is newFixture on a broker that trusts both clusters by name, whose engineering
// and research namespaces of podIssuer are role namespaces, engineering's roster listing ada and
// research's grace, and the cluster stand-in holding ada's pod in engineering, labelled hers. No
// setting names any account.
func podPersonFixture(t *testing.T) (*Service, *podpersontest.Cluster, *groupstest.Directory) {
	t.Helper()
	svc := newFixture(t)
	svc.Enroll.Issuers = []oidc.NamedIssuer{{Name: podOtherIssuer, URL: "https://b.issuer.example"}, {Name: podIssuer, URL: "https://a.issuer.example"}}
	svc.Enroll.ServiceLogins, svc.Enroll.ServicesByAccount, svc.Enroll.PodOperators = nil, nil, nil
	cluster := podpersontest.New()
	cluster.AddPod(podToken(podAccount), podAccount, "engineering", podName, podUID, podpersontest.Owned("ada"))
	directory := groupstest.New()
	directory.Set("engineering@example.com", adaPerson)
	directory.Set("research@example.com", "grace@example.com")
	svc.Enroll.Persons = &podperson.Persons{
		Issuer: podIssuer, Rosters: map[string]string{"engineering": "engineering@example.com", "research": "research@example.com"},
		Domain: "example.com", Audiences: []string{testAudience}, Cluster: cluster, Groups: directory,
	}
	return svc, cluster, directory
}

// podToken is the stand-in token text of account's pod.
func podToken(account string) string { return "a token of " + account }

// podTokenVerified has svc's verifier answer a token of account from issuer bound to pod uid (""
// for none), and answers what VerifyServiceToken makes of it.
func podTokenVerified(t *testing.T, svc *Service, issuer, account, uid string) (ServiceAccount, error) {
	t.Helper()
	now := time.Now()
	svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{Subject: account, PodUID: uid, Issuer: issuer, IssuedAt: now, Expiry: now.Add(10 * time.Minute)}}
	return svc.VerifyServiceToken(context.Background(), podToken(account))
}

// podTokenLogin logs verified in as POST /v1/launcher-credentials/token does, under a fresh key,
// from a request object that names service, and answers the credential as enroll.Service.Create
// reads it, or TokenLogin's refusal.
func podTokenLogin(t *testing.T, svc *Service, verified ServiceAccount, service string) (enroll.Credential, error) {
	t.Helper()
	ctx := context.Background()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	compact, err := record.Sign(key, testAudience, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: service, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	issued, err := svc.TokenLogin(ctx, verified, compact)
	if err != nil {
		return enroll.Credential{}, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := svc.Enroll.CredentialForKey(ctx, issued.ID, thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", issued.ID, err)
	}
	return cred, nil
}

// TestAPersonsPodTokenLogsInAsItsOwner: ada's pod's token, bound to her pod, which the cluster
// accepts and whose owner label names her, logs in under the person login service, with her as the
// credential's operator, with no BROKER_SERVICE_LOGINS entry for the account. The credential is a
// person's pod login, and it authenticates while engineering is a role namespace.
func TestAPersonsPodTokenLogsInAsItsOwner(t *testing.T) {
	svc, cluster, _ := podPersonFixture(t)
	verified, err := podTokenVerified(t, svc, podIssuer, podAccount, podUID)
	if err != nil {
		t.Fatalf("VerifyServiceToken(ada's pod) = %v, want it ada's", err)
	}
	if verified.Person != adaPerson || verified.Service != podperson.LoginService || !verified.PersonPod {
		t.Fatalf("VerifyServiceToken(ada's pod) = person %q, service %q, person's pod %v; want %s under %s", verified.Person, verified.Service, verified.PersonPod, adaPerson, podperson.LoginService)
	}
	if reviews, reads := cluster.Calls(); reviews != 1 || reads != 1 {
		t.Fatalf("the login made %d TokenReviews and %d pod reads, want one of each", reviews, reads)
	}
	cred, err := podTokenLogin(t, svc, verified, podperson.LoginService)
	if err != nil {
		t.Fatalf("TokenLogin(ada's pod) = %v, want a credential", err)
	}
	wantOperator(t, "ada's pod's token", cred, adaPerson)
	if cred.PodUID != podUID || deref(cred.Service) != podperson.LoginService {
		t.Fatalf("credential %s = pod %q, service %q; want %s and %s", cred.ID, cred.PodUID, deref(cred.Service), podUID, podperson.LoginService)
	}
	if _, live, err := svc.Enroll.AuthenticateLauncher(context.Background(), cred.ID.String()); err != nil || !live {
		t.Fatalf("AuthenticateLauncher(%s) = %v, %v; want it to authenticate", cred.ID, live, err)
	}
	// The control of the line above: with engineering no role namespace, the same credential no
	// longer authenticates.
	svc.Enroll.Persons.Rosters = map[string]string{"research": "research@example.com"}
	if _, live, err := svc.Enroll.AuthenticateLauncher(context.Background(), cred.ID.String()); err != nil || live {
		t.Fatalf("AuthenticateLauncher(%s) with engineering no role namespace = %v, %v; want it refused", cred.ID, live, err)
	}
}

// TestAPersonsPodTokenIsRefused: each token that names no person whom the pod's namespace's roster
// lists now is refused at the login, with the error that says why, and writes nothing. A refusal of
// an account that is no person's pod's says which rule it fails (says), so the three such rows read
// apart.
func TestAPersonsPodTokenIsRefused(t *testing.T) {
	for _, row := range []struct {
		name            string
		issuer, account string
		uid             string
		change          func(c *podpersontest.Cluster, g *groupstest.Directory)
		want            error
		says            string
	}{
		{"an account of a namespace no roster names", podIssuer, "system:serviceaccount:legion:agent-session", podUID, nil, ErrAccountNotListed, `its namespace "legion" is no role namespace`},
		{"another account of engineering", podIssuer, "system:serviceaccount:engineering:fans", podUID, nil, ErrAccountNotListed, "runs as agent-session, and this token is of system:serviceaccount:engineering:fans"},
		{"engineering's account in a token of another cluster", podOtherIssuer, podAccount, podUID, nil, ErrAccountNotListed, `its token is of the issuer "elsewhere"`},
		{"a token bound to no pod", podIssuer, podAccount, "", nil, ErrAccountNotListed, "bound to no pod"},
		{"a deleted pod's token", podIssuer, podAccount, podUID, func(c *podpersontest.Cluster, _ *groupstest.Directory) {
			c.DeletePod("engineering", podName)
		}, ErrTokenInvalid, ""},
		{"an unlabelled pod", podIssuer, podAccount, podUID, func(c *podpersontest.Cluster, _ *groupstest.Directory) {
			c.Label("engineering", podName, podperson.OwnerLabel, "")
		}, podperson.ErrPodUnowned, ""},
		{"a pod labelled as a person of another role", podIssuer, podAccount, podUID, func(c *podpersontest.Cluster, _ *groupstest.Directory) {
			c.Label("engineering", podName, podperson.OwnerLabel, "grace")
		}, podperson.ErrNotEntitled, ""},
		{"an owner whose roster has no fresh read", podIssuer, podAccount, podUID, func(_ *podpersontest.Cluster, g *groupstest.Directory) {
			g.MarkStale("engineering@example.com")
		}, podperson.ErrNotEntitled, ""},
		{"a cluster that does not answer", podIssuer, podAccount, podUID, func(c *podpersontest.Cluster, _ *groupstest.Directory) {
			c.Down(errors.New("connection refused"))
		}, podperson.ErrClusterUnavailable, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc, cluster, directory := podPersonFixture(t)
			if row.change != nil {
				row.change(cluster, directory)
			}
			verified, err := podTokenVerified(t, svc, row.issuer, row.account, row.uid)
			if !errors.Is(err, row.want) || verified.Person != "" {
				t.Fatalf("VerifyServiceToken(%s) = %+v, %v; want no person and %v", row.name, verified, err, row.want)
			}
			if row.says != "" && !strings.Contains(err.Error(), row.says) {
				t.Errorf("VerifyServiceToken(%s) = %q, want it to say %q", row.name, err, row.says)
			}
			if count := liveLogins(t, svc, row.account); count != 0 {
				t.Fatalf("%d live logins of %s after the refusal, want none", count, row.account)
			}
		})
	}
}

// TestAPersonsPodTokenBoundToNoPodWritesNothing: TokenLogin refuses, and writes nothing for, a
// person's pod's answer whose token is bound to no pod, should one ever reach it.
func TestAPersonsPodTokenBoundToNoPodWritesNothing(t *testing.T) {
	svc, _, _ := podPersonFixture(t)
	now := time.Now()
	verified := ServiceAccount{
		AccountClaims: identity.AccountClaims{Subject: podAccount, Issuer: podIssuer, IssuedAt: now, Expiry: now.Add(10 * time.Minute)},
		Service:       podperson.LoginService, Host: "engineering/agent-session", Person: adaPerson, PersonPod: true,
	}
	if _, err := podTokenLogin(t, svc, verified, podperson.LoginService); !errors.Is(err, ErrAccountNotListed) {
		t.Fatalf("TokenLogin(a person's pod's token bound to no pod) = %v, want ErrAccountNotListed", err)
	}
	if count := liveLogins(t, svc, podAccount); count != 0 {
		t.Fatalf("%d live logins of %s, want none", count, podAccount)
	}
}

// TestAnAccountASettingNamesIsNoPersonsPodAtLogin: the setting that names an account of a role
// namespace decides it, and the cluster is not asked: an account BROKER_SERVICE_LOGINS names logs
// in as the service its entry names and acts for nobody; an account BROKER_SERVICES binds, and one
// BROKER_POD_OPERATORS maps to another person, with no BROKER_SERVICE_LOGINS entry, are refused as
// an account no setting lists is.
func TestAnAccountASettingNamesIsNoPersonsPodAtLogin(t *testing.T) {
	for _, row := range []struct {
		name    string
		set     func(e *enroll.Service)
		service string
		want    error
	}{
		{"BROKER_SERVICE_LOGINS", func(e *enroll.Service) {
			e.ServiceLogins = map[string]enroll.ServiceLogin{podAccount: {Service: "legion-daemon", Issuers: []string{podIssuer}}}
		}, "legion-daemon", nil},
		{"BROKER_SERVICES", func(e *enroll.Service) { e.ServicesByAccount = map[string]string{podAccount: "legion-daemon"} }, "", ErrAccountNotListed},
		{"BROKER_POD_OPERATORS", func(e *enroll.Service) { e.PodOperators = map[string]string{podAccount: "grace@example.com"} }, "", ErrAccountNotListed},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc, cluster, _ := podPersonFixture(t)
			row.set(svc.Enroll)
			verified, err := podTokenVerified(t, svc, podIssuer, podAccount, podUID)
			if !errors.Is(err, row.want) || verified.Service != row.service || verified.PersonPod {
				t.Fatalf("VerifyServiceToken(%s, which %s names) = service %q, person's pod %v, %v; want service %q and %v", podAccount, row.name, verified.Service, verified.PersonPod, err, row.service, row.want)
			}
			if verified.Person == adaPerson {
				t.Fatalf("VerifyServiceToken(%s, which %s names) acts for ada, the pod's owner label's person", podAccount, row.name)
			}
			if reviews, reads := cluster.Calls(); reviews != 0 || reads != 0 {
				t.Fatalf("the cluster was asked %d TokenReviews and %d pod reads for an account %s names, want none", reviews, reads, row.name)
			}
		})
	}
}

// liveLogins counts the live launcher credentials of subject.
func liveLogins(t *testing.T, svc *Service, subject string) int {
	t.Helper()
	var count int
	if err := svc.Enroll.Store.Pool.QueryRow(context.Background(), `select count(*) from launcher_credentials where subject=$1 and revoked_at is null`, subject).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
