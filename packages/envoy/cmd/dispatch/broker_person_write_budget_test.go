package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBrokerAuthenticatedRelayTimesOutBeforeSending(t *testing.T) {
	t.Parallel()
	testBrokerAuthenticatedRelayDeadline(t, false)
}

func TestSlowBrokerLivenessReadSpendsTheRelayBudget(t *testing.T) {
	t.Parallel()
	testBrokerAuthenticatedRelayDeadline(t, true)
}

func testBrokerAuthenticatedRelayDeadline(t *testing.T, slow bool) {
	t.Helper()
	r := newApprovalCredentialsRig(t)
	a := r.signIn(rigAda)
	key := ciphertest.NewSigningKey(t)
	form := r.machineSignInForm(a)
	form.Set("requested_token_type", oauthwire.TokenTypeProxyPlaceholder)
	grant, got := r.tokenRequest(key, form)
	if got.status != http.StatusOK || grant.GrantID == "" {
		t.Fatalf("open a broker approve grant: %s", got)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	token := r.broker.MintApproveGrantForTest(t, grant.GrantID, thumbprint)
	ctx := testwait.Context(t)

	login := r.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "bounded-relay")
	id := pendingEarlierAccountRequest(t, r, a, login.UserCode, false)
	relayedPath := "/v1/credential-requests/" + id + "/approve"
	path, body := "/api"+relayedPath, fmt.Sprintf(`{"code":%q}`, login.UserCode)
	capture := &proofCapture{}
	sign, err := http.NewRequestWithContext(ctx, http.MethodPost, rigOrigin+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	sign.Header.Set("Authorization", "DPoP "+token)
	resp, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, capture)}).Do(sign)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	req := httptest.NewRequest(http.MethodPost, rigOrigin+path, strings.NewReader(body)).WithContext(ctx)
	req.Header = capture.last.Header.Clone()
	req.Header.Set("Content-Type", "application/json")

	lock, err := r.people.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select 1 from people where email = $1 for update`, a.email); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	recheckStarted := make(chan time.Time, 1)
	if slow {
		delayFinalIntrospection := func(req *http.Request) {
			if req.URL.Path != ciphertoken.IntrospectPath || calls.Add(1) != 2 {
				return
			}
			recheckStarted <- time.Now()
			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-req.Context().Done():
			}
		}
		r.brokerFront.lookupHook.Store(&delayFinalIntrospection)
	}
	result := make(chan credentialAnswer, 1)
	go func() { result <- r.serve(req) }()
	_, early, answered := earlierAccountLockWait(t, r.people.pool, lock.Conn().PgConn().PID(), "select %from people where email = $1 for share", result)
	if answered {
		t.Fatalf("the broker-authenticated relay did not wait on the people lock: %s", early)
	}
	expires := time.Now().Add(6 * time.Second)
	if slow {
		expires = testwait.Receive(t, "fresh liveness read to reach the broker", recheckStarted).Add(6 * time.Second)
	}
	select {
	case got := <-result:
		if got.status != http.StatusInternalServerError || got.code != "INTERNAL" {
			t.Fatalf("broker-authenticated relay past the deadline: %s, want 500 INTERNAL", got)
		}
	case <-time.After(time.Until(expires)):
		if err := lock.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the action after releasing the lock past the deadline", result)
		t.Fatalf("broker-authenticated relay outlived its budget and returned %d after unlock", got.status)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ask := range r.brokerFront.asks() {
		if ask.method == http.MethodPost && ask.path == relayedPath {
			t.Fatal("the expired approval reached the broker")
		}
	}
}

func newApprovalCredentialsRig(t *testing.T) *credentialsRig {
	t.Helper()
	options := earlierAccountRigOptions(ciphertest.WithPersonSignInApproval(&oauth.ApproveSettings{
		EntryDigest: strings.Repeat("ab", 32), ProxyURL: "http://proxy.test:3128",
		ProxyRoots: func() string { return "-----BEGIN CERTIFICATE-----\ntest\n-----END CERTIFICATE-----\n" },
		Host:       "dispatch.test",
	}))
	options.machineSignIn = true
	return newCredentialsRig(t, options)
}
