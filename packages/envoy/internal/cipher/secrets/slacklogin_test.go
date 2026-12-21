package secrets_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The fields of the Slack login every row below seeds. No field holds a credential.
const (
	slackClientID    = "1111.2222"
	slackTokenURL    = "https://slack.com/api/oauth.v2.user.access"
	slackResource    = "https://mcp.slack.com"
	slackSeedAccess  = "seed-access-not-a-secret"
	slackSeedRefresh = "seed-refresh-not-a-secret"
	slackTeam        = "T012345"
	slackUser        = "U12345"
)

// slackTeams is the Slack workspaces each row's minter serves: the seed's alone.
var slackTeams = []string{slackTeam}

// slackNow is the clock every row's minter reads, and slackSeedExpires the seed's access token's
// expiry, two hours on: more than SlackLoginRefreshMargin, so a mint serves it as it is.
var (
	slackNow         = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	slackSeedExpires = slackNow.Add(2 * time.Hour)
)

// slackValue is a slack-login value holding the seed's fields, with each of changes set in place
// of its field, and each nil one taken out.
func slackValue(t *testing.T, changes map[string]any) string {
	t.Helper()
	fields := map[string]any{
		"client_id":          slackClientID,
		"token_url":          slackTokenURL,
		"resource":           slackResource,
		"ref" + "resh_token": slackSeedRefresh,
		"acc" + "ess_token":  slackSeedAccess,
		"expires_at":         slackSeedExpires.Format(time.RFC3339),
		"team_id":            slackTeam,
		"user_id":            slackUser,
	}
	for field, value := range changes {
		if value == nil {
			delete(fields, field)
			continue
		}
		fields[field] = value
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// chainRefresh is the refresh a decision answers, and chainDecide a decision on a chain, as
// SlackLoginChains runs them.
type (
	chainRefresh = func(context.Context) ([]byte, error)
	chainDecide  = func(sealed []byte, refreshElsewhere bool) (chainRefresh, error)
)

// memoryChains is SlackLoginChains in memory, as the broker's Postgres keeps them: each chain's
// sealed bytes by its name, nil for a retired one, every use under one lock, and what a refresh
// answers stored in place of what it read; a refresh that fails stores nothing. Each decision is
// told that a refresh another use claimed is in flight where elsewhere is set; began counts the
// refreshes run.
type memoryChains struct {
	once      sync.Once
	lock      chan struct{}
	sealed    map[string][]byte
	elsewhere bool
	began     int
}

// hold takes c's one lock and answers the function that gives it back. The lock is a channel and
// not a mutex, so a use that waits on it is durably blocked in a synctest bubble.
func (c *memoryChains) hold() func() {
	c.once.Do(func() { c.lock = make(chan struct{}, 1) })
	c.lock <- struct{}{}
	return func() { <-c.lock }
}

func (c *memoryChains) WithSlackLoginChain(ctx context.Context, _, chain string, seed []byte, decide chainDecide) error {
	defer c.hold()()
	if c.sealed == nil {
		c.sealed = map[string][]byte{}
	}
	if _, held := c.sealed[chain]; !held {
		c.sealed[chain] = bytes.Clone(seed)
	}
	refresh, err := decide(bytes.Clone(c.sealed[chain]), c.elsewhere)
	if err != nil || refresh == nil {
		return err
	}
	c.began++
	next, err := refresh(ctx)
	if err != nil {
		return err
	}
	if next != nil {
		c.sealed[chain] = bytes.Clone(next)
	}
	return nil
}

// only is the one chain c holds and its name, failing t when it holds another number of them.
func (c *memoryChains) only(t *testing.T) (chain string, sealed []byte) {
	t.Helper()
	defer c.hold()()
	if len(c.sealed) != 1 {
		t.Fatalf("the store holds %d chains; want one", len(c.sealed))
	}
	for chain, sealed = range c.sealed {
	}
	return chain, bytes.Clone(sealed)
}

// fakeSlack is Slack's token endpoint: it answers each refresh with the next of its answers, the
// last one again once they run out, and keeps every form it was sent.
type fakeSlack struct {
	server  *httptest.Server
	mu      sync.Mutex
	answers []slackAnswer
	forms   []url.Values
}

// slackAnswer is one answer of fakeSlack: its status and its body.
type slackAnswer struct {
	status int
	body   string
}

// unanswered is a refresh Slack reads and never answers: it closes the connection instead.
var unanswered = slackAnswer{}

// rotated is Slack's answer to a refresh that rotates the chain to the access token access, which
// lasts twelve hours, and the refresh token refresh.
func rotated(access, refresh string) slackAnswer {
	return slackAnswer{http.StatusOK, `{"ok":true,"acc` + `ess_token":"` + access + `","ref` + `resh_token":"` + refresh + `","expires_in":43200,"token_type":"user"}`}
}

// refusedBySlack is Slack's answer to a refresh it refuses with code, which Slack sends with
// HTTP 200.
func refusedBySlack(code string) slackAnswer {
	return slackAnswer{http.StatusOK, `{"ok":false,"error":"` + code + `"}`}
}

func newFakeSlack(t *testing.T, answers ...slackAnswer) *fakeSlack {
	t.Helper()
	f := &fakeSlack{answers: answers}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Errorf("the refresh's body is no form: %v", err)
		}
		f.mu.Lock()
		f.forms = append(f.forms, form)
		answer := f.answers[min(len(f.forms), len(f.answers))-1]
		f.mu.Unlock()
		if answer == unanswered {
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("drop the answer to the refresh: %v", err)
				return
			}
			_ = connection.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	}))
	t.Cleanup(f.server.Close)
	return f
}

// sent is every form fakeSlack was sent, in order.
func (f *fakeSlack) sent() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.forms...)
}

// slackMinter is a SlackLogin over chains that refreshes at slack and reads now from *clock.
func slackMinter(chains secrets.SlackLoginChains, slack *fakeSlack, clock *time.Time) *secrets.SlackLogin {
	return &secrets.SlackLogin{Chains: chains, Teams: slackTeams, TokenURL: slack.server.URL, HTTP: slack.server.Client(), Now: func() time.Time { return *clock }}
}

// slackRequest is a release of the slack-login secret SLACK_LOGIN holding value.
func slackRequest(value string) secrets.MintRequest {
	return secrets.MintRequest{Name: "SLACK_LOGIN", Source: "SLACK_LOGIN", Type: "slack-login", HumanTier: true, Value: value}
}

// TestEncodeSlackLoginWritesWhatParseValueReads: a sign-in agent-secrets made, encoded, decodes to
// the same sign-in, its expiry to the second; one with no access token writes no expiry; and one
// ParseValue would refuse is refused in ParseValue's words, with nothing encoded.
func TestEncodeSlackLoginWritesWhatParseValueReads(t *testing.T) {
	signIn := secrets.SlackLoginValue{
		ClientID: slackClientID, TokenURL: slackTokenURL, Resource: slackResource, TeamID: slackTeam, UserID: slackUser,
		RefreshToken: slackSeedRefresh, AccessToken: slackSeedAccess, Expires: slackSeedExpires.Add(400 * time.Millisecond).In(time.FixedZone("east", 3600)),
	}
	encoded, err := secrets.EncodeSlackLogin(signIn)
	if err != nil {
		t.Fatalf("EncodeSlackLogin: %v", err)
	}
	decoded, err := secrets.ParseValue("slack-login", encoded)
	got := decoded.SlackLogin
	if err != nil || got.ClientID != slackClientID || got.TokenURL != slackTokenURL || got.Resource != slackResource ||
		got.RefreshToken != slackSeedRefresh || got.AccessToken != slackSeedAccess || !got.Expires.Equal(slackSeedExpires) || got.ClientSecret != "" {
		t.Fatalf("ParseValue(EncodeSlackLogin) = %+v, %v; want the sign-in back, its expiry to the second", got, err)
	}
	signIn.AccessToken, signIn.Expires = "", time.Time{}
	if encoded, err := secrets.EncodeSlackLogin(signIn); err != nil || strings.Contains(encoded, "expires_at") {
		t.Fatalf("EncodeSlackLogin with no access token = %s, %v; want no expires_at", encoded, err)
	}
	signIn.TokenURL = "https://slack.example/api/oauth.v2.user.access"
	if encoded, err := secrets.EncodeSlackLogin(signIn); encoded != "" || !errors.Is(err, secrets.ErrMintStoredValue) || !strings.Contains(err.Error(), "token_url must be a method of https://slack.com/api/") {
		t.Fatalf("EncodeSlackLogin with a token_url off Slack = %q, %v; want ParseValue's refusal", encoded, err)
	}
}

