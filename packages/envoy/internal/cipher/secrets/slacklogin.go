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
	"slices"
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

// SlackLoginRotationLostMessage is logged, at ERROR, by a release whose refresh Slack answered with
// a new refresh token and whose write of it failed, followed by name=, source= and error=, the
// store's failure; never a token. Slack has replaced the refresh token the store still holds, so
// the next release refreshes with it once more, and Slack takes it only within a grace period it
// does not publish; past that, the login needs a new sign-in.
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
// reach or that did not answer, an answer that names no access token or no expiry for it) or for
// the store's, while the stored access token had not expired, which the release serves in place of
// a new one. It is followed by name=, source=, expires_at=, the stored token's expiry, and error=,
// the refresh's failure; never a token.
const SlackLoginServedStoredMessage = "broker: a Slack login's refresh failed and the broker served its stored access token, which has not expired"

// SlackLoginRefreshElsewhereMessage is logged, at WARN, by a release whose chain was due a refresh
// while a refresh another release claimed was still at Slack after this release had waited half
// its time for it, as one whose broker pod stopped or lost the database does. The release sends no
// refresh, since Slack would get the refresh token that refresh sent; it serves the stored access
// token while that has not expired and fails as upstream once it has. It is followed by name=,
// source= and expires_at=, the stored token's expiry; never a token.
const SlackLoginRefreshElsewhereMessage = "broker: a Slack login's refresh that another release began may still be at Slack, so the broker sent none"

// SlackLoginNoTimeToRefreshMessage is logged, at WARN, by a release that serves a Slack login's
// stored access token, which has not expired, in place of a refresh that was due, because it came to
// the chain with less of its work left than a refresh needs (slackRefreshLeast). It is followed by
// name=, source=, expires_at=, the stored token's expiry, and error=, the time that was left; never
// a token. Once the stored token has expired, such a release fails as upstream instead.
const SlackLoginNoTimeToRefreshMessage = "broker: a Slack login's release had too little time left for a refresh and the broker served its stored access token, which has not expired"

// SlackLoginNoNewRefreshMessage is logged, at ERROR, by a release whose refresh Slack answered with
// an access token and no new refresh token, followed by name= and source=; never a token. Slack's
// rotation contract (https://docs.slack.dev/authentication/using-token-rotation) gives a new
// refresh token with every refresh, revokes the one sent after a short grace period, and cannot be
// turned off once on, so the refresh token the chain keeps is likely revoked soon and the next
// refresh refused. The release serves the access token Slack issued, which works to its expiry:
// failing the release would drop a working token and refresh again, adding live tokens of which
// Slack keeps two. The login needs a new sign-in before that token expires.
const SlackLoginNoNewRefreshMessage = "broker: Slack refreshed a Slack login and named no new refresh token, so the refresh token the broker keeps is likely revoked and the login needs a new sign-in"

// SlackLoginChains is where the broker keeps the refresh chain of each Slack sign-in that a
// slack-login secret holds: its own Postgres (store.Store.WithSlackLoginChain). A chain is named by
// the sign-in it grew from alone (chain), whichever stored secret holds that sign-in, and is held
// sealed: the store never reads it.
type SlackLoginChains interface {
	// WithSlackLoginChain runs decide on the sealed chain under a lock that no other use of that
	// chain, in any broker process, holds at the same time, having first stored seed as that chain
	// where none is stored. source is the stored secret whose release uses it. sealed is nil where
	// the store retired the chain, or where source is not on a chain that has been refreshed: a
	// source joins a chain only while it is still its seed, whose refresh token is then Slack's live
	// one. A use that finds another use's refresh in flight waits for it,
	// for half of what is left of ctx's time, and past that runs decide with refreshElsewhere set,
	// when decide may not refresh. decide answers nil to leave the chain as it read it, or the
	// refresh to make: the store claims the chain for it under the lock, and runs it only once the
	// claim is stored, outside the lock and before the claim can lapse, so a use that lost its lock
	// first sends nothing. What the refresh answers is stored in place of the chain read only while
	// the claim is still its own, before WithSlackLoginChain returns; nil leaves the chain as it
	// was, and a refresh that fails stores nothing. An error of decide or of the refresh is
	// returned as it is.
	WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, decide func(sealed []byte, refreshElsewhere bool) (refresh func(context.Context) (next []byte, err error), err error)) error
}

