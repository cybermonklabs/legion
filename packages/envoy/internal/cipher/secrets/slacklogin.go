package secrets

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/redirects"
)

// SlackLoginRefreshMargin is how much of an access token's life is left when a release of its
// slack-login secret refreshes it rather than serving it: under an hour. Slack's access tokens last
// 12 hours, and the token a refresh replaces lives on to its own expiry, so a refresh made by time
// alone leaves two tokens live: the new one, and the one it replaces, which has under an hour
// left. Slack revokes the oldest token of a sign-in that holds more than two
// (https://docs.slack.dev/authentication/using-token-rotation), so the minter refreshes for no
// other reason, a 401 a client met included.
const SlackLoginRefreshMargin = time.Hour

// SlackLoginRefreshedMessage is logged, at INFO, for each refresh a release stores, followed by
// name=, source= and expires_at=, the new access token's expiry; never a token.
const SlackLoginRefreshedMessage = "broker: a Slack login was refreshed"

// SlackLoginRotationLostMessage is logged, at ERROR, by a release whose refresh Slack answered and
// whose write of the new pair then failed, followed by name=, source= and error=, the store's
// failure; never a token. Slack has replaced the refresh token the store still holds, so the next
// release refreshes with it once more, and Slack takes it only within a grace period it does not
// publish; past that, the login needs a new sign-in.
const SlackLoginRotationLostMessage = "broker: Slack rotated a Slack login's tokens and the broker could not store them"

// SlackLoginMayHaveRotatedMessage is logged, at WARN, by a release whose refresh failed after an
// attempt that may have reached Slack and got no answer the broker could read: one that was sent
// and failed in transport, or that its deadline cut (mintRetry.lost), whatever ended the refresh
// after it, an answer to an attempt sent again that the refresh cannot use included. It is followed
// by name=, source= and error=, the refresh's failure; never a token. Slack may have rotated the
// chain, and the next refresh sends the refresh token the store still holds, which Slack then
// takes only within the grace period SlackLoginRotationLostMessage names.
const SlackLoginMayHaveRotatedMessage = "broker: a Slack login's refresh may have reached Slack and its answer was lost, so Slack may have rotated its tokens"

// SlackLoginServedStoredMessage is logged, at WARN, by a release whose refresh failed for Slack's
// own reason (ErrMintUpstream: a 5xx, one of Slack's failure codes, a Slack the broker could not
// reach or that did not answer) while the stored access token had not expired, which the release
// serves in place of a new one. It is followed by name=, source=, expires_at=, the stored token's
// expiry, and error=, the refresh's failure; never a token.
const SlackLoginServedStoredMessage = "broker: a Slack login's refresh failed and the broker served its stored access token, which has not expired"

// SlackLoginChains is where the broker keeps each slack-login secret's refresh chain: its own
// Postgres (store.Store.WithSlackLoginChain). A chain is named by the stored secret it belongs to
// (source) and by the sign-in it grew from (chain), and is held sealed: the store never reads it.
type SlackLoginChains interface {
	// WithSlackLoginChain runs use on the sealed chain of source and chain under a lock that no
	// other use of that chain, in any broker process, holds at the same time, having first stored
	// seed as that chain where none is stored. A chain use answers is stored in place of the one
	// it read before WithSlackLoginChain returns; nil leaves the chain as it was. A use that fails
	// stores nothing, and its error is returned.
	WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, use func(sealed []byte) (next []byte, err error)) error
}

