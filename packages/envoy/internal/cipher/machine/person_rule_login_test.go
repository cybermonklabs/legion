// person_rule_login_test.go drives VerifyServiceToken and TokenLogin for an account that a
// BROKER_POD_PERSON_RULES rule maps to a person, with no setting naming the account: such an
// account logs in under the one login service personrule.LoginService, and a token of it bound to
// its pod logs in with the person as the credential's operator.
package machine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/personrule"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	// ruleIssuer is the cluster the rule names, and ruleOtherIssuer a cluster the broker trusts
	// whose accounts the rule maps to nobody.
	ruleIssuer      = "cluster-a"
	ruleOtherIssuer = "cluster-b"
	// ruleAdaAccount is ada's account in a role namespace the rule lists.
	ruleAdaAccount = "system:serviceaccount:engineering:person-ada"
	ruleAdaPodUID  = "pod-uid-rule-ada"
)

// newPersonRuleFixture is newFixture on a broker that trusts both clusters by name and maps, by
// one rule of ruleIssuer, person-<name> in engineering or research to <name>@example.com. No
// setting names any account.
func newPersonRuleFixture(t *testing.T, template string) *Service {
	t.Helper()
	svc := newFixture(t)
	svc.Enroll.Issuers = []oidc.NamedIssuer{{Name: ruleOtherIssuer, URL: "https://b.issuer.example"}, {Name: ruleIssuer, URL: "https://a.issuer.example"}}
	list, err := personrule.Parse(template + `=^system:serviceaccount:(?:engineering|research):person-([a-z0-9-]+)$=` + ruleIssuer)
	if err != nil {
		t.Fatal(err)
	}
	svc.Enroll.PersonRules = personrule.Rules{List: list, Domain: "example.com"}
	return svc
}

// ruleTokenVerified has svc's verifier answer a token of account from issuer bound to pod podUID
// ("" for none), and answers what VerifyServiceToken makes of it.
func ruleTokenVerified(t *testing.T, svc *Service, issuer, account, podUID string) (ServiceAccount, error) {
	t.Helper()
	now := time.Now()
	svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{Subject: account, PodUID: podUID, Issuer: issuer, IssuedAt: now, Expiry: now.Add(time.Hour)}}
	return svc.VerifyServiceToken(context.Background(), "a token of "+account)
}

// ruleTokenLogin logs verified in as POST /v1/launcher-credentials/token does, under a fresh key,
// from a request object that names service, and answers the credential as enroll.Service.Create
// reads it, or TokenLogin's refusal.
func ruleTokenLogin(t *testing.T, svc *Service, verified ServiceAccount, service string) (enroll.Credential, error) {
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

// TestARuleMappedPodTokenLogsInAsItsPerson: a pod-bound token of an account the rule maps, of the
// rule's issuer, logs in under the person login service, with the person as the credential's
// operator, with no BROKER_SERVICE_LOGINS entry for the account. The credential is a person's pod
// login, and it authenticates while the rule maps its account.
func TestARuleMappedPodTokenLogsInAsItsPerson(t *testing.T) {
	svc := newPersonRuleFixture(t, "$1@example.com")
	verified, err := ruleTokenVerified(t, svc, ruleIssuer, ruleAdaAccount, ruleAdaPodUID)
	if err != nil {
		t.Fatalf("VerifyServiceToken(%s of %s) = %v, want it mapped by the rule", ruleAdaAccount, ruleIssuer, err)
	}
	if verified.Person != adaPerson || verified.Service != personrule.LoginService {
		t.Fatalf("VerifyServiceToken(%s of %s) = person %q, service %q; want %s under %s", ruleAdaAccount, ruleIssuer, verified.Person, verified.Service, adaPerson, personrule.LoginService)
	}
	cred, err := ruleTokenLogin(t, svc, verified, personrule.LoginService)
	if err != nil {
		t.Fatalf("TokenLogin(%s of %s) = %v, want a credential", ruleAdaAccount, ruleIssuer, err)
	}
	wantOperator(t, "a pod-bound token of "+ruleAdaAccount+" of "+ruleIssuer, cred, adaPerson)
	if cred.PodUID != ruleAdaPodUID || deref(cred.Service) != personrule.LoginService {
		t.Fatalf("credential %s = pod %q, service %q; want %s and %s", cred.ID, cred.PodUID, deref(cred.Service), ruleAdaPodUID, personrule.LoginService)
	}
	if _, live, err := svc.Enroll.AuthenticateLauncher(context.Background(), cred.ID.String()); err != nil || !live {
		t.Fatalf("AuthenticateLauncher(%s) = %v, %v; want it to authenticate while the rule maps %s", cred.ID, live, err, ruleAdaAccount)
	}
	// The control of the line above: with the rule gone, the same credential no longer
	// authenticates.
	svc.Enroll.PersonRules = personrule.Rules{}
	if _, live, err := svc.Enroll.AuthenticateLauncher(context.Background(), cred.ID.String()); err != nil || live {
		t.Fatalf("AuthenticateLauncher(%s) with no rule = %v, %v; want it refused", cred.ID, live, err)
	}
}

// TestARuleMapsNobodyItDoesNotMatch: a token the rule does not map is refused at the login,
// ErrAccountNotListed, as a token of an account no setting names is: the same account of the other
// cluster, an account in a namespace the rule does not list, and an account whose template spells
// an address outside the person domain.
func TestARuleMapsNobodyItDoesNotMatch(t *testing.T) {
	for _, tc := range []struct {
		name, template, issuer, account string
	}{
		{"the same account of the other cluster", "$1@example.com", ruleOtherIssuer, ruleAdaAccount},
		{"person-ada in a namespace the rule does not list", "$1@example.com", ruleIssuer, "system:serviceaccount:legion:person-ada"},
		{"an account whose template spells an address of another domain", "$1@example.org", ruleIssuer, ruleAdaAccount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newPersonRuleFixture(t, tc.template)
			verified, err := ruleTokenVerified(t, svc, tc.issuer, tc.account, ruleAdaPodUID)
			if !errors.Is(err, ErrAccountNotListed) {
				t.Fatalf("VerifyServiceToken(%s of %s, template %s) = %+v, %v; want ErrAccountNotListed", tc.account, tc.issuer, tc.template, verified, err)
			}
		})
	}
}

