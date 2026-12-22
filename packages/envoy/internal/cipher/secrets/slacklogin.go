package secrets

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	SlackLoginRefreshedMessage = "broker: slack login chain refreshed"
	SlackLoginRevokedMessage   = "broker: slack login token revoked before its expiry"
	SlackLoginSignInMessage    = "broker: slack login needs a new sign-in"
	SlackLoginUnsavedMessage   = "broker: slack login refreshed pair unsaved"
)

// Sealer protects a pair and binds it to the additional authenticated data of its chain.
type Sealer interface {
	Seal(ctx context.Context, plaintext, aad []byte) ([]byte, error)
	Open(ctx context.Context, ciphertext, aad []byte) ([]byte, error)
}

// SlackLogin releases the current access token of a rotating Slack login. The database
// coordinates refreshes across brokers; only ciphertext passes through it.
type SlackLogin struct {
	Chains      secretstore.Database
	Sealer      Sealer
	HTTP        *http.Client
	AuthTestURL string // Empty uses Slack's auth.test endpoint.
	Now         func() time.Time
	Retry       *Retry

	mu      sync.Mutex
	storing map[slackChainKey]struct{}
	waitFor time.Duration
	onWait  func()
}

type slackChainKey struct{ source, seed string }

func (k slackChainKey) aad() []byte {
	return []byte("slack-login-chain\x00" + k.source + "\x00" + k.seed)
}

func slackDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

type slackTokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}

type slackPair struct {
	tokens     slackTokens
	expires    time.Time
	count      int64
	team, user string
}

func (p slackPair) minted() Minted { return Minted{Value: p.tokens.Access, Expires: p.expires} }

type slackChain struct {
	sealed                    []byte
	digest, refused, sentFrom string
	markerLive                bool
	expires                   time.Time
	count                     int64
	team, user                string
}

func (c slackChain) inFlight() bool { return c.markerLive && c.sentFrom == c.digest }
func (c slackChain) fresh(now time.Time) bool {
	return len(c.sealed) != 0 && c.expires.Sub(now) > time.Hour
}

func slackRead(ctx context.Context, tx secretstore.Tx, key slackChainKey, locked bool) (slackChain, error) {
	query := `select sealed_pair, refresh_digest, access_expires_at, coalesce(refused_code,''),
		coalesce(refresh_sent_from,''), coalesce(refresh_sent_at > now()-interval '2 minutes',false),
		refresh_count, coalesce(team_id,''), coalesce(user_id,'')
		from slack_login_chains where source=$1 and seed_digest=$2`
	if locked {
		query += ` for update`
	}
	var row slackChain
	var expires *time.Time
	err := tx.QueryRow(ctx, query, key.source, key.seed).Scan(&row.sealed, &row.digest, &expires, &row.refused, &row.sentFrom,
		&row.markerLive, &row.count, &row.team, &row.user)
	if expires != nil {
		row.expires = expires.UTC()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return slackChain{}, nil
	}
	return row, err
}

func (m *SlackLogin) read(ctx context.Context, key slackChainKey) (row slackChain, err error) {
	err = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		var err error
		row, err = slackRead(ctx, tx, key, false)
		return err
	})
	return row, err
}

func (m *SlackLogin) open(ctx context.Context, key slackChainKey, row slackChain) (slackTokens, error) {
	plain, err := m.Sealer.Open(ctx, row.sealed, key.aad())
	var tokens slackTokens
	if err != nil || json.Unmarshal(plain, &tokens) != nil || tokens.Access == "" || tokens.Refresh == "" {
		return slackTokens{}, fmt.Errorf("%w: could not open the stored Slack pair", ErrMintUpstream)
	}
	return tokens, nil
}