// SlackLogin serves a slack-login secret's Slack access token, from the refresh chain the broker
// keeps for the sign-in its stored value holds (SlackLoginValue). The stored value is the chain's
// seed: Slack rotates the refresh token at each refresh and the token Slack replaced works no
// more, so the chain lives in Chains, where one refresh at a time replaces it, and never in the
// secret store, which only the secret's owner writes. Chains names the chain by the stored secret
// and a digest of the sign-in's refresh token, so a new sign-in stored over the old one starts a
// chain of its own, and keeps it sealed with AES-256-GCM under a key drawn from that refresh
// token (HKDF-SHA256): the secret store's key protects the chain too, and the broker's database
// alone opens nothing.
//
// A release reads the chain under its lock and serves its access token while SlackLoginRefreshMargin
// or more of the token's life is left. Otherwise it refreshes the chain at Slack, still under the
// lock, stores what Slack answered, and serves it only once that is stored, so two releases at once,
// in one broker process or in two, make one refresh, and the second serves the token the first
// stored. The refresh has half of what is left of the release's work when it starts, and the write
// of Slack's answer the other half, since a write cut short there loses the pair Slack rotated to.
// A refresh Slack refuses stores nothing and answers ErrMintRefused, a login that needs a new
// sign-in: Slack has ended the sign-in, its access token with it. Slack's own failure
// (ErrMintUpstream) stores nothing either, and the release serves the stored access token in place
// of a new one while that token's expiry has not come, since it works until then
// (SlackLoginServedStoredMessage), and answers the failure once it has. An attempt that got no
// answer is sent again with the same refresh token, which Slack still takes for a short while after
// it has rotated it (mintCall's resendLost), and a refresh that failed after such an attempt says
// that Slack may have rotated the chain (SlackLoginMayHaveRotatedMessage). A write that fails after
// Slack answered loses the pair Slack rotated to: the release serves nothing and answers
// ErrMintUpstream naming that case (SlackLoginRotationLostMessage), and the next release refreshes
// once more with the replaced refresh token, which only that grace period, whose length Slack does
// not publish, lets through.
//
// TokenURL, when set, is where every chain is refreshed in place of the stored token_url, as the
// local stack points the minter at a stand-in Slack; HTTP is the client it refreshes through (the
// minters' own when nil), which follows no redirect, since the refresh carries the refresh token
// and any client secret; Now is its clock, Retry the policy its refresh is retried under, and Log
// the logger of its refresh lines (slog's default when nil). It is used by pointer: it keeps the
// gate of each chain it has served.
type SlackLogin struct {
	Chains   SlackLoginChains
	TokenURL string
	HTTP     *http.Client
	Now      func() time.Time
	Retry    *Retry
	Log      *slog.Logger

	// gates holds, for each chain this process has served, a channel of one slot that its releases
	// take in turn before they ask Chains: a burst of releases of one chain then holds one database
	// connection waiting on the chain's row lock, not one each, which would starve the broker's
	// pool for the length of a refresh.
	gates sync.Map
}

// slackChain is one state of a refresh chain: the access token served, the refresh token the next
// refresh sends, and when the access token stops working, zero where Slack did not say.
type slackChain struct {
	Access  string    `json:"access_token,omitempty"`
	Refresh string    `json:"refresh_token"`
	Expires time.Time `json:"expires_at"`
}

// due reports whether a release at now refreshes the chain rather than serving it: it holds no
// access token, or one with less than SlackLoginRefreshMargin left. A token whose expiry Slack did
// not name is served until a new sign-in replaces it.
func (c slackChain) due(now time.Time) bool {
	return c.Access == "" || !c.Expires.IsZero() && c.Expires.Sub(now) < SlackLoginRefreshMargin
}

// slackRefreshAnswer is the fields of Slack's answer to a refresh that the minter reads.
type slackRefreshAnswer struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// The codes of Slack's "ok": false that a refusal names, each of them Slack's own documented word
// (https://docs.slack.dev/reference/methods/oauth.v2.access): any other is named "unknown", since
// the code is Slack's text and an answer that echoed the request there must not reach the log. The
// first set refuses the chain; the second is Slack failing, and leaves the chain to the next release.
var (
	slackRefusalCodes = map[string]bool{
		"invalid_refresh_token": true, "token_revoked": true, "token_expired": true, "invalid_client_id": true,
		"bad_client_secret": true, "invalid_grant_type": true, "account_inactive": true, "invalid_auth": true, "invalid_arguments": true,
	}
	slackUpstreamCodes = map[string]bool{"internal_error": true, "fatal_error": true, "service_unavailable": true, "request_timeout": true, "ratelimited": true}
)

// slackCode is code as a refusal names it: itself where Slack documents it, "unknown" otherwise.
func slackCode(code string) string {
	if slackRefusalCodes[code] || slackUpstreamCodes[code] {
		return code
	}
	return "unknown"
}

