package cipher

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
)

func newBrokerRig(t *testing.T) *ciphertest.Rig {
	t.Helper()
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" && (os.Getenv("TEST_SRCDIR") != "" || os.Getenv("GITHUB_ACTIONS") == "true") {
		t.Fatal("BROKER_TEST_DATABASE_URL is unset; the target's PostgreSQL service sets it")
	}
	return ciphertest.NewRig(t)
}

func daemonTokenFile(t *testing.T, rig *ciphertest.Rig, account string, lifetime time.Duration) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(rig.MintAccountToken(t, account, lifetime)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func count(t *testing.T, rig *ciphertest.Rig, query string) int {
	t.Helper()
	var n int
	if err := rig.Store.Pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func enrollPod(t *testing.T, rig *ciphertest.Rig, c *Client, podUID string) Enrollment {
	t.Helper()
	e, err := c.Enroll(context.Background(), PodEnrollment{PodUID: podUID, Thumbprint: "tp-" + podUID, PodToken: rig.MintPodToken(t, podUID)})
	if err != nil || e.ID == "" {
		t.Fatalf("Enroll %s = %+v, %v", podUID, e, err)
	}
	return e
}

func TestContractARestartedDaemonLogsInWithItsTokenAndAsksNoOne(t *testing.T) {
	rig := newBrokerRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	first := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	if err := first.Start(ctx); err != nil {
		t.Fatalf("first boot's Start: %v", err)
	}
	earlier := enrollPod(t, rig, first, "pod-uid-1")
	cancel()

	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	restarted := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	if err := restarted.Start(ctx2); err != nil {
		t.Fatalf("restart's Start: %v", err)
	}
	if got := restarted.LoginStatus().State; got != "issued" {
		t.Fatalf("after the restart: LoginStatus = %q, want issued", got)
	}
	enrollPod(t, rig, restarted, "pod-uid-2")
	if err := restarted.Revoke(ctx2, earlier.ID); err != nil {
		t.Fatalf("the restart ends the pod the first boot enrolled: %v", err)
	}
	if _, err := first.Enroll(ctx2, PodEnrollment{PodUID: "pod-uid-3", Thumbprint: "tp-pod-uid-3", PodToken: rig.MintPodToken(t, "pod-uid-3")}); !isNoCredential(err, "") {
		t.Fatalf("the first boot's key after the restart = %v, want the broker's refusal", err)
	}
	if n := count(t, rig, `select count(*) from credential_requests`); n != 0 {
		t.Fatalf("the broker holds %d machine-login records, want none: no person approves a token login", n)
	}
	if n := count(t, rig, `select count(*) from launcher_credentials`); n != 1 {
		t.Fatalf("the broker holds %d launcher credentials, want the account's one", n)
	}
}

func TestContractARefusedCredentialLogsInAgain(t *testing.T) {
	rig := newBrokerRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Store.Pool.Exec(ctx, `update launcher_credentials set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Enroll(ctx, PodEnrollment{PodUID: "pod-uid-1", Thumbprint: "tp-1", PodToken: rig.MintPodToken(t, "pod-uid-1")}); !isNoCredential(err, "") {
		t.Fatalf("Enroll with an expired credential = %v, want NO_MACHINE_CREDENTIAL", err)
	}
	eventually(t, func() bool {
		_, err := c.Enroll(ctx, PodEnrollment{PodUID: "pod-uid-2", Thumbprint: "tp-2", PodToken: rig.MintPodToken(t, "pod-uid-2")})
		return err == nil
	}, "the login loop to log in again and a pod to enroll")
	if n := count(t, rig, `select count(*) from credential_requests`); n != 0 {
		t.Fatalf("the broker holds %d machine-login records, want none", n)
	}
}

func TestContractARenewalKeepsTheCredentialAndItsPods(t *testing.T) {
	rig := newBrokerRig(t)
	ctx := context.Background()
	c := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	first, err := c.Login(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := c.snapshot().cred
	enrolled := enrollPod(t, rig, c, "pod-uid-1")
	time.Sleep(10 * time.Millisecond)
	c.TokenFile = daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour+30*time.Second)
	renewed, err := c.Login(ctx)
	if err != nil {
		t.Fatal(err)
	}
	after := c.snapshot().cred
	if after.id != before.id || after.key != before.key || !renewed.After(first) {
		t.Fatalf("renewal moved the credential from %s to %s (same key %v), expiry %v to %v; want the same credential, later", before.id, after.id, after.key == before.key, first, renewed)
	}
	c.state.Store(&loginState{cred: before})
	if err := c.Revoke(ctx, enrolled.ID); err != nil {
		t.Fatalf("a proof under the credential as it was before the renewal: %v", err)
	}
	if n := count(t, rig, `select count(*) from launcher_credentials`); n != 1 {
		t.Fatalf("the broker holds %d launcher credentials, want the account's one", n)
	}
}

func TestContractOnlyTheListedAccountWithALiveTokenLogsIn(t *testing.T) {
	rig := newBrokerRig(t)
	ctx := context.Background()
	for _, c := range []struct {
		name, account string
		lifetime      time.Duration
		code          string
	}{
		{"an unlisted account", "system:serviceaccount:legion-system:someone-else", time.Hour, "ACCOUNT_NOT_LISTED"},
		{"an expired token", ciphertest.DaemonAccount, -time.Minute, "TOKEN_EXPIRED"},
	} {
		client := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, c.account, c.lifetime)}
		_, err := client.Login(ctx)
		var api *APIError
		if !errors.As(err, &api) || api.Code != c.code || client.LoginStatus().State != "failed" {
			t.Fatalf("%s: Login = %v, state %q; want %s and failed", c.name, err, client.LoginStatus().State, c.code)
		}
	}

	c := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	if _, err := c.Login(ctx); err != nil {
		t.Fatal(err)
	}
	enrollPod(t, rig, c, "pod-uid-1")
	rig.DropServiceLogin(ciphertest.DaemonAccount)
	if _, err := c.Enroll(ctx, PodEnrollment{PodUID: "pod-uid-2", Thumbprint: "tp-2", PodToken: rig.MintPodToken(t, "pod-uid-2")}); !isNoCredential(err, "") {
		t.Fatalf("Enroll once the account is unlisted = %v, want the broker's refusal", err)
	}
	_, err := c.Login(ctx)
	var api *APIError
	if !errors.As(err, &api) || api.Code != "ACCOUNT_NOT_LISTED" {
		t.Fatalf("Login once the account is unlisted = %v, want ACCOUNT_NOT_LISTED", err)
	}
}

func TestContractAPodEnrollmentStatesItsClaim(t *testing.T) {
	rig := newBrokerRig(t)
	ctx := context.Background()
	c := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	if _, err := c.Login(ctx); err != nil {
		t.Fatal(err)
	}
	const claim = "legion-acme-acme-12-planner"
	enrolled, err := c.Enroll(ctx, PodEnrollment{PodUID: "pod-uid-1", Thumbprint: "tp-1", PodToken: rig.MintPodToken(t, "pod-uid-1"), Session: "planner-session-1", Claim: claim})
	if err != nil {
		t.Fatalf("Enroll with a claim: %v", err)
	}
	var owner, stated *string
	if err := rig.Store.Pool.QueryRow(ctx, `select owner, claim from enrollments where id=$1`, enrolled.ID).Scan(&owner, &stated); err != nil {
		t.Fatal(err)
	}
	if want := "claim:" + ciphertest.DaemonAccount + "/" + claim; owner == nil || *owner != want || stated == nil || *stated != claim {
		t.Fatalf("the enrollment records owner %v and claim %v, want %s and %s", deref(owner), deref(stated), want, claim)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

func TestContractARegistrationIsAuthenticatedByTheDaemonsOwnToken(t *testing.T) {
	rig := newBrokerRig(t)
	ctx := context.Background()
	podToken := rig.MintPodToken(t, "pod-uid-registered")
	for _, c := range []struct {
		name, account string
		status        int
		code          string
	}{
		{"the daemon's own token", ciphertest.DaemonAccount, http.StatusForbidden, "POD_ACCOUNT_NOT_LISTED"},
		{"an unlisted account's token", "system:serviceaccount:legion-system:someone-else", http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
	} {
		client := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, c.account, time.Hour)}
		_, err := client.RegisterPodSession(ctx, "pod-uid-registered", podToken, "ses_contract", testThumbprint, 1)
		var api *APIError
		if !errors.As(err, &api) || api.Status != c.status || api.Code != c.code {
			t.Fatalf("%s: RegisterPodSession = %v, want %d %s", c.name, err, c.status, c.code)
		}
	}
}

type rolesSubject struct{ token string }

func (s rolesSubject) Token(context.Context) (string, string, error) {
	return s.token, "urn:envoy:params:oauth:token-type:kubernetes-service-account", nil
}

func (rolesSubject) Describe() string { return "the issue pod's exchange token" }

func TestContractASiblingRoleIsRefusedAnotherRolesSession(t *testing.T) {
	rig := newBrokerRig(t)
	ctx := context.Background()
	const (
		pod      = "pod-uid-siblings"
		sessionA = "ses-role-a"
		sessionB = "ses-role-b"
	)
	keyA, keyB := mustTestKey(t), mustTestKey(t)
	daemon := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	podToken := rig.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour)
	for session, key := range map[string]*ecdsa.PrivateKey{sessionA: keyA, sessionB: keyB} {
		if _, err := daemon.RegisterPodSession(ctx, pod, podToken, session, keyThumbprint(t, key), 1); err != nil {
			t.Fatalf("the daemon's registration of %s for %s: %v", session, pod, err)
		}
	}

	exchangeToken := rig.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod)
	trade := func(key *ecdsa.PrivateKey, session string) error {
		t.Helper()
		return tradeAs(t, rig, exchangeToken, key, session)
	}
	err := trade(keyA, sessionB)
	var refused *cipherclient.RefusedError
	if !errors.As(err, &refused) || refused.Code != "invalid_grant" || !strings.Contains(refused.Description, sessionB) {
		t.Fatalf("role A, holding the pod's exchange token and its own key, traded for role B's session %s: %v; want it refused invalid_grant naming %s", sessionB, err, sessionB)
	}
	for _, c := range []struct {
		key     *ecdsa.PrivateKey
		session string
	}{{keyB, sessionB}, {keyA, sessionA}} {
		if err := trade(c.key, c.session); err != nil {
			t.Errorf("a trade for %s proved with that role's own key: %v, want it admitted", c.session, err)
		}
	}
}

func keyThumbprint(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	tp, err := thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return tp
}

func tradeAs(t *testing.T, rig *ciphertest.Rig, exchangeToken string, key *ecdsa.PrivateKey, session string) error {
	t.Helper()
	client, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(rig.URL), Key: key, Subject: rolesSubject{token: exchangeToken}, Session: session})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Token(context.Background())
	return err
}

func TestContractALateOldIncarnationWriteKeepsTheNewKey(t *testing.T) {
	rig := newBrokerRig(t)
	ctx := context.Background()
	const (
		pod     = "pod-uid-relaunched"
		session = "ses-relaunched"
	)
	oldKey, newKey := mustTestKey(t), mustTestKey(t)
	daemon := &Client{URL: rig.URL, TokenFile: daemonTokenFile(t, rig, ciphertest.DaemonAccount, time.Hour)}
	podToken := rig.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour)

	if _, err := daemon.RegisterPodSession(ctx, pod, podToken, session, keyThumbprint(t, newKey), 2); err != nil {
		t.Fatalf("the new process's registration of %s at generation 2: %v", session, err)
	}
	_, err := daemon.RegisterPodSession(ctx, pod, podToken, session, keyThumbprint(t, oldKey), 1)
	var superseded *SupersededError
	if !errors.As(err, &superseded) || superseded.Sent != 1 || superseded.Answered != 2 {
		t.Fatalf("the earlier process's late write of %s at generation 1 = %v, want it answered as superseded by generation 2", session, err)
	}

	exchangeToken := rig.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod)
	if err := tradeAs(t, rig, exchangeToken, newKey, session); err != nil {
		t.Errorf("a trade for %s proved with the new process's key: %v, want it admitted: the late write put the old key back", session, err)
	}
	err = tradeAs(t, rig, exchangeToken, oldKey, session)
	var refused *cipherclient.RefusedError
	if !errors.As(err, &refused) || refused.Code != "invalid_grant" || !strings.Contains(refused.Description, session) {
		t.Errorf("a trade for %s proved with the earlier process's key: %v, want it refused invalid_grant naming %s", session, err, session)
	}
}
