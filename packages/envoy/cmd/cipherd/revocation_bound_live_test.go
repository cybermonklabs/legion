// cmd/cipherd/revocation_bound_live_test.go
// R7 of INFRA-7125 (c-every-holder), against the REAL compiled broker on a test Postgres: one
// revocation of an access token and of an airlock grant stops every independent holder within ten
// seconds of its commit. The holders are a real ciphertoken.Verifier, a batch renewer of POST
// /v1/oauth/introspect/batch, and the broker's own airlock, each probed every 100 ms on the
// revoked credential and on one the revocation leaves alone. revocation.qnt in
// internal/ciphertoken states the same bound as a bounded Quint simulation. INFRA-8199 adds the
// NATS hub's row.
package main

//ci:reads packages/envoy/internal/cipher/api/routes_table.go TestEveryIndependentHolderHasARevocationRow parses it for the routes whose handler needs readsTokensBack

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// revocationBound is the bound of spec R7: a holder admits a revoked credential at most this
	// long after the revocation's commit. The test measures it from the moment it sent the
	// revocation, which comes before the commit, so a measured span is never shorter than the
	// span from the commit.
	revocationBound = 10 * time.Second
	// probeEvery is how often each holder is asked to admit each of its credentials.
	probeEvery = 100 * time.Millisecond
	// inFlightPastCommit is how long the answers the broker wrote just before the commit stay on
	// their way to the verifier and the batch renewer after the revocations have answered. A
	// holder that counted an answer's validity from its arrival would admit past revocationBound.
	inFlightPastCommit = 3 * time.Second
	// verifierIntrospectWindow is the window ciphertoken gives one introspection when
	// Options.HTTP is nil (introspectTimeout), kept on the client the test gives the verifier.
	verifierIntrospectWindow = 5 * time.Second
	// batchRenewEvery is the batch renewer's period: one call for all its tokens every 4 s, as an
	// edge renewer makes it (spec R1).
	batchRenewEvery = 4 * time.Second
	// stalledRenewalUntil is how long after the revocation was sent the renewal after the held one
	// reaches the renewer. It is past revocationBound, so until then only the deadline of the
	// answer the renewer keeps stops it.
	stalledRenewalUntil = 12 * time.Second
	// refusedPast is how long after the revocation was sent each holder must be seen refusing the
	// revoked credential before the measurement ends, so its probes ran past revocationBound.
	refusedPast = revocationBound + time.Second

	// The two credentials of each holder: one the revocation ends, and one it leaves alone.
	revokedCredential = "revoked"
	keptCredential    = "kept"

	// The names of the independent holders (independentHolders).
	verifierHolder = "verifier"
	renewerHolder  = "batch renewer"
	airlockHolder  = "airlock request"

	// batchIntrospectPath is the broker's batch introspection route (spec R3).
	batchIntrospectPath = "/v1/oauth/introspect/batch"
	// holdersBoundHost is the host the airlock's kind binds in this test, which resolves to the
	// stand-in service.
	holdersBoundHost = "holders.airlock.test"
	// holdersOrigin and holdersResource are the origin the verifier serves and the route a probe
	// presents its token to.
	holdersOrigin   = "https://dispatch.holders.test"
	holdersResource = "/api/v1/sessions"
	// holdersSession and holdersPodUID are the session and the pod both access tokens are
	// exchanged for.
	holdersSession = "example-revocation-holders"
	holdersPodUID  = "pod-uid-revocation-holders"
	// holdersKeptName and holdersKeptValue are the second stored secret, whose grant no revocation
	// ends.
	holdersKeptName  = "AIRLOCK_KEPT"
	holdersKeptValue = "the-kept-airlock-value"
)

// holderCredentials is the two credentials each holder is probed on.
var holderCredentials = []string{revokedCredential, keptCredential}

// independentHolder is one holder Cipher builds that stops admitting a revoked credential by its
// own rule, with no sweep or kick: a row of the spec's ten-second table (R7). route is the broker
// route it reads its answers from, and "" for the airlock's request, which reads its grant on the
// primary. row builds the holder's decision for TestARevocationStopsEveryHolderWithinTenSeconds.
type independentHolder struct {
	name  string
	route string
	row   func(r *holdersRig) holderDecide
}