// Mint serves the slack-login secret's access token and when it stops working, refreshing its
// chain first where it is due. It never puts the stored value, a token or a sealed chain in an
// error or a log line, and every error wraps one of ErrMintStoredValue, ErrMintRefused or
// ErrMintUpstream.
func (m *SlackLogin) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	parsed, err := ParseValue(typeSlackLogin, req.Value)
	if err != nil {
		return Minted{}, err
	}
	signIn := parsed.SlackLogin
	keys := slackKeysOf(signIn.RefreshToken)
	seed, err := keys.seal(req.Source, slackChain{Access: signIn.AccessToken, Refresh: signIn.RefreshToken, Expires: signIn.Expires})
	if err != nil {
		return Minted{}, err
	}
	release, err := m.gate(ctx, req.Source+"\x00"+keys.chain)
	if err != nil {
		return Minted{}, fmt.Errorf("%w: wait for another release of this Slack login: %w", ErrMintUpstream, err)
	}
	defer release()
	// From the lock on, the work does not end with the caller's leaving, and outlives its deadline
	// by the margin the broker gives a write it began (wire.RequestWriteMargin), within which the
	// server's write timeout and stop budget hold: a caller that went away, or a deadline that fell,
	// once Slack had rotated the chain would drop Slack's answer or the write of it, and lose the
	// pair, whose replaced refresh token then works only within Slack's grace period.
	end := time.Now().Add(slackWorkBound)
	if deadline, ok := ctx.Deadline(); ok && deadline.Add(wire.RequestWriteMargin).Before(end) {
		end = deadline.Add(wire.RequestWriteMargin)
	}
	work, stop := context.WithDeadline(context.WithoutCancel(ctx), end)
	defer stop()
	var served slackChain
	refreshed := false
	var failure error
	err = m.Chains.WithSlackLoginChain(work, req.Source, keys.chain, seed, func(sealed []byte) ([]byte, error) {
		current, err := keys.open(req.Source, sealed)
		if err != nil {
			return nil, err
		}
		if !current.due(m.now()) {
			served = current
			return nil, nil
		}
		// Slack can answer at the last moment the refresh is given, so the refresh ends halfway to
		// the work's end and leaves the write of that answer the other half.
		refreshing, stopRefreshing := context.WithDeadline(work, time.Now().Add(time.Until(end)/2))
		defer stopRefreshing()
		next, lost, err := m.refresh(refreshing, req.Type, signIn, current)
		if err != nil {
			if lost {
				m.logger().Warn(SlackLoginMayHaveRotatedMessage, "name", req.Name, "source", req.Source, "error", err)
			}
			if MintErrorClass(err) != "upstream" || current.Access == "" || !m.now().Before(current.Expires) {
				return nil, err
			}
			served, failure = current, err
			return nil, nil
		}
		stored, err := keys.seal(req.Source, next)
		if err != nil {
			return nil, err
		}
		served, refreshed = next, true
		return stored, nil
	})
	if err != nil && MintErrorClass(err) == "unknown" {
		if refreshed {
			m.logger().Error(SlackLoginRotationLostMessage, "name", req.Name, "source", req.Source, "error", err)
			return Minted{}, fmt.Errorf("%w: Slack rotated this Slack login's tokens and the broker could not store them (%w); the next release refreshes once more with the refresh token Slack replaced, which Slack takes only within a grace period it does not publish, and past it the login needs a new sign-in", ErrMintUpstream, err)
		}
		return Minted{}, fmt.Errorf("%w: the broker's store of Slack logins: %w", ErrMintUpstream, err)
	}
	if err != nil {
		return Minted{}, err
	}
	if refreshed {
		m.logger().Info(SlackLoginRefreshedMessage, "name", req.Name, "source", req.Source, "expires_at", served.Expires.UTC().Format(time.RFC3339))
	}
	if failure != nil {
		m.logger().Warn(SlackLoginServedStoredMessage, "name", req.Name, "source", req.Source, "expires_at", served.Expires.UTC().Format(time.RFC3339), "error", failure)
	}
	return Minted{Value: served.Access, Expires: served.Expires}, nil
}