func (m *SlackLogin) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Mint checks a cached token, or claims a refresh before sending Slack the current refresh token.
// A new access token is released only after its successor pair is durable.
func (m *SlackLogin) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	value, err := ParseValue(typeSlackLogin, req.Value)
	if err != nil {
		return Minted{}, err
	}
	if m.Sealer == nil || m.Chains == nil {
		return Minted{}, fmt.Errorf("%w: the deployment binds no Cloud KMS key to Slack login chains", ErrMintNotBound)
	}
	seed := value.SlackLogin
	key := slackChainKey{req.Source, slackDigest(seed.RefreshToken)}
	client := redirects.Refused(cmp.Or(m.HTTP, ownClient))
	row, err := m.read(ctx, key)
	if err != nil {
		return Minted{}, slackChainFailure("read")
	}
	if row.refused != "" {
		return Minted{}, slackSignIn(row.refused)
	}
	var deadAccess string
	if row.fresh(m.now()) {
		tokens, err := m.open(ctx, key, row)
		if err != nil {
			return Minted{}, err
		}
		code := m.authTest(ctx, client, tokens.Access).Error
		switch code {
		case "token_revoked", "invalid_auth", "account_inactive", "token_expired", "not_authed":
			slog.WarnContext(ctx, SlackLoginRevokedMessage, "name", req.Name, "source", key.source, "seed", key.seed[:12], "code", code)
			deadAccess = slackDigest(tokens.Access)
		default:
			return Minted{Value: tokens.Access, Expires: row.expires}, nil
		}
	}
	for range 2 {
		claim, err := m.claim(ctx, key, deadAccess)
		if err != nil || claim.cached.Value != "" {
			return claim.cached, err
		}
		if !claim.wait {
			return m.refresh(ctx, client, req.Name, key, seed, claim.from, cmp.Or(claim.refresh, seed.RefreshToken), m.now().UTC())
		}
		if err := m.wait(ctx, key); err != nil {
			return Minted{}, err
		}
	}
	return Minted{}, slackInFlight()
}

func slackChainFailure(action string) error {
	return fmt.Errorf("%w: could not %s the Slack login chain", ErrMintUpstream, action)
}
func slackInFlight() error {
	return fmt.Errorf("%w: a refresh of this chain is in flight on another broker", ErrMintUpstream)
}

func slackSignIn(code string) error {
	if !slackNeedsSignIn(code) {
		code = "unknown"
	}
	return fmt.Errorf("%w: Slack login needs a new sign-in: %s", ErrMintRefused, code)
}

type slackClaim struct {
	from, refresh string
	cached        Minted
	wait          bool
}

func (m *SlackLogin) claim(ctx context.Context, key slackChainKey, deadAccess string) (claim slackClaim, err error) {
	err = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		if err := tx.Exec(ctx, `set local lock_timeout = '20s'`); err != nil {
			return err
		}
		if err := tx.Exec(ctx, `insert into slack_login_chains (source, seed_digest, refresh_digest) values ($1,$2,$2) on conflict do nothing`, key.source, key.seed); err != nil {
			return err
		}
		row, err := slackRead(ctx, tx, key, true)
		if err != nil {
			return err
		}
		if row.digest == "" {
			return slackChainFailure("claim a refresh of")
		}
		if row.refused != "" {
			return slackSignIn(row.refused)
		}
		var tokens slackTokens
		if row.fresh(m.now()) {
			tokens, err = m.open(ctx, key, row)
			if err != nil {
				return err
			}
			if deadAccess == "" || slackDigest(tokens.Access) != deadAccess {
				claim.cached = Minted{Value: tokens.Access, Expires: row.expires}
				return nil
			}
		}
		if row.inFlight() {
			claim.wait = true
			return nil
		}
		// An unreadable pair must leave no marker, or other brokers wait for a refresh that never starts.
		if len(row.sealed) != 0 && tokens.Refresh == "" {
			tokens, err = m.open(ctx, key, row)
			if err != nil {
				return err
			}
		}
		claim.from, claim.refresh = row.digest, tokens.Refresh
		return tx.Exec(ctx, `update slack_login_chains set refresh_sent_at=now(), refresh_sent_from=refresh_digest
			where source=$1 and seed_digest=$2`, key.source, key.seed)
	})
	if err != nil && !errors.Is(err, ErrMintRefused) && !errors.Is(err, ErrMintUpstream) {
		err = slackChainFailure("claim a refresh of")
	}
	if err != nil {
		return slackClaim{}, err
	}
	return claim, nil
}

func (m *SlackLogin) wait(ctx context.Context, key slackChainKey) error {
	if m.onWait != nil {
		m.onWait()
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(m.waitFor, 15*time.Second))
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return slackInFlight()
		case <-tick.C:
			row, err := m.read(ctx, key)
			if err != nil {
				if ctx.Err() != nil {
					return slackInFlight()
				}
				return slackChainFailure("read")
			}
			if !row.inFlight() {
				return nil
			}
		}
	}
}

func slackRetriable(code string) bool {
	switch code {
	case "internal_error", "fatal_error", "service_unavailable", "request_timeout", "ratelimited":
		return true
	}
	return false
}

func slackNeedsSignIn(code string) bool {
	switch code {
	case "invalid_refresh_token", "token_revoked", "token_expired", "invalid_auth", "account_inactive",
		"access_denied", "invalid_client_id", "app_not_admin_approved", "workspace_denied_app":
		return true
	}
	return false
}