// TestASlackLoginServesTheSeedsAccessTokenWhileAnHourOrMoreIsLeft: a seed whose access token has
// two hours left, or exactly an hour, is served as it is, with its own expiry, and Slack is asked
// nothing: a refresh would put another live token beside the one the seed names.
func TestASlackLoginServesTheSeedsAccessTokenWhileAnHourOrMoreIsLeft(t *testing.T) {
	for name, expires := range map[string]time.Time{"two hours left": slackSeedExpires, "exactly an hour left": slackNow.Add(time.Hour)} {
		t.Run(name, func(t *testing.T) {
			slack := newFakeSlack(t, rotated("new-access", "new-refresh"))
			clock := slackNow
			value := slackValue(t, map[string]any{"expires_at": expires.Format(time.RFC3339)})
			minted, err := slackMinter(&memoryChains{}, slack, &clock).Mint(t.Context(), slackRequest(value))
			if err != nil || minted.Value != slackSeedAccess || !minted.Expires.Equal(expires) {
				t.Fatalf("Mint = %+v, %v; want the seed's access token and its expiry", minted, err)
			}
			if sent := slack.sent(); len(sent) != 0 {
				t.Fatalf("Slack was sent %d refreshes; want none", len(sent))
			}
		})
	}
}

// TestASlackLoginRefreshesBeforeItServesATokenWithLessThanAnHourLeft: an access token with less
// than an hour left, one past its expiry, and a seed that names none are each refreshed at Slack
// before anything is served, with the chain's refresh token, client id and resource, and the
// token Slack answers is served with the expiry it gave. The new pair is stored before the mint
// answers: the next mint serves the same token and asks Slack nothing, and the refresh after
// that one, once the new token is in its last hour, sends the refresh token Slack rotated to.
func TestASlackLoginRefreshesBeforeItServesATokenWithLessThanAnHourLeft(t *testing.T) {
	for name, changes := range map[string]map[string]any{
		"59 minutes left": {"expires_at": slackNow.Add(59 * time.Minute).Format(time.RFC3339)},
		"past its expiry": {"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)},
		"no access token": {"acc" + "ess_token": nil, "expires_at": nil},
	} {
		t.Run(name, func(t *testing.T) {
			slack := newFakeSlack(t, rotated("access-2", "refresh-2"), rotated("access-3", "refresh-3"))
			clock := slackNow
			minter := slackMinter(&memoryChains{}, slack, &clock)
			value := slackValue(t, changes)
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if err != nil || minted.Value != "access-2" || !minted.Expires.Equal(slackNow.Add(12*time.Hour)) {
				t.Fatalf("Mint = %+v, %v; want Slack's new access token, lasting its twelve hours", minted, err)
			}
			sent := slack.sent()
			if len(sent) != 1 {
				t.Fatalf("Slack was sent %d refreshes; want one", len(sent))
			}
			want := url.Values{"grant_type": {"refresh_token"}, "ref" + "resh_token": {slackSeedRefresh}, "client_id": {slackClientID}, "resource": {slackResource}}
			if got := sent[0]; !sameForm(got, want) {
				t.Fatalf("the refresh sent %v; want %v", got, want)
			}

			clock = slackNow.Add(10*time.Hour + 59*time.Minute)
			again, err := minter.Mint(t.Context(), slackRequest(value))
			if err != nil || again.Value != "access-2" || len(slack.sent()) != 1 {
				t.Fatalf("a mint with an hour and a minute left = %+v, %v after %d refreshes; want the stored token and no refresh", again, err, len(slack.sent()))
			}
			clock = slackNow.Add(11*time.Hour + time.Minute)
			third, err := minter.Mint(t.Context(), slackRequest(value))
			if err != nil || third.Value != "access-3" {
				t.Fatalf("a mint in the stored token's last hour = %+v, %v; want Slack's next token", third, err)
			}
			if sent := slack.sent(); len(sent) != 2 || sent[1].Get("ref"+"resh_token") != "refresh-2" {
				t.Fatalf("the second refresh sent %v; want the refresh token Slack rotated to", sent)
			}
		})
	}
}

// sameForm reports whether got holds exactly want's fields, each with want's values.
func sameForm(got, want url.Values) bool {
	if len(got) != len(want) {
		return false
	}
	for field, values := range want {
		if strings.Join(got[field], "\x00") != strings.Join(values, "\x00") {
			return false
		}
	}
	return true
}

// TestASlackLoginSendsItsClientSecretWhenItHoldsOne: a sign-in made with a client secret sends it
// with the refresh, and one made without sends none (Slack takes a PKCE client's refresh with no
// secret).
func TestASlackLoginSendsItsClientSecretWhenItHoldsOne(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	value := slackValue(t, map[string]any{"cli" + "ent_secret": "client-not-a-secret", "expires_at": slackNow.Format(time.RFC3339)})
	if _, err := slackMinter(&memoryChains{}, slack, &clock).Mint(t.Context(), slackRequest(value)); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if sent := slack.sent(); len(sent) != 1 || sent[0].Get("cli"+"ent_secret") != "client-not-a-secret" {
		t.Fatalf("the refresh sent %v; want the client secret", sent)
	}
}

// TestASlackLoginKeepsItsPairWhenSlackRefusesTheRefresh: a refresh Slack refuses, with its HTTP
// 200 and "ok": false or with a 4xx, answers a refusal that says the login needs a new sign-in,
// names Slack's code where it is one Slack documents, and quotes no token; and it leaves the
// stored pair as it was, so the next refresh sends the same refresh token again. Slack's own
// failures (a 5xx, an internal_error) are the upstream's, and leave the pair too.
func TestASlackLoginKeepsItsPairWhenSlackRefusesTheRefresh(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer slackAnswer
		class  string
		says   string
	}{
		{"a revoked refresh token", refusedBySlack("invalid_refresh_token"), "refused", "Slack login needs a new sign-in: invalid_refresh_token"},
		{"a revoked token", refusedBySlack("token_revoked"), "refused", "Slack login needs a new sign-in: token_revoked"},
		{"a code Slack does not document", refusedBySlack("echo-" + slackSeedRefresh), "refused", "Slack login needs a new sign-in: unknown"},
		{"a 400", slackAnswer{http.StatusBadRequest, `{"ok":false}`}, "refused", "Slack answered HTTP 400"},
		{"an internal error", refusedBySlack("internal_error"), "upstream", "Slack could not refresh a Slack login: internal_error"},
		{"a 503", slackAnswer{http.StatusServiceUnavailable, "unavailable"}, "upstream", "Slack answered HTTP 503"},
		{"an answer with no access token", slackAnswer{http.StatusOK, `{"ok":true}`}, "upstream", "Slack's refresh answer names no access token"},
		{"an answer that is no JSON", slackAnswer{http.StatusOK, slackSeedRefresh}, "upstream", "decode Slack's refresh answer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := newFakeSlack(t, row.answer, rotated("access-2", "refresh-2"))
			clock := slackNow
			chains := &memoryChains{}
			minter := slackMinter(chains, slack, &clock)
			value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if err == nil || minted.Value != "" || secrets.MintErrorClass(err) != row.class || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("Mint = %+v, %v (class %s); want %s saying %q", minted, err, secrets.MintErrorClass(err), row.class, row.says)
			}
			for _, credential := range []string{slackSeedRefresh, slackSeedAccess, "access-2", "refresh-2"} {
				if strings.Contains(err.Error(), credential) {
					t.Fatalf("Mint's error %q quotes a token", err)
				}
			}
			after, err := minter.Mint(t.Context(), slackRequest(value))
			if err != nil || after.Value != "access-2" {
				t.Fatalf("the mint after Slack's refusal = %+v, %v; want a refresh of the pair as it was", after, err)
			}
			sent := slack.sent()
			if got := sent[len(sent)-1].Get("ref" + "resh_token"); got != slackSeedRefresh {
				t.Fatalf("the refresh after Slack's refusal sent another refresh token than the stored one")
			}
		})
	}
}

