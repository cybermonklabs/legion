//go:build e2e

// Row f of scripts/e2e/role-publishers-retry.sh, the auth row, and what its --auth-only mode
// filters. The control service of role_publishers_live_test.go is also the secrets broker of the
// rig: the listener asks it about each broker token (ENVOY_AGENT_SECRETS_URL names it), and each
// publisher trades its pod identity at it for a token bound to its own key. Each publisher is built
// by the constructor its host runs and presents the credential that constructor gives it, through
// the gateway, which forwards the headers and the proof unchanged and replaces nothing.
package daemon

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// rpAuthRow is the auth row: every publisher built by its production constructor over a real
	// credential, against the real listener.
	rpAuthRow = "f"
	// rpBrokerRecovers401 and the variants beside it are the row's cases. The first two present a
	// broker token the control service trades, the others a fixed bearer and no credential.
	rpBrokerRecovers401 = "broker-401-recovers"
	rpBrokerRecovers429 = "broker-429-recovers"
	rpFixedFinal401     = "fixed-401-final"
	rpBrokerFinal403    = "broker-403-final"
	rpAbsentFinal401    = "absent-401-final"
	// rpDaemonProject is the Dispatch project of the daemon the rig's flows run as, which names the
	// session its broker token is traded for (dispatch.DaemonSession).
	rpDaemonProject = "LEGION"
	// rpExchangeClientID is the OAuth client every token of the broker's exchange is issued to
	// (ciphertoken.ExchangeClientID).
	rpExchangeClientID = "dispatch-token-exchange"
	rpTokenLife        = time.Hour
)

// rpAuthOnly is whether the run is --auth-only: the control service lists and begins row f alone.
func rpAuthOnly() bool { return os.Getenv("ROLE_PUBLISH_AUTH_ONLY") != "" }

// rpRowListed is whether the control service lists and begins row.
func rpRowListed(row string) bool { return !rpAuthOnly() || row == rpAuthRow }

// rpAuthPublisher is whether name is a publisher row f runs: the ten flows of the daemon's outbox,
// the Oh My Pi stall teller and phase reminder, and the Claude channel server's reminder.
func rpAuthPublisher(name string) bool {
	switch name {
	case "stall-teller", "omp-reminder", "claude-reminder":
		return true
	}
	return slices.ContainsFunc(roleFlows(), func(flow roleFlow) bool { return flow.name == name })
}

