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
	rpAuthRow           = "f"
	rpBrokerRecovers401 = "broker-401-recovers"
	rpBrokerRecovers429 = "broker-429-recovers"
	rpFixedFinal401     = "fixed-401-final"
	rpBrokerFinal403    = "broker-403-final"
	rpAbsentFinal401    = "absent-401-final"
	rpDaemonProject     = "LEGION"
	rpExchangeClientID  = "dispatch-token-exchange"
	rpTokenLife         = time.Hour
)

func rpAuthOnly() bool { return os.Getenv("ROLE_PUBLISH_AUTH_ONLY") != "" }

func rpRowListed(row string) bool { return !rpAuthOnly() || row == rpAuthRow }

func rpAuthPublisher(name string) bool {
	switch name {
	case "stall-teller", "omp-reminder", "claude-reminder":
		return true
	}
	return slices.ContainsFunc(roleFlows(), func(flow roleFlow) bool { return flow.name == name })
}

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

type rpBrokerToken struct {
	value   string
	session string
	jkt     string
	expires time.Time
	ended   bool
	checked time.Time
	checks  int
}

type rpTrade struct {
	Ended          bool `json:"ended"`
	Introspections int  `json:"introspections"`
}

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
		"jkt": held.jkt, "exp": held.expires.Unix(), "valid_for": 8,
	}
	if project, daemon := strings.CutPrefix(held.session, "legion-daemon:"); daemon {
		answer["project_scope"], answer["projects"], answer["scope"] = "named", []string{project}, "legion-status"
	} else {
		answer["project_scope"] = "person"
	}
	rpJSON(w, answer)
}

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

func (c *rpControl) brokerClock(ctx context.Context, action string) (time.Duration, error) {
	answer, err := c.requireAPIIn(ctx, http.MethodPost, "/__role_publishers/broker-clock/"+action, nil)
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
	ctx, cancel := testwait.TeardownContext(c.t)
	defer cancel()
	if _, err := c.brokerClock(ctx, "release"); err != nil {
		return err
	}
	c.mu.Lock()
	run.brokerClockHeld = false
	c.mu.Unlock()
	return nil
}

func (c *rpControl) holdBrokerAtItsLimit(run *rpRun, listener, authorization string, body []byte) (held bool, err error) {
	if err := c.handlerWait("the broker's cache hold of the publish's token to end", func() (string, bool) {
		hold := c.broker.cacheHold(authorization)
		return hold.String() + " left", hold == 0
	}); err != nil {
		return false, err
	}
	run.brokerClockHeld = true
	every, err := c.brokerClock(testwait.Context(c.t), "hold")
	if err != nil {
		return true, err
	}
	if err := c.exhaustTokenChecks(listener, body); err != nil {
		return true, err
	}
	if os.Getenv("ROLE_PUBLISH_BROKER_429_FORWARD_DELAY") == "" {
		return true, nil
	}
	refilled := time.Now().Add(2 * every)
	c.t.Logf("%s/%s setup: delaying the publisher forward until two exported refill intervals (%s) have passed since the bucket ran out", run.Row, run.Variant, 2*every)
	return true, c.handlerWait("two refill intervals of real time since the bucket ran out", func() (string, bool) {
		left := time.Until(refilled)
		return left.String() + " left", left <= 0
	})
}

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

func (c *rpControl) authorize(header http.Header, row string) {
	if row == rpAuthRow || header.Get("Authorization") != "" {
		return
	}
	header.Set("Authorization", "Bearer "+c.bearer)
}

func rpTrades(t *testing.T, control, session string) []rpTrade {
	t.Helper()
	var answer struct {
		Trades []rpTrade `json:"trades"`
	}
	rpCall(t, control, http.MethodGet, "/trades?session="+session, nil, &answer)
	return answer.Trades
}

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

func rpRandom(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

func rpDaemonAuthCase(t *testing.T, control string, flow roleFlow, scenario rpCase) {
	logs := &syncBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	publisher, session := rpDaemonPublisher(ctx, t, control, scenario.Variant)
	affirmed := time.Now()
	broker := scenario.Variant == rpBrokerRecovers401 || scenario.Variant == rpBrokerRecovers429
	before := rpTrades(t, control, session)
	bootTrades := len(before)
	if broker && bootTrades == 0 {
		t.Fatalf("the daemon's boot traded no token for %s", session)
	}
	readsFirst := flow.name == "controller_notice" && scenario.ExpectedStatus == http.StatusUnauthorized
	final, level := rpDaemonEnd(flow, scenario)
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
	followUp, followUpKey := rpHookFollowUp(t, rig, flow, final)
	if !final {
		rpNoHookFollowUp(t, rig, flow)
	}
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
	case !final:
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
		if !final {
			if !outboxRowStands(t, rig.pool, id) || len(observed.Sends) != 2 {
				t.Fatalf("retryable refusal = %+v, want two sends and a queued row", observed)
			}
			for _, send := range observed.Sends {
				if send.Status != scenario.ExpectedStatus || send.Code != scenario.ExpectedCode {
					t.Errorf("retried answer = %+v, want %d/%s", send, scenario.ExpectedStatus, scenario.ExpectedCode)
				}
			}
			if len(errorsLogged) != 2 {
				t.Errorf("retry ERROR lines = %v, want the two failed attempts", errorsLogged)
			}
			for _, line := range errorsLogged {
				if line["msg"] != "outbox row failed" {
					t.Errorf("retry ERROR line = %v, want only a failed-attempt line", line)
				}
			}
			if len(observed.Stored)+len(observed.Kept)+len(observed.Delivered) != 0 {
				t.Errorf("refused notice has copies: %+v", observed)
			}
			break
		}
		if len(observed.Sends) != 1 || outboxRowStands(t, rig.pool, id) {
			t.Errorf("final refusal = %+v, want one send and a finished row", observed)
		}
		if len(errorsLogged) != 1 || errorsLogged[0]["level"] != level.String() {
			t.Fatalf("final refusal lines = %v, want one at %s", errorsLogged, level)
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
