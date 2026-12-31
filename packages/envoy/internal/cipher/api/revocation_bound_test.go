package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (ts *testServer) replica(t *testing.T, adjust func(*oauth.Config), holdGate *hold.Gate) string {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	deps := ts.deps
	deps.PublicURL = srv.URL
	withProvider(t, adjust)(&deps)
	deps.Hold = holdGate
	api.Register(mux, deps)
	return srv.URL
}

func secondGate(ts *testServer, dispatchURL string, account *brokerAccount) (*projectaccess.Client, *hold.Gate) {
	access := projectaccess.New(dispatchURL, account, nil)
	access.Keep(ts.Store, nil, nil)
	return access, hold.New(hold.Config{Access: access})
}

func introspectAt(t *testing.T, client *http.Client, base, bearer, token string) oauthwire.Introspection {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, base+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+bearer)
	sent := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s/v1/oauth/introspect: %v", base, err)
	}
	defer response.Body.Close()
	var answer oauthwire.Introspection
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("POST %s/v1/oauth/introspect = %d (%v), want 200 and an introspection", base, response.StatusCode, err)
	}
	ciphertest.RequireValidFor(t, answer, sent, time.Now())
	return answer
}

const holderOrigin = "https://holder.example.test"

type memoryProofs struct {
	mu    sync.Mutex
	spent map[string]bool
}

func (m *memoryProofs) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := jti + "\x00" + htu
	if m.spent[key] {
		return true, nil
	}
	m.spent[key] = true
	return false, nil
}

type delayedAnswers struct {
	t        testing.TB
	base     http.RoundTripper
	delay    time.Duration
	armed    atomic.Bool
	answered chan struct{}
	release  <-chan struct{}
}

func (d *delayedAnswers) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := d.base.RoundTrip(request)
	if err == nil && d.armed.CompareAndSwap(true, false) {
		close(d.answered)
		<-d.release
	}
	testwait.Span(d.t, d.delay, "positions the answer's arrival on the wall clock, the delay after the broker gave it: "+
		"the holder counts the answer's deadline on its real monotonic clock and the replica its validity on its real "+
		"clock, which only real time moves, and nothing the holder or the broker does marks that moment")
	return response, err
}

type presentation struct {
	at  time.Time
	err error
}

//nolint:paralleltest // it measures the ten-second wall-clock bound of a revocation, which the load of the package's parallel tests could push past.
func TestARevokedTokenIsLastAcceptedWithinTenSecondsWhenAnswersArriveAtOnce(t *testing.T) {
	t.Parallel()
	revokedTokenIsLastAcceptedWithinTenSeconds(t, 0)
}

//nolint:paralleltest // it measures the ten-second wall-clock bound of a revocation, which the load of the package's parallel tests could push past.
func TestARevokedTokenIsLastAcceptedWithinTenSecondsWhenAnswersArriveThreeSecondsLate(t *testing.T) {
	t.Parallel()
	revokedTokenIsLastAcceptedWithinTenSeconds(t, 3*time.Second)
}

//nolint:paralleltest // it measures the ten-second wall-clock bound of a revocation, which the load of the package's parallel tests could push past.
func TestARevokedTokenIsLastAcceptedWithinTenSecondsWhenAnswersArrive4900MillisecondsLate(t *testing.T) {
	t.Parallel()
	revokedTokenIsLastAcceptedWithinTenSeconds(t, 4900*time.Millisecond)
}

func revokedTokenIsLastAcceptedWithinTenSeconds(t *testing.T, delay time.Duration) {
	b := newHoldBroker(t)
	access, gate := secondGate(b.testServer, b.dispatch.URL, &brokerAccount{bearer: b.dispatch.Token})
	second := b.replica(t, func(c *oauth.Config) {
		c.Exchange.Projects, c.Exchange.Hold = access, gate
		c.IntrospectionNow = func() time.Time { return time.Now().Add(time.Second) }
	}, gate)
	m := b.login(t, servedBob, "revocation-bound-host")
	token := b.exchangeFor(t, m, "ses-revocation-bound")
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	release := make(chan struct{})
	allowAnswer := sync.OnceFunc(func() { close(release) })
	transport := &delayedAnswers{t: t, base: base, delay: delay, answered: make(chan struct{}), release: release}
	holder, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:    second,
		Account:      projectaccesstest.StaticAccount(b.uiToken),
		Origins:      []string{holderOrigin},
		Replay:       &memoryProofs{spent: map[string]bool{}},
		Address:      func(*http.Request) string { return "203.0.113.9" },
		AddressLimit: ratelimit.Limit{Every: time.Millisecond, Burst: 1000},
		HTTP:         &http.Client{Transport: transport},
	})
	if err != nil {
		t.Fatalf("build the holder: %v", err)
	}
	signer := ciphertokentest.NewCallerWith(t, m.key)

	var mu sync.Mutex
	var results []presentation
	var checks sync.WaitGroup
	t.Cleanup(func() {
		allowAnswer()
		checks.Wait()
	})
	present := func() {
		request := signer.Signed(t, http.MethodGet, holderOrigin+"/resource", token)
		checks.Add(1)
		go func() {
			defer checks.Done()
			_, err := holder.Verify(t.Context(), request)
			mu.Lock()
			results = append(results, presentation{at: time.Now(), err: err})
			mu.Unlock()
		}()
	}
	accepted := func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range results {
			if p.err == nil {
				return true
			}
		}
		return false
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	bound := time.Now().Add(time.Minute)
	var revokeStart, revokeEnd time.Time
	armed := false