// independentHolders is every independent holder of R7. INFRA-8199 adds the NATS hub's row.
var independentHolders = []independentHolder{
	{name: verifierHolder, route: http.MethodPost + " " + ciphertoken.IntrospectPath, row: verifierRow},
	{name: renewerHolder, route: http.MethodPost + " " + batchIntrospectPath, row: batchRow},
	{name: airlockHolder, row: airlockRow},
}

// holderDecide asks a holder to admit one request on credential. It answers whether the holder
// admitted it and, when it did not, why; and, for the batch renewer, the send of the call whose
// answer admitted it.
type holderDecide func(ctx context.Context, credential string) (admitted bool, why string, answerSent time.Time)

// holderProbe is one decision of a holder: when the probe began, when the decision came, and the
// decision.
type holderProbe struct {
	sent, decided time.Time
	admitted      bool
	why           string
	answerSent    time.Time
}

// holderRow is one holder's probes on each credential.
type holderRow struct {
	name   string
	decide holderDecide
	mu     sync.Mutex
	seen   map[string][]holderProbe
}

// probe asks the holder to admit credential every probeEvery until ctx ends, recording each
// decision.
func (row *holderRow) probe(ctx context.Context, credential string, done *sync.WaitGroup) {
	defer done.Done()
	ticker := time.NewTicker(probeEvery)
	defer ticker.Stop()
	for {
		sent := time.Now()
		admitted, why, answerSent := row.decide(ctx, credential)
		if ctx.Err() != nil {
			return
		}
		row.mu.Lock()
		row.seen[credential] = append(row.seen[credential], holderProbe{sent: sent, decided: time.Now(), admitted: admitted, why: why, answerSent: answerSent})
		row.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// probes is a copy of every decision on credential so far.
func (row *holderRow) probes(credential string) []holderProbe {
	row.mu.Lock()
	defer row.mu.Unlock()
	return slices.Clone(row.seen[credential])
}

// decided reports whether a probe of credential sent at or after from was decided admitted, and
// describes the last probe for a wait's reading.
func (row *holderRow) decided(credential string, from time.Time, admitted bool) (string, bool) {
	probes := row.probes(credential)
	for _, p := range probes {
		if !p.sent.Before(from) && p.admitted == admitted {
			return "", true
		}
	}
	if len(probes) == 0 {
		return "no probe yet", false
	}
	last := probes[len(probes)-1]
	return fmt.Sprintf("last probe sent %s: admitted %t %s", last.sent.Format(time.RFC3339Nano), last.admitted, last.why), false
}

// holdersRig is one compiled broker serving the token exchange and the airlock, the two access
// tokens and the two airlock grants, and the holders' own machinery.
type holdersRig struct {
	airlock  *airlockRereadRig
	live     *liveBroker
	apiToken string
	key      *ecdsa.PrivateKey
	tokens   map[string]string
	grants   map[string]proxied

	verifier        *ciphertoken.Verifier
	verifierAnswers *heldAnswers
	renewer         *batchRenewer
	renewerAnswers  *heldAnswers
}

// startHoldersRig starts the airlock rig's broker with the token exchange beside its airlock: a
// pod's session registered by the registrar and exchanged twice, and the rig's pod granted
// AIRLOCK_TOKEN and holdersKeptName. Every account and pod token is the rig's issuer's, at the
// rig's audience.
func startHoldersRig(t *testing.T) *holdersRig {
	t.Helper()
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{holdersBoundHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(upstream.Close)
	keptSecret := `{"name": "` + testSecretsPrefix + `airlock-kept", "tags": {"owner": "` + rereadService +
		`", "tier": "agent", "` + policy.TagProxy + `": "` + rereadKind + `"}, "value": "` + holdersKeptValue + `"}`
	airlock := startAirlockRereadWith(t, airlockRereadExtras{
		upstream: upstream,
		secrets:  []string{keptSecret},
		env: []string{
			// After the rig's own: os/exec keeps the last copy of a variable.
			"BROKER_SERVICE_LOGINS=" + rereadService + "=" + rereadLoginAccount + " " + registrarService + "=" + registrarAccount,
			"BROKER_API_ACCOUNTS=dispatch=" + apiAccount,
			"BROKER_POD_REGISTRARS=" + registrarAccount + "=" + podAccount,
			"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
			"BROKER_EXCHANGE_ACCOUNTS=" + podAccount + "=" + project + "=" + person,
		},
	}, []string{holdersBoundHost})
	airlock.broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "kubernetes": true})
	issuer, issuerKey, audience := airlock.api.issuer, airlock.api.key, airlock.api.audience
	accountOf := func(account string) string {
		claims := issuer.Claims(account, audience)
		claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
		return issuer.Mint(t, issuerKey, claims)
	}

	r := &holdersRig{airlock: airlock, apiToken: accountOf(apiAccount), key: proofKey(t)}
	r.live = newLiveBroker(airlock.broker.Addr, r.key)
	r.live.registered(t, mintPodToken(t, issuer, issuerKey, podAccount, audience, holdersPodUID), holdersSession, accountOf(registrarAccount))
	form := exchangeForm(mintPodToken(t, issuer, issuerKey, podAccount, exchangeAudience, holdersPodUID), holdersSession)
	r.tokens = map[string]string{revokedCredential: r.live.exchanged(t, form), keptCredential: r.live.exchanged(t, form)}
	if r.tokens[revokedCredential] == r.tokens[keptCredential] {
		t.Fatal("the two exchanges answered one access token, so the test could not tell the revoked token from the kept one")
	}
	r.grants = map[string]proxied{revokedCredential: airlock.grant("AIRLOCK_TOKEN"), keptCredential: airlock.grant(holdersKeptName)}

	r.verifierAnswers = newHeldAnswers(t)
	r.verifier, err = ciphertoken.New(ciphertoken.Options{
		BrokerURL: "http://" + airlock.broker.Addr,
		Account:   staticAccount(r.apiToken),
		Origins:   []string{holdersOrigin},
		Replay:    &spentProofs{},
		Address:   func(*http.Request) string { return "127.0.0.1" },
		HTTP:      &http.Client{Timeout: verifierIntrospectWindow, Transport: r.verifierAnswers},
		// Each probe of the revoked token past its answer's deadline introspects again, ten a
		// second, which the default bucket of five a second would refuse as rate limited.
		AddressLimit: ratelimit.Limit{Every: time.Millisecond, Burst: 1000},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.renewerAnswers = newHeldAnswers(t)
	r.renewer = &batchRenewer{
		base: "http://" + airlock.broker.Addr, bearer: r.apiToken, client: &http.Client{Transport: r.renewerAnswers},
		tokens:   []string{r.tokens[revokedCredential], r.tokens[keptCredential]},
		renewNow: make(chan struct{}, 1), kept: map[string]renewedAnswer{},
	}
	return r
}

// verifierRow is the verifier's decision: a request presenting the credential's token under the
// DPoP scheme, with a fresh proof of the tokens' key, decided by Verify.
func verifierRow(r *holdersRig) holderDecide {
	return func(ctx context.Context, credential string) (bool, string, time.Time) {
		token := r.tokens[credential]
		proof, err := dpopproof.Sign(r.key, http.MethodGet, holdersOrigin+holdersResource, "", dpopproof.TokenHash(token))
		if err != nil {
			return false, "sign the proof: " + err.Error(), time.Time{}
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, holdersOrigin+holdersResource, nil)
		request.Header.Set("Authorization", "DPoP "+token)
		request.Header.Set("DPoP", proof)
		if _, err := r.verifier.Verify(ctx, request); err != nil {
			return false, err.Error(), time.Time{}
		}
		return true, "", time.Time{}
	}
}

// batchRow is the batch renewer's decision: whether it keeps a live answer for the credential's
// token now.
func batchRow(r *holdersRig) holderDecide {
	return func(_ context.Context, credential string) (bool, string, time.Time) {
		return r.renewer.admits(r.tokens[credential])
	}
}

// airlockRow is the airlock's decision: a GET of the bound host through the broker's proxy with
// the credential's grant, carrying its placeholder, which the airlock forwards only for a live
// grant.
func airlockRow(r *holdersRig) holderDecide {
	return func(ctx context.Context, credential string) (bool, string, time.Time) {
		grant := r.grants[credential]
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+holdersBoundHost+"/v1/holder-probe", nil)
		if err != nil {
			return false, err.Error(), time.Time{}
		}
		request.Header.Set("Authorization", "Bearer "+grant.placeholder)
		answer, err := grant.client.Do(request)
		if err != nil {
			return false, "the request through the proxy failed: " + err.Error(), time.Time{}
		}
		defer answer.Body.Close()
		_, _ = io.Copy(io.Discard, answer.Body)
		if answer.StatusCode == http.StatusOK && answer.Header.Get("Cipher-Proxy-Forwarded") == "true" {
			return true, "", time.Time{}
		}
		return false, fmt.Sprintf("%d %s", answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code")), time.Time{}
	}
}

// renewedAnswer is a live answer the batch renewer keeps for a token: until its deadline, the
// renewer's send of the call that answered it plus the answer's validity.
type renewedAnswer struct {
	sent, until time.Time
}

// batchRenewer renews its tokens through POST /v1/oauth/introspect/batch, one call for all of
// them, as the listed dispatch caller. It keeps each live answer until its own send of that call
// plus the answer's valid_for (ciphertoken.ValidFor), on its monotonic clock, which is the rule an
// edge renewer is held to (spec R1 and R3). A position's refusal drops its token at once. An
// error at a position, or a failed call, keeps what the renewer holds until its own deadline.
type batchRenewer struct {
	base, bearer string
	client       *http.Client
	tokens       []string
	// renewNow starts a renewal at once.
	renewNow chan struct{}

	mu   sync.Mutex
	kept map[string]renewedAnswer
	// calls is the send of each call the renewer made, in order.
	calls []time.Time
}

// run renews every batchRenewEvery, and whenever renewNow asks, until ctx ends.
func (b *batchRenewer) run(ctx context.Context, done *sync.WaitGroup) {
	defer done.Done()
	ticker := time.NewTicker(batchRenewEvery)
	defer ticker.Stop()
	for {
		b.renew(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-b.renewNow:
		}
	}
}

// renew makes one call and applies its answers.
func (b *batchRenewer) renew(ctx context.Context) {
	body, err := json.Marshal(oauthwire.IntrospectionBatchRequest{Tokens: b.tokens})
	if err != nil {
		return
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+batchIntrospectPath, bytes.NewReader(body))
	if err != nil {
		return
	}
	request.Header.Set("Authorization", "Bearer "+b.bearer)
	request.Header.Set("Content-Type", "application/json")
	// The renewer's own send, from which each answer's validity counts, so the time the answer
	// takes to arrive is spent from it.
	sent := time.Now()
	b.mu.Lock()
	b.calls = append(b.calls, sent)
	b.mu.Unlock()
	response, err := b.client.Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()
	var answer oauthwire.IntrospectionBatch
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&answer) != nil || len(answer.Results) != len(b.tokens) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, item := range answer.Results {
		token := b.tokens[i]
		switch {
		case item.Answer != nil && item.Answer.Active:
			validFor, err := ciphertoken.ValidFor(*item.Answer)
			if err != nil {
				delete(b.kept, token)
				continue
			}
			b.kept[token] = renewedAnswer{sent: sent, until: sent.Add(validFor)}
		case item.Answer != nil:
			delete(b.kept, token)
		}
	}
}

// admits reports whether the renewer keeps a live answer for token now, and the send of the call
// that answered it.
func (b *batchRenewer) admits(token string) (bool, string, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept, ok := b.kept[token]
	switch {
	case !ok:
		return false, "the renewer keeps no live answer", time.Time{}
	case !time.Now().Before(kept.until):
		return false, "the renewer's answer ran out at " + kept.until.Format(time.RFC3339Nano), kept.sent
	}
	return true, "", kept.sent
}

// lastCall is the send of the renewer's latest call.
func (b *batchRenewer) lastCall() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.calls) == 0 {
		return time.Time{}
	}
	return b.calls[len(b.calls)-1]
}

