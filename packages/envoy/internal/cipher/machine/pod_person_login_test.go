package machine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/groups/groupstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson/podpersontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const (
	podIssuer      = "central"
	podOtherIssuer = "elsewhere"
	podAccount     = "system:serviceaccount:engineering:agent-session"
	podUID         = "pod-uid-ada-agent"
	podName        = "ada-agent-0"
)

func podPersonFixture(t *testing.T) (*Service, *podpersontest.Cluster, *groupstest.Directory) {
	t.Helper()
	svc := newFixture(t)
	svc.Enroll.Issuers = []oidc.NamedIssuer{{Name: podOtherIssuer, URL: "https://b.issuer.example"}, {Name: podIssuer, URL: "https://a.issuer.example"}}
	svc.Enroll.ServiceLogins, svc.Enroll.ServicesByAccount, svc.Enroll.PodOperators = nil, nil, nil
	cluster := podpersontest.New()
	cluster.AddPod(podToken(podAccount), podAccount, "engineering", podName, podUID, podpersontest.Owned("ada"), testAudience)
	directory := groupstest.New()
	directory.Set("engineering@example.com", adaPerson)
	directory.Set("research@example.com", "grace@example.com")
	svc.Enroll.Persons = &podperson.Persons{
		Issuer: podIssuer, Rosters: map[string]string{"engineering": "engineering@example.com", "research": "research@example.com"},
		Domain: "example.com", Audiences: []string{testAudience}, Cluster: cluster, Groups: directory,
	}
	return svc, cluster, directory
}

func podToken(account string) string { return "a token of " + account }

func podTokenVerified(t *testing.T, svc *Service, issuer, account, uid string) (ServiceAccount, error) {
	t.Helper()
	now := time.Now()
	svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{Subject: account, PodUID: uid, Issuer: issuer, IssuedAt: now, Expiry: now.Add(10 * time.Minute)}}
	return svc.VerifyServiceToken(context.Background(), podToken(account))
}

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

func TestAPersonsPodTokenLogsInAsItsOwner(t *testing.T) {
	svc, cluster, _ := podPersonFixture(t)
	verified, err := podTokenVerified(t, svc, podIssuer, podAccount, podUID)
	if err != nil {
		t.Fatalf("VerifyServiceToken(ada's pod) = %v, want it ada's", err)
	}
	if verified.Person != adaPerson || verified.Service != podperson.LoginService {
		t.Fatalf("VerifyServiceToken(ada's pod) = person %q, service %q; want %s under %s", verified.Person, verified.Service, adaPerson, podperson.LoginService)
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
	svc.Enroll.Persons.Rosters = map[string]string{"research": "research@example.com"}
	if _, live, err := svc.Enroll.AuthenticateLauncher(context.Background(), cred.ID.String()); err != nil || live {
		t.Fatalf("AuthenticateLauncher(%s) with engineering no role namespace = %v, %v; want it refused", cred.ID, live, err)
	}
}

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
		}, podperson.ErrRosterUnavailable, ""},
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

func TestAnAccountASettingNamesIsNoPersonsPodAtLogin(t *testing.T) {
	for _, row := range []struct {
		name    string
		set     func(e *enroll.Service)
		why     string
		service string
		want    error
	}{
		{"BROKER_SERVICE_LOGINS", func(e *enroll.Service) {
			e.ServiceLogins = map[string]enroll.ServiceLogin{podAccount: {Service: "legion-daemon", Issuers: []string{podIssuer}}}
		}, "BROKER_SERVICE_LOGINS names it", "legion-daemon", nil},
		{"BROKER_SERVICES", func(e *enroll.Service) { e.ServicesByAccount = map[string]string{podAccount: "legion-daemon"} },
			"BROKER_SERVICES binds it to the service legion-daemon", "", ErrAccountNotListed},
		{"BROKER_POD_OPERATORS", func(e *enroll.Service) { e.PodOperators = map[string]string{podAccount: "grace@example.com"} },
			"BROKER_POD_OPERATORS maps it to a person", "", ErrAccountNotListed},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc, cluster, _ := podPersonFixture(t)
			row.set(svc.Enroll)
			svc.Enroll.Persons.Named = map[string]string{podAccount: row.why}
			verified, err := podTokenVerified(t, svc, podIssuer, podAccount, podUID)
			if !errors.Is(err, row.want) || verified.Service != row.service || verified.Person == adaPerson {
				t.Fatalf("VerifyServiceToken(%s, which %s names) = service %q, person %q, %v; want service %q, no pod owner, and %v", podAccount, row.name, verified.Service, verified.Person, err, row.service, row.want)
			}
			if row.want != nil && !strings.Contains(err.Error(), row.why) {
				t.Errorf("VerifyServiceToken(%s, which %s names) = %q, want it to say %q", podAccount, row.name, err, row.why)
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

func liveLogins(t *testing.T, svc *Service, subject string) int {
	t.Helper()
	var count int
	if err := svc.Enroll.Store.Pool.QueryRow(context.Background(), `select count(*) from launcher_credentials where subject=$1 and revoked_at is null`, subject).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