checking:
	for {
		<-ticker.C
		present()
		switch {
		case time.Now().After(bound):
			t.Fatalf("the row ran past a minute: accepted before the revocation %t, revoked at %v", accepted(), revokeStart)
		case !armed && accepted():
			transport.armed.Store(true)
			armed = true
		case armed && revokeStart.IsZero():
			select {
			case <-transport.answered:
				revokeStart = time.Now()
				if status, body := b.ui(t, http.MethodPost, "/v1/launcher-credentials/"+m.credential+"/revoke-by-approver", map[string]any{"approver": servedBob}); status != http.StatusOK {
					t.Fatalf("revoke %s's machine login = %d: %s", servedBob, status, body)
				}
				revokeEnd = time.Now()
				allowAnswer()
			default:
			}
		case !revokeStart.IsZero() && time.Since(revokeEnd) > 12*time.Second:
			break checking
		}
	}
	checks.Wait()

	var last time.Time
	acceptedAfter, refusedAfter := 0, 0
	for _, p := range results {
		switch {
		case p.err == nil:
			if p.at.After(last) {
				last = p.at
			}
			if p.at.After(revokeEnd) {
				acceptedAfter++
			}
		case p.at.After(revokeEnd) && errors.Is(p.err, ciphertoken.ErrNotActive):
			refusedAfter++
		}
		if p.at.After(revokeStart.Add(10*time.Second)) && !errors.Is(p.err, ciphertoken.ErrNotActive) {
			t.Errorf("a check %s after the revocation was asked for answered %v, want ErrNotActive", p.at.Sub(revokeStart), p.err)
		}
	}
	if took := last.Sub(revokeStart); took > 10*time.Second {
		t.Fatalf("the revoked token was last accepted %s after its revocation was asked for, want at most 10s", took)
	}
	if acceptedAfter == 0 {
		t.Fatalf("no check accepted the token after the revocation committed: the answer on its way across the commit, or the one kept from before it, was never used")
	}
	if refusedAfter == 0 {
		t.Fatalf("no check refused the token as not live after the revocation committed")
	}
}

func TestIntrospectionReadsThePrimaryIncludingHolds(t *testing.T) {
	t.Parallel()
	b := newHoldBroker(t)
	access, gate := secondGate(b.testServer, "http://"+testport.Refused(t), &brokerAccount{bearer: b.dispatch.Token})
	second := b.replica(t, func(c *oauth.Config) { c.Exchange.Projects, c.Exchange.Hold = access, gate }, gate)
	ada := b.login(t, heldAda, "primary-read-host")
	token := b.exchangeFor(t, ada, "ses-primary-read")
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}

	expect := func(base, which, when string, held bool) {
		t.Helper()
		answer := introspectAt(t, client, base, b.uiToken, token)
		if !answer.Active || answer.Held != held {
			t.Fatalf("the %s broker's answer for %s's token %s = %+v, want active and held %t", which, heldAda, when, answer, held)
		}
	}
	expect(b.URL, "first", "before any hold", false)
	if err := b.access.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	expect(second, "second", "before any hold, from the standing the first kept", false)

	b.dispatch.SetHeld(heldAda, true)
	expect(b.URL, "first", "once Dispatch holds her, inside its cache of Dispatch's answer", false)
	expect(second, "second", "once Dispatch holds her, before the first asked again", false)
	b.clock.pastCache()
	expect(b.URL, "first", "past its cache", true)
	expect(second, "second", "from the standing the first kept past its cache", true)

	if status, body := b.ui(t, http.MethodPost, "/v1/launcher-credentials/"+ada.credential+"/revoke-by-approver", map[string]any{"approver": heldAda}); status != http.StatusOK {
		t.Fatalf("revoke %s's machine login = %d: %s", heldAda, status, body)
	}
	if answer := introspectAt(t, client, second, b.uiToken, token); answer.Active || answer.ValidFor != nil {
		t.Fatalf("the second broker's answer for the token the first revoked = %+v, want not active and no validity", answer)
	}
}
