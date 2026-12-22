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
	storing map[string]struct{}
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
	claimID, lastCommittedID  string
	createdAt                 time.Time
}

func (c slackChain) inFlight() bool { return c.markerLive && c.sentFrom == c.digest }
func (c slackChain) fresh(now time.Time) bool {
	return len(c.sealed) != 0 && c.expires.Sub(now) > time.Hour
}

func slackRead(ctx context.Context, tx secretstore.Tx, key slackChainKey, locked bool) (slackChain, error) {
	query := `select sealed_pair, refresh_digest, access_expires_at, coalesce(refused_code,''),
		coalesce(refresh_sent_from,''), coalesce(refresh_sent_at > clock_timestamp()-interval '2 minutes',false),
		refresh_count, coalesce(team_id,''), coalesce(user_id,''),
		coalesce(refresh_claim_id::text,''), coalesce(last_committed_claim_id::text,''), created_at
		from slack_login_chains where source=$1 and seed_digest=$2`
	if locked {
		query += ` for update`
	}
	var row slackChain
	var expires *time.Time
	err := tx.QueryRow(ctx, query, key.source, key.seed).Scan(&row.sealed, &row.digest, &expires, &row.refused, &row.sentFrom,
		&row.markerLive, &row.count, &row.team, &row.user, &row.claimID, &row.lastCommittedID, &row.createdAt)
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

// Metadata is what Mint would release for req without asking Slack anything: the refusals Mint
// makes before its first call to Slack, of a stored value the decoder does not read, of a
// deployment that binds no Cloud KMS key to Slack login chains, of a chain row it cannot read, of
// a seed a newer seed's chain retired, of a chain whose sign-in Slack refused, of a chain whose
// refresh a broker claimed and never finished (claim_expired, which Mint settles and Metadata
// only reads) and of a stored pair that does not open, which Mint opens before it checks or
// refreshes the token, except while another broker's refresh of a stale pair is in flight.
// Opening the pair asks Cloud KMS to decrypt what the broker already holds and mints no
// credential. Metadata writes nothing. A login releases one bare access token, so it names
// nothing more.
func (m *SlackLogin) Metadata(ctx context.Context, req MintRequest) (Metadata, error) {
	value, err := ParseValue(typeSlackLogin, req.Value)
	if err != nil {
		return Metadata{}, err
	}
	if m.Sealer == nil || m.Chains == nil {
		return Metadata{}, fmt.Errorf("%w: the deployment binds no Cloud KMS key to Slack login chains", ErrMintNotBound)
	}
	key := slackChainKey{req.Source, slackDigest(value.SlackLogin.RefreshToken)}
	var row slackChain
	var retired bool
	err = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		var err error
		if row, err = slackRead(ctx, tx, key, false); err != nil || !row.createdAt.IsZero() {
			return err
		}
		return tx.QueryRow(ctx, `select exists (select 1 from slack_login_retired_seeds where source=$1 and seed_digest=$2)`,
			key.source, key.seed).Scan(&retired)
	})
	switch {
	case err != nil:
		return Metadata{}, slackChainFailure("read")
	case retired:
		return Metadata{}, slackChainFailure("claim a refresh of")
	case row.refused != "":
		return Metadata{}, slackSignIn(row.refused)
	case row.claimID != "" && !row.markerLive:
		return Metadata{}, slackSignIn("claim_expired")
	case len(row.sealed) != 0 && (row.fresh(m.now()) || !row.inFlight()):
		if _, err := m.open(ctx, key, row); err != nil {
			return Metadata{}, err
		}
	}
	return Metadata{}, nil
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
	if row.fresh(m.now()) && (row.claimID == "" || row.markerLive) {
		tokens, err := m.open(ctx, key, row)
		if err != nil {
			return Minted{}, err
		}
		cached := Minted{Value: tokens.Access, Expires: row.expires}
		if m.checkCached(ctx, client, req.Name, key, cached) {
			return cached, nil
		}
		deadAccess = slackDigest(tokens.Access)
	}
	observed := row.createdAt
	for waits, rechecks := 0, 0; ; {
		claim, err := m.claim(ctx, key, observed, deadAccess)
		if err != nil {
			return Minted{}, err
		}
		if claim.refused != "" {
			return Minted{}, logSlackSignIn(ctx, req.Name, key, claim.refused)
		}
		observed = claim.createdAt
		if claim.cached.Value != "" {
			if m.checkCached(ctx, client, req.Name, key, claim.cached) {
				return claim.cached, nil
			}
			// Check and act on a revoked token outside the claim transaction. Do not
			// keep checking fresh tokens indefinitely if other replicas keep replacing them.
			if rechecks == 1 {
				return Minted{}, slackChainFailure("check the replacement of")
			}
			rechecks++
			deadAccess = slackDigest(claim.cached.Value)
			continue
		}
		if !claim.wait {
			return m.refresh(ctx, client, req.Name, key, seed, claim.id, cmp.Or(claim.refresh, seed.RefreshToken), m.now().UTC())
		}
		if waits == 1 {
			return Minted{}, slackInFlight()
		}
		waits++
		if err := m.wait(ctx, key); err != nil {
			return Minted{}, err
		}
	}
}

