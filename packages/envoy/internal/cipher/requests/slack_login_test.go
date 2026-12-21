package requests

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// slackStandIn is Slack's token endpoint for the rows below: each refresh it answers rotates the
// chain to access-<n> and refresh-<n>, n counting from 2, lasting twelve hours, unless code is set,
// when it answers Slack's "ok": false with that code. It keeps the refresh token each refresh sent,
// signals each on arrived, and while hold is set holds each refresh until hold is closed.
type slackStandIn struct {
	server  *httptest.Server
	mu      sync.Mutex
	sent    []string
	code    string
	hold    chan struct{}
	arrived chan struct{}
}

func newSlackStandIn(t *testing.T) *slackStandIn {
	t.Helper()
	s := &slackStandIn{arrived: make(chan struct{}, 8)}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("the refresh's body is no form: %v", err)
		}
		s.mu.Lock()
		s.sent = append(s.sent, r.PostForm.Get("ref"+"resh_token"))
		n, code, hold := len(s.sent)+1, s.code, s.hold
		s.mu.Unlock()
		s.arrived <- struct{}{}
		if hold != nil {
			<-hold
		}
		w.Header().Set("Content-Type", "application/json")
		if code != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": code})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "acc" + "ess_token": "access-" + strconv.Itoa(n), "ref" + "resh_token": "refresh-" + strconv.Itoa(n), "expires_in": 43200})
	}))
	t.Cleanup(s.server.Close)
	return s
}

// refreshes is the refresh token each refresh sent, in order.
func (s *slackStandIn) refreshes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// minter is a slack-login minter of one broker process over m's store, refreshing at s.
func (s *slackStandIn) minter(m *Machine) Minter {
	return (&secrets.SlackLogin{Chains: m.Store, TokenURL: s.server.URL, HTTP: s.server.Client()}).Mint
}

// minterAt is minter, reading the time from now.
func (s *slackStandIn) minterAt(m *Machine, now func() time.Time) Minter {
	return (&secrets.SlackLogin{Chains: m.Store, TokenURL: s.server.URL, HTTP: s.server.Client(), Now: now}).Mint
}

// expiredSlackLogin is a slack-login secret of the fixture's operator whose sign-in's access token
// expired a minute ago, so its first release refreshes.
func expiredSlackLogin(name, tier string) memory.Secret {
	value, _ := json.Marshal(map[string]string{
		"client_id": "1111.2222", "token_url": "https://slack.com/api/oauth.v2.user.access", "resource": "https://mcp.slack.com",
		"ref" + "resh_token": "seed-refresh", "acc" + "ess_token": "seed-access", "expires_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	})
	return policytest.TypeSecret(name, fixtureOperator, tier, policy.TypeSlackLogin, string(value))
}

// TestASlackLoginAtHumanTierIsReleasedOnceApprovedForTheWholeSession: a human-tier slack-login
// secret tagged default-grant session waits for its owner's approval; the approved grant's release
// refreshes the expired sign-in at Slack before it serves anything, and serves the token Slack
// rotated to. The same session's next request for the secret is answered by that grant with no
// second approval, and its release serves the stored token with no second refresh.
func TestASlackLoginAtHumanTierIsReleasedOnceApprovedForTheWholeSession(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	slack := newSlackStandIn(t)
	m.Minters = map[string]Minter{policy.TypeSlackLogin: slack.minter(m)}
	secret := expiredSlackLogin("SLACK_MCP", policy.TierHuman)
	secret.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	retag(t, m, secret)

	pending, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack as its owner", "SLACK_MCP"), "")
	if err != nil || pending.State != "pending" || pending.RecordID == nil || pending.GrantID != nil {
		t.Fatalf("Create = %+v, %v; want a request pending its owner's approval", pending, err)
	}
	if sent := slack.refreshes(); len(sent) != 0 {
		t.Fatalf("Slack was sent %d refreshes before the approval; want none", len(sent))
	}
	decision, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, approver)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", decision, err)
	}
	release, err := m.Values(t.Context(), decision.GrantID, enr, ReleaseCall{})
	if err != nil || release.Values["SLACK_MCP"] != "access-2" {
		t.Fatalf("Values = %v, %v; want Slack's refreshed access token", release.Values, err)
	}
	if sent := slack.refreshes(); len(sent) != 1 || sent[0] != "seed-refresh" {
		t.Fatalf("the release sent refreshes %v; want one, of the sign-in's refresh token", sent)
	}

	again, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack again", "SLACK_MCP"), "")
	if err != nil || again.State != "granted" || again.GrantID == nil || *again.GrantID != decision.GrantID {
		t.Fatalf("the session's second request = %+v, %v; want the approved grant %s, with no second approval", again, err, decision.GrantID)
	}
	second, err := m.Values(t.Context(), *again.GrantID, enr, ReleaseCall{})
	if err != nil || second.Values["SLACK_MCP"] != "access-2" || len(slack.refreshes()) != 1 {
		t.Fatalf("the second release = %v, %v after %d refreshes; want the stored token and no refresh", second.Values, err, len(slack.refreshes()))
	}
}