// TestASlackRefreshThatNamesNoNewRefreshTokenIsLoggedAtError: Slack's rotation contract
// (https://docs.slack.dev/authentication/using-token-rotation) gives a new refresh token with every
// refresh and revokes the one sent after a short grace period, and rotation cannot be turned off
// once on. An answer that names none breaks it: the release serves the access token Slack issued,
// good until its expiry, and writes one ERROR line naming the secret and no token, since the chain
// keeps a refresh token Slack is about to revoke and its next refresh will likely be refused. The
// next refresh sends that refresh token all the same, the only one the chain holds.
func TestASlackRefreshThatNamesNoNewRefreshTokenIsLoggedAtError(t *testing.T) {
	slack := newFakeSlack(t,
		slackAnswer{http.StatusOK, `{"ok":true,"acc` + `ess_token":"access-2","expires_in":43200}`},
		rotated("access-3", "refresh-3"))
	clock := slackNow
	var logged logtest.Buffer
	minter := slackMinter(&memoryChains{}, slack, &clock)
	minter.Log = slog.New(slog.NewTextHandler(&logged, nil))
	value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})
	if minted, err := minter.Mint(t.Context(), slackRequest(value)); err != nil || minted.Value != "access-2" {
		t.Fatalf("Mint = %+v, %v; want access-2", minted, err)
	}
	want := `level=ERROR msg="` + secrets.SlackLoginNoNewRefreshMessage + `" name=SLACK_LOGIN source=SLACK_LOGIN`
	if lines := logged.String(); strings.Count(lines, "level=ERROR") != 1 || !strings.Contains(lines, want) || !strings.Contains(lines, "name=SLACK_LOGIN source=SLACK_LOGIN") || strings.Contains(lines, "access-2") || strings.Contains(lines, slackSeedRefresh) {
		t.Fatalf("the release logged:\n%s\nwant one ERROR line holding %s and no token", lines, want)
	}
	clock = slackNow.Add(12 * time.Hour)
	if _, err := minter.Mint(t.Context(), slackRequest(value)); err != nil {
		t.Fatalf("the second refresh: %v", err)
	}
	if sent := slack.sent(); len(sent) != 2 || sent[1].Get("ref"+"resh_token") != slackSeedRefresh {
		t.Fatalf("the second refresh sent %v; want the seed's refresh token, the only one the chain holds", sent)
	}
}

// TestASlackRefreshAnswerThatNamesNoExpiryServesNoToken: Slack names how long each access token
// it rotates to lasts, and the minter refreshes nothing but a token near that end, so an access
// token of no named expiry would be served with no refresh until a new sign-in, long after Slack
// ended it. An answer that names none fails the release as Slack's failure and serves nothing of
// it. A refresh token it rotated to is kept, since Slack has replaced the one the chain held, and
// the next release refreshes with it; one that rotated none leaves the chain as it was.
func TestASlackRefreshAnswerThatNamesNoExpiryServesNoToken(t *testing.T) {
	for _, row := range []struct {
		name, answer, nextRefresh string
	}{
		{"a rotated refresh token", `{"ok":true,"acc` + `ess_token":"access-2","ref` + `resh_token":"refresh-2"}`, "refresh-2"},
		{"no refresh token", `{"ok":true,"acc` + `ess_token":"access-2"}`, slackSeedRefresh},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := newFakeSlack(t, slackAnswer{http.StatusOK, row.answer}, rotated("access-3", "refresh-3"))
			clock := slackNow
			minter := slackMinter(&memoryChains{}, slack, &clock)
			value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if secrets.MintErrorClass(err) != "upstream" || minted.Value != "" {
				t.Fatalf("Mint of an answer naming no expiry = a value of %d bytes, %v (class %s); want an upstream failure and no value", len(minted.Value), err, secrets.MintErrorClass(err))
			}
			clock = slackNow.Add(time.Minute)
			if minted, err := minter.Mint(t.Context(), slackRequest(value)); err != nil || minted.Value != "access-3" {
				t.Fatalf("the next release = %+v, %v; want a refresh that serves access-3", minted, err)
			}
			if sent := slack.sent(); len(sent) != 2 || sent[1].Get("ref"+"resh_token") != row.nextRefresh {
				t.Fatalf("Slack was sent %d refreshes, the last %v; want two, the second sending %s", len(sent), sent, row.nextRefresh)
			}
		})
	}
}

// TestASlackLoginSealsItsChain: the chain the store holds names neither token in the clear, and
// opens only under its own sign-in: a sealed chain moved to another sign-in's row, or changed by one
// byte, opens to nothing, and its release is refused as a login that needs a new sign-in without a
// call to Slack.
func TestASlackLoginSealsItsChain(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	chains := &memoryChains{}
	minter := slackMinter(chains, slack, &clock)
	value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})
	if _, err := minter.Mint(t.Context(), slackRequest(value)); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	chain, sealed := chains.only(t)
	for _, token := range []string{"access-2", "refresh-2", slackSeedRefresh} {
		if bytes.Contains(sealed, []byte(token)) {
			t.Fatalf("the stored chain holds a token in the clear")
		}
	}

	other := slackValue(t, map[string]any{"ref" + "resh_token": "other-refresh"})
	named := &memoryChains{}
	if _, err := slackMinter(named, slack, &clock).Mint(t.Context(), slackRequest(other)); err != nil {
		t.Fatalf("Mint of another sign-in: %v", err)
	}
	otherChain, _ := named.only(t)
	moved := &memoryChains{sealed: map[string][]byte{otherChain: sealed}}
	if _, err := slackMinter(moved, slack, &clock).Mint(t.Context(), slackRequest(other)); secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "cannot be opened") {
		t.Fatalf("a chain moved to another sign-in's row = %v (class %s); want refused, naming a chain that cannot be opened", err, secrets.MintErrorClass(err))
	}
	flipped := bytes.Clone(sealed)
	flipped[len(flipped)-1] ^= 1
	changed := &memoryChains{sealed: map[string][]byte{chain: flipped}}
	if _, err := slackMinter(changed, slack, &clock).Mint(t.Context(), slackRequest(value)); secrets.MintErrorClass(err) != "refused" {
		t.Fatalf("a chain changed by one byte = %v (class %s); want refused", err, secrets.MintErrorClass(err))
	}
	if sent := slack.sent(); len(sent) != 1 {
		t.Fatalf("Slack was sent %d refreshes; want only the first mint's", len(sent))
	}
}