// heldAnswers is a holder's transport to the broker. For each hold the test arms, it holds the
// answer the broker wrote to the next matching request on its way back to the holder, until the
// test lets it go: an answer in flight across the revocation's commit.
type heldAnswers struct {
	inner *http.Transport
	mu    sync.Mutex
	holds []*heldAnswer
}

// heldAnswer is one armed hold. The next request whose body match accepts is held: written
// receives the body the broker answered it with, once the broker has, and the answer goes on to
// the holder once release is closed.
type heldAnswer struct {
	match   func(body []byte) bool
	written chan []byte
	release chan struct{}
}

func newHeldAnswers(t *testing.T) *heldAnswers {
	inner := &http.Transport{}
	t.Cleanup(inner.CloseIdleConnections)
	return &heldAnswers{inner: inner}
}

// hold arms a hold of the next request whose body match accepts.
func (h *heldAnswers) hold(match func(body []byte) bool) *heldAnswer {
	held := &heldAnswer{match: match, written: make(chan []byte, 1), release: make(chan struct{})}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds = append(h.holds, held)
	return held
}

// take disarms and answers the first hold body matches, nil for none.
func (h *heldAnswers) take(body []byte) *heldAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, held := range h.holds {
		if held.match(body) {
			h.holds = slices.Delete(h.holds, i, i+1)
			return held
		}
	}
	return nil
}