// TestASlackRefusalOfARefreshFailsTheReleaseAndKeepsTheSecretServed: a release whose refresh
// Slack refuses fails as a mint Slack refused, naming a login that needs a new sign-in; the
// secret's value is not refused (it is a fine sign-in whose chain Slack ended), and the stored pair
// is the one the refused refresh sent, so a release once Slack takes it again sends it again.
func TestASlackRefusalOfARefreshFailsTheReleaseAndKeepsTheSecretServed(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	slack := newSlackStandIn(t)
	slack.code = "invalid_refresh_token"
	m.Minters = map[string]Minter{policy.TypeSlackLogin: slack.minter(m)}
	retag(t, m, expiredSlackLogin("SLACK_AGENT", policy.TierAgent))
	request, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack", "SLACK_AGENT"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want a grant", request, err)
	}
	release, err := m.Values(t.Context(), *request.GrantID, enr, ReleaseCall{})
	if !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "Slack login needs a new sign-in: invalid_refresh_token") || release.Values != nil {
		t.Fatalf("Values = %v, %v (class %s); want a refused mint naming a new sign-in", release.Values, err, secrets.MintErrorClass(err))
	}
	if _, served := m.Policy.Get().Secrets["SLACK_AGENT"]; !served {
		t.Fatal("Slack's refusal made the policy refuse the secret; want it served")
	}
	slack.mu.Lock()
	slack.code = ""
	slack.mu.Unlock()
	after, err := m.Values(t.Context(), *request.GrantID, enr, ReleaseCall{})
	if err != nil || after.Values["SLACK_AGENT"] != "access-3" {
		t.Fatalf("the release once Slack answers = %v, %v; want the refreshed token", after.Values, err)
	}
	if sent := slack.refreshes(); len(sent) != 2 || sent[0] != "seed-refresh" || sent[1] != "seed-refresh" {
		t.Fatalf("the refreshes sent %v; want the sign-in's refresh token twice", sent)
	}
}

// TestASlackFailureThatArrivesAfterTheCallerLeftIsLogged: the Slack minter's refresh runs on when
// its release's caller goes away, so Slack's answer can arrive after the caller left. A failure it
// answers then, a refusal or Slack's own failure, is Slack's, not the caller's leaving, and writes
// its MintFailedMessage line of its class at once, not at the next release whose caller waits.
//
// The named revert: count every failure of a release whose caller left as its leaving, and this
// release writes no line.
func TestASlackFailureThatArrivesAfterTheCallerLeftIsLogged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ code, class string }{{"invalid_refresh_token", "refused"}, {"internal_error", "upstream"}} {
		t.Run(row.class, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newFixture(t)
			slack := newSlackStandIn(t)
			slack.code, slack.hold = row.code, make(chan struct{})
			m.Minters = map[string]Minter{policy.TypeSlackLogin: slack.minter(m)}
			retag(t, m, expiredSlackLogin("SLACK_LEFT", policy.TierAgent))
			request, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack", "SLACK_LEFT"), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create = %+v, %v; want a grant", request, err)
			}
			capture := captureRecords(m)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, err := m.Values(ctx, *request.GrantID, enr, ReleaseCall{})
				ended <- err
			}()
			<-slack.arrived
			cancel()
			close(slack.hold)
			if err := <-ended; !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != row.class {
				t.Fatalf("Values = %v (class %s); want Slack's %s failure", err, secrets.MintErrorClass(err), row.class)
			}
			if lines := loggedLines(t, capture, MintFailedMessage); len(lines) != 1 || lines[0].level != slog.LevelError {
				t.Fatalf("the log holds\n%s\nwant one %q line at ERROR", loggedText(capture), MintFailedMessage)
			}
			if want := MintFailedMessage + " name=SLACK_LEFT type=slack-login class=" + row.class; !strings.Contains(loggedText(capture), want) {
				t.Fatalf("the log holds\n%s\nwant a line that opens %q", loggedText(capture), want)
			}
		})
	}
}