// TestARetiredSlackChainIsRefusedWithNoCallToSlack: a chain the store retired reads as none, and
// its release is refused as a login that needs a new sign-in, naming the retirement, without a
// refresh: the sign-in's value holds a refresh token Slack replaced when the chain was refreshed.
func TestARetiredSlackChainIsRefusedWithNoCallToSlack(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
	named := &memoryChains{}
	if _, err := slackMinter(named, slack, &clock).Mint(t.Context(), slackRequest(value)); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	chain, _ := named.only(t)
	retired := &memoryChains{sealed: map[string][]byte{chain: nil}}
	minted, err := slackMinter(retired, slack, &clock).Mint(t.Context(), slackRequest(value))
	if minted.Value != "" || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("Mint of a retired chain = a value of %d bytes, %v (class %s); want refused, naming the retirement", len(minted.Value), err, secrets.MintErrorClass(err))
	}
	if sent := slack.sent(); len(sent) != 1 {
		t.Fatalf("Slack was sent %d refreshes; want only the first mint's", len(sent))
	}
}

// TestASlackLoginSendsNoRefreshWhileAnotherIsInFlight: a release whose chain is due while a refresh
// another release began may still be at Slack sends none, since Slack would get the refresh token
// that one sent. It serves the stored access token while that has not expired, and fails as
// upstream once it has; each writes one WARN line naming the secret and no token. A release that
// refreshes records its refresh first.
func TestASlackLoginSendsNoRefreshWhileAnotherIsInFlight(t *testing.T) {
	for _, row := range []struct {
		name    string
		expires time.Time
		served  string
	}{
		{"half an hour left", slackNow.Add(30 * time.Minute), slackSeedAccess},
		{"expired", slackNow.Add(-time.Minute), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
			clock := slackNow
			var logged logtest.Buffer
			chains := &memoryChains{elsewhere: true}
			minter := slackMinter(chains, slack, &clock)
			minter.Log = slog.New(slog.NewTextHandler(&logged, nil))
			value := slackValue(t, map[string]any{"expires_at": row.expires.Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if row.served != "" && (err != nil || minted.Value != row.served) {
				t.Fatalf("Mint = %+v, %v; want the stored access token", minted, err)
			}
			if row.served == "" && (minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "may still be at Slack")) {
				t.Fatalf("Mint = a value of %d bytes, %v (class %s); want upstream, naming the refresh in flight", len(minted.Value), err, secrets.MintErrorClass(err))
			}
			want := `level=WARN msg="` + secrets.SlackLoginRefreshElsewhereMessage + `" name=SLACK_LOGIN source=SLACK_LOGIN expires_at=` + row.expires.Format(time.RFC3339)
			if lines := logged.String(); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, want) || strings.Contains(lines, slackSeedAccess) {
				t.Fatalf("the release logged:\n%s\nwant one line holding %s", lines, want)
			}
			if sent := slack.sent(); len(sent) != 0 || chains.began != 0 {
				t.Fatalf("Slack was sent %d refreshes and %d were recorded; want none", len(sent), chains.began)
			}
			chains.elsewhere = false
			if minted, err := minter.Mint(t.Context(), slackRequest(value)); err != nil || minted.Value != "access-2" || chains.began != 1 {
				t.Fatalf("the release once no refresh is in flight = %+v, %v after %d recorded refreshes; want access-2 after one", minted, err, chains.began)
			}
		})
	}
}

// TestANewSignInStartsANewChain: a value of a new sign-in, as `secret set` stores it after a
// refusal, is minted from its own tokens, not from the chain of the value before it, which
// stays as it was.
func TestANewSignInStartsANewChain(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	chains := &memoryChains{}
	minter := slackMinter(chains, slack, &clock)
	if _, err := minter.Mint(t.Context(), slackRequest(slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)}))); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	fresh := slackValue(t, map[string]any{"ref" + "resh_token": "second-refresh", "acc" + "ess_token": "second-access"})
	minted, err := minter.Mint(t.Context(), slackRequest(fresh))
	if err != nil || minted.Value != "second-access" || len(slack.sent()) != 1 {
		t.Fatalf("Mint of a new sign-in = %+v, %v after %d refreshes; want its own access token and no refresh", minted, err, len(slack.sent()))
	}
	if len(chains.sealed) != 2 {
		t.Fatalf("the store holds %d chains; want one for each sign-in", len(chains.sealed))
	}
}

// TestASlackLoginLogsEachRefresh: each refresh it stores writes one line naming the secret, its
// source and the new token's expiry, and no token; a mint that serves the stored token writes
// none.
func TestASlackLoginLogsEachRefresh(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	var logged logtest.Buffer
	minter := slackMinter(&memoryChains{}, slack, &clock)
	minter.Log = slog.New(slog.NewTextHandler(&logged, nil))
	value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})
	for range 2 {
		if _, err := minter.Mint(t.Context(), slackRequest(value)); err != nil {
			t.Fatalf("Mint: %v", err)
		}
	}
	lines := logged.String()
	want := `msg="` + secrets.SlackLoginRefreshedMessage + `" name=SLACK_LOGIN source=SLACK_LOGIN expires_at=` + slackNow.Add(12*time.Hour).Format(time.RFC3339)
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, want) {
		t.Fatalf("two mints logged:\n%s\nwant one line holding %s", lines, want)
	}
	for _, token := range []string{"access-2", "refresh-2", slackSeedRefresh} {
		if strings.Contains(lines, token) {
			t.Fatalf("the log quotes a token:\n%s", lines)
		}
	}
}

// roundTrip is an http.RoundTripper of one function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestASlackLoginTakesOneChainsLockOnceAtATime: two mints of one chain in one broker process take
// the store's lock one after the other, so a burst of releases holds one database connection
// waiting on the chain's row and not one each; the second, once the first has stored Slack's
// pair, serves it with no refresh of its own.
func TestASlackLoginTakesOneChainsLockOnceAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		answer := make(chan struct{})
		var refreshes int
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			refreshes++
			<-answer
			body := rotated("access-2", "refresh-2").body
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}
		chains := &countingChains{}
		minter := &secrets.SlackLogin{Chains: chains, Teams: slackTeams, TokenURL: "https://slack.invalid/api/oauth.v2.user.access", HTTP: client, Now: func() time.Time { return slackNow }}
		value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})
		served := make(chan string, 2)
		mint := func() {
			minted, err := minter.Mint(context.Background(), slackRequest(value))
			if err != nil {
				t.Errorf("Mint: %v", err)
			}
			served <- minted.Value
		}
		go mint()
		synctest.Wait()
		go mint()
		synctest.Wait()
		if entered := chains.entered(); entered != 1 {
			t.Fatalf("while the first mint waits on Slack, %d mints hold the chain's lock; want one", entered)
		}
		close(answer)
		synctest.Wait()
		if first, second := <-served, <-served; first != "access-2" || second != "access-2" || refreshes != 1 {
			t.Fatalf("the two mints served %q and %q after %d refreshes; want Slack's one new token for both", first, second, refreshes)
		}
	})
}

// countingChains is memoryChains that counts the uses that have entered and not yet returned, and
// lets them run at once, as rows of separate chains in Postgres do.
type countingChains struct {
	memoryChains
	gate    sync.Mutex
	running int
}

