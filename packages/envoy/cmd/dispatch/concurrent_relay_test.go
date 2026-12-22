package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReplacementWhileV2LookupIsInFlight(t *testing.T) {
	for _, replacing := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%v", replacing), func(t *testing.T) {
			rig := newCredentialsRig(t, earlierAccountRigOptions())
			a := rig.signIn(rigAda)
			rig.mintPersonalToken(a)
			login := rig.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "relay-race-machine")
			id := pendingEarlierAccountRequest(t, rig, a, login.UserCode, false)
			path := "/api/v2/credential-requests/" + id + "/state"
			entered, release := make(chan struct{}), make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			var first atomic.Bool
			hook := func(r *http.Request) {
				if r.URL.Path == "/v1/machine-logins/lookup" && first.CompareAndSwap(false, true) {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}
			}
			rig.brokerFront.lookupHook.Store(&hook)
			result := make(chan credentialAnswer, 1)
			go func() {
				result <- rig.cookieSend(a, http.MethodPut, path, fmt.Sprintf(`{"state":"approved","code":%q}`, login.UserCode))
			}()
			testwait.Receive(t, "the version two decision's broker lookup", entered)
			if replacing {
				b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
				rig.signInAs(b, b.subject)
				requireEarlierAccount(t, rig, a, b)
			}
			close(release)
			got := testwait.Receive(t, "the version two decision", result)
			var relayed bool
			for _, ask := range rig.brokerFront.asks() {
				if ask.method == http.MethodPost && ask.path == "/v1/credential-requests/"+id+"/approve" {
					relayed = true
				}
			}
			if !replacing {
				if got.status != http.StatusOK || !relayed {
					t.Fatalf("control did not approve: relayed=%t; %d %s", relayed, got.status, got.body)
				}
				return
			}
			if got.status != http.StatusUnauthorized || got.code != "NO_IDENTITY" || relayed {
				t.Fatalf("A's session ended while lookup was paused: relayed=%t; %d %s; want no approval relayed and 401 NO_IDENTITY", relayed, got.status, got.body)
			}
		})
	}
}

func TestReplacementWhileADecisionRefreshesMembership(t *testing.T) {
	rig := newCredentialsRig(t, earlierAccountRigOptions())
	a := rig.signIn(rigAda)
	b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
	login := rig.client.DeviceLogin(t, ciphertest.NewSigningKey(t), a.email, "refresh-race-machine")
	id := pendingEarlierAccountRequest(t, rig, a, login.UserCode, false)
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	body := &decisionBodyGate{reader: strings.NewReader(fmt.Sprintf(`{"code":%q}`, login.UserCode)), entered: entered, release: release}
	path := "/api/v1/credential-requests/" + id + "/approve"
	req := httptest.NewRequest(http.MethodPost, rigOrigin+path, body).WithContext(testwait.Context(t))
	req.AddCookie(a.cookie)
	req.Header.Set("Origin", rigOrigin)
	req.Header.Set("Content-Type", "application/json")
	result := make(chan credentialAnswer, 1)
	go func() { result <- rig.serve(req) }()
	testwait.Receive(t, "A's decision to reach its body after admission", entered)

	setConfirmationAge(t, rig.people.pool, a.email, 2*time.Hour)
	fake := clocktest.New(time.Now())
	const delay = time.Second
	rig.google.DelayTokenOn(fake, delay)
	unblock.Do(func() { close(release) })
	fake.AwaitArmedAt(t, "A's membership refresh at Google", fake.Now().Add(delay))
	rig.google.DelayToken(0)
	rig.signInAs(b, b.subject)
	if row := anotherAccountMembership(t, rig, a.email); row.Held || row.Subject != b.subject {
		t.Fatalf("B's sign-in with no earlier access: held=%t account=%q, want B not held", row.Held, row.Subject)
	}
	fake.Advance(delay)

	got := testwait.Receive(t, "A's decision after the refresh answered", result)
	if got.status != http.StatusUnauthorized || got.code != "NO_IDENTITY" {
		t.Fatalf("A's session ended during the refresh: %s, want 401 NO_IDENTITY", got)
	}
	for _, ask := range rig.brokerFront.asks() {
		if ask.method == http.MethodPost && ask.path == strings.TrimPrefix(path, "/api") {
			t.Fatal("A's approval reached the broker after B's sign-in")
		}
	}
}

type decisionBodyGate struct {
	reader  *strings.Reader
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (b *decisionBodyGate) Read(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	return b.reader.Read(p)
}
