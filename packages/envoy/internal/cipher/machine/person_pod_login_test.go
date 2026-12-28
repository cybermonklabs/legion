package machine

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const (
	adaPerson       = "ada@example.com"
	gracePerson     = "grace@example.com"
	adaPodAccount   = "system:serviceaccount:people:ada"
	adaLoginService = "person-ada"
	adaPodUID       = "pod-uid-ada-one"
	daemonPodUID    = "pod-uid-daemon-one"
)

func newPersonPodFixture(t *testing.T) *Service {
	t.Helper()
	svc := newFixture(t)
	svc.Enroll.ServiceLogins = map[string]enroll.ServiceLogin{
		adaPodAccount:      {Service: adaLoginService},
		daemonTokenAccount: {Service: "legion-daemon"},
	}
	svc.Enroll.PodOperators = map[string]string{adaPodAccount: adaPerson}
	return svc
}

func personPodTokenLogin(t *testing.T, svc *Service, account, podUID, service string) (ServiceAccount, enroll.Credential) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	svc.Enroll.Issuers = []oidc.NamedIssuer{{URL: "https://issuer.example"}}
	svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{Subject: account, PodUID: podUID, IssuedAt: now, Expiry: now.Add(time.Hour)}}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	compact, err := record.Sign(key, testAudience, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: service, Service: service},
	}, "", "", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := svc.VerifyServiceToken(ctx, "a token of "+account)
	if err != nil {
		t.Fatalf("VerifyServiceToken(%s, pod %q): %v", account, podUID, err)
	}
	issued, err := svc.TokenLogin(ctx, verified, compact)
	if err != nil {
		t.Fatalf("TokenLogin(%s, pod %q): %v", account, podUID, err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := svc.Enroll.CredentialForKey(ctx, issued.ID, thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s, the key of the login of %s): %v", issued.ID, account, err)
	}
	return verified, cred
}

func wantOperator(t *testing.T, what string, cred enroll.Credential, want string) {
	t.Helper()
	if want == "" {
		if cred.Operator != nil {
			t.Fatalf("%s: credential %s carries operator %q, so it would act as that person; want no operator", what, cred.ID, *cred.Operator)
		}
		return
	}
	if cred.Operator == nil || *cred.Operator != want {
		t.Fatalf("%s: credential %s carries operator %q (\"\" is none); want %q", what, cred.ID, deref(cred.Operator), want)
	}
	if !(&enroll.Service{Subjects: identities(t)}).PersonPodLogin(cred) {
		t.Fatalf("%s: credential %s (operator %q, subject %q) is not a person's pod login (enroll.Service.PersonPodLogin)", what, cred.ID, want, deref(cred.Subject))
	}
}

func TestPersonPodTokenLoginWritesThePersonAsOperator(t *testing.T) {
	svc := newPersonPodFixture(t)
	account, cred := personPodTokenLogin(t, svc, adaPodAccount, adaPodUID, adaLoginService)
	if account.Person != adaPerson || account.Service != adaLoginService {
		t.Fatalf("VerifyServiceToken(%s) = person %q, service %q; want %q, %q", adaPodAccount, account.Person, account.Service, adaPerson, adaLoginService)
	}
	if cred.Subject == nil || *cred.Subject != adaPodAccount || cred.PodUID != adaPodUID || cred.Service == nil || *cred.Service != adaLoginService {
		t.Fatalf("credential %s = subject %q, pod %q, service %q; want %s, %s, %s", cred.ID, deref(cred.Subject), cred.PodUID, deref(cred.Service), adaPodAccount, adaPodUID, adaLoginService)
	}
	wantOperator(t, "a pod-bound token of "+adaPodAccount, cred, adaPerson)
}

func TestPersonPodTokenBoundToNoPodLogsInWithNoOperator(t *testing.T) {
	svc := newPersonPodFixture(t)
	account, cred := personPodTokenLogin(t, svc, adaPodAccount, "", adaLoginService)
	if account.Person != adaPerson {
		t.Fatalf("VerifyServiceToken(%s, no pod) = person %q; want %q", adaPodAccount, account.Person, adaPerson)
	}
	if cred.PodUID != "" {
		t.Fatalf("credential %s names pod %q; want none", cred.ID, cred.PodUID)
	}
	wantOperator(t, "a token of "+adaPodAccount+" bound to no pod", cred, "")
}

func TestPersonPodOperatorsGiveAnUnmappedAccountNoOperator(t *testing.T) {
	for _, c := range []struct {
		name         string
		podOperators map[string]string
	}{
		{"the setting unset", nil},
		{"the setting maps another account", map[string]string{adaPodAccount: adaPerson}},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newPersonPodFixture(t)
			svc.Enroll.PodOperators = c.podOperators
			account, cred := personPodTokenLogin(t, svc, daemonTokenAccount, daemonPodUID, "legion-daemon")
			if account.Person != "" {
				t.Fatalf("VerifyServiceToken(%s) = person %q; want none", daemonTokenAccount, account.Person)
			}
			wantOperator(t, "a pod-bound token of "+daemonTokenAccount, cred, "")
		})
	}
}

func TestPersonPodLoginReadsTheSettingAtEachLogin(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(podOperators map[string]string)
		want   string
	}{
		{"the setting drops the account", func(m map[string]string) { delete(m, adaPodAccount) }, ""},
		{"the setting moves the account to another person", func(m map[string]string) { m[adaPodAccount] = gracePerson }, gracePerson},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newPersonPodFixture(t)
			ctx := context.Background()
			_, first := personPodTokenLogin(t, svc, adaPodAccount, adaPodUID, adaLoginService)
			wantOperator(t, "the first login of pod "+adaPodUID, first, adaPerson)

			c.change(svc.Enroll.PodOperators)
			account, next := personPodTokenLogin(t, svc, adaPodAccount, adaPodUID, adaLoginService)
			if account.Person != c.want {
				t.Fatalf("VerifyServiceToken(%s) after %s = person %q; want %q", adaPodAccount, c.name, account.Person, c.want)
			}
			if next.ID != first.ID {
				t.Fatalf("the next login of pod %s issued credential %s; want it to move credential %s", adaPodUID, next.ID, first.ID)
			}
			wantOperator(t, "the next login of pod "+adaPodUID+" after "+c.name, next, c.want)

			var operator *string
			var live int
			if err := svc.Store.Pool.QueryRow(ctx, `select operator, (select count(*) from launcher_credentials where subject=$2 and revoked_at is null)
				from launcher_credentials where id=$1`, first.ID, adaPodAccount).Scan(&operator, &live); err != nil {
				t.Fatalf("read launcher_credentials %s: %v", first.ID, err)
			}
			if c.want == "" && operator != nil {
				t.Fatalf("launcher_credentials %s has operator %q after %s; want null", first.ID, *operator, c.name)
			}
			if c.want != "" && (operator == nil || *operator != c.want) {
				t.Fatalf("launcher_credentials %s has operator %q (\"\" is null) after %s; want %q", first.ID, deref(operator), c.name, c.want)
			}
			if live != 1 {
				t.Fatalf("%s holds %d live credentials after the next login of pod %s; want 1", adaPodAccount, live, adaPodUID)
			}
		})
	}
}