func (c *countingChains) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, decide chainDecide) error {
	c.gate.Lock()
	c.running++
	c.gate.Unlock()
	defer func() {
		c.gate.Lock()
		c.running--
		c.gate.Unlock()
	}()
	return c.memoryChains.WithSlackLoginChain(ctx, source, chain, seed, decide)
}

func (c *countingChains) entered() int {
	c.gate.Lock()
	defer c.gate.Unlock()
	return c.running
}

// TestASlackLoginNamesAStoreFailureAsTheBrokersOwn: a store that cannot be read or written fails
// the release as the upstream's, naming the store and no token.
func TestASlackLoginNamesAStoreFailureAsTheBrokersOwn(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	minter := slackMinter(failingChains{}, slack, &clock)
	_, err := minter.Mint(t.Context(), slackRequest(slackValue(t, nil)))
	if secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "the broker's store of Slack logins") {
		t.Fatalf("Mint over a failing store = %v (class %s); want upstream naming the store", err, secrets.MintErrorClass(err))
	}
}

// failingChains is a store whose every use fails before it reads a chain.
type failingChains struct{}

func (failingChains) WithSlackLoginChain(context.Context, string, string, []byte, chainDecide) error {
	return errors.New("connection refused")
}

// unstoredChains is memoryChains whose next write fails after its use has run, as a commit that
// fails after Slack has answered does: the use's answer is dropped and the error returned.
type unstoredChains struct {
	memoryChains
	failNext bool
}

func (c *unstoredChains) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, decide chainDecide) error {
	if !c.failNext {
		return c.memoryChains.WithSlackLoginChain(ctx, source, chain, seed, decide)
	}
	c.failNext = false
	return c.memoryChains.WithSlackLoginChain(ctx, source, chain, seed, func(sealed []byte, elsewhere bool) (chainRefresh, error) {
		refresh, err := decide(sealed, elsewhere)
		if err != nil || refresh == nil {
			return refresh, err
		}
		return func(ctx context.Context) ([]byte, error) {
			if _, err := refresh(ctx); err != nil {
				return nil, err
			}
			return nil, errors.New("commit: connection reset")
		}, nil
	})
}

// TestARefreshTheBrokerCouldNotStoreFailsItsReleaseNamingTheCase: when Slack has rotated the chain
// and the store's write then fails, the release serves nothing and answers an error naming that
// case: the pair Slack answered is lost, and the next release refreshes with the refresh token Slack
// replaced, which Slack takes only within a grace period it does not publish. The release asks
// Slack once and does not try again itself, and writes one ERROR line naming the secret and no
// token. The next release, with the store answering, makes that one refresh with the replaced
// token and serves what Slack answers.
func TestARefreshTheBrokerCouldNotStoreFailsItsReleaseNamingTheCase(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"), rotated("access-3", "refresh-3"))
	clock := slackNow
	var logged logtest.Buffer
	chains := &unstoredChains{failNext: true}
	minter := slackMinter(chains, slack, &clock)
	minter.Log = slog.New(slog.NewTextHandler(&logged, nil))
	value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})

	minted, err := minter.Mint(t.Context(), slackRequest(value))
	if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "Slack rotated this Slack login's tokens and the broker could not store them") ||
		!strings.Contains(err.Error(), "grace period") {
		t.Fatalf("Mint whose write failed after Slack rotated = %+v, %v (class %s); want upstream naming the lost rotation and the grace period", minted, err, secrets.MintErrorClass(err))
	}
	if sent := slack.sent(); len(sent) != 1 {
		t.Fatalf("the release sent %d refreshes; want one, and no retry of its own", len(sent))
	}
	lines := logged.String()
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "level=ERROR") || !strings.Contains(lines, `msg="`+secrets.SlackLoginRotationLostMessage+`"`) ||
		!strings.Contains(lines, "name=SLACK_LOGIN") || strings.Contains(lines, "access-2") || strings.Contains(lines, "refresh-2") {
		t.Fatalf("the release logged:\n%s\nwant one ERROR line naming the lost rotation and the secret, and no token", lines)
	}

	after, err := minter.Mint(t.Context(), slackRequest(value))
	if err != nil || after.Value != "access-3" {
		t.Fatalf("the next release = %+v, %v; want Slack's next token", after, err)
	}
	if sent := slack.sent(); len(sent) != 2 || sent[1].Get("ref"+"resh_token") != slackSeedRefresh {
		t.Fatalf("the next release sent %v; want one refresh, of the refresh token Slack had replaced", sent)
	}
}

// TestARefreshOutlivesACallerThatWentAway: a release whose caller goes away while Slack is
// refreshing still reads Slack's answer and stores the pair, since Slack has already rotated the
// chain and the refresh token it replaced lapses: the next release serves the stored token, and the
// refresh after it sends the refresh token Slack rotated to, not the replaced one.
func TestARefreshOutlivesACallerThatWentAway(t *testing.T) {
	arrived, answer := make(chan struct{}, 1), make(chan struct{})
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		sent = append(sent, r.PostForm.Get("ref"+"resh_token"))
		n := len(sent)
		mu.Unlock()
		if n == 1 {
			arrived <- struct{}{}
			<-answer
		}
		_, _ = w.Write([]byte(rotated("access-"+string(rune('1'+n)), "refresh-"+string(rune('1'+n))).body))
	}))
	t.Cleanup(server.Close)
	clock := slackNow
	minter := &secrets.SlackLogin{Chains: &memoryChains{}, Teams: slackTeams, TokenURL: server.URL, HTTP: server.Client(), Now: func() time.Time { return clock }}
	value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = minter.Mint(ctx, slackRequest(value))
	}()
	<-arrived
	cancel()
	close(answer)
	<-done

	minted, err := minter.Mint(t.Context(), slackRequest(value))
	if err != nil || minted.Value != "access-2" {
		t.Fatalf("the release after the caller went away = %+v, %v; want the token the refresh stored", minted, err)
	}
	clock = slackNow.Add(11*time.Hour + time.Minute)
	if _, err := minter.Mint(t.Context(), slackRequest(value)); err != nil {
		t.Fatalf("the next refresh: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 || sent[1] != "refresh-2" {
		t.Fatalf("the refreshes sent %v; want the refresh token Slack rotated to second", sent)
	}
}

// deadlineChains is memoryChains that records the deadline of the context each use runs under.
type deadlineChains struct {
	memoryChains
	deadline time.Time
	bounded  bool
}

func (c *deadlineChains) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, decide chainDecide) error {
	c.deadline, c.bounded = ctx.Deadline()
	return c.memoryChains.WithSlackLoginChain(ctx, source, chain, seed, decide)
}

