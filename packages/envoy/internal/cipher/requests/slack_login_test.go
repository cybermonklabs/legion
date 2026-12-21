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

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
			// A test that fails before it closes hold would otherwise leave this handler, and the
			// server's Close at cleanup, waiting forever.
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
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

// slackFixtureTeams is the Slack workspaces each minter below serves: the fixture sign-in's.
var slackFixtureTeams = []string{"T012345"}

// minter is a slack-login minter of one broker process over m's store, refreshing at s.
func (s *slackStandIn) minter(m *Machine) Minter {
	return (&secrets.SlackLogin{Chains: m.Store, Teams: slackFixtureTeams, TokenURL: s.server.URL, HTTP: s.server.Client()}).Mint
}

// minterAt is minter, reading the time from now.
func (s *slackStandIn) minterAt(m *Machine, now func() time.Time) Minter {
	return (&secrets.SlackLogin{Chains: m.Store, Teams: slackFixtureTeams, TokenURL: s.server.URL, HTTP: s.server.Client(), Now: now}).Mint
}

// expiredSlackLogin is a slack-login secret of the fixture's operator whose sign-in's access token
// expired a minute ago, so its first release refreshes.
func expiredSlackLogin(name, tier string) memory.Secret {
	value, _ := json.Marshal(map[string]string{
		"client_id": "1111.2222", "token_url": "https://slack.com/api/oauth.v2.user.access", "resource": "https://mcp.slack.com",
		"ref" + "resh_token": "seed-refresh", "acc" + "ess_token": "seed-access", "expires_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		"team_id": "T012345", "user_id": "U12345",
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

// TestANewSecretHoldingAReplacedSeedGetsNoAccessToTheLiveChain: a human-tier slack-login secret is
// approved and released, and its release refreshes the sign-in, so Slack replaced the seed's
// refresh token. A new agent-tier secret stored with that old seed (under another client id) is
// granted at once, as its tier allows, and its release must serve nothing of the live chain: it is
// refused as a login that needs a new sign-in, with no call to Slack. A replaced refresh token is
// no proof of holding the chain, and joining it would skip the human tier's approval.
func TestANewSecretHoldingAReplacedSeedGetsNoAccessToTheLiveChain(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	slack := newSlackStandIn(t)
	m.Minters = map[string]Minter{policy.TypeSlackLogin: slack.minter(m)}
	retag(t, m, expiredSlackLogin("SLACK_MCP", policy.TierHuman))
	pending, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack as its owner", "SLACK_MCP"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want a request pending its owner's approval", pending, err)
	}
	decision, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, approver)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", decision, err)
	}
	if release, err := m.Values(t.Context(), decision.GrantID, enr, ReleaseCall{}); err != nil || release.Values["SLACK_MCP"] != "access-2" {
		t.Fatalf("Values of SLACK_MCP = %v, %v; want the refreshed access-2", release.Values, err)
	}
	var seed map[string]string
	if err := json.Unmarshal([]byte(expiredSlackLogin("SLACK_MCP", policy.TierHuman).Value), &seed); err != nil {
		t.Fatal(err)
	}
	seed["client_id"] = "9999.8888"
	copied, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	retag(t, m, policytest.TypeSecret("SLACK_COPY", fixtureOperator, policy.TierAgent, policy.TypeSlackLogin, string(copied)))
	request, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack", "SLACK_COPY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create of SLACK_COPY = %+v, %v; want an agent-tier grant", request, err)
	}
	release, err := m.Values(t.Context(), *request.GrantID, enr, ReleaseCall{})
	if release.Values != nil || !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "needs a new sign-in") {
		t.Fatalf("SLACK_COPY release = %v, %v (class %s); want refused, needing a new sign-in, and no value", release.Values, err, secrets.MintErrorClass(err))
	}
	if sent := slack.refreshes(); !slices.Equal(sent, []string{"seed-refresh"}) {
		t.Fatalf("Slack was sent refreshes %v; want only SLACK_MCP's", sent)
	}
}

