package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

type wireTokenLogin struct {
	CredentialID string    `json:"credential_id"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (ts *testServer) accountToken(t *testing.T, account, podUID string, lifetime time.Duration) string {
	t.Helper()
	return ts.audienceToken(t, account, podUID, podAudience, lifetime)
}

func (ts *testServer) tokenLogin(t *testing.T, token, request string) (int, []byte) {
	t.Helper()
	return ts.req(t, http.MethodPost, "/v1/launcher-credentials/token", nil, map[string]any{"token": token, "request": request})
}

func (ts *testServer) daemonRequest(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	return signMachineLoginRequest(t, key, ts.URL, "", "legion-daemon-test-7d9f", "legion-daemon")
}

func (ts *testServer) enrollPodWith(t *testing.T, key *ecdsa.PrivateKey, credentialID string) (int, []byte) {
	t.Helper()
	podUID := uuid.NewString()
	return ts.launcher(t, key, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"pod_token": ts.podToken(t, workerAccount, podUID),
	})
}

// If this test fails because it is brittle, delete it.
func TestAServiceLogsInWithItsOwnTokenAndNoOneApproves(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	key := newSigningKey(t)
	daemonPod := uuid.NewString()
	before := time.Now()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, daemonPod, 20*time.Minute), ts.daemonRequest(t, key))
	if status != http.StatusOK {
		t.Fatalf("token login = %d %s, want 200", status, body)
	}
	login := decode[wireTokenLogin](t, body)
	if want := before.Add(20 * time.Minute).Truncate(time.Second); login.ExpiresAt.Before(want.Add(-time.Second)) || login.ExpiresAt.After(want.Add(2*time.Second)) {
		t.Fatalf("expires_at = %s, want the token's own expiry, about %s", login.ExpiresAt, want)
	}
	if status, body := ts.enrollPodWith(t, key, login.CredentialID); status != http.StatusCreated {
		t.Fatalf("enroll a pod with the token-issued credential = %d %s, want 201", status, body)
	}
	if got := ts.column(t, `select count(*)::text from credential_requests`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("credential-request records = %v, want none: no person approves a token login", got)
	}
	if got := ts.column(t, `select coalesce(service,'') || ' ' || host || ' ' || coalesce(subject,'') from launcher_credentials where id=$1`, login.CredentialID); !slices.Equal(got, []string{"legion-daemon legion-system/legion-daemon-test " + daemonAccount}) {
		t.Fatalf("launcher credential = %v, want legion-daemon on host legion-system/legion-daemon-test for %s", got, daemonAccount)
	}
	if got := ts.column(t, `select actor || ' ' || (detail->>'subject') || ' ' || (detail->>'pod_uid') || ' ' || (detail->>'key_thumbprint')
		from audit where kind='launcher_credential.token_login'`); !slices.Equal(got, []string{record.LauncherActor(login.CredentialID) + " " + daemonAccount + " " + daemonPod + " " + thumbprintOf(t, key)}) {
		t.Fatalf("token_login audit rows = %v, want one naming the account, its pod and the key", got)
	}
	if got := ts.column(t, `select ((detail->>'token_expires_at')::timestamptz = (detail->>'expires_at')::timestamptz)::text from audit where kind='launcher_credential.token_login'`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("token_login audit row's token_expires_at matches its expires_at = %v, want true for a 20-minute token", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenLoginIsCappedAtAnHour(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	before := time.Now()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour+40*time.Second), ts.daemonRequest(t, newSigningKey(t)))
	if status != http.StatusOK {
		t.Fatalf("token login = %d %s, want 200", status, body)
	}
	if got := decode[wireTokenLogin](t, body).ExpiresAt; got.Before(before.Add(time.Hour-time.Second)) || got.After(time.Now().Add(time.Hour)) {
		t.Fatalf("expires_at = %s, want an hour after the login", got)
	}
	if got := ts.column(t, `select ((detail->>'token_expires_at')::timestamptz > (detail->>'expires_at')::timestamptz)::text from audit where kind='launcher_credential.token_login'`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("token_login audit row's token_expires_at after its expires_at = %v, want true", got)
	}
}

func TestATokenLoginRefusesAKeyAnotherLoginHolds(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	personsID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox")
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, key))
	if status != http.StatusConflict || decode[wireError](t, body).Code != "KEY_HOLDS_LIVE_CREDENTIAL" {
		t.Fatalf("token login with a person's key = %d %s, want 409 KEY_HOLDS_LIVE_CREDENTIAL", status, body)
	}
	if got := ts.column(t, `select count(*)::text from launcher_credentials where subject is not null`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("token-issued credentials = %v, want none", got)
	}
	if got := ts.column(t, `select key_thumbprint from launcher_credentials where id=$1`, personsID); !slices.Equal(got, []string{thumbprintOf(t, key)}) {
		t.Fatalf("the person's credential's key = %v, want it unchanged", got)
	}
}

func TestAVerifiedAccountSpendsItsOwnBucketToo(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		if status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, newSigningKey(t))); status != want {
			t.Fatalf("the daemon's login %d = %d %s, want %d", i, status, body, want)
		}
	}
}

func TestALoginBoundToNoPodSpendsItsAccountsCeilingToo(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 2},
		}
	})
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		if status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, newSigningKey(t))); status != want {
			t.Fatalf("the daemon's login %d with a token bound to no pod = %d %s, want %d: it spends its account's ceiling of 2 too", i+1, status, body, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenLoginTheBrokerCouldNotCompleteSpendsNoAccountBucket(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 2},
		}
	})
	ts.Store.Close()
	for i := range 4 {
		status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, newSigningKey(t)))
		if status < 500 || status > 599 {
			t.Fatalf("the daemon's login %d with the database away = %d %s, want a 5xx: a login the broker could not complete spends none of its account's bucket of 2 or of its ceiling of 2", i, status, body)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenLoginTheBrokerCouldNotCompleteSpendsNoAddressBucket(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	ts.Store.Close()
	for i := range 4 {
		status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, newSigningKey(t)))
		if status < 500 || status > 599 {
			t.Fatalf("the daemon's login %d with the database away = %d %s, want a 5xx: a login the broker could not complete spends none of its address's bucket of 2", i, status, body)
		}
	}
}

func TestATokenThatDoesNotVerifySpendsItsAddressBucketWhileTheDatabaseIsAway(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	ts.Store.Close()
	forger := oidctest.NewKey(t, "forger")
	for i, want := range []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusTooManyRequests} {
		claims := ts.podIssuer.Claims(daemonAccount, podAudience)
		status, body := ts.tokenLogin(t, ts.podIssuer.Mint(t, forger, claims), ts.daemonRequest(t, newSigningKey(t)))
		if status != want {
			t.Fatalf("forged token claiming %s with the database away, attempt %d = %d %s, want %d", daemonAccount, i, status, body, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedTokenLoginStillSpendsItsAccountBucket(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 5},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	for i := range 5 {
		request := signMachineLoginRequest(t, newSigningKey(t), ts.URL, "", "legion-daemon-test-7d9f", "other-service")
		status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), request)
		if status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_NOT_LISTED" {
			t.Fatalf("the daemon's login %d naming another service = %d %s, want 403 ACCOUNT_NOT_LISTED", i, status, body)
		}
	}
	request := signMachineLoginRequest(t, newSigningKey(t), ts.URL, "", "legion-daemon-test-7d9f", "other-service")
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), request)
	if refusal := decode[wireError](t, body); status != http.StatusTooManyRequests || refusal.Code != "RATE_LIMITED" ||
		!strings.Contains(refusal.Error, "too many token logins for this ServiceAccount") {
		t.Fatalf("the daemon's sixth refused login = %d %s, want 429 RATE_LIMITED: too many token logins for this ServiceAccount", status, body)
	}
}

func TestARestartLogsInAgainAndKeepsItsOneCredential(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	firstKey := newSigningKey(t)
	daemonPod := uuid.NewString()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, daemonPod, time.Hour), ts.daemonRequest(t, firstKey))
	if status != http.StatusOK {
		t.Fatalf("first boot's token login = %d %s, want 200", status, body)
	}
	first := decode[wireTokenLogin](t, body)
	status, body = ts.enrollPodWith(t, firstKey, first.CredentialID)
	if status != http.StatusCreated {
		t.Fatalf("first boot's enrollment = %d %s, want 201", status, body)
	}
	earlier := decode[wireEnrolled](t, body).EnrollmentID

	restartKey := newSigningKey(t)
	status, body = ts.tokenLogin(t, ts.accountToken(t, daemonAccount, daemonPod, time.Hour), ts.daemonRequest(t, restartKey))
	if status != http.StatusOK {
		t.Fatalf("restart's token login = %d %s, want 200", status, body)
	}
	if restart := decode[wireTokenLogin](t, body); restart.CredentialID != first.CredentialID {
		t.Fatalf("restart's credential = %s, want the pod's one credential %s", restart.CredentialID, first.CredentialID)
	}
	if status, body := ts.enrollPodWith(t, firstKey, first.CredentialID); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("the first boot's key after the restart = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	if status, body := ts.enrollPodWith(t, restartKey, first.CredentialID); status != http.StatusCreated {
		t.Fatalf("the restart's key enrolls a pod = %d %s, want 201", status, body)
	}
	if status, body := ts.launcher(t, restartKey, first.CredentialID, http.MethodDelete, "/v1/enrollments/"+earlier, nil); status != http.StatusNoContent {
		t.Fatalf("the restart ends the pod the first boot enrolled = %d %s, want 204", status, body)
	}
	if got := ts.column(t, `select count(*)::text from launcher_credentials`); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("launcher credentials = %v, want the pod's one", got)
	}
}

func TestAReplacedPodGetsALoginOfItsOwnAndEndsItsPredecessorsPods(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	firstKey := newSigningKey(t)
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, uuid.NewString(), time.Hour), ts.daemonRequest(t, firstKey))
	if status != http.StatusOK {
		t.Fatalf("the first pod's token login = %d %s, want 200", status, body)
	}
	first := decode[wireTokenLogin](t, body)
	status, body = ts.enrollPodWith(t, firstKey, first.CredentialID)
	if status != http.StatusCreated {
		t.Fatalf("the first pod's enrollment = %d %s, want 201", status, body)
	}
	earlier := decode[wireEnrolled](t, body).EnrollmentID

	nextKey := newSigningKey(t)
	status, body = ts.tokenLogin(t, ts.accountToken(t, daemonAccount, uuid.NewString(), time.Hour), ts.daemonRequest(t, nextKey))
	if status != http.StatusOK {
		t.Fatalf("the replacement pod's token login = %d %s, want 200", status, body)
	}
	next := decode[wireTokenLogin](t, body)
	if next.CredentialID == first.CredentialID {
		t.Fatalf("the replacement pod took credential %s over, want one of its own", first.CredentialID)
	}
	if got := ts.column(t, `select count(*)::text from launcher_credentials where subject=$1 and revoked_at is null`, daemonAccount); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("live credentials of the account = %v, want one per pod", got)
	}
	if status, body := ts.enrollPodWith(t, nextKey, next.CredentialID); status != http.StatusCreated {
		t.Fatalf("the replacement pod's enrollment = %d %s, want 201", status, body)
	}
	if status, body := ts.launcher(t, nextKey, next.CredentialID, http.MethodDelete, "/v1/enrollments/"+earlier, nil); status != http.StatusNoContent {
		t.Fatalf("the replacement ends the first pod's enrollment = %d %s, want 204", status, body)
	}
	if got := ts.column(t, `select (revoked_at is not null)::text from enrollments where id=$1`, earlier); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the first pod's enrollment ended = %v, want true: ended at once, not at its lease", got)
	}
}

func TestEachPodOfAnAccountHoldsALiveLoginOfItsOwn(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	type pod struct {
		uid, credential string
		key             *ecdsa.PrivateKey
	}
	pods := []*pod{
		{uid: "pod-uid-first-" + uuid.NewString(), key: newSigningKey(t)},
		{uid: "pod-uid-second-" + uuid.NewString(), key: newSigningKey(t)},
	}
	for _, p := range pods {
		p.credential = ts.podLogin(t, p.key, p.uid)
	}
	if pods[0].credential == pods[1].credential {
		t.Fatalf("the two pods of %s hold one credential %s, want one each", daemonAccount, pods[0].credential)
	}
	if got := ts.column(t, `select count(*)::text from launcher_credentials where subject=$1 and revoked_at is null`, daemonAccount); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("live credentials of the account = %v, want one per pod", got)
	}
	for _, p := range pods {
		if got := ts.column(t, `select coalesce(pod_uid,'') from launcher_credentials where id=$1`, p.credential); !slices.Equal(got, []string{p.uid}) {
			t.Errorf("credential %s's pod = %v, want the pod whose login made it, %s", p.credential, got, p.uid)
		}
		if status, body := ts.enrollPodWith(t, p.key, p.credential); status != http.StatusCreated {
			t.Errorf("pod %s's key enrols under its own credential = %d %s, want 201", p.uid, status, body)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTwoPodsOfAnAccountLoggingInAtOnceEachKeepALoginOfTheirOwn(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	type pod struct {
		key    *ecdsa.PrivateKey
		login  []byte
		status int
		body   []byte
		err    error
	}
	pods := make([]*pod, 2)
	for i := range pods {
		key := newSigningKey(t)
		login, err := json.Marshal(map[string]any{
			"token":   ts.accountToken(t, daemonAccount, fmt.Sprintf("pod-uid-at-once-%d-%s", i, uuid.NewString()), time.Hour),
			"request": ts.daemonRequest(t, key),
		})
		if err != nil {
			t.Fatalf("marshal pod %d's login: %v", i, err)
		}
		pods[i] = &pod{key: key, login: login}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, p := range pods {
		wg.Go(func() {
			<-start
			resp, err := http.Post(ts.URL+"/v1/launcher-credentials/token", "application/json", bytes.NewReader(p.login))
			if err != nil {
				p.err = err
				return
			}
			defer resp.Body.Close()
			p.status = resp.StatusCode
			p.body, p.err = io.ReadAll(resp.Body)
		})
	}
	close(start)
	wg.Wait()
	for i, p := range pods {
		if p.err != nil || p.status != http.StatusOK {
			t.Fatalf("pod %d's token login = %d %s, %v; want 200", i, p.status, p.body, p.err)
		}
	}
	for i, p := range pods {
		credential := decode[wireTokenLogin](t, p.body).CredentialID
		if status, body := ts.enrollPodWith(t, p.key, credential); status != http.StatusCreated {
			t.Errorf("pod %d's key enrols under the credential its login answered, %s = %d %s, want 201", i, credential, status, body)
		}
	}
}

func TestAPodBoundLoginFromBeforeTheUpgradeRenewsOnItsOwnRow(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	key := newSigningKey(t)
	daemonPod := uuid.NewString()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, daemonPod, time.Hour), ts.daemonRequest(t, key))
	if status != http.StatusOK {
		t.Fatalf("the daemon's login before the upgrade = %d %s, want 200", status, body)
	}
	before := decode[wireTokenLogin](t, body)
	status, body = ts.enrollPodWith(t, key, before.CredentialID)
	if status != http.StatusCreated {
		t.Fatalf("the enrollment it made before the upgrade = %d %s, want 201", status, body)
	}
	enrollment := decode[wireEnrolled](t, body).EnrollmentID
	if _, err := ts.Store.Pool.Exec(context.Background(), `update launcher_credentials set pod_uid=null where id=$1`, before.CredentialID); err != nil {
		t.Fatal(err)
	}

	status, body = ts.tokenLogin(t, ts.accountToken(t, daemonAccount, daemonPod, time.Hour), ts.daemonRequest(t, key))
	if status != http.StatusOK {
		t.Fatalf("the daemon's renewal after the upgrade = %d %s, want 200: its own key on its own row", status, body)
	}
	if after := decode[wireTokenLogin](t, body); after.CredentialID != before.CredentialID {
		t.Fatalf("the renewal's credential = %s, want the row the daemon already holds, %s", after.CredentialID, before.CredentialID)
	}
	if got := ts.column(t, `select count(*)::text from launcher_credentials`); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("launcher credentials = %v, want the one row, now bound to its pod", got)
	}
	if got := ts.column(t, `select coalesce(pod_uid,'') from launcher_credentials where id=$1`, before.CredentialID); !slices.Equal(got, []string{daemonPod}) {
		t.Fatalf("the row's pod = %v, want the pod the renewal's token proved, %s", got, daemonPod)
	}
	if status, body := ts.launcher(t, key, before.CredentialID, http.MethodDelete, "/v1/enrollments/"+enrollment, nil); status != http.StatusNoContent {
		t.Fatalf("it still ends the pod it enrolled before the upgrade = %d %s, want 204", status, body)
	}
}

func TestATokenLoginRefusesWhatDoesNotProveTheAccount(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	wrongAudience := ts.podIssuer.Claims(daemonAccount, "somebody-else")
	replayed := ts.daemonRequest(t, newSigningKey(t))
	if status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), replayed); status != http.StatusOK {
		t.Fatalf("the first use of the request = %d %s, want 200", status, body)
	}
	if _, err := ts.Store.Pool.Exec(context.Background(), `update launcher_credentials set revoked_at=now()`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, token, request string
		status               int
		code                 string
	}{
		{"another ServiceAccount's token", ts.accountToken(t, workerAccount, uuid.NewString(), time.Hour), ts.daemonRequest(t, newSigningKey(t)), http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"an expired token", ts.accountToken(t, daemonAccount, uuid.NewString(), -time.Minute), ts.daemonRequest(t, newSigningKey(t)), http.StatusUnauthorized, "TOKEN_EXPIRED"},
		{"a token that lives three hours", ts.accountToken(t, daemonAccount, "", 3*time.Hour), ts.daemonRequest(t, newSigningKey(t)), http.StatusUnauthorized, "TOKEN_TOO_LONG_LIVED"},
		{"a token for another audience", ts.podIssuer.Mint(t, ts.podKey, wrongAudience), ts.daemonRequest(t, newSigningKey(t)), http.StatusUnauthorized, "TOKEN_INVALID"},
		{"a token the issuer never signed", "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln", ts.daemonRequest(t, newSigningKey(t)), http.StatusUnauthorized, "TOKEN_INVALID"},
		{"a request naming another service", ts.accountToken(t, daemonAccount, "", time.Hour), signMachineLoginRequest(t, newSigningKey(t), ts.URL, "", "legion-daemon-test-7d9f", "other-service"), http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"a replayed request object", ts.accountToken(t, daemonAccount, "", time.Hour), replayed, http.StatusBadRequest, "REQUEST_INVALID"},
	} {
		if status, body := ts.tokenLogin(t, c.token, c.request); status != c.status || decode[wireError](t, body).Code != c.code {
			t.Errorf("%s = %d %s, want %d %s", c.name, status, body, c.status, c.code)
		}
	}
	if got := ts.column(t, `select count(*)::text from launcher_credentials where revoked_at is null`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("live launcher credentials = %v, want none: every refused login issues nothing", got)
	}
}

func TestAnAccountTakenOffTheListLosesItsCredential(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	credentialID, key := ts.mintServiceLauncherCredential(t)
	if status, body := ts.enrollPodWith(t, key, credentialID); status != http.StatusCreated {
		t.Fatalf("enroll while listed = %d %s, want 201", status, body)
	}
	delete(ts.ServiceLogins, daemonAccount)
	if status, body := ts.enrollPodWith(t, key, credentialID); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("enroll once unlisted = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	if status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, newSigningKey(t))); status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_NOT_LISTED" {
		t.Fatalf("token login once unlisted = %d %s, want 403 ACCOUNT_NOT_LISTED", status, body)
	}
}

func TestAServiceDeviceCodeLoginIsRefused(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	for _, hint := range []string{"", testApprover} {
		status, body := ts.deviceLogin(t, newSigningKey(t), hint, "cluster.example", "legion-daemon")
		if desc, _ := body["error_description"].(string); status != http.StatusBadRequest || !strings.HasPrefix(desc, "SERVICE_LOGS_IN_WITH_TOKEN: ") {
			t.Fatalf("a service's device-code login (login_hint %q) = %d %v, want 400 SERVICE_LOGS_IN_WITH_TOKEN", hint, status, body)
		}
	}
	if got := ts.column(t, `select count(*)::text from credential_requests`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("credential-request records = %v, want none", got)
	}
}

func TestAnyoneRevokesAServicesTokenLoginAndItLogsInAgain(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	credentialID, key := ts.mintServiceLauncherCredential(t)
	status, body := ts.enrollPodWith(t, key, credentialID)
	if status != http.StatusCreated {
		t.Fatalf("enroll a pod = %d %s, want 201", status, body)
	}
	enrollment := decode[wireEnrolled](t, body).EnrollmentID
	for _, person := range []string{testApprover, "bob@example.com"} {
		logins := ts.machineLogins(t, person)
		if len(logins) != 1 || logins[0].CredentialID != credentialID || logins[0].Service == nil || *logins[0].Service != "legion-daemon" ||
			logins[0].ApprovedBy != "" || logins[0].Subject == nil || *logins[0].Subject != daemonAccount || logins[0].Host != "legion-system/legion-daemon-test" {
			t.Fatalf("machine logins of %s = %+v, want the daemon's token login, approved by no one", person, logins)
		}
	}
	if status, body := ts.ui(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver", map[string]any{"approver": "bob@example.com"}); status != http.StatusOK {
		t.Fatalf("bob revokes the daemon's token login = %d %s, want 200", status, body)
	}
	if got := ts.column(t, `select (revoked_at is not null)::text from enrollments where id=$1`, enrollment); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the pod's enrollment after the revoke: revoked = %v, want true", got)
	}
	if status, body := ts.enrollPodWith(t, key, credentialID); status != http.StatusUnauthorized {
		t.Fatalf("the revoked credential enrolls = %d %s, want 401", status, body)
	}
	again, againKey := ts.mintServiceLauncherCredential(t)
	if again == credentialID {
		t.Fatal("the daemon's next token login answered the revoked credential, want a new one")
	}
	if status, body := ts.enrollPodWith(t, againKey, again); status != http.StatusCreated {
		t.Fatalf("the new credential enrolls = %d %s, want 201", status, body)
	}
}

func TestATokenLoginEnrolsOnlyItsOwnPodAndItsServicesOverTheWire(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	key := newSigningKey(t)
	ownPod := uuid.NewString()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, ownPod, 20*time.Minute), ts.daemonRequest(t, key))
	if status != http.StatusOK {
		t.Fatalf("token login = %d %s, want 200", status, body)
	}
	credentialID := decode[wireTokenLogin](t, body).CredentialID

	enrol := func(account, podUID, session string) (int, []byte) {
		t.Helper()
		enrolment := map[string]any{
			"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)),
			"pod_token": ts.podToken(t, account, podUID),
		}
		if session != "" {
			enrolment["session_id"] = session
		}
		return ts.launcher(t, key, credentialID, http.MethodPost, "/v1/enrollments", enrolment)
	}
	if status, body := enrol(daemonAccount, uuid.NewString(), ""); status != http.StatusForbidden || decode[wireError](t, body).Code != "POD_SELF_ENROLL_ONLY" {
		t.Fatalf("enrol another pod of its own account = %d %s, want 403 POD_SELF_ENROLL_ONLY", status, body)
	}
	if status, body := enrol(daemonAccount, ownPod, "worker-g1"); status != http.StatusForbidden || decode[wireError](t, body).Code != "POD_SELF_ENROLL_NO_SESSION" {
		t.Fatalf("enrol its own pod under a session name = %d %s, want 403 POD_SELF_ENROLL_NO_SESSION", status, body)
	}
	if status, body := enrol(daemonAccount, ownPod, ""); status != http.StatusCreated {
		t.Fatalf("enrol its own pod = %d %s, want 201", status, body)
	}
	if status, body := enrol("system:serviceaccount:other:stranger", uuid.NewString(), ""); status != http.StatusForbidden || decode[wireError](t, body).Code != "POD_NOT_LAUNCHED" {
		t.Fatalf("enrol a pod of an account no setting binds = %d %s, want 403 POD_NOT_LAUNCHED", status, body)
	}
	if status, body := ts.enrollPodWith(t, key, credentialID); status != http.StatusCreated {
		t.Fatalf("enrol a pod of the account it launches = %d %s, want 201", status, body)
	}
}