// gate takes the slot of the chain key names, waiting while another release of it holds the slot
// or until ctx ends, and answers the function that gives the slot back.
func (m *SlackLogin) gate(ctx context.Context, key string) (func(), error) {
	held, ok := m.gates.Load(key)
	if !ok {
		held, _ = m.gates.LoadOrStore(key, make(chan struct{}, 1))
	}
	slot := held.(chan struct{})
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// refresh asks Slack for the next state of the chain current, of the sign-in signIn, counting its
// attempts under secretType. lost reports whether an attempt may have reached Slack and got no
// answer the refresh could read (mintRetry.lost): Slack may have rotated the chain on that attempt
// whatever the refresh's end, an answer to an attempt sent again that the refresh cannot use
// included.
func (m *SlackLogin) refresh(ctx context.Context, secretType string, signIn SlackLoginValue, current slackChain) (next slackChain, lost bool, err error) {
	const what = "refresh Slack login"
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {current.Refresh}, "client_id": {signIn.ClientID}}
	if signIn.ClientSecret != "" {
		form.Set("client_secret", signIn.ClientSecret)
	}
	if signIn.Resource != "" {
		form.Set("resource", signIn.Resource)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(m.TokenURL, signIn.TokenURL), strings.NewReader(form.Encode()))
	if err != nil {
		return slackChain{}, false, fmt.Errorf("%w: create Slack refresh request: %w", ErrMintUpstream, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	// Read before the call, so the expiry below is measured from no later than the moment the
	// answer describes.
	asked := m.now()
	share := m.Retry.start(secretType)
	payload, err := mintCall(share, redirects.Refused(cmp.Or(m.HTTP, ownClient)), request, what, "Slack", http.StatusOK, mintResponseLimit, true, nil)
	if err == nil {
		next, err = readSlackRefresh(payload, current, asked)
	}
	return next, share.lost, err
}

// readSlackRefresh is the next state of the chain current that Slack's answer payload to a refresh
// asked at asked names.
func readSlackRefresh(payload []byte, current slackChain, asked time.Time) (slackChain, error) {
	var answer slackRefreshAnswer
	// encoding/json's syntax errors quote the offending byte, so this decode does not wrap its
	// error: Slack's answer holds the new tokens.
	if json.Unmarshal(payload, &answer) != nil {
		return slackChain{}, fmt.Errorf("%w: decode Slack's refresh answer: not a JSON object of its fields", ErrMintUpstream)
	}
	if !answer.OK {
		if slackUpstreamCodes[answer.Error] {
			return slackChain{}, fmt.Errorf("%w: Slack could not refresh a Slack login: %s", ErrMintUpstream, answer.Error)
		}
		return slackChain{}, fmt.Errorf("%w: Slack login needs a new sign-in: %s", ErrMintRefused, slackCode(answer.Error))
	}
	if answer.AccessToken == "" {
		return slackChain{}, fmt.Errorf("%w: Slack returned no access token", ErrMintUpstream)
	}
	next := slackChain{Access: answer.AccessToken, Refresh: cmp.Or(answer.RefreshToken, current.Refresh)}
	if answer.ExpiresIn > 0 {
		next.Expires = asked.Add(time.Duration(answer.ExpiresIn) * time.Second)
	}
	return next, nil
}

// slackWorkBound bounds a chain's work under a caller with no deadline, or one whose deadline and
// wire.RequestWriteMargin end later than this: the wait for a database connection and for another
// broker pod's row lock, the read, the refresh and the write. The refresh's own attempts are
// bounded (mintAttemptTimeout, mintWaitBudget).
const slackWorkBound = time.Minute

func (m *SlackLogin) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *SlackLogin) logger() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

// slackKeys is what a sign-in's refresh token gives its chain: the AES-256 key the chain is sealed
// under, and the chain's name, each drawn from the token by HKDF-SHA256 under its own label, so
// neither tells anything of the token or of the other.
type slackKeys struct {
	key   []byte
	chain string
}

func slackKeysOf(refreshToken string) slackKeys {
	// hkdf.Key fails only for a length past 255 hashes, which neither of these is.
	key, _ := hkdf.Key(sha256.New, []byte(refreshToken), nil, "agent-secrets slack-login chain key", 32)
	name, _ := hkdf.Key(sha256.New, []byte(refreshToken), nil, "agent-secrets slack-login chain name", 16)
	return slackKeys{key: key, chain: hex.EncodeToString(name)}
}

// aead is the chain's cipher: AES-256-GCM, each seal under a nonce of its own drawn at random and
// kept at the front of what it seals.
func (k slackKeys) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return nil, fmt.Errorf("%w: the Slack login chain's cipher: %w", ErrMintUpstream, err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("%w: the Slack login chain's cipher: %w", ErrMintUpstream, err)
	}
	return aead, nil
}

// bound is what a sealed chain is bound to besides its key: the stored secret and the chain's
// name, so a chain copied into another row opens to nothing.
func (k slackKeys) bound(source string) []byte {
	return []byte("slack-login\x00" + source + "\x00" + k.chain)
}

func (k slackKeys) seal(source string, chain slackChain) ([]byte, error) {
	aead, err := k.aead()
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(chain)
	if err != nil {
		return nil, fmt.Errorf("%w: encode the Slack login chain", ErrMintUpstream)
	}
	return aead.Seal(nil, nil, plain, k.bound(source)), nil
}

// open is the chain sealed holds, or ErrMintRefused for one that does not open under this sign-in's
// key and this source: a new sign-in, which starts a chain of its own, is what serves the secret
// again.
func (k slackKeys) open(source string, sealed []byte) (slackChain, error) {
	aead, err := k.aead()
	if err != nil {
		return slackChain{}, err
	}
	var chain slackChain
	plain, err := aead.Open(nil, nil, sealed, k.bound(source))
	if err != nil || json.Unmarshal(plain, &chain) != nil {
		return slackChain{}, fmt.Errorf("%w: the broker's chain of this Slack login cannot be opened, so the login needs a new sign-in", ErrMintRefused)
	}
	return chain, nil
}