func (m *SlackLogin) checkCached(ctx context.Context, client *http.Client, name string, key slackChainKey, cached Minted) bool {
	code := m.authTest(ctx, client, cached.Value).Error
	switch code {
	case "token_revoked", "invalid_auth", "account_inactive", "token_expired", "not_authed":
		slog.WarnContext(ctx, SlackLoginRevokedMessage, "name", name, "source", key.source, "seed", key.seed[:12], "code", code)
		return false
	default:
		return true
	}
}

func slackChainFailure(action string) error {
	return fmt.Errorf("%w: could not %s the Slack login chain", ErrMintUpstream, action)
}
func slackInFlight() error {
	return fmt.Errorf("%w: a refresh of this chain is in flight on another broker", ErrMintUpstream)
}

func slackSignIn(code string) error {
	if !slackNeedsSignIn(code) && code != "claim_expired" && code != "exchange_uncertain" {
		code = "unknown"
	}
	return fmt.Errorf("%w: Slack login needs a new sign-in: %s", ErrMintRefused, code)
}

func logSlackSignIn(ctx context.Context, name string, key slackChainKey, code string) error {
	slog.WarnContext(ctx, SlackLoginSignInMessage, "name", name, "source", key.source, "seed", key.seed[:12], "code", code)
	return slackSignIn(code)
}

type slackClaim struct {
	id, refresh, refused string
	createdAt            time.Time
	cached               Minted
	wait                 bool
}