// TestTwoBrokerProcessesReleasingOneSlackLoginAtOnceMakeOneRefresh: two broker processes, each with
// a minter of its own over the one database, release one slack-login secret at once when the chain
// already stored comes due, as it does in its twelfth hour. The first claims the chain under its row
// lock (select … for update) and refreshes at Slack; the second finds the claim, waits for it to
// end, and serves the token the first stored with no refresh of its own, so Slack sees one refresh
// and no third live token is made. The store's own tests show the second waiting
// (TestAUseWaitsForARefreshInFlightAndReadsItsAnswer); this one shows the two processes' outcome.
func TestTwoBrokerProcessesReleasingOneSlackLoginAtOnceMakeOneRefresh(t *testing.T) {
	t.Parallel()
	for name, repeatable := range map[string]bool{"server default": false, "repeatable read by default": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			twoProcessesMakeOneRefresh(t, repeatable)
		})
	}
}

// twoProcessesMakeOneRefresh is TestTwoBrokerProcessesReleasingOneSlackLoginAtOnceMakeOneRefresh on
// a database whose transactions default to READ COMMITTED, or where repeatable, to REPEATABLE READ
// (storetest.RepeatableReadByDefault): the chain's transaction names READ COMMITTED, and without the
// name the second release fails with a serialization error once the first commits.
func twoProcessesMakeOneRefresh(t *testing.T, repeatable bool) {
	m, _, _, _ := newFixture(t)
	if repeatable {
		m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
	}
	slack := newSlackStandIn(t)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	first, second := slack.minterAt(m, now), slack.minterAt(m, now)
	secret := expiredSlackLogin("SLACK_POD", policy.TierHuman)
	req := secrets.MintRequest{Name: "SLACK_POD", Source: "SLACK_POD", Type: policy.TypeSlackLogin, HumanTier: true, Value: secret.Value}
	if minted, err := first(t.Context(), req); err != nil || minted.Value != "access-2" {
		t.Fatalf("the release that stores the chain = %+v, %v; want access-2", minted, err)
	}
	clock.Add(int64(11*time.Hour + 30*time.Minute))
	slack.mu.Lock()
	slack.hold = make(chan struct{})
	slack.mu.Unlock()
	type result struct {
		minted secrets.Minted
		err    error
	}
	firstDone, secondDone := make(chan result, 1), make(chan result, 1)
	<-slack.arrived
	go func() {
		minted, err := first(context.WithoutCancel(t.Context()), req)
		firstDone <- result{minted, err}
	}()
	select {
	case <-slack.arrived:
	case r := <-firstDone:
		t.Fatalf("the first release ended before it asked Slack: %+v", r)
	}
	go func() {
		minted, err := second(context.WithoutCancel(t.Context()), req)
		secondDone <- result{minted, err}
	}()
	// The second release either finds the first's claim and waits for it, or, scheduled late, reads
	// the chain the first stored; neither sends Slack a refresh.
	close(slack.hold)
	a, b := <-firstDone, <-secondDone
	if a.err != nil || b.err != nil || a.minted.Value != "access-3" || b.minted.Value != "access-3" {
		t.Fatalf("the two releases served %+v and %+v; want Slack's one new token for both", a, b)
	}
	if sent := slack.refreshes(); len(sent) != 2 || sent[1] != "refresh-2" {
		t.Fatalf("Slack was sent refreshes %v; want the one that stored the chain and one more, of the refresh token it rotated to", sent)
	}
}