type slackAnswer struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	slackTokens
	Expires int64  `json:"expires_in"`
	Team    string `json:"team_id"`
	User    string `json:"user_id"`
}

func (m *SlackLogin) refresh(ctx context.Context, client *http.Client, name string, key slackChainKey, seed SlackLoginValue, from, token string, asked time.Time) (Minted, error) {
	// A caller that stopped waiting cannot cancel a rotation Slack may already have applied.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {seed.ClientID}}
	if seed.Resource != "" {
		form.Set("resource", seed.Resource)
	}
	if seed.ClientSecret != "" {
		form.Set("client_secret", seed.ClientSecret)
	}
	encoded := form.Encode()
	share := m.Retry.start(typeSlackLogin)
	post := func() (answer slackAnswer, err error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, seed.TokenURL, strings.NewReader(encoded))
		if err != nil {
			return answer, fmt.Errorf("%w: could not construct the Slack refresh request", ErrMintUpstream)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		body, err := mintCall(share, client, request, "refresh Slack login", "Slack", http.StatusOK, mintResponseLimit, true, nil)
		if err != nil {
			return answer, withAttempts(fmt.Errorf("%w: Slack did not answer the refresh with a token", ErrMintUpstream), err)
		}
		if json.Unmarshal(body, &answer) != nil {
			return answer, fmt.Errorf("%w: Slack returned an unreadable refresh answer", ErrMintUpstream)
		}
		return answer, nil
	}
	answer, err := post()
	if err == nil && !answer.OK && slackRetriable(answer.Error) {
		if err = cmp.Or(m.Retry, &Retry{}).sleep(ctx, time.Second); err == nil {
			answer, err = post()
		} else {
			err = fmt.Errorf("%w: Slack refresh timed out before its retry", ErrMintUpstream)
		}
	}
	if err != nil {
		m.settle(ctx, key, from, "")
		return Minted{}, err
	}
	if !answer.OK {
		if slackNeedsSignIn(answer.Error) {
			m.settle(ctx, key, from, answer.Error)
			slog.WarnContext(ctx, SlackLoginSignInMessage, "name", name, "source", key.source, "seed", key.seed[:12], "code", answer.Error)
			return Minted{}, slackSignIn(answer.Error)
		}
		m.settle(ctx, key, from, "")
		if slackRetriable(answer.Error) {
			return Minted{}, fmt.Errorf("%w: Slack could not refresh: %s", ErrMintUpstream, answer.Error)
		}
		return Minted{}, fmt.Errorf("%w: Slack refused the refresh: unknown", ErrMintRefused)
	}
	if answer.Access == "" || answer.Expires <= 0 || answer.Expires > int64(math.MaxInt64)/int64(time.Second) {
		m.settle(ctx, key, from, "")
		return Minted{}, fmt.Errorf("%w: Slack returned no access token or usable expiry", ErrMintUpstream)
	}
	answer.Refresh = cmp.Or(answer.Refresh, token)
	pair := slackPair{tokens: answer.slackTokens, expires: asked.Add(time.Duration(answer.Expires) * time.Second)}
	stored, err := m.store(ctx, key, from, &pair)
	if err != nil {
		m.logUnsaved(ctx, name, key, "store_failed")
		m.storeLater(client, name, key, from, pair)
		return Minted{}, fmt.Errorf("%w: the refreshed Slack pair is not stored yet; this broker keeps trying to store it", ErrMintUpstream)
	}
	if !stored {
		m.logUnsaved(ctx, name, key, "superseded")
		if row, err := m.read(ctx, key); err == nil && row.refused == "" && row.fresh(m.now()) {
			if tokens, err := m.open(ctx, key, row); err == nil {
				return Minted{Value: tokens.Access, Expires: row.expires}, nil
			}
		}
		return Minted{}, slackChainFailure("read the replacement of")
	}
	m.after(ctx, client, name, key, pair, false)
	return pair.minted(), nil
}