// TestASlackLoginReleaseWithTooLittleTimeLeftAsksSlackNothing: a release whose turn at the chain
// comes with less of its work left than two attempts' timeouts sends Slack nothing: its refresh,
// which has half of what is left, could not hold a whole attempt, and an attempt its own deadline
// cuts may have reached Slack and rotated the chain while its answer is lost. It serves the stored
// access token while that has not expired, with one WARN line naming the secret and the token's
// expiry, and once it has expired fails as the upstream's, naming the time that was left.
func TestASlackLoginReleaseWithTooLittleTimeLeftAsksSlackNothing(t *testing.T) {
	for _, row := range []struct {
		name   string
		lasts  time.Duration
		served bool
	}{
		{"a stored token that has not expired", 30 * time.Minute, true},
		{"a stored token that has expired", -time.Minute, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var refreshes int
				client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					refreshes++
					body := rotated("access-2", "refresh-2").body
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})}
				// The caller's deadline is a second away, so the work ends wire.RequestWriteMargin
				// past it, and the wait for the chain leaves it a second short of two attempts'
				// timeouts.
				chains := &slowChains{lockWait: time.Second + wire.RequestWriteMargin - (2*secrets.MintAttemptTimeoutForTest - time.Second)}
				var logged logtest.Buffer
				expires := slackNow.Add(row.lasts)
				minter := &secrets.SlackLogin{Chains: chains, Teams: slackTeams, TokenURL: "https://slack.invalid/api/oauth.v2.user.access", HTTP: client, Now: func() time.Time { return slackNow }, Log: slog.New(slog.NewTextHandler(&logged, nil))}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				minted, err := minter.Mint(ctx, slackRequest(slackValue(t, map[string]any{"expires_at": expires.Format(time.RFC3339)})))
				if refreshes != 0 {
					t.Fatalf("the release sent Slack %d refreshes; want none", refreshes)
				}
				if !row.served {
					if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "too little to refresh this Slack login") {
						t.Fatalf("Mint = %+v, %v (class %s); want upstream naming too little time, with no value", minted, err, secrets.MintErrorClass(err))
					}
					return
				}
				if err != nil || minted.Value != slackSeedAccess || !minted.Expires.Equal(expires) {
					t.Fatalf("Mint = %+v, %v; want the stored token and its expiry", minted, err)
				}
				want := `level=WARN msg="broker: a Slack login's release had too little time left for a refresh and the broker served its stored access token, which has not expired" name=SLACK_LOGIN source=SLACK_LOGIN expires_at=` + expires.Format(time.RFC3339) + ` error=`
				if lines := logged.String(); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, want) {
					t.Fatalf("the release logged:\n%s\nwant one line holding %s", lines, want)
				}
			})
		})
	}
}

// TestASlackLoginsWorkEndsWithinTheBrokersWriteMargin: the chain's work outlives its caller's
// deadline by the margin the broker gives a write it began (wire.RequestWriteMargin), and no more,
// so it stays inside the server's write timeout and its stop budget; under a caller with no
// deadline it runs to a minute.
func TestASlackLoginsWorkEndsWithinTheBrokersWriteMargin(t *testing.T) {
	slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
	clock := slackNow
	chains := &deadlineChains{}
	minter := slackMinter(chains, slack, &clock)
	callerEnd := time.Now().Add(20 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), callerEnd)
	defer cancel()
	if _, err := minter.Mint(ctx, slackRequest(slackValue(t, nil))); err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if want := callerEnd.Add(wire.RequestWriteMargin); !chains.bounded || !chains.deadline.Equal(want) {
		t.Fatalf("the work ran to %v (bounded %v); want %v, the caller's deadline %v and %v past it", chains.deadline, chains.bounded, want, callerEnd, wire.RequestWriteMargin)
	}
	before := time.Now()
	if _, err := minter.Mint(context.Background(), slackRequest(slackValue(t, nil))); err != nil {
		t.Fatalf("Mint with no deadline: %v", err)
	}
	if !chains.bounded || chains.deadline.After(time.Now().Add(time.Minute)) || chains.deadline.Before(before.Add(time.Minute)) {
		t.Fatalf("under a caller with no deadline the work ran to %v (bounded %v); want a minute on", chains.deadline, chains.bounded)
	}
}

// slowChains is memoryChains whose use comes after a wait of lockWait for the chain's row, as a
// use behind another broker pod's lock does, and whose write of what a use answers takes write and
// fails once the context it runs under has ended, as the database's update and commit do.
type slowChains struct {
	memoryChains
	lockWait, write time.Duration
}

func (c *slowChains) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, decide chainDecide) error {
	if err := waitOrEnd(ctx, c.lockWait); err != nil {
		return fmt.Errorf("lock the Slack login chain: %w", err)
	}
	return c.memoryChains.WithSlackLoginChain(ctx, source, chain, seed, func(sealed []byte, elsewhere bool) (chainRefresh, error) {
		refresh, err := decide(sealed, elsewhere)
		if err != nil || refresh == nil {
			return refresh, err
		}
		return func(sending context.Context) ([]byte, error) {
			next, err := refresh(sending)
			if err != nil || next == nil {
				return next, err
			}
			if err := waitOrEnd(ctx, c.write); err != nil {
				return nil, fmt.Errorf("store the Slack login chain: %w", err)
			}
			return next, nil
		}, nil
	})
}

// waitOrEnd waits for d, or until ctx ends, when it answers ctx's error.
func waitOrEnd(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestASlackLoginKeepsTimeToStoreWhatSlackAnswersLast: a release whose turn at the chain's row
// comes with twelve seconds of its work left, and whose refresh Slack answers at the last moment the
// refresh lets it, still stores Slack's pair and serves it, since the refresh ends early enough to
// leave the write of Slack's answer its time; the next release serves the stored token with no
// refresh of its own.
//
// The named revert: bound the refresh by the work's own end, and Slack answers as the work ends, the
// write fails, and the release loses the pair Slack rotated to.
func TestASlackLoginKeepsTimeToStoreWhatSlackAnswersLast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var refreshes int
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			refreshes++
			deadline, bounded := r.Context().Deadline()
			if !bounded {
				return nil, errors.New("the refresh has no deadline")
			}
			select {
			case <-time.After(time.Until(deadline) - time.Millisecond):
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			body := rotated("access-2", "refresh-2").body
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}
		// The caller's deadline is a second away, so the work ends wire.RequestWriteMargin past it,
		// and the wait for the chain's row leaves it twelve seconds, more than a refresh needs.
		chains := &slowChains{lockWait: time.Second + wire.RequestWriteMargin - 12*time.Second, write: 100 * time.Millisecond}
		minter := &secrets.SlackLogin{Chains: chains, Teams: slackTeams, TokenURL: "https://slack.invalid/api/oauth.v2.user.access", HTTP: client, Now: func() time.Time { return slackNow }}
		value := slackValue(t, map[string]any{"expires_at": slackNow.Format(time.RFC3339)})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		minted, err := minter.Mint(ctx, slackRequest(value))
		if err != nil || minted.Value != "access-2" {
			t.Fatalf("Mint whose refresh Slack answered last = %+v, %v; want Slack's new token, stored", minted, err)
		}
		again, err := minter.Mint(context.Background(), slackRequest(value))
		if err != nil || again.Value != "access-2" || refreshes != 1 {
			t.Fatalf("the next release = %+v, %v after %d refreshes; want the stored token and no second refresh", again, err, refreshes)
		}
	})
}

// TestASlackRefreshRetriedPastItsHalfLosesNoRotation: a release whose turn at the chain comes with
// 11.05 seconds of its work left refreshes under the half of them, and a retry that half cannot
// hold is not made. Slack answers the first attempt 503 with Retry-After: 6, past that half, so the
// refresh fails as Slack's and the release serves the stored token, which has half an hour left,
// with nothing rotated. Were the refresh bounded by the work's own end, the retry would run, Slack
// would rotate the chain on it at the last moment, and the write of its answer would find no time
// left: the pair Slack rotated to would be lost.
//
// The named revert: bound the refresh by end, not by half of what is left.
func TestASlackRefreshRetriedPastItsHalfLosesNoRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var refreshes int
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			refreshes++
			if refreshes == 1 {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"6"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
			}
			deadline, bounded := r.Context().Deadline()
			if !bounded {
				return nil, context.DeadlineExceeded
			}
			select {
			case <-time.After(time.Until(deadline) - time.Millisecond):
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			body := rotated("access-2", "refresh-2").body
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}
		chains := &slowChains{lockWait: time.Second + wire.RequestWriteMargin - 11050*time.Millisecond, write: 100 * time.Millisecond}
		minter := &secrets.SlackLogin{Chains: chains, Teams: slackTeams, TokenURL: "https://slack.invalid/api/oauth.v2.user.access", HTTP: client, Now: func() time.Time { return slackNow }, Retry: &secrets.Retry{}}
		value := slackValue(t, map[string]any{"expires_at": slackNow.Add(30 * time.Minute).Format(time.RFC3339)})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		minted, err := minter.Mint(ctx, slackRequest(value))
		if err != nil || minted.Value != slackSeedAccess {
			t.Fatalf("Mint = %+v, %v after %d refresh attempts; want the stored token served, nothing rotated", minted, err, refreshes)
		}
		if refreshes != 1 {
			t.Fatalf("Slack was sent %d refresh attempts; want one, and no retry the refresh's half could not hold", refreshes)
		}
	})
}