// rpAuthCases are the cases of row f. The first listener answer of each is exact: the broker token
// the control service ended gets the coded 401, the exhausted introspection bucket the 429 with its
// Retry-After, and a fixed bearer the listener does not hold, or none, the plain 401 no publisher
// sends again.
func rpAuthCases(publisher string) []rpCase {
	if !rpAuthPublisher(publisher) {
		return nil
	}
	return []rpCase{
		{rpAuthRow, rpBrokerRecovers401, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{rpAuthRow, rpBrokerRecovers429, http.StatusTooManyRequests, ""},
		{rpAuthRow, rpFixedFinal401, http.StatusUnauthorized, ""},
		{rpAuthRow, rpAbsentFinal401, http.StatusUnauthorized, ""},
		{rpAuthRow, rpBrokerFinal403, http.StatusForbidden, "capability"},
	}
}

// rpProofThumbprint is the JWK thumbprint (RFC 7638) of the key a DPoP proof carries and is signed
// with: what a token traded under that proof is bound to, and what the listener holds each
// presentation of it to.
func rpProofThumbprint(proof string) (string, error) {
	signed, err := jose.ParseSigned(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return "", errors.New("the request carries no ES256 DPoP proof")
	}
	key := signed.Signatures[0].Protected.JSONWebKey
	if key == nil {
		return "", errors.New("the DPoP proof carries no key")
	}
	if _, err := signed.Verify(key); err != nil {
		return "", errors.New("the DPoP proof is not signed by its own key")
	}
	sum, err := key.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

// rpBrokerToken is one token the rig's broker traded: the session and key it is bound to, when it
// lapses, and whether the rig ended it, as a revoke ends a token before it lapses.
type rpBrokerToken struct {
	value   string
	session string
	jkt     string
	expires time.Time
	ended   bool
	checked time.Time
	checks  int
}

// rpTrade exposes lifecycle facts only. Token values and keys stay in the broker.
type rpTrade struct {
	Ended          bool `json:"ended"`
	Introspections int  `json:"introspections"`
}

// rpPresentation contains equality facts computed inside the fixture, not credential material.
type rpPresentation struct {
	HasCredential      bool `json:"hasCredential"`
	SameAsPrevious     bool `json:"sameAsPrevious"`
	MatchesTrade       bool `json:"matchesTrade"`
	MatchesLatestTrade bool `json:"matchesLatestTrade"`
	TradeEnded         bool `json:"tradeEnded"`
}

func (b *rpBroker) presentation(authorization, previous string) rpPresentation {
	b.mu.Lock()
	defer b.mu.Unlock()
	result := rpPresentation{HasCredential: authorization != "", SameAsPrevious: previous != "" && authorization == previous}
	value, dpop := strings.CutPrefix(authorization, "DPoP ")
	if !dpop {
		return result
	}
	for i, token := range b.tokens {
		if token.value != value {
			continue
		}
		result.MatchesTrade, result.TradeEnded, result.MatchesLatestTrade = true, token.ended, true
		for _, newer := range b.tokens[i+1:] {
			if newer.session == token.session {
				result.MatchesLatestTrade = false
			}
		}
		break
	}
	return result
}

// rpBroker is the secrets broker of the rig: its token route trades a pod identity for a random
// access token bound to the key of the request's DPoP proof, for the session the trade names, and
// its introspection route (RFC 7662) answers each token it traded live until it lapses or the rig
// ends it. A token of the session legion-daemon:<PROJECT> is the Legion daemon's own, as the
// listener reads it (ciphertoken.ScopeLegionStatus under one named project); every other is a
// session's.
type rpBroker struct {
	mu     sync.Mutex
	tokens []*rpBrokerToken
}

func rpOAuthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	rpJSON(w, map[string]string{"error": code, "error_description": description})
}

func (b *rpBroker) trade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "the broker's token route takes POST", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		rpOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	jkt, err := rpProofThumbprint(r.Header.Get("DPoP"))
	if err != nil {
		rpOAuthError(w, http.StatusBadRequest, "invalid_dpop_proof", err.Error())
		return
	}
	session := r.PostForm.Get("session")
	if session == "" {
		rpOAuthError(w, http.StatusBadRequest, "invalid_request", "the trade names no session")
		return
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	token := &rpBrokerToken{value: "rp-" + hex.EncodeToString(raw), session: session, jkt: jkt, expires: time.Now().Add(rpTokenLife)}
	b.mu.Lock()
	b.tokens = append(b.tokens, token)
	b.mu.Unlock()
	rpJSON(w, map[string]any{
		"access_token": token.value, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		"token_type": "DPoP", "expires_in": int(rpTokenLife / time.Second),
	})
}

func (b *rpBroker) introspect(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		rpOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var held rpBrokerToken
	live := false
	b.mu.Lock()
	for _, token := range b.tokens {
		if token.value == r.PostForm.Get("token") {
			token.checks++
			held, live = *token, !token.ended && time.Now().Before(token.expires)
			break
		}
	}
	b.mu.Unlock()
	if !live {
		rpJSON(w, map[string]bool{"active": false})
		return
	}
	answer := map[string]any{
		"active": true, "session": held.session, "person": "operator@example.com", "client_id": rpExchangeClientID,
		"jkt": held.jkt, "exp": held.expires.Unix(),
	}
	if project, daemon := strings.CutPrefix(held.session, "legion-daemon:"); daemon {
		answer["project_scope"], answer["projects"], answer["scope"] = "named", []string{project}, "legion-status"
	} else {
		answer["project_scope"] = "person"
	}
	rpJSON(w, answer)
}

// end ends every live token traded for session, as a revoke does, and answers how many it ended.
func (b *rpBroker) end(session string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	ended := 0
	for _, token := range b.tokens {
		if token.session == session && !token.ended {
			token.ended = true
			ended++
		}
	}
	return ended
}

// trades reports token lifecycle facts in trade order, never the tokens or their fingerprints.
func (b *rpBroker) trades(session string) []rpTrade {
	b.mu.Lock()
	defer b.mu.Unlock()
	trades := []rpTrade{}
	for _, token := range b.tokens {
		if token.session == session {
			trades = append(trades, rpTrade{Ended: token.ended, Introspections: token.checks})
		}
	}
	return trades
}

// brokerClock calls the hook present only in the rig's tagged listener. Its interval comes from
// ciphertoken.DefaultAddressLimit.Every, which this module cannot import through Go's internal rule.
func (c *rpControl) brokerClock(action string) (time.Duration, error) {
	answer, err := c.requireAPI(http.MethodPost, "/__role_publishers/broker-clock/"+action, nil)
	if err != nil {
		return 0, fmt.Errorf("broker-429 clock %s failed (the listener needs -tags role_publishers_auth_clock): %w", action, err)
	}
	var state struct {
		Held        bool          `json:"held"`
		RefillNanos time.Duration `json:"refillNanos"`
	}
	if err := json.Unmarshal(answer, &state); err != nil {
		return 0, fmt.Errorf("broker-429 clock %s response: %w", action, err)
	}
	if state.Held != (action == "hold") || state.RefillNanos <= 0 {
		return 0, fmt.Errorf("broker-429 clock %s was not confirmed: held=%t refill=%s", action, state.Held, state.RefillNanos)
	}
	return state.RefillNanos, nil
}

func (c *rpControl) releaseBrokerClock(run *rpRun) error {
	if _, err := c.brokerClock("release"); err != nil {
		return err
	}
	c.mu.Lock()
	run.brokerClockHeld = false
	c.mu.Unlock()
	return nil
}

// rpRequireBrokerRateLimit distinguishes the auth_rate_limited answer from a sender-rate 429.
// The listener leaves its code empty; its error and Retry-After identify this auth refusal.
func rpRequireBrokerRateLimit(response *http.Response, answer []byte) error {
	var refusal struct {
		Error string `json:"error"`
	}
	bodyErr := json.Unmarshal(answer, &refusal)
	seconds, waitErr := strconv.Atoi(response.Header.Get("Retry-After"))
	if response.StatusCode != http.StatusTooManyRequests || bodyErr != nil ||
		refusal.Error != "too many access tokens checked from this address" || waitErr != nil || seconds < 1 {
		return fmt.Errorf("want auth_rate_limited 429 with a named wait, got status=%d error=%q Retry-After=%q",
			response.StatusCode, refusal.Error, response.Header.Get("Retry-After"))
	}
	return nil
}

// exhaustTokenChecks spends the introspection bucket of the address the listener sees these
// requests from, with presentations of tokens the broker never traded, until the listener answers
// its auth_rate_limited 429. The tagged listener's clock stays held through the publisher's own
// request, so real time spent before that forward cannot refill the bucket.
func (c *rpControl) exhaustTokenChecks(listener string, body []byte) error {
	for i := range 512 {
		req, err := http.NewRequestWithContext(testwait.Context(c.t), http.MethodPost, listener+"/v1/messages/publish", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", fmt.Sprintf("DPoP %s-not-active-%d-%d", c.bearer, c.seq, i))
		req.Header.Set("DPoP", "not-a-proof")
		response, err := c.client.Do(req)
		if err != nil {
			return err
		}
		answer, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			return readErr
		}
		if response.StatusCode == http.StatusTooManyRequests {
			return rpRequireBrokerRateLimit(response, answer)
		}
	}
	return errors.New("the listener never exhausted its broker-token introspection bucket")
}

// affirmed records a completed successful listener response, after the listener cached its answer.
func (b *rpBroker) affirmed(authorization string) {
	value, dpop := strings.CutPrefix(authorization, "DPoP ")
	if !dpop {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, token := range b.tokens {
		if token.value == value {
			token.checked = time.Now()
			return
		}
	}
}

// cacheHold waits out an affirmative answer after the listener response using it completed.
// A new TypeScript token has no cached answer and needs no hold; a daemon preflight may
// have just populated one. The check uses private token values, which never leave this fixture.
func (b *rpBroker) cacheHold(authorization string) time.Duration {
	value, dpop := strings.CutPrefix(authorization, "DPoP ")
	if !dpop {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, token := range b.tokens {
		if token.value == value {
			return max(0, time.Until(ciphertest.IntrospectionCacheExpiresAfter(token.checked)))
		}
	}
	return 0
}

// authorize gives a gateway request the run's bearer where the publisher presented no credential
// of its own, as the direct publishers of rows a to e present none. Row f's publishers present
// theirs or none, and the gateway forwards exactly that.
func (c *rpControl) authorize(header http.Header, row string) {
	if row == rpAuthRow || header.Get("Authorization") != "" {
		return
	}
	header.Set("Authorization", "Bearer "+c.bearer)
}

// rpTrades is every token the rig's broker traded for session, read from the control service.
func rpTrades(t *testing.T, control, session string) []rpTrade {
	t.Helper()
	var answer struct {
		Trades []rpTrade `json:"trades"`
	}
	rpCall(t, control, http.MethodGet, "/trades?session="+session, nil, &answer)
	return answer.Trades
}

// rpDaemonPublisher is the daemon's publisher for one case of row f, built as the daemon's boot
// builds it: settleCredentials over a configuration and an environment, and the publisher that
// credential gives (listenerCredential.publisher). The broker cases run the daemon under runtime:
// kubernetes with no envoy_token_file, beside its exchange audience and the pod identity it trades
// at the control service, so the credential is cipherclient.NewTokenTransport over the daemon's
// broker client, as listenerCredentialOf chooses it; the boot trades once and reads the listener's
// controller role with that token. The fixed case holds a bearer the listener does not, and the
// absent case none. The last answer is the session the daemon's token is traded for.
func rpDaemonPublisher(ctx context.Context, t *testing.T, control, variant string) (*notify.HTTPPublisher, string) {
	t.Helper()
	cfg := config.Config{Project: rpDaemonProject, EnvoyURL: control}
	envoyToken := ""
	getenv := func(string) string { return "" }
	switch variant {
	case rpBrokerRecovers401, rpBrokerRecovers429, rpBrokerFinal403:
		cfg = listenerBrokerConfig(control)
		cfg.Project = rpDaemonProject
		cfg.Runtime.Kubernetes.AgentSecrets.URL = control
		getenv = getenvOf(podIdentity(t, control))
	case rpFixedFinal401:
		cfg.EnvoyTokenFile = "/run/legion/ENVOY_TOKEN"
		envoyToken = "not-the-listeners-bearer-" + rpRandom(t)
	case rpAbsentFinal401:
	default:
		t.Fatalf("row f has no variant %q", variant)
	}
	settled, err := settleCredentials(ctx, cfg, envoyToken, "", contractDeclarationEvery, getenv, quietLogger())
	if err != nil {
		t.Fatalf("settle the daemon's listener credential for %s: %v", variant, err)
	}
	return settled.listener.publisher(control), dispatch.DaemonSession(cfg.Project)
}

// rpRandom is a random value of this case alone.
func rpRandom(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

// rpDaemonAuthCase is one case of row f for one flow of the daemon's outbox: the row is made and
// drained over a real Postgres database through RunOnce as in rpDaemonCase, but the publisher is
// the one the daemon's own credential gives (rpDaemonPublisher), and the listener decides each
// answer from the credential that reaches it.
//
// A broker token is ended before its first use: the listener, which asked the broker about it once
// at the boot's role lookup, is given time for that answer to expire before it asks again and
// is answered that the token is not active. Its coded 401 is the daemon's cue to trade again, and
// the row, left queued by that answer, is sent again under its own key with the new token. The
// controller notice reads its role's holder before it publishes, with the same credential, so the
// lookup meets that 401 first: its row is left queued with nothing published, and its one
// publish carries the new token. A bearer the listener does not hold, or none, is the 401 no
// credential cures: a flow that publishes first ends its row on that answer, and the controller
// notice, whose lookup is refused each time it is asked, publishes nothing.
func rpDaemonAuthCase(t *testing.T, control string, flow roleFlow, scenario rpCase) {
	logs := &syncBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	publisher, session := rpDaemonPublisher(ctx, t, control, scenario.Variant)
	affirmed := time.Now() // The boot's listener lookup and its affirmative response have completed.
	broker := scenario.Variant == rpBrokerRecovers401 || scenario.Variant == rpBrokerRecovers429
	before := rpTrades(t, control, session)
	bootTrades := len(before)
	if broker && bootTrades == 0 {
		t.Fatalf("the daemon's boot traded no token for %s", session)
	}
	// A flow that reads before it publishes meets the refusal at its read, which no publish records.
	readsFirst := flow.name == "controller_notice" && scenario.ExpectedStatus == http.StatusUnauthorized
	clock := &rpResponseClock{}
	rig, id, started := rpStartDaemonCase(t, control, flow, scenario, rpClockPublisher{outboxNotices: publisher, clock: clock}, logs)
	key := rig.keyOf(t, id)
	if scenario.Variant == rpBrokerRecovers401 {
		var ended struct {
			Ended int `json:"ended"`
		}
		rpCall(t, control, http.MethodPost, "/revoke", map[string]string{"id": started.ID, "session": session}, &ended)
		if ended.Ended == 0 {
			t.Fatalf("the broker ended no token of %s", session)
		}
	}
	if broker {
		timer := time.NewTimer(max(0, time.Until(ciphertest.IntrospectionCacheExpiresAfter(affirmed))))
		defer timer.Stop()
		testwait.Receive(t, "the listener's completed affirmative answer to expire", timer.C)
	}
	rig.runner.now = clock.now
	if err := rig.runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("the first live publish: %v", err)
	}
	if scenario.Variant == rpBrokerRecovers401 {
		after := rpTrades(t, control, session)
		if after[bootTrades-1].Introspections <= before[bootTrades-1].Introspections {
			t.Fatal("the first request after expiry did not cause the listener to introspect its revoked token again")
		}
	}
	standing := outboxRowStands(t, rig.pool, id)
	var first rpObserved
	rpCall(t, control, http.MethodGet, "/observed?id="+started.ID, nil, &first)
	wantFirst := 1
	if readsFirst {
		wantFirst = 0
	}
	if len(first.Sends) != wantFirst {
		t.Fatalf("first drain made %d publishes, want %d: %+v; logs %s", len(first.Sends), wantFirst, first, logs.String())
	}
	if !readsFirst {
		if got := first.Sends[0]; got.Status != scenario.ExpectedStatus || got.Code != scenario.ExpectedCode {
			t.Fatalf("listener answered %d %q, want %d %q: %+v", got.Status, got.Code, scenario.ExpectedStatus, scenario.ExpectedCode, first)
		}
	}
	followUp, followUpKey := rpHookFollowUp(t, rig, flow, !broker && !readsFirst)
	retriedAtFloor := false
	retryAfter := 0
	switch {
	case scenario.Variant == rpBrokerRecovers429:
		seconds, err := strconv.Atoi(first.Sends[0].RetryAfterHeader)
		if err != nil || seconds < 1 {
			t.Fatalf("the listener's 429 carried Retry-After %q, want whole seconds of at least 1: %+v", first.Sends[0].RetryAfterHeader, first)
		}
		retryAfter = seconds
		if !standing {
			t.Fatalf("the row the 429 refused is finished, want it queued until its Retry-After; logs %s", logs.String())
		}
		// An independent response-time clock determines both sides of the exact send floor.
		floor := clock.response.Add(max(time.Duration(seconds)*time.Second, fault.Backoff(0)))
		rig.runner.now = func() time.Time { return floor.Add(-time.Nanosecond) }
		if err := rig.runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		var waiting rpObserved
		rpCall(t, control, http.MethodGet, "/observed?id="+started.ID, nil, &waiting)
		if len(waiting.Sends) != 1 {
			t.Fatalf("a drain before the 429's Retry-After made %d publishes in all, want the first alone: %+v", len(waiting.Sends), waiting)
		}
		// This timer waits the actual listener's named bucket refill, not an absence window.
		if remaining := time.Until(floor); remaining > 0 {
			timer := time.NewTimer(remaining)
			defer timer.Stop()
			testwait.Receive(t, "the actual listener's Retry-After floor", timer.C)
		}
		clock.fixed.Store(&floor)
		rig.runner.now = clock.now
		if err := rig.runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		retriedAtFloor = true
	case broker || readsFirst:
		if !standing {
			t.Fatalf("the row the listener refused is finished, want it queued for its next permitted attempt; logs %s", logs.String())
		}
	default:
		if standing {
			t.Fatalf("the row the listener refused for good is queued, want it finished; logs %s", logs.String())
		}
	}
	if !retriedAtFloor {
		drainAt(t, rig.runner, 2*time.Minute, "the live row after its backoff")
	}
	var observed rpObserved
	rpCall(t, control, http.MethodGet, "/observed?id="+started.ID, nil, &observed)
	observed, errorsLogged := rpOriginalObservation(t, rig, id, followUp, key, followUpKey, scenario, observed, logs)
	trades := rpTrades(t, control, session)
	switch {
	case broker:
		wantSends := 2
		if readsFirst {
			wantSends = 1
		}
		if len(observed.Sends) != wantSends || observed.Sends[wantSends-1].Status != http.StatusOK || outboxRowStands(t, rig.pool, id) {
			t.Fatalf("resend = %+v, want %d sends, the last one stored, and a finished row; logs %s", observed, wantSends, logs.String())
		}
		last := observed.Sends[wantSends-1]
		mine := trades[bootTrades-1:]
		if scenario.Variant == rpBrokerRecovers401 {
			if len(mine) != 2 || !mine[0].Ended || mine[1].Ended || !last.MatchesLatestTrade || last.TradeEnded {
				t.Errorf("the daemon did not present its replacement trade: lifecycle %+v, presentation %+v", mine, last.rpPresentation)
			}
			if !readsFirst && (!observed.Sends[0].TradeEnded || !observed.Sends[0].MatchesTrade || last.SameAsPrevious) {
				t.Error("the retry did not replace the exact ended presentation")
			}
		} else {
			if last.At < observed.Sends[0].At+int64(retryAfter)*1000 {
				t.Errorf("the resend came %d ms after the 429, before its Retry-After of %d s", last.At-observed.Sends[0].At, retryAfter)
			}
			if len(mine) != 1 || mine[0].Ended || !observed.Sends[0].MatchesLatestTrade || !last.SameAsPrevious {
				t.Error("a 429 must retain and present the same broker token without another trade")
			}
		}
		for _, line := range errorsLogged {
			if line["msg"] != "outbox row failed" {
				t.Errorf("ERROR line %v, want only settle's per-attempt outbox row failed", line)
			}
		}
		if len(errorsLogged) != 1 {
			t.Errorf("retry ERROR lines = %v, want the one failed attempt's", errorsLogged)
		}
		rpDeliveredOnce(t, control, started, rig.holder)
	case readsFirst:
		// The lookup the listener refuses fails each attempt and publishes nothing.
		if len(observed.Sends) != 0 || !outboxRowStands(t, rig.pool, id) {
			t.Errorf("a controller notice whose lookup the listener refuses = %+v, queued %t, want nothing published and the row queued", observed, outboxRowStands(t, rig.pool, id))
		}
		for _, line := range errorsLogged {
			if line["msg"] != "outbox row failed" {
				t.Errorf("ERROR line %v, want only settle's per-attempt outbox row failed", line)
			}
		}
		if len(observed.Stored)+len(observed.Kept)+len(observed.Delivered) != 0 {
			t.Errorf("refused notice has copies: %+v", observed)
		}
	default:
		if len(observed.Sends) != 1 || outboxRowStands(t, rig.pool, id) {
			t.Errorf("final refusal = %+v, want one send and a finished row", observed)
		}
		if len(errorsLogged) != 1 {
			t.Fatalf("final refusal ERROR lines = %v, want one", errorsLogged)
		}
		if !lineNames(errorsLogged[0], regexp.MustCompile(`\b`+strconv.Itoa(scenario.ExpectedStatus)+`\b`)) {
			t.Errorf("ERROR %v names no status %d", errorsLogged[0], scenario.ExpectedStatus)
		}
		if len(observed.Stored)+len(observed.Kept)+len(observed.Delivered) != 0 {
			t.Errorf("refused notice has copies: %+v", observed)
		}
	}
	if !broker && len(trades) != bootTrades {
		t.Errorf("a credential with no broker traded again: %d tokens of %s, want the %d before", len(trades), session, bootTrades)
	}
	if !t.Failed() {
		fmt.Printf("PUBLISHERS row=%s publisher=%s variant=%s PASS\n", scenario.Row, flow.name, scenario.Variant)
	}
}