// Hold the same transaction lock for a claim and a store, including a seed's first insert.
func lockSlackSource(ctx context.Context, tx secretstore.Tx, source string) error {
	if err := tx.Exec(ctx, `set local lock_timeout = '20s'`); err != nil {
		return err
	}
	return tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('slack-login:' || $1, 0))`, source)
}

func (m *SlackLogin) claim(ctx context.Context, key slackChainKey, observed time.Time, deadAccess string) (claim slackClaim, err error) {
	err = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		if err := lockSlackSource(ctx, tx, key.source); err != nil {
			return err
		}
		if observed.IsZero() {
			// A transaction may have started before it got the lock. Assign the order
			// here, with a strict tie-break even when the database clock has not advanced.
			if err := tx.Exec(ctx, `insert into slack_login_chains (source, seed_digest, refresh_digest, created_at)
				select $1, $2, $2, greatest(clock_timestamp(), max(created_at) + interval '1 microsecond')
				from slack_login_chains where source=$1
				having not exists (select 1 from slack_login_retired_seeds where source=$1 and seed_digest=$2)
				on conflict do nothing`, key.source, key.seed); err != nil {
				return err
			}
		}
		row, err := slackRead(ctx, tx, key, true)
		if err != nil {
			return err
		}
		if row.digest == "" || !observed.IsZero() && !row.createdAt.Equal(observed) {
			return slackChainFailure("claim a refresh of")
		}
		claim.createdAt = row.createdAt
		if row.refused != "" {
			return slackSignIn(row.refused)
		}
		if row.claimID != "" && !row.markerLive {
			claim.refused = "claim_expired"
			return finishSlackClaim(ctx, tx, key, row.claimID, claim.refused)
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
		claim.refresh = tokens.Refresh
		return tx.QueryRow(ctx, `update slack_login_chains
			set refresh_sent_at=clock_timestamp(), refresh_sent_from=refresh_digest, refresh_claim_id=gen_random_uuid()
			where source=$1 and seed_digest=$2 returning refresh_claim_id::text`, key.source, key.seed).Scan(&claim.id)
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

// exchange sends the token again only when Slack explicitly says it did not process the request.
func (m *SlackLogin) exchange(ctx context.Context, client *http.Client, key slackChainKey, seed SlackLoginValue, claimID, token string) (slackAnswer, string, int) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {seed.ClientID}}
	if seed.Resource != "" {
		form.Set("resource", seed.Resource)
	}
	if seed.ClientSecret != "" {
		form.Set("client_secret", seed.ClientSecret)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, seed.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return slackAnswer{}, "exchange_uncertain", 0
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	share := m.Retry.start(typeSlackLogin)
	for attempt := 1; ; attempt++ {
		var body []byte
		var headers http.Header
		var err error
		if attempt == 1 {
			body, headers, err = m.refreshAttempt(client, request, attempt)
		} else {
			var sent bool
			body, headers, err, sent = m.retryRefresh(ctx, client, request, key, claimID, attempt)
			if !sent {
				return slackAnswer{}, "ratelimited", attempt - 1
			}
		}
		var status *mintStatusError
		limited := answeredStatus(err) == http.StatusTooManyRequests ||
			errors.As(err, &status) && status.code == http.StatusTooManyRequests
		if err != nil && !limited {
			outcome, _ := classify(ctx, err)
			share.count(outcome, attempt)
			return slackAnswer{}, "exchange_uncertain", attempt
		}
		var reply struct {
			OK    *bool  `json:"ok"`
			Error string `json:"error"`
		}
		if !limited {
			if json.Unmarshal(body, &reply) != nil {
				share.count(attemptUpstream, attempt)
				return slackAnswer{}, "exchange_uncertain", attempt
			}
			if reply.OK != nil && *reply.OK {
				var answer slackAnswer
				if json.Unmarshal(body, &answer) == nil && answer.Access != "" && answer.Refresh != "" && answer.Refresh != token &&
					answer.Expires > 0 && answer.Expires <= int64(math.MaxInt64)/int64(time.Second) {
					share.count(attemptOK, attempt)
					return answer, "", attempt
				}
				share.count(attemptUpstream, attempt)
				return slackAnswer{}, "exchange_uncertain", attempt
			}
		}
		// A missing or null "ok" is not a refusal, even if the body names a rate limit.
		if limited || reply.OK != nil && !*reply.OK && reply.Error == "ratelimited" {
			share.count(attemptRateLimited, attempt)
			wait, named := serverWait(http.Header{"Retry-After": headers.Values("Retry-After")}, false, m.Retry.now())
			if attempt == 1 && named && share.again(ctx, attempt, &mintStatusError{wait: wait, waitNamed: true}) {
				continue
			}
			return slackAnswer{}, "ratelimited", attempt
		}
		if slackNeedsSignIn(reply.Error) {
			share.count(attemptRefused, attempt)
			return slackAnswer{}, reply.Error, attempt
		}
		share.count(attemptUpstream, attempt)
		return slackAnswer{}, "exchange_uncertain", attempt
	}
}

func (m *SlackLogin) refreshAttempt(client *http.Client, request *http.Request, attempt int) ([]byte, http.Header, error) {
	return mintAttempt(client, request, attempt, m.Retry.now, "refresh Slack login", "Slack", http.StatusOK, mintResponseLimit)
}

func (m *SlackLogin) retryRefresh(ctx context.Context, client *http.Client, request *http.Request, key slackChainKey, claimID string, attempt int) (body []byte, headers http.Header, err error, sent bool) {
	// Keep retirement from overtaking the resend, but don't hold the source lock during Retry-After.
	// If ending this read-only transaction fails after the send, Slack's reply still decides the outcome.
	_ = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		if err := lockSlackSource(ctx, tx, key.source); err != nil {
			return err
		}
		var current bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from slack_login_chains
			where source=$1 and seed_digest=$2 and refresh_claim_id=$3::text::uuid
				and refresh_sent_at > clock_timestamp()-interval '2 minutes'
				and not exists (select 1 from slack_login_retired_seeds where source=$1 and seed_digest=$2)
		)`, key.source, key.seed, claimID).Scan(&current); err != nil {
			return err
		}
		if current && retryFits(ctx, 0, m.Retry.now()) {
			body, headers, err = m.refreshAttempt(client, request, attempt)
			sent = true
		}
		return nil
	})
	return
}

func (m *SlackLogin) refresh(ctx context.Context, client *http.Client, name string, key slackChainKey, seed SlackLoginValue, claimID, token string, asked time.Time) (Minted, error) {
	// A caller that stopped waiting cannot cancel a rotation Slack may already have applied.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	answer, code, attempts := m.exchange(ctx, client, key, seed, claimID, token)
	if code != "" {
		if code == "ratelimited" {
			// A definitive rate limit leaves the token unspent. A later mint can try it.
			err := m.settle(ctx, key, claimID, "")
			if err == nil {
				err = fmt.Errorf("%w: Slack rate limited the refresh", ErrMintUpstream)
			}
			return Minted{}, &attemptsError{err: err, attempts: attempts}
		}
		if err := m.settle(ctx, key, claimID, code); err != nil {
			return Minted{}, &attemptsError{err: err, attempts: attempts}
		}
		return Minted{}, &attemptsError{err: logSlackSignIn(ctx, name, key, code), attempts: attempts}
	}
	pair := slackPair{tokens: answer.slackTokens, expires: asked.Add(time.Duration(answer.Expires) * time.Second)}
	stored, err := m.store(ctx, key, claimID, &pair)
	if err != nil {
		m.logUnsaved(ctx, name, key, "store_failed")
		m.storeLater(client, name, key, claimID, pair)
		return Minted{}, fmt.Errorf("%w: the refreshed Slack pair is not stored yet; this broker keeps trying to store it", ErrMintUpstream)
	}
	if !stored {
		m.logUnsaved(ctx, name, key, "superseded")
		if row, err := m.read(ctx, key); err == nil {
			if row.refused != "" {
				return Minted{}, slackSignIn(row.refused)
			}
			if !row.fresh(m.now()) || (row.claimID != "" && !row.markerLive) {
				return Minted{}, slackChainFailure("read the replacement of")
			}
			if tokens, err := m.open(ctx, key, row); err == nil {
				cached := Minted{Value: tokens.Access, Expires: row.expires}
				if m.checkCached(ctx, client, name, key, cached) {
					return cached, nil
				}
			}
		}
		return Minted{}, slackChainFailure("read the replacement of")
	}
	m.after(ctx, client, name, key, claimID, pair, false)
	return pair.minted(), nil
}