// TestARuleMappedTokenBoundToNoPodActsForNobody: a token of an account the rule maps that is bound
// to no pod, such as one `kubectl create token` mints, still names the person to the service
// routes, which refuse it PERSON_ACCOUNT, but logs in as nobody: the login is refused and writes
// no credential, since the person login service is no service of its own.
func TestARuleMappedTokenBoundToNoPodActsForNobody(t *testing.T) {
	svc := newPersonRuleFixture(t, "$1@example.com")
	verified, err := ruleTokenVerified(t, svc, ruleIssuer, ruleAdaAccount, "")
	if err != nil || verified.Person != adaPerson {
		t.Fatalf("VerifyServiceToken(%s of %s, no pod) = %+v, %v; want ada named, so a service route refuses it as a person's account", ruleAdaAccount, ruleIssuer, verified, err)
	}
	cred, err := ruleTokenLogin(t, svc, verified, personrule.LoginService)
	if !errors.Is(err, ErrAccountNotListed) {
		t.Fatalf("TokenLogin(%s of %s, no pod) = credential %s, %v; want ErrAccountNotListed", ruleAdaAccount, ruleIssuer, cred.ID, err)
	}
	var rows int
	if err := svc.Enroll.Store.Pool.QueryRow(context.Background(), `select count(*) from launcher_credentials where subject=$1`, ruleAdaAccount).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("launcher credentials of %s after the refused login = %d, %v; want none", ruleAdaAccount, rows, err)
	}
}

// TestAListedLoginIsNoRulesPerson: an account BROKER_SERVICE_LOGINS names logs in as the service
// its entry names and acts for nobody, though the rule matches it: the setting that names the
// account decides it, and the rule maps only accounts no setting names.
func TestAListedLoginIsNoRulesPerson(t *testing.T) {
	svc := newPersonRuleFixture(t, "$1@example.com")
	svc.Enroll.ServiceLogins = map[string]enroll.ServiceLogin{ruleAdaAccount: {Service: "example-service", Issuers: []string{ruleIssuer}}}
	verified, err := ruleTokenVerified(t, svc, ruleIssuer, ruleAdaAccount, ruleAdaPodUID)
	if err != nil || verified.Person != "" || verified.Service != "example-service" {
		t.Fatalf("VerifyServiceToken(%s, listed for example-service) = %+v, %v; want example-service and no person", ruleAdaAccount, verified, err)
	}
}