// TestASweepRetiresTheChainOfASecretThePolicyNoLongerLists: a slack-login secret is released, so
// its chain holds the sign-in's live refresh token, and is then deleted from the store. A sweep
// within the day after the secret's last use keeps its chain, since another pod's policy can still
// list it; the sweep after that day takes the secret off its chain and retires the chain, which no
// secret holds any more: the live refresh token does not stay in the database for a copy of the
// seed to open. A chain whose secret the store still holds is kept.
func TestASweepRetiresTheChainOfASecretThePolicyNoLongerLists(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	slack := newSlackStandIn(t)
	m.Minters = map[string]Minter{policy.TypeSlackLogin: slack.minter(m)}
	kept := expiredSlackLogin("SLACK_KEPT", policy.TierAgent)
	var seed map[string]string
	if err := json.Unmarshal([]byte(kept.Value), &seed); err != nil {
		t.Fatal(err)
	}
	seed["ref"+"resh_token"] = "gone-seed-refresh"
	goneValue, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	retag(t, m, kept, policytest.TypeSecret("SLACK_GONE", fixtureOperator, policy.TierAgent, policy.TypeSlackLogin, string(goneValue)))
	for _, name := range []string{"SLACK_KEPT", "SLACK_GONE"} {
		request, err := m.Create(t.Context(), enr, signRequest(t, m, key, "read Slack", name), "")
		if err != nil || request.GrantID == nil {
			t.Fatalf("Create of %s = %+v, %v; want a grant", name, request, err)
		}
		if _, err := m.Values(t.Context(), *request.GrantID, enr, ReleaseCall{}); err != nil {
			t.Fatalf("the release of %s: %v", name, err)
		}
	}
	fixtureStore(m).Delete(policytest.ID("SLACK_GONE"))
	if err := m.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh: %v", err)
	}
	sweeper := &Sweeper{Enrollments: enrollments(t, m.Store), Machine: m, MachineLogins: machineLogins(t, m), OAuth: oauthstore.New(m.Store.Pool)}
	chains := func() (live, retired int) {
		t.Helper()
		if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) filter (where sealed is not null), count(*) filter (where sealed is null) from slack_login_chains`).Scan(&live, &retired); err != nil {
			t.Fatal(err)
		}
		return live, retired
	}
	sweeper.Tick(t.Context())
	if live, retired := chains(); live != 2 || retired != 0 {
		t.Fatalf("after a sweep within the day the store holds %d live and %d retired chains; want both live", live, retired)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `update slack_login_chain_sources set used_at = now() - interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	sweeper.Tick(t.Context())
	if live, retired := chains(); live != 1 || retired != 1 {
		t.Fatalf("after the sweep a day on the store holds %d live and %d retired chains; want SLACK_KEPT's live and SLACK_GONE's retired", live, retired)
	}
}

// TestASlackChainSweepBehindTheHeadRetiresNothing: the sweep retires a chain for a secret the
// policy does not list, a decision of the policy's, so it decides only under the committed head
// with a full validation of it younger than PolicyAgeLimit (fence). A pod whose published set is
// behind the head, as one whose metadata reloads have failed, retires nothing, whatever its set
// lists and however long the chain's secret has gone unused, counts no failure of the sweep, and
// leaves the chain to the pods at the head.
func TestASlackChainSweepBehindTheHeadRetiresNothing(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	capture := captureRecords(m)
	if err := m.Store.WithSlackLoginChain(t.Context(), "SLACK_UNSEEN", "chain-unseen", []byte("seed"), func([]byte, bool) (func(context.Context) ([]byte, error), error) {
		return nil, nil
	}); err != nil {
		t.Fatalf("seed the chain: %v", err)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `update slack_login_chain_sources set used_at = now() - interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	s := newBehindScene(t, m, "")
	moveHead(t, m, s.ahead, func() { unrelated(s.local, "ANOTHER_KEY") })
	if published, head := m.Policy.Get().Head.Revision, headOf(t, m).Revision; published == head {
		t.Fatalf("the pod publishes revision %d, the head's; want it behind", head)
	}
	sweeperOf(t, m, nil).Tick(t.Context())
	var live int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from slack_login_chains where sealed is not null`).Scan(&live); err != nil || live != 1 {
		t.Fatalf("after the sweep behind the head the store holds %d live chains, %v; want the one kept", live, err)
	}
	if failed := sweepLines(capture.Records()); len(failed) != 0 {
		t.Fatalf("the sweep behind the head logged %q; want no sweep's failure", failed)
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
// lock (select … for update) and refreshes at Slack, which holds the refresh. The second is
// released meanwhile, and Slack answers the first only once the second has locked the chain and
// found the first's claim (secondFoundTheClaim). The second sends Slack nothing: it waits for the
// claim to end and serves the token the first stored, so Slack sees one refresh and no third live
// token is made.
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
	found := secondFoundTheClaim(t, m)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		minted, err := second(ctx, req)
		secondDone <- result{minted, err}
	}()
	found()
	select {
	case <-slack.arrived:
		t.Fatal("the second process sent a refresh while the first one's was at Slack")
	default:
	}
	close(slack.hold)
	if a := <-firstDone; a.err != nil || a.minted.Value != "access-3" {
		t.Fatalf("the first process's release = %+v; want Slack's answer, access-3", a)
	}
	if b := <-secondDone; b.err != nil || b.minted.Value != "access-3" {
		t.Fatalf("the second process's release, which waited on the first's claim = %+v; want the token the first stored, access-3", b)
	}
	if sent := slack.refreshes(); len(sent) != 2 || sent[1] != "refresh-2" {
		t.Fatalf("Slack was sent refreshes %v; want the one that stored the chain and one more, of the refresh token it rotated to", sent)
	}
}