func (m *SlackLogin) store(ctx context.Context, key slackChainKey, claimID string, pair *slackPair) (stored bool, err error) {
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
		if err := lockSlackSource(ctx, tx, key.source); err != nil {
			return err
		}
		row, err := slackRead(ctx, tx, key, true)
		if err != nil {
			return err
		}
		if row.lastCommittedID == claimID {
			pair.count, pair.team, pair.user = row.count, row.team, row.user
			stored = true
			return nil
		}
		if row.claimID != claimID {
			return nil
		}
		if err := tx.Exec(ctx, `update slack_login_chains set sealed_pair=$3, refresh_digest=$4, access_expires_at=$5,
			refreshed_at=now(), refresh_count=refresh_count+1, refused_code=null, refused_at=null,
			refresh_sent_at=null, refresh_sent_from=null, refresh_claim_id=null, last_committed_claim_id=$6::text::uuid
			where source=$1 and seed_digest=$2`, key.source, key.seed, sealed, digest, pair.expires, claimID); err != nil {
			return err
		}
		if err := tx.Exec(ctx, `with older_seeds as (
			delete from slack_login_chains where source=$1 and created_at<$2 returning source, seed_digest
		)
		insert into slack_login_retired_seeds (source, seed_digest) select source, seed_digest from older_seeds`,
			key.source, row.createdAt); err != nil {
			return err
		}
		pair.count, pair.team, pair.user = row.count+1, row.team, row.user
		stored = true
		return nil
	})
	return stored, err
}

func (m *SlackLogin) storeLater(client *http.Client, name string, key slackChainKey, claimID string, pair slackPair) {
	m.mu.Lock()
	if _, exists := m.storing[claimID]; exists {
		m.mu.Unlock()
		return
	}
	if m.storing == nil {
		m.storing = make(map[string]struct{})
	}
	m.storing[claimID] = struct{}{}
	m.mu.Unlock()
	go func() {
		defer func() { m.mu.Lock(); delete(m.storing, claimID); m.mu.Unlock() }()
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for range tick.C {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			stored, err := m.store(ctx, key, claimID, &pair)
			cancel()
			if err != nil {
				continue
			}
			if stored {
				m.after(context.Background(), client, name, key, claimID, pair, true)
			} else {
				m.logUnsaved(context.Background(), name, key, "superseded")
			}
			return
		}
	}()
}

func (m *SlackLogin) settle(ctx context.Context, key slackChainKey, claimID, refused string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
		return finishSlackClaim(ctx, tx, key, claimID, refused)
	}); err != nil {
		return slackChainFailure("settle a refresh of")
	}
	return nil
}

func finishSlackClaim(ctx context.Context, tx secretstore.Tx, key slackChainKey, claimID, code string) error {
	var updated int
	return tx.QueryRow(ctx, `update slack_login_chains
		set refresh_sent_at=null, refresh_sent_from=null, refresh_claim_id=null,
		refused_at=case when $4<>'' then now() end, refused_code=nullif($4,'')
		where source=$1 and seed_digest=$2 and refresh_claim_id=$3::text::uuid returning 1`,
		key.source, key.seed, claimID, code).Scan(&updated)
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

func (m *SlackLogin) after(ctx context.Context, client *http.Client, name string, key slackChainKey, claimID string, pair slackPair, late bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	auth := m.authTest(ctx, client, pair.tokens.Access)
	if auth.OK && slackID(auth.Team, "T") && slackID(auth.User, "UW") {
		pair.team, pair.user = auth.Team, auth.User
		_ = m.Chains.InTx(ctx, func(tx secretstore.Tx) error {
			return tx.Exec(ctx, `update slack_login_chains set team_id=$3, user_id=$4
				where source=$1 and seed_digest=$2 and last_committed_claim_id=$5::text::uuid`,
				key.source, key.seed, pair.team, pair.user, claimID)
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