// SlackLogin serves a slack-login secret's Slack access token, from the refresh chain the broker
// keeps for the sign-in its stored value holds (SlackLoginValue). The stored value is the chain's
// seed: Slack rotates the refresh token at each refresh and the token Slack replaced works no
// more, so the chain lives in Chains, where one refresh at a time replaces it, and never in the
// secret store, which only the secret's owner writes. Chains names the chain by a digest of the
// sign-in's refresh token alone, so two stored secrets that hold one sign-in and first used it
// before its first refresh share its chain and never refresh one refresh token apart; a secret
// that first brings the sign-in after that refresh gets nothing of it, since the refresh token it
// holds is one Slack has replaced, and needs a new sign-in. A new sign-in stored over the old one
// starts a chain of its own. It keeps the chain sealed with AES-256-GCM under a key drawn from that
// refresh token (HKDF-SHA256), so the broker's database alone opens nothing; the database and a copy
// of the seed together do, which is why a chain is joined only before its first refresh and retired
// once no stored secret holds it.
//
// A release reads the chain under its lock and serves its access token while SlackLoginRefreshMargin
// or more of the token's life is left. Otherwise it claims the chain under that lock, refreshes it
// at Slack once the claim is stored, stores what Slack answered while the claim is still its own,
// and serves it only once that is stored, so two releases at once, in one broker process or in
// two, make one refresh, and the second, which waits for the first's claim to end, serves the token
// the first stored. A release that finds another's claim still in flight after waiting half its time
// sends none (SlackLoginRefreshElsewhereMessage). The refresh has half of what is left of the
// release's work when it starts, and the write of Slack's answer the other half, since a write cut
// short there loses the pair Slack rotated to. A refresh Slack refuses stores nothing and answers
// ErrMintRefused, a login that needs a new sign-in: Slack has ended the sign-in, its access token
// with it. Slack's own failure (ErrMintUpstream) stores nothing either, and the release serves the
// stored access token in place of a new one while that token's expiry has not come, since it works
// until then (SlackLoginServedStoredMessage), and answers the failure once it has. An answer that
// names no access token, or no expiry for it, is such a failure: no token is served without the
// expiry its refresh depends on, but a refresh token Slack rotated to in it is stored, since Slack
// has replaced the one the chain held. An answer that names no new refresh token is served and
// logged at ERROR (SlackLoginNoNewRefreshMessage). An attempt that got no answer is sent again with
// the same refresh token, which Slack still takes for a short while after it has rotated it
// (mintCall's resendLost), and a refresh that failed after such an attempt says that Slack may have
// rotated the chain (SlackLoginMayHaveRotatedMessage). A write that fails after Slack answered loses
// the pair Slack rotated to: the release serves nothing and answers ErrMintUpstream naming that
// case (SlackLoginRotationLostMessage), and the next release refreshes once more with the replaced
// refresh token, which only that grace period, whose length Slack does not publish, lets through.
//
// Teams is the Slack workspaces, by id, the deployment expects a sign-in to be made in
// (BROKER_SLACK_TEAMS): a value whose team_id is none of them is refused with ErrMintNotBound
// before its chain is read or Slack is asked, and with no Teams every value is. Someone who reads
// the sign-in link `agent-secrets` prints can approve it with their own Slack account; one of
// another workspace is refused here as at the form, and one of the same workspace is named by its
// user in `agent-secrets secret show`. TokenURL, when set, is where every chain is refreshed in
// place of the stored token_url, as the local stack points the minter at a stand-in Slack; HTTP is
// the client it refreshes through (the minters' own when nil), which follows no redirect, since
// the refresh carries the refresh token and any client secret; Now is its clock, Retry the policy
// its refresh is retried under, and Log the logger of its refresh lines (slog's default when nil).
// It is used by pointer: it keeps the gate of each chain it has served.
type SlackLogin struct {
	Chains   SlackLoginChains
	Teams    []string
	TokenURL string
	HTTP     *http.Client
	Now      func() time.Time
	Retry    *Retry
	Log      *slog.Logger

	// gates holds, for each chain this process has served, a channel of one slot that its releases
	// take in turn before they ask Chains: a burst of releases of one chain then makes one use of
	// the store at a time, not one each waiting on the chain's lock or polling its claim.
	gates sync.Map
}

// slackChain is one state of a refresh chain: the access token served, the refresh token the next
// refresh sends, and when the access token stops working.
type slackChain struct {
	Access  string    `json:"access_token,omitempty"`
	Refresh string    `json:"refresh_token"`
	Expires time.Time `json:"expires_at"`
}