// secondFoundTheClaim marks the moment the first release is at Slack, its claim committed, and
// answers the wait for a later lock of the chain's row by another release: each lock of a chain
// renews its source's used_at, so a used_at past the mark is a lock taken while the claim stood.
// A release that found the claim keeps polling it; one that did not, as a store that reads no
// claim, sends its own refresh, which the caller's check of Slack's arrivals catches.
func secondFoundTheClaim(t *testing.T, m *Machine) func() {
	t.Helper()
	var mark time.Time
	if err := m.Store.Pool.QueryRow(t.Context(), `select now()`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		testwait.Until(t, "the second release to lock the chain while the first's claim stands", func() (time.Time, bool) {
			var used time.Time
			if err := m.Store.Pool.QueryRow(t.Context(), `select coalesce(max(used_at), 'epoch') from slack_login_chain_sources`).Scan(&used); err != nil {
				t.Fatalf("read the chain's sources: %v", err)
			}
			return used, used.After(mark)
		})
	}
}

// TestTwoSecretsHoldingOneSignInMakeOneRefresh: one Slack sign-in stored under two names, each
// released while the seed's access token still has two hours left, is one chain, which both names
// joined while the seed was still Slack's live refresh token. Once the token is due, two broker
// processes each release one of the names; the second serves the token the first one's refresh
// stored and sends no refresh of its own, so the two names never refresh one refresh token apart
// and revoke each other. A third name stored with the same value after that refresh is refused:
// the seed it holds is a refresh token Slack replaced.
func TestTwoSecretsHoldingOneSignInMakeOneRefresh(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	slack := newSlackStandIn(t)
	var clock atomic.Int64
	clock.Store(time.Now().Add(-2 * time.Hour).UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	value := expiredSlackLogin("SLACK_POD", policy.TierHuman).Value
	release := func(minter Minter, name string) (secrets.Minted, error) {
		return minter(t.Context(), secrets.MintRequest{Name: name, Source: name, Type: policy.TypeSlackLogin, HumanTier: true, Value: value})
	}
	first, second := slack.minterAt(m, now), slack.minterAt(m, now)
	for _, name := range []string{"SLACK_POD", "SLACK_POD_COPY"} {
		if minted, err := release(first, name); err != nil || minted.Value != "seed-access" {
			t.Fatalf("the release of %s before the token is due = %+v, %v; want the seed's access token", name, minted, err)
		}
	}
	clock.Store(time.Now().UnixNano())
	for _, step := range []struct {
		minter Minter
		name   string
	}{{first, "SLACK_POD"}, {second, "SLACK_POD_COPY"}} {
		if minted, err := release(step.minter, step.name); err != nil || minted.Value != "access-2" {
			t.Fatalf("the release of %s once the token is due = %+v, %v; want access-2", step.name, minted, err)
		}
	}
	if minted, err := release(second, "SLACK_POD_LATE_COPY"); minted.Value != "" || secrets.MintErrorClass(err) != "refused" {
		t.Fatalf("the release of a copy made after the refresh = %+v, %v (class %s); want refused, needing a new sign-in", minted, err, secrets.MintErrorClass(err))
	}
	if sent := slack.refreshes(); len(sent) != 1 {
		t.Fatalf("Slack was sent refreshes %v; want one for the sign-in both names hold", sent)
	}
}

// TestARefreshThatOutlivesItsDatabaseConnectionsIsStoredAndSentOnce: the server can end every
// session of the broker's database while a refresh is at Slack, as a failover or a restarted
// database proxy does. The refresh holds no session while it is at Slack, and its claim is stored
// before it is sent, so another broker process released meanwhile sends no refresh of its own:
// Slack answers the first only once the second has locked the chain and found the claim
// (secondFoundTheClaim), and the second waits for the claim to end and serves the token the first
// stored. The first process stores Slack's answer on a new connection and serves it; the release
// after both serves it with no refresh.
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
	found := secondFoundTheClaim(t, m)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		minted, err := second(ctx, req)
		secondDone <- result{minted, err}
	}()
	found()
	select {
	case <-slack.arrived:
		t.Fatal("the second process sent a refresh while the first one's was at Slack")
	default:
	}
	close(slack.hold)
	if a := <-firstDone; a.err != nil || a.minted.Value != "access-3" {
		t.Fatalf("the first process's release = %+v; want Slack's answer, access-3", a)
	}
	if b := <-secondDone; b.err != nil || b.minted.Value != "access-3" {
		t.Fatalf("the second process's release, which waited on the first's claim = %+v; want the token the first stored, access-3", b)
	}
	if minted, err := second(t.Context(), req); err != nil || minted.Value != "access-3" {
		t.Fatalf("the release after both = %+v, %v; want the stored access-3", minted, err)
	}
	if sent := slack.refreshes(); !slices.Equal(sent, []string{"seed-refresh", "refresh-2"}) {
		t.Fatalf("Slack was sent refreshes %v; want the seed's and one of refresh-2", sent)
	}
}
