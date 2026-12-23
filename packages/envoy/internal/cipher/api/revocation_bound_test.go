// revocation_bound_test.go checks the revocation bound against the real broker: a
// token a person revokes is accepted by a holder that checks it every 100 ms for at most ten
// seconds after the revocation commits, with Cipher's clock a second ahead of the holder's, and
// introspection reads token state and a person's kept standing from the one database every broker
// process shares, the hold gate's own cache of Dispatch's answers left as it is.
package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replica starts a second broker process on ts's database: the routes and verifiers ts serves,
// mounted at an address of its own, with an OAuth provider of its own over the same store
// (withProvider, configured by adjust) and the hold gate holdGate, so what it introspects it reads
// from the one database every replica shares, as a second cipherd replica does. It answers the
// replica's base URL.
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

// secondGate is a hold gate of a second broker process: over its own Dispatch client of the Dispatch
// at dispatchURL, whose answers it keeps in the database ts and every replica share, with the
// projectaccess cache of answers each broker process keeps (projectaccess.CacheTTL).
func secondGate(ts *testServer, dispatchURL string, account *brokerAccount) (*projectaccess.Client, *hold.Gate) {
	access := projectaccess.New(dispatchURL, account, nil)
	access.Keep(ts.Store, nil, nil)
	return access, hold.New(hold.Config{Access: access})
}

// introspectAt posts token to the introspection route at base as Dispatch's server does, failing
// t on any answer but 200, and holds the answer's validity to what the broker must write
// (ciphertest.RequireValidFor).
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

// holderOrigin is the origin the revocation bound's holder is reached at, which its callers sign
// their proofs for.
const holderOrigin = "https://holder.example.test"

// memoryProofs is one holder process's replay store, in the test's memory.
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

// delayedAnswers delays each answer after the broker returns it. Once armed, it also holds the
// next answer until the test commits its revocation and closes release. Even the zero-delay row
// therefore has an answer in flight across the commit.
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

// presentation is one check of the holder: when it ended and what it answered.
type presentation struct {
	at  time.Time
	err error
}

// TestARevokedTokenIsLastAcceptedWithinTenSecondsWithCipherOneSecondAhead: a holder that
// checks a session's token every 100 ms through the verifier Dispatch and the Envoy listener mount
// (ciphertoken) accepts it for at most ten seconds after a person's revocation commits, and refuses
// it as not live after that. The token is exchanged from the person's machine login and ended by
// revoking that login (POST /v1/launcher-credentials/{id}/revoke-by-approver), which deactivates
// every access token naming the login's credential, the exchanged one among them
// (oauthstore.EndCredential), in the revocation's one transaction. The revocation commits through
// one broker process, and the holder asks a second one on the same database (replica), so what it
// learns is what the database committed. Responses are delayed 0, 3 or 4.9 seconds, and one live
// answer is held in flight until the revocation commits. The replica's provider computes validity
// with Config.IntrospectionNow one second ahead of the holder's real clock. The OAuth library's
// own token-expiry checks still use the real clock. The holder counts validity from its own send,
// not from a difference between the two clocks.
//
// The bound is measured from the moment the revocation was asked for, at or before its commit, so
// it can only read longer than the true one. Control: a holder that counts the answer's validity
// from its arrival keeps the answer delayed 4.9 seconds past the bound and the row fails naming
// how long; so does one that keeps an answer for the token's exp.
func TestARevokedTokenIsLastAcceptedWithinTenSecondsWithCipherOneSecondAhead(t *testing.T) {
	// Not parallel: this measures the ten-second wall-clock bound with a 4.9 s response delay.
	for _, delay := range []time.Duration{0, 3 * time.Second, 4900 * time.Millisecond} {
		t.Run(fmt.Sprintf("answers arriving %s after the broker gave them", delay), func(t *testing.T) {
			// Keep the delay rows serial for the same timing bound.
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
				BrokerURL: second,
				Account:   projectaccesstest.StaticAccount(b.uiToken),
				Origins:   []string{holderOrigin},
				Replay:    &memoryProofs{spent: map[string]bool{}},
				Address:   func(*http.Request) string { return "203.0.113.9" },
				// Every check after the revocation introspects again: a bucket wide enough for all
				// of them, so each refusal is the broker's answer and none the address's.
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
		})
	}
}

// TestIntrospectionReadsThePrimaryIncludingHolds: every broker process reads token state and a
// person's kept standing from the one database the deployment configures, so a second broker
// process (replica) answers what the first committed. Its hold gate cannot ask Dispatch at all,
// and answers from the standing the first broker's gate kept in person_standing: ada not held, and
// held once the first broker learned it from Dispatch. The first broker's gate keeps Dispatch's
// answer for projectaccess.CacheTTL as before: once Dispatch holds ada, its kept answer that she is
// not held still serves until the gate's clock passes that cache, and the second broker, which
// reads the standing the first kept, answers the same. A revocation committed through the first
// broker is not live at the second at once. Each answer says how long it holds
// (ciphertest.RequireValidFor).
//
// Controls: a second broker whose gate keeps its own standing in memory answers ada not held
// after the first learned the hold, and the row fails naming it; a gate that asks Dispatch past
// its cache answers ada held before the cache ends, and the row fails naming it.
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