func (h *heldAnswers) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		read, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		body = read
	}
	forward := r.Clone(r.Context())
	forward.Body = io.NopCloser(bytes.NewReader(body))
	held := h.take(body)
	response, err := h.inner.RoundTrip(forward)
	if err != nil || held == nil {
		return response, err
	}
	answer, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(answer))
	held.written <- answer
	select {
	case <-held.release:
		return response, nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// introspectionOf matches the body of a scalar introspection of token.
func introspectionOf(token string) func([]byte) bool {
	return func(body []byte) bool {
		form, err := url.ParseQuery(string(body))
		return err == nil && form.Get("token") == token
	}
}

// anyCall matches every request body.
func anyCall([]byte) bool { return true }

// TestARevocationStopsEveryHolderWithinTenSeconds (R7): the compiled broker, on a test Postgres,
// serves the token exchange and the airlock. A pod's session holds two access tokens, and the
// airlock's pod two grants. Three holders are probed every 100 ms on one token or grant that is
// revoked and one that is not: a real ciphertoken.Verifier, deciding each request with Verify and a
// fresh DPoP proof; a batch renewer of POST /v1/oauth/introspect/batch, holding each answer from
// its own send plus valid_for; and the airlock's next request through the broker's proxy. Each
// admits both of its credentials first. Then the verifier's next introspection of the revoked
// token, and the renewer's next call, are answered by the broker and held on their way back. The
// token and the grant are revoked through the broker's own routes. The two answers, written
// before the commit, reach their holders 3 s after it, and the renewal after that one arrives 12 s
// after the revocation was sent.
//
//   - Each holder's last admission of its revoked credential comes at most 10 s after the
//     revocation was sent, which is before its commit.
//   - The verifier admits a request on the answer that was on its way across the commit, and so
//     does the renewer: an answer in flight at the commit is kept, and only its send's deadline
//     ends it.
//   - The airlock refuses every request sent after the revocation answered.
//   - Each holder still admits its kept credential 12 s after the revocation was sent, so a
//     holder that refused everything would fail here and not pass.
//
// Controls, each failing the verifier's and the renewer's rows on an admission past 10 s: count
// validity from the answer's arrival, in ciphertoken's known and the renewer's renew alike; or let
// the shared cap, oauthwire.MaxValidFor, and the producer's fixture cap, ciphertest's validForCap,
// be 12 s. The broker binary is built by its own go build, so a control reaches it through
// GOFLAGS=-overlay.
//
// It runs serially: it holds each holder to ten seconds of wall-clock time measured from the
// revocation's send, a bound the parallel tests' load could push past on a correct broker
// (docs/testing, "A test in the broker's requests, api or cmd/cipherd package runs beside the
// others").
func TestARevocationStopsEveryHolderWithinTenSeconds(t *testing.T) {
	r := startHoldersRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		testwait.Returns(t, "every holder's probes and the batch renewer to stop", running.Wait)
	}
	t.Cleanup(stop)
	running.Add(1)
	go r.renewer.run(ctx, &running)
	rows := make([]*holderRow, 0, len(independentHolders))
	for _, holder := range independentHolders {
		row := &holderRow{name: holder.name, decide: holder.row(r), seen: map[string][]holderProbe{}}
		rows = append(rows, row)
		for _, credential := range holderCredentials {
			running.Add(1)
			go row.probe(ctx, credential, &running)
		}
	}
	for _, row := range rows {
		for _, credential := range holderCredentials {
			testwait.Until(t, fmt.Sprintf("the %s to admit the %s credential before the revocation", row.name, credential), func() (string, bool) {
				return row.decided(credential, time.Time{}, true)
			})
		}
	}

	// The verifier's next introspection of the revoked token comes once its first answer's
	// validity runs out. The renewer's next call is sent at once after it.
	verifierHeld := r.verifierAnswers.hold(introspectionOf(r.tokens[revokedCredential]))
	requireLiveScalar(t, testwait.Receive(t, "the broker's answer to the verifier's next introspection of the revoked token", verifierHeld.written))
	renewerHeld := r.renewerAnswers.hold(anyCall)
	r.renewer.renewNow <- struct{}{}
	requireLiveBatch(t, testwait.Receive(t, "the broker's answer to the batch renewer's next call", renewerHeld.written))
	heldCall := r.renewer.lastCall()

	revokeSent := time.Now()
	r.live.revoked(t, r.tokens[revokedCredential], oauthwire.ExchangeClientID, r.apiToken)
	grantID := r.grants[revokedCredential].grantID
	if status, answer := r.airlock.api.signed(r.airlock.pod, "/v1/grants/"+grantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("the pod's revoke of grant %s = %d %s; want 200", grantID, status, answer)
	}
	revokeAnswered := time.Now()
	stalled := r.renewerAnswers.hold(anyCall)
	go func() {
		testwait.Pause(time.Until(revokeSent.Add(stalledRenewalUntil)))
		close(stalled.release)
	}()
	testwait.Pause(inFlightPastCommit)
	close(verifierHeld.release)
	close(renewerHeld.release)

	for _, row := range rows {
		testwait.Until(t, fmt.Sprintf("the %s to refuse the revoked credential at a probe sent %s after the revocation", row.name, refusedPast), func() (string, bool) {
			return row.decided(revokedCredential, revokeSent.Add(refusedPast), false)
		})
		testwait.Until(t, fmt.Sprintf("the %s to admit the kept credential at a probe sent %s after the revocation", row.name, stalledRenewalUntil), func() (string, bool) {
			return row.decided(keptCredential, revokeSent.Add(stalledRenewalUntil), true)
		})
	}
	stop()

	for _, row := range rows {
		probes := row.probes(revokedCredential)
		var last holderProbe
		for _, p := range probes {
			if p.admitted && p.decided.After(last.decided) {
				last = p
			}
		}
		// A span below zero is a last admission before the revocation was sent.
		if took := last.decided.Sub(revokeSent); took > revocationBound {
			t.Errorf("the %s last admitted the revoked credential %s after the revocation was sent; want %s at most", row.name, took.Round(time.Millisecond), revocationBound)
		} else {
			t.Logf("the %s last admitted the revoked credential %s from the revocation's send", row.name, took.Round(time.Millisecond))
		}
		switch row.name {
		case verifierHolder:
			// The verifier kept no answer for the revoked token while its introspection was on
			// its way, so an admission decided after the revocation answered is the held answer's.
			if !slices.ContainsFunc(probes, func(p holderProbe) bool { return p.admitted && p.decided.After(revokeAnswered) }) {
				t.Errorf("the verifier admitted no request on the answer that was on its way across the commit; want it kept until its send plus valid_for")
			}
		case renewerHolder:
			if !slices.ContainsFunc(probes, func(p holderProbe) bool {
				return p.admitted && p.decided.After(revokeAnswered) && p.answerSent.Equal(heldCall)
			}) {
				t.Errorf("the batch renewer admitted no request on the answer of its call sent at %s, which was on its way across the commit; want it kept until that send plus valid_for", heldCall.Format(time.RFC3339Nano))
			}
		case airlockHolder:
			for _, p := range probes {
				if p.admitted && !p.sent.Before(revokeAnswered) {
					t.Errorf("the airlock admitted a request of the revoked grant sent %s after the revocation answered; want its next request refused", p.sent.Sub(revokeAnswered).Round(time.Millisecond))
					break
				}
			}
		}
	}
}