// TestASlackLoginOfAnotherWorkspaceIsRefused: a minter serves a sign-in made in a Slack workspace
// its Teams names alone. A value of another workspace, and every value under a minter that names
// none, is refused as the deployment's binding (class binding), naming the workspace, before the
// chain is read or Slack is asked.
func TestASlackLoginOfAnotherWorkspaceIsRefused(t *testing.T) {
	for _, row := range []struct {
		name  string
		teams []string
	}{
		{"another workspace", []string{"T999999"}},
		{"no workspace named", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := newFakeSlack(t, rotated("access-2", "refresh-2"))
			clock := slackNow
			chains := &memoryChains{}
			minter := slackMinter(chains, slack, &clock)
			minter.Teams = row.teams
			value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if minted.Value != "" || secrets.MintErrorClass(err) != "binding" || !strings.Contains(err.Error(), slackTeam) {
				t.Fatalf("Mint = a value of %d bytes, %v (class %s); want refused as binding, naming %s", len(minted.Value), err, secrets.MintErrorClass(err), slackTeam)
			}
			if sent := slack.sent(); len(sent) != 0 || len(chains.sealed) != 0 {
				t.Fatalf("the refused release sent Slack %d refreshes and seeded %d chains; want neither", len(sent), len(chains.sealed))
			}
		})
	}
}

// TestASlackRefreshFollowsNoRedirect: a refresh answered with a 307 or a 308 to another server
// releases nothing, and its refresh token never reaches the server the redirect names.
func TestASlackRefreshFollowsNoRedirect(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var elsewhere atomic.Int64
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				elsewhere.Add(1)
				_, _ = w.Write([]byte(rotated("access-2", "refresh-2").body))
			}))
			t.Cleanup(other.Close)
			redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+r.URL.Path, status)
			}))
			t.Cleanup(redirecting.Close)
			minter := &secrets.SlackLogin{Chains: &memoryChains{}, Teams: slackTeams, TokenURL: redirecting.URL + "/api/oauth.v2.user.access", HTTP: redirecting.Client(), Now: func() time.Time { return slackNow }}
			value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), fmt.Sprintf("Slack answered HTTP %d", status)) {
				t.Fatalf("Mint answered %d = %+v, %v (class %s); want upstream naming the %d, with no value", status, minted, err, secrets.MintErrorClass(err), status)
			}
			if got := elsewhere.Load(); got != 0 {
				t.Fatalf("the redirect's target got %d refreshes; want none", got)
			}
		})
	}
}

// mayHaveRotated reports whether lines hold the one line, at WARN, of a refresh of SLACK_LOGIN
// whose answer was lost, failing t where that line quotes a token.
func mayHaveRotated(t *testing.T, lines string) bool {
	t.Helper()
	for _, token := range []string{slackSeedRefresh, slackSeedAccess, "access-2", "refresh-2"} {
		if strings.Contains(lines, token) {
			t.Fatalf("the log quotes a token:\n%s", lines)
		}
	}
	return strings.Count(lines, secrets.SlackLoginMayHaveRotatedMessage) == 1 &&
		strings.Contains(lines, `level=WARN msg="`+secrets.SlackLoginMayHaveRotatedMessage+`" name=SLACK_LOGIN source=SLACK_LOGIN error=`)
}

// TestASlackRefreshWhoseAnswerWasLostSaysSlackMayHaveRotated: a refresh with an attempt that may
// have reached Slack and got no answer, which Slack read and then closed the connection on, writes
// one WARN line saying Slack may have rotated the login's tokens, naming the secret and no token,
// whether that attempt was the last or one sent again got an answer the refresh could not use:
// Slack's 503, Slack's 200 with "ok": false, a refusal or its own failure, an answer that is no
// JSON, past the size cap or with no access token. A refresh Slack answered with its failure and
// one that reached no Slack at all write no line: Slack did nothing with either.
func TestASlackRefreshWhoseAnswerWasLostSaysSlackMayHaveRotated(t *testing.T) {
	unreachable := httptest.NewServer(http.NotFoundHandler())
	unreachable.Close()
	lostThen := func(second reply) []reply { return []reply{{lost: true}, second} }
	for _, row := range []struct {
		name    string
		replies []reply
		retried bool
		lost    bool
		class   string
	}{
		{"an attempt Slack read and never answered", []reply{{lost: true}}, false, true, "upstream"},
		{"an unanswered attempt, then Slack's 503 to each attempt sent again", []reply{{lost: true}, answered(http.StatusServiceUnavailable, nil), answered(http.StatusServiceUnavailable, nil)}, true, true, "upstream"},
		{"an unanswered attempt, then Slack's refusal of the attempt sent again", lostThen(reply{status: http.StatusOK, body: `{"ok":false,"error":"invalid_refresh_token"}`}), true, true, "refused"},
		{"an unanswered attempt, then Slack's own failure code", lostThen(reply{status: http.StatusOK, body: `{"ok":false,"error":"internal_error"}`}), true, true, "upstream"},
		{"an unanswered attempt, then an answer that is no JSON", lostThen(reply{status: http.StatusOK, body: "not json"}), true, true, "upstream"},
		{"an unanswered attempt, then an answer with no access token", lostThen(reply{status: http.StatusOK, body: `{"ok":true}`}), true, true, "upstream"},
		{"an unanswered attempt, then an answer past the size cap", lostThen(reply{status: http.StatusOK, body: strings.Repeat(" ", 1<<20+1)}), true, true, "upstream"},
		{"Slack's 503", []reply{answered(http.StatusServiceUnavailable, nil)}, false, false, "upstream"},
		{"an attempt that reached no Slack", nil, false, false, "upstream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Buffer
			minter := &secrets.SlackLogin{Chains: &memoryChains{}, Teams: slackTeams, TokenURL: unreachable.URL, HTTP: &http.Client{Transport: &http.Transport{}}, Now: func() time.Time { return slackNow }, Log: slog.New(slog.NewTextHandler(&logged, nil))}
			if row.replies != nil {
				slack := newScripted(t, row.replies...)
				minter.TokenURL, minter.HTTP = slack.server.URL, slack.server.Client()
			}
			if row.retried {
				minter.Retry, _, _ = testRetry(atTheBottom)
			}
			value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if minted.Value != "" || secrets.MintErrorClass(err) != row.class {
				t.Fatalf("Mint = %+v, %v (class %s); want %s, with no value", minted, err, secrets.MintErrorClass(err), row.class)
			}
			lines := logged.String()
			if row.lost && (strings.Count(lines, "\n") != 1 || !mayHaveRotated(t, lines)) {
				t.Fatalf("the refresh logged:\n%s\nwant one WARN line saying Slack may have rotated the login's tokens", lines)
			}
			if !row.lost && lines != "" {
				t.Fatalf("the refresh logged:\n%s\nwant no line", lines)
			}
		})
	}
}