// TestTwoSecretsHoldingOneSignInMakeOneRefresh: one Slack sign-in stored under two names, as a
// copy made to rename a secret holds it, is one chain. Two broker processes each release one of
// the names; the second serves the token the first one's refresh stored and sends no refresh of
// its own, so the two names never refresh one refresh token apart and revoke each other.
func TestTwoSecretsHoldingOneSignInMakeOneRefresh(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	slack := newSlackStandIn(t)
	value := expiredSlackLogin("SLACK_POD", policy.TierHuman).Value
	for _, release := range []struct {
		name   string
		minter Minter
	}{{"SLACK_POD", slack.minter(m)}, {"SLACK_POD_COPY", slack.minter(m)}} {
		req := secrets.MintRequest{Name: release.name, Source: release.name, Type: policy.TypeSlackLogin, HumanTier: true, Value: value}
		if minted, err := release.minter(t.Context(), req); err != nil || minted.Value != "access-2" {
			t.Fatalf("the release of %s = %+v, %v; want access-2", release.name, minted, err)
		}
	}
	if sent := slack.refreshes(); len(sent) != 1 {
		t.Fatalf("Slack was sent refreshes %v; want one for the sign-in both names hold", sent)
	}
}

// TestARefreshThatOutlivesItsDatabaseConnectionsIsStoredAndSentOnce: the server can end every
// session of the broker's database while a refresh is at Slack, as a failover or a restarted
// database proxy does. The refresh holds no session while it is at Slack, and its claim is stored
// before it is sent, so another broker process that releases meanwhile sends no refresh of its own:
// it waits for the claim to end. The first process stores Slack's answer on a new connection and
// serves it, and so does the second; the release after both serves it with no refresh.
func TestARefreshThatOutlivesItsDatabaseConnectionsIsStoredAndSentOnce(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	slack := newSlackStandIn(t)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	first, second := slack.minterAt(m, now), slack.minterAt(m, now)
	secret := expiredSlackLogin("SLACK_POD", policy.TierHuman)
	req := secrets.MintRequest{Name: "SLACK_POD", Source: "SLACK_POD", Type: policy.TypeSlackLogin, HumanTier: true, Value: secret.Value}
	if minted, err := first(t.Context(), req); err != nil || minted.Value != "access-2" {
		t.Fatalf("the release that stores the chain = %+v, %v; want access-2", minted, err)
	}
	<-slack.arrived
	clock.Add(int64(11*time.Hour + 30*time.Minute))
	slack.mu.Lock()
	slack.hold = make(chan struct{})
	slack.mu.Unlock()
	type result struct {
		minted secrets.Minted
		err    error
	}
	firstDone, secondDone := make(chan result, 1), make(chan result, 1)
	go func() {
		minted, err := first(context.WithoutCancel(t.Context()), req)
		firstDone <- result{minted, err}
	}()
	select {
	case <-slack.arrived:
	case r := <-firstDone:
		t.Fatalf("the first release ended before it asked Slack: %+v", r)
	}
	var ended int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(pg_terminate_backend(pid)) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()`).Scan(&ended); err != nil {
		t.Fatalf("end the database's sessions: %v", err)
	}
	// The pool holds the ended sessions' connections; a broker's pool finds each dead at its next
	// use or its ping. Closing them here keeps that one failed use out of the releases below.
	m.Store.Pool.Reset()
	go func() {
		minted, err := second(context.WithoutCancel(t.Context()), req)
		secondDone <- result{minted, err}
	}()
	close(slack.hold)
	if a := <-firstDone; a.err != nil || a.minted.Value != "access-3" {
		t.Fatalf("the first process's release = %+v; want Slack's answer, access-3", a)
	}
	if b := <-secondDone; b.err != nil || b.minted.Value != "access-3" {
		t.Fatalf("the second process's release = %+v; want the first's answer, access-3", b)
	}
	if minted, err := second(t.Context(), req); err != nil || minted.Value != "access-3" {
		t.Fatalf("the release after both = %+v, %v; want the stored access-3", minted, err)
	}
	if sent := slack.refreshes(); !slices.Equal(sent, []string{"seed-refresh", "refresh-2"}) {
		t.Fatalf("Slack was sent refreshes %v; want the seed's and one of refresh-2", sent)
	}
}