// requireLiveScalar fails t unless body is a live scalar introspection answer: the broker wrote it
// before the revocation's commit.
func requireLiveScalar(t *testing.T, body []byte) {
	t.Helper()
	var answer oauthwire.Introspection
	if err := json.Unmarshal(body, &answer); err != nil || !answer.Active {
		t.Fatalf("the held introspection answer is %s; want a live answer, written before the revocation", body)
	}
}

// requireLiveBatch fails t unless body is a batch answer whose first position, the revoked
// token's, is live: the broker wrote it before the revocation's commit.
func requireLiveBatch(t *testing.T, body []byte) {
	t.Helper()
	var answer oauthwire.IntrospectionBatch
	if err := json.Unmarshal(body, &answer); err != nil || len(answer.Results) != 2 || answer.Results[0].Answer == nil || !answer.Results[0].Answer.Active {
		t.Fatalf("the held batch answer is %s; want two positions, the revoked token's live, written before the revocation", body)
	}
}

// routesTable is the broker's route table, from this package's directory.
var routesTable = filepath.Join("..", "..", "internal", "cipher", "api", "routes_table.go")

// TestEveryIndependentHolderHasARevocationRow (R7): every independent holder of the spec's
// ten-second table has a row that TestARevocationStopsEveryHolderWithinTenSeconds starts and holds
// to the bound: the verifier, the batch renewer and the airlock's request. A holder reads a
// token's answer from a route whose handler needs readsTokensBack, and those routes are read from
// the broker's own route table, so a new route of that power fails this test until a holder reads
// it and has a row. The airlock's request reads its grant on the primary and no broker route, and
// it is the one such holder.
func TestEveryIndependentHolderHasARevocationRow(t *testing.T) {
	t.Parallel()
	declared := tokenAnswerRoutes(t)
	var read []string
	names := map[string]bool{}
	routeless := 0
	for _, holder := range independentHolders {
		if names[holder.name] {
			t.Errorf("two independent holders are named %q", holder.name)
		}
		names[holder.name] = true
		if holder.row == nil {
			t.Errorf("the %s has no row in TestARevocationStopsEveryHolderWithinTenSeconds", holder.name)
		}
		if holder.route == "" {
			routeless++
			continue
		}
		read = append(read, holder.route)
	}
	slices.Sort(declared)
	slices.Sort(read)
	if !slices.Equal(declared, read) {
		t.Errorf("the routes that hand a holder a token's answer (readsTokensBack in %s) are %v, and the independent holders read %v; want a holder with a row for each", routesTable, declared, read)
	}
	if routeless != 1 {
		t.Errorf("%d independent holders read no broker route; want one, the airlock's request", routeless)
	}
}