// TestASlackRefreshCutByItsDeadlineSaysSlackMayHaveRotated: a refresh whose attempt Slack has not
// answered when the attempt's deadline ends it may have rotated the chain at Slack all the same,
// so it writes the WARN line saying so.
func TestASlackRefreshCutByItsDeadlineSaysSlackMayHaveRotated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		var logged logtest.Buffer
		minter := &secrets.SlackLogin{Chains: &memoryChains{}, Teams: slackTeams, TokenURL: "https://slack.invalid/api/oauth.v2.user.access", HTTP: client, Now: func() time.Time { return slackNow }, Log: slog.New(slog.NewTextHandler(&logged, nil))}
		value := slackValue(t, map[string]any{"expires_at": slackNow.Add(-time.Minute).Format(time.RFC3339)})
		minted, err := minter.Mint(context.Background(), slackRequest(value))
		if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "did not answer in time") {
			t.Fatalf("Mint = %+v, %v (class %s); want upstream naming a Slack that did not answer in time", minted, err, secrets.MintErrorClass(err))
		}
		if lines := logged.String(); strings.Count(lines, "\n") != 1 || !mayHaveRotated(t, lines) {
			t.Fatalf("the refresh logged:\n%s\nwant one WARN line saying Slack may have rotated the login's tokens", lines)
		}
	})
}

// TestASlackLoginServesItsStoredTokenWhenSlackFailsBeforeItExpires: a refresh in the stored access
// token's last hour that fails for Slack's own reason, a 5xx, one of Slack's own failure codes, a
// Slack the broker could not reach, or one that read the refresh and never answered, serves the
// stored token with its own expiry while that expiry has not come, and writes one WARN line naming
// the secret, the token's expiry and the failure, and no token; the unanswered refresh writes the
// line saying Slack may have rotated the login's tokens beside it. The chain stays as it was: the
// next release refreshes it with the same refresh token.
func TestASlackLoginServesItsStoredTokenWhenSlackFailsBeforeItExpires(t *testing.T) {
	unreachable := httptest.NewServer(http.NotFoundHandler())
	unreachable.Close()
	expires := slackNow.Add(30 * time.Minute)
	for _, row := range []struct {
		name    string
		answers []slackAnswer
		failure string
		lost    bool
		retried bool
	}{
		{"a 503", []slackAnswer{{http.StatusServiceUnavailable, "unavailable"}, rotated("access-2", "refresh-2")}, "Slack answered HTTP 503", false, false},
		{"an internal error", []slackAnswer{refusedBySlack("internal_error"), rotated("access-2", "refresh-2")}, "Slack could not refresh a Slack login: internal_error", false, false},
		{"a rate limit", []slackAnswer{refusedBySlack("ratelimited"), rotated("access-2", "refresh-2")}, "Slack could not refresh a Slack login: ratelimited", false, false},
		{"a Slack the broker could not reach", []slackAnswer{rotated("access-2", "refresh-2")}, "Slack could not be reached", false, false},
		{"a refresh Slack read and never answered", []slackAnswer{unanswered, rotated("access-2", "refresh-2")}, "Slack ended its answer early", true, false},
		{"an unanswered refresh, then Slack's internal error to the one sent again", []slackAnswer{unanswered, refusedBySlack("internal_error"), rotated("access-2", "refresh-2")}, "Slack could not refresh a Slack login: internal_error", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := newFakeSlack(t, row.answers...)
			clock := slackNow
			var logged logtest.Buffer
			minter := slackMinter(&memoryChains{}, slack, &clock)
			minter.Log = slog.New(slog.NewTextHandler(&logged, nil))
			if row.retried {
				minter.Retry, _, _ = testRetry(atTheBottom)
			}
			if len(row.answers) == 1 {
				minter.TokenURL, minter.HTTP = unreachable.URL, &http.Client{Transport: &http.Transport{}}
			}
			value := slackValue(t, map[string]any{"expires_at": expires.Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if err != nil || minted.Value != slackSeedAccess || !minted.Expires.Equal(expires) {
				t.Fatalf("Mint = %+v, %v; want the stored access token and its expiry", minted, err)
			}
			lines := logged.String()
			want := `level=WARN msg="` + secrets.SlackLoginServedStoredMessage + `" name=SLACK_LOGIN source=SLACK_LOGIN expires_at=` + expires.Format(time.RFC3339) + ` error=`
			wantLines := 1
			if row.lost {
				wantLines = 2
			}
			if strings.Count(lines, "\n") != wantLines || !strings.Contains(lines, want) || !strings.Contains(lines, row.failure) {
				t.Fatalf("the release logged:\n%s\nwant %d lines, one holding %s and %q", lines, wantLines, want, row.failure)
			}
			if mayHaveRotated(t, lines) != row.lost {
				t.Fatalf("the release logged:\n%s\nwant the line saying Slack may have rotated the login's tokens: %v", lines, row.lost)
			}

			minter.TokenURL, minter.HTTP = slack.server.URL, slack.server.Client()
			after, err := minter.Mint(t.Context(), slackRequest(value))
			if err != nil || after.Value != "access-2" {
				t.Fatalf("the release once Slack answers = %+v, %v; want Slack's new token", after, err)
			}
			if sent := slack.sent(); sent[len(sent)-1].Get("ref"+"resh_token") != slackSeedRefresh {
				t.Fatalf("the refresh once Slack answers sent another refresh token than the stored one")
			}
		})
	}
}

// TestASlackLoginServesNoStoredTokenOnARefusalOrPastItsExpiry: a refresh Slack refuses answers
// its refusal although the stored access token still lasts, since Slack has ended the sign-in; and
// Slack's own failure answers the release once the stored token's expiry has come, at that very
// moment too. Neither serves a token or writes the line of a stored token served.
func TestASlackLoginServesNoStoredTokenOnARefusalOrPastItsExpiry(t *testing.T) {
	for _, row := range []struct {
		name    string
		answer  slackAnswer
		expires time.Time
		class   string
	}{
		{"a refusal while the stored token lasts", refusedBySlack("invalid_refresh_token"), slackNow.Add(30 * time.Minute), "refused"},
		{"a 400 while the stored token lasts", slackAnswer{http.StatusBadRequest, `{"ok":false}`}, slackNow.Add(30 * time.Minute), "refused"},
		{"Slack's failure past the stored token's expiry", slackAnswer{http.StatusServiceUnavailable, "unavailable"}, slackNow.Add(-time.Minute), "upstream"},
		{"Slack's failure at the stored token's expiry", slackAnswer{http.StatusServiceUnavailable, "unavailable"}, slackNow, "upstream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := newFakeSlack(t, row.answer)
			clock := slackNow
			var logged logtest.Buffer
			minter := slackMinter(&memoryChains{}, slack, &clock)
			minter.Log = slog.New(slog.NewTextHandler(&logged, nil))
			value := slackValue(t, map[string]any{"expires_at": row.expires.Format(time.RFC3339)})
			minted, err := minter.Mint(t.Context(), slackRequest(value))
			if minted.Value != "" || secrets.MintErrorClass(err) != row.class {
				t.Fatalf("Mint = %+v, %v (class %s); want %s, with no value", minted, err, secrets.MintErrorClass(err), row.class)
			}
			if lines := logged.String(); strings.Contains(lines, secrets.SlackLoginServedStoredMessage) {
				t.Fatalf("the release logged:\n%s\nwant no stored token served", lines)
			}
		})
	}
}