func (m *SlackLogin) store(ctx context.Context, key slackChainKey, from string, pair *slackPair) (stored bool, err error) {
	plain, err := json.Marshal(pair.tokens)
	if err != nil {
		return false, err
	}
	sealed, err := m.Sealer.Seal(ctx, plain, key.aad())
	if err != nil {
		return false, err
	}
	digest := slackDigest(pair.tokens.Refresh)
	err = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		row, err := slackRead(ctx, tx, key, true)
		if err != nil {
			return err
		}
		if row.digest == digest {
			// A commit can land before its reply is lost. When Slack did not replace the
			// refresh token, the digest alone cannot tell the old and new pairs apart.
			alreadyStored := digest != from
			if !alreadyStored && pair.count != 0 && row.count == pair.count && row.expires.Equal(pair.expires.Truncate(time.Microsecond)) {
				tokens, err := m.open(ctx, key, row)
				if err != nil {
					return err
				}
				alreadyStored = tokens == pair.tokens
			}
			if alreadyStored {
				pair.count, pair.team, pair.user = row.count, row.team, row.user
				stored = true
				return nil
			}
		}
		if row.digest != from {
			return nil
		}
		if err := tx.Exec(ctx, `update slack_login_chains set sealed_pair=$3, refresh_digest=$4, access_expires_at=$5,
			refreshed_at=now(), refresh_count=refresh_count+1, refused_code=null, refused_at=null,
			refresh_sent_at=null, refresh_sent_from=null where source=$1 and seed_digest=$2`, key.source, key.seed, sealed, digest, pair.expires); err != nil {
			return err
		}
		if err := tx.Exec(ctx, `delete from slack_login_chains where source=$1 and seed_digest<>$2`, key.source, key.seed); err != nil {
			return err
		}
		pair.count, pair.team, pair.user = row.count+1, row.team, row.user
		stored = true
		return nil
	})
	return stored, err
}

func (m *SlackLogin) storeLater(client *http.Client, name string, key slackChainKey, from string, pair slackPair) {
	m.mu.Lock()
	if _, exists := m.storing[key]; exists {
		m.mu.Unlock()
		return
	}
	if m.storing == nil {
		m.storing = make(map[slackChainKey]struct{})
	}
	m.storing[key] = struct{}{}
	m.mu.Unlock()
	go func() {
		defer func() { m.mu.Lock(); delete(m.storing, key); m.mu.Unlock() }()
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for range tick.C {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			stored, err := m.store(ctx, key, from, &pair)
			cancel()
			if err != nil {
				continue
			}
			if stored {
				m.after(context.Background(), client, name, key, pair, true)
			} else {
				m.logUnsaved(context.Background(), name, key, "superseded")
			}
			return
		}
	}()
}

func (m *SlackLogin) settle(ctx context.Context, key slackChainKey, from, refused string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// UPDATE locks and rechecks the digest, so a different pair's marker is left alone.
	_ = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		return tx.Exec(ctx, `update slack_login_chains set refresh_sent_at=null, refresh_sent_from=null,
			refused_at=case when $4<>'' then now() else refused_at end,
			refused_code=coalesce(nullif($4,''),refused_code)
			where source=$1 and seed_digest=$2 and refresh_digest=$3`, key.source, key.seed, from, refused)
	})
}

func (*SlackLogin) logUnsaved(ctx context.Context, name string, key slackChainKey, reason string) {
	slog.ErrorContext(ctx, SlackLoginUnsavedMessage, "name", name, "source", key.source, "seed", key.seed[:12], "reason", reason)
}

func (m *SlackLogin) authTest(ctx context.Context, client *http.Client, access string) slackAnswer {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(m.AuthTestURL, "https://slack.com/api/auth.test"), nil)
	if err != nil {
		return slackAnswer{}
	}
	request.Header.Set("Authorization", "Bearer "+access)
	body, err := mintCall(m.Retry.startOnce(typeSlackLogin), client, request, "check Slack login", "Slack", http.StatusOK, mintResponseLimit, false, nil)
	var answer slackAnswer
	if err != nil || json.Unmarshal(body, &answer) != nil {
		return slackAnswer{}
	}
	if answer.OK {
		answer.Error = ""
	}
	return answer
}

func (m *SlackLogin) after(ctx context.Context, client *http.Client, name string, key slackChainKey, pair slackPair, late bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	auth := m.authTest(ctx, client, pair.tokens.Access)
	if auth.OK && slackID(auth.Team, "T") && slackID(auth.User, "UW") {
		pair.team, pair.user = auth.Team, auth.User
		_ = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
			return tx.Exec(ctx, `update slack_login_chains set team_id=$3, user_id=$4 where source=$1 and seed_digest=$2 and refresh_digest=$5 and refresh_count=$6`,
				key.source, key.seed, pair.team, pair.user, slackDigest(pair.tokens.Refresh), pair.count)
		})
	}
	slog.InfoContext(ctx, SlackLoginRefreshedMessage, "name", name, "source", key.source, "seed", key.seed[:12], "refresh_count", pair.count,
		"team_id", pair.team, "user_id", pair.user, "access_expires_at", pair.expires, "late", late)
}

func slackID(s, prefixes string) bool {
	if len(s) < 2 || !strings.ContainsRune(prefixes, rune(s[0])) {
		return false
	}
	for _, c := range s[1:] {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