// tokenAnswerRoutes is each row of the broker's route table, {method, path, handler}, whose
// handler needs readsTokensBack, as "METHOD path".
func tokenAnswerRoutes(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(gotoken.NewFileSet(), routesTable, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the broker's route table: %v", err)
	}
	var routes []string
	ast.Inspect(file, func(node ast.Node) bool {
		row, ok := node.(*ast.CompositeLit)
		if !ok || len(row.Elts) != 3 {
			return true
		}
		method, path := routeMethod(row.Elts[0]), routePath(row.Elts[1])
		if method != "" && path != "" && needsPower(row.Elts[2], "readsTokensBack") {
			routes = append(routes, method+" "+path)
		}
		return true
	})
	if len(routes) == 0 {
		t.Fatalf("%s holds no {method, path, handler} row whose handler needs readsTokensBack, so this inventory reads no route", routesTable)
	}
	return routes
}

// routeMethod is the method a row's http.MethodX names, "" for any other expression.
func routeMethod(expr ast.Expr) string {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "http" {
		return ""
	}
	method, ok := strings.CutPrefix(selector.Sel.Name, "Method")
	if !ok {
		return ""
	}
	return strings.ToUpper(method)
}

// routePath is the path a row's string literal names, "" for any other expression.
func routePath(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != gotoken.STRING {
		return ""
	}
	path, err := strconv.Unquote(literal.Value)
	if err != nil {
		return ""
	}
	return path
}

// needsPower reports whether a row's handler is built by accountAuth with power as its need.
func needsPower(expr ast.Expr, power string) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && len(call.Args) > 0 {
			fun, isIdent := call.Fun.(*ast.Ident)
			need, needIsIdent := call.Args[0].(*ast.Ident)
			if isIdent && needIsIdent && fun.Name == "accountAuth" && need.Name == power {
				found = true
			}
		}
		return !found
	})
	return found
}