// due reports whether a release at now refreshes the chain rather than serving it: it holds no
// access token, or one with less than SlackLoginRefreshMargin left, an expiry it does not know
// included.
func (c slackChain) due(now time.Time) bool {
	return c.Access == "" || c.Expires.Sub(now) < SlackLoginRefreshMargin
}

// unexpired reports whether the chain holds an access token whose expiry has not come at now: one
// a release may serve in place of a refresh that failed.
func (c slackChain) unexpired(now time.Time) bool {
	return c.Access != "" && now.Before(c.Expires)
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

// errSlackRefreshElsewhere is the failure of a release that sent no refresh because another
// release's may still be at Slack (SlackLoginRefreshElsewhereMessage).
var errSlackRefreshElsewhere = fmt.Errorf("%w: a refresh of this Slack login that another release began may still be at Slack, so this release sent none; a release once that refresh has ended serves its answer", ErrMintUpstream)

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
	if !slices.Contains(m.Teams, signIn.TeamID) {
		return Minted{}, fmt.Errorf("%w: this Slack login was made in the Slack workspace %s, which BROKER_SLACK_TEAMS does not name", ErrMintNotBound, signIn.TeamID)
	}
	keys := slackKeysOf(signIn.RefreshToken)
	seed, err := keys.seal(slackChain{Access: signIn.AccessToken, Refresh: signIn.RefreshToken, Expires: signIn.Expires})
	if err != nil {
		return Minted{}, err
	}
	release, err := m.gate(ctx, keys.chain)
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
	// rotated is whether the refresh answered a chain whose refresh token Slack rotated to,
	// refreshed whether that chain also holds a new access token the release serves, kept whether
	// Slack's answer named no new refresh token, and elsewhere whether the release found another
	// release's refresh still at Slack. failure is the failure of a refresh in place of which the
	// release serves the stored access token, short why it served that token with too little time
	// left for a refresh, and unserved the failure of an answer that rotated the chain and named no
	// token to serve.
	rotated, refreshed, kept, elsewhere := false, false, false, false
	var failure, short, unserved error
	err = m.Chains.WithSlackLoginChain(work, req.Source, keys.chain, seed, func(sealed []byte, refreshElsewhere bool) (func(context.Context) ([]byte, error), error) {
		if sealed == nil {
			return nil, fmt.Errorf("%w: the broker holds no chain of this Slack login that this secret may use: the chain was retired, as one no secret holds is, or was refreshed before this secret first used it, so the refresh token this secret holds is one Slack has replaced; the login needs a new sign-in", ErrMintRefused)
		}
		current, err := keys.open(sealed)
		if err != nil {
			return nil, err
		}
		if !current.due(m.now()) {
			served = current
			return nil, nil
		}
		if refreshElsewhere {
			elsewhere = true
			served = current
			if !current.unexpired(m.now()) {
				return nil, errSlackRefreshElsewhere
			}
			return nil, nil
		}
		if left := time.Until(end); left < slackRefreshLeast {
			err := fmt.Errorf("%w: %s of this release's work was left, too little to refresh this Slack login, which needs %s", ErrMintUpstream, max(left, 0).Round(time.Millisecond), slackRefreshLeast)
			if !current.unexpired(m.now()) {
				return nil, err
			}
			served, short = current, err
			return nil, nil
		}
		// orStored serves the stored access token in place of a refresh that failed with err, for
		// Slack's own reason, while that token has not expired.
		orStored := func(err error) error {
			if MintErrorClass(err) != "upstream" || !current.unexpired(m.now()) {
				return err
			}
			served, failure = current, err
			return nil
		}
		return func(sending context.Context) ([]byte, error) {
			// Slack can answer at the last moment the refresh is given, so the refresh ends halfway
			// to the work's end and leaves the write of that answer the other half.
			refreshing, stopRefreshing := context.WithDeadline(sending, time.Now().Add(time.Until(end)/2))
			defer stopRefreshing()
			next, lost, err := m.refresh(refreshing, req.Type, signIn, current)
			if err != nil && lost {
				m.logger().Warn(SlackLoginMayHaveRotatedMessage, "name", req.Name, "source", req.Source, "error", err)
			}
			if err != nil && next.Refresh == "" {
				return nil, orStored(err)
			}
			stored, sealErr := keys.seal(next)
			if sealErr != nil {
				return nil, sealErr
			}
			rotated = next.Refresh != current.Refresh
			if err != nil {
				unserved = orStored(err)
				return stored, nil
			}
			served, refreshed, kept = next, true, next.Refresh == current.Refresh
			return stored, nil
		}, nil
	})
	if elsewhere {
		m.logger().Warn(SlackLoginRefreshElsewhereMessage, "name", req.Name, "source", req.Source, "expires_at", served.Expires.UTC().Format(time.RFC3339))
	}
	if err != nil && MintErrorClass(err) == "unknown" {
		if rotated {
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
	if kept {
		m.logger().Error(SlackLoginNoNewRefreshMessage, "name", req.Name, "source", req.Source)
	}
	if short != nil {
		m.logger().Warn(SlackLoginNoTimeToRefreshMessage, "name", req.Name, "source", req.Source, "expires_at", served.Expires.UTC().Format(time.RFC3339), "error", short)
	}
	if failure != nil {
		m.logger().Warn(SlackLoginServedStoredMessage, "name", req.Name, "source", req.Source, "expires_at", served.Expires.UTC().Format(time.RFC3339), "error", failure)
	}
	if unserved != nil {
		return Minted{}, unserved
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
// included. A failed refresh whose answer rotated the chain names that chain in next
// (readSlackRefresh); next is otherwise zero.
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
// asked at asked names. An answer that names no access token, or no expiry for it, fails as
// Slack's: no token is served whose expiry, and so whose refresh, is not known. Where it rotated
// the refresh token all the same, the chain it names is answered with the failure, holding the new
// refresh token and current's access token, so that the rotation is stored.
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
	if answer.AccessToken == "" || answer.ExpiresIn <= 0 {
		missing := "no access token"
		if answer.AccessToken != "" {
			missing = "no expiry for its access token"
		}
		err := fmt.Errorf("%w: Slack's refresh answer names %s, so the broker serves none of it", ErrMintUpstream, missing)
		if answer.RefreshToken == "" {
			return slackChain{}, err
		}
		return slackChain{Access: current.Access, Refresh: answer.RefreshToken, Expires: current.Expires}, err
	}
	return slackChain{
		Access:  answer.AccessToken,
		Refresh: cmp.Or(answer.RefreshToken, current.Refresh),
		Expires: asked.Add(time.Duration(answer.ExpiresIn) * time.Second),
	}, nil
}

// slackWorkBound bounds a chain's work under a caller with no deadline, or one whose deadline and
// wire.RequestWriteMargin end later than this: the wait for a database connection and for another
// broker pod's row lock, the read, the refresh and the write. The refresh's own attempts are
// bounded (mintAttemptTimeout, mintWaitBudget).
const slackWorkBound = time.Minute

// slackRefreshLeast is the least of a release's work, left when it decides at the chain, with which
// it refreshes the chain: the refresh, which has half of what is left, then holds one whole attempt
// (mintAttemptTimeout), and the write of Slack's answer keeps the other half, as long. With less,
// the refresh would send an attempt its own deadline cuts, which may have reached Slack and rotated
// the chain all the same, and whose answer would then be lost.
const slackRefreshLeast = 2 * mintAttemptTimeout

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

// bound is what a sealed chain is bound to besides its key: the chain's name, so a chain copied
// into another chain's row opens to nothing.
func (k slackKeys) bound() []byte {
	return []byte("slack-login\x00" + k.chain)
}

func (k slackKeys) seal(chain slackChain) ([]byte, error) {
	aead, err := k.aead()
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(chain)
	if err != nil {
		return nil, fmt.Errorf("%w: encode the Slack login chain", ErrMintUpstream)
	}
	return aead.Seal(nil, nil, plain, k.bound()), nil
}

// open is the chain sealed holds, or ErrMintRefused for one that does not open under this sign-in's
// key and this chain's name: a new sign-in, which starts a chain of its own, is what serves the
// secret again.
func (k slackKeys) open(sealed []byte) (slackChain, error) {
	aead, err := k.aead()
	if err != nil {
		return slackChain{}, err
	}
	var chain slackChain
	plain, err := aead.Open(nil, nil, sealed, k.bound())
	if err != nil || json.Unmarshal(plain, &chain) != nil {
		return slackChain{}, fmt.Errorf("%w: the broker's chain of this Slack login cannot be opened, so the login needs a new sign-in", ErrMintRefused)
	}
	return chain, nil
}
