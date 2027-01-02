package oauthstore

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"authelia.com/provider/oauth2"
	hoauth2 "authelia.com/provider/oauth2/handler/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8628"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"authelia.com/provider/oauth2/handler/rfc9449"
	"authelia.com/provider/oauth2/storage"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var (
	_ oauth2.ClientManager           = (*Store)(nil)
	_ rfc8628.Storage                = (*Store)(nil)
	_ hoauth2.CoreStorage            = (*Store)(nil)
	_ hoauth2.TokenRevocationStorage = (*Store)(nil)
	_ rfc9449.Storage                = (*Store)(nil)
	_ rfc8693.Storage                = (*Store)(nil)
	_ storage.Transactional          = (*Store)(nil)
)

const refreshGrace = 5 * time.Minute

var sweepBatch = 1000

var sweepMaxBatches = 10

// sweepStatements lists the per-table expiry deletes that Sweep runs before its separate
// refresh-token pass.
var sweepStatements = []struct{ what, sql string }{
	{"device codes", sweepDelete("oauth_device_codes", "expires_at < now() - interval '1 hour'", "signature")},
	{"DPoP proofs", sweepDelete("oauth_dpop_proofs", "expires_at <= now()", "jti", "htu")},
	{"DPoP nonces", sweepDelete("oauth_dpop_nonces", "expires_at <= now()", "nonce")},
	{"access tokens", sweepDelete("oauth_access_tokens", "expires_at <= now()", "signature")},
	{"narrowed access tokens", sweepDelete("oauth_narrowed_access_tokens", "expires_at <= now()", "signature")},
	{"session bindings", sweepDelete("oauth_session_bindings", "expires_at <= now()", "session")},
	{"exchanged JWT ids", sweepDelete("oauth_exchange_jtis", "expires_at <= now()", "jti")},
	{"pod session registrations", sweepDelete("oauth_pod_sessions", "expires_at <= now()", "pod_uid", "session")},
	{"pane session registrations", sweepDelete("oauth_pane_sessions", "expires_at <= now()", "machine", "session")},
	{"result grants", sweepDelete("result_grants", "expires_at <= now()", "id")},
	{"approve grants", sweepDelete("approve_grants", "expires_at <= now()", "id")},
	{"losses of access", sweepDelete("access_losses", "expires_at <= now()", "id")},
	{"ended rights", sweepDelete("ended_rights", "expires_at <= now()", "number")},
}

// sweepDelete is the delete of one batch of a table's spent rows, oldest first, by the table's primary key.
// The batch is materialized, so it is chosen once and not again for each row of the table.
// A row that a request or another broker's sweep holds is left out: this sweep does not wait for it, and a later one deletes it.
// The lock tests a row that changed meanwhile once more, so a row that was renewed stays.
func sweepDelete(table, spent string, key ...string) string {
	same := make([]string, len(key))
	for i, column := range key {
		same[i] = "t." + column + " = spent." + column
	}
	return `with spent as materialized (select ` + strings.Join(key, ", ") + ` from ` + table + `
		where ` + spent + ` order by expires_at limit $1 for update skip locked)
		delete from ` + table + ` t using spent where ` + strings.Join(same, " and ")
}

const sweepRefreshCandidates = `select signature, expires_at from oauth_refresh_tokens
	where (expires_at, signature) > (coalesce($2::timestamptz, '-infinity'), $3) order by expires_at, signature limit $1`

const sweepRefreshDelete = `with spent as materialized (select t.signature from oauth_refresh_tokens t where t.signature = any($1)
	and (not t.active or t.expires_at <= now() or t.grace_until < now())
	and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
		and coalesce(r.grace_until, 'infinity') >= now() and r.active and r.expires_at > now())
	for update of t skip locked)
	delete from oauth_refresh_tokens t using spent where t.signature = spent.signature`

// sweepPlans has PostgreSQL plan a sweep's delete, and the deletes that a foreign key adds to it, for the tables as they are now.
// A plan that was kept while a table was nearly empty compares each row with the whole batch once the table is full.
const sweepPlans = `select set_config('plan_cache_mode', 'force_custom_plan', true)`

// deleteSpent sends the setting and the delete together, in one transaction and one trip to the database.
func (s *Store) deleteSpent(ctx context.Context, sql string, batch any) (int64, error) {
	var both pgx.Batch
	var deleted int64
	both.Queue(sweepPlans)
	both.Queue(sql, batch).Exec(func(tag pgconn.CommandTag) error {
		deleted = tag.RowsAffected()
		return nil
	})
	err := s.db(ctx).SendBatch(ctx, &both).Close()
	return deleted, err
}

type sweepCursor struct {
	expiresAt pgtype.Timestamptz
	signature string
}

func (s *Store) Sweep(ctx context.Context) error {
	for _, q := range sweepStatements {
		for range sweepMaxBatches {
			deleted, err := s.deleteSpent(ctx, q.sql, sweepBatch)
			if err != nil {
				return fmt.Errorf("sweep %s: %w", q.what, err)
			}
			if deleted < int64(sweepBatch) {
				break
			}
		}
	}
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	for range sweepMaxBatches {
		rows, err := s.db(ctx).Query(ctx, sweepRefreshCandidates, sweepBatch, s.sweepAt.expiresAt, s.sweepAt.signature)
		if err != nil {
			return fmt.Errorf("sweep refresh tokens: %w", err)
		}
		var signatures []string
		next := s.sweepAt
		for rows.Next() {
			if err := rows.Scan(&next.signature, &next.expiresAt); err != nil {
				rows.Close()
				return fmt.Errorf("sweep refresh tokens: %w", err)
			}
			signatures = append(signatures, next.signature)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("sweep refresh tokens: %w", err)
		}
		if len(signatures) > 0 {
			if _, err := s.deleteSpent(ctx, sweepRefreshDelete, signatures); err != nil {
				return fmt.Errorf("sweep refresh tokens: %w", err)
			}
		}
		if len(signatures) < sweepBatch {
			s.sweepAt = sweepCursor{}
			break
		}
		s.sweepAt = next
	}
	return nil
}

const deviceInvalidated = -1

type Store struct {
	pool   *pgxpool.Pool
	beside Beside

	issuers issuerRing

	Reused func(ctx context.Context, tx pgx.Tx, credentialID string) error

	ExchangeSubject func(ctx context.Context, request oauth2.Requester, subjectToken map[string]any) (string, error)

	exchangeSubjectTypes, exchangeActorTypes []string

	testWriteHook func(ctx context.Context)

	sessionPairs map[string][]string

	sessionHandovers map[string]SessionHandover

	Reserved map[string]string

	sweepMu sync.Mutex
	sweepAt sweepCursor
}

// New answers a store on db, which is the broker store's pool (store.Open): its connections open
// at read committed, which the store's writes need where the database's default is another level.
func New(db *pgxpool.Pool) *Store {
	return &Store{pool: db}
}

// Beside has connections beside the shared pool, for work that must go on while token requests hold each connection of
// that one.
type Beside interface {
	ForEndedRights() (*pgxpool.Pool, error)
	ForLosses() (*pgxpool.Pool, error)
	ForShortReads() (*pgxpool.Pool, error)
}

// NewBeside is New for a broker that serves: what beside has connections for goes over those.
func NewBeside(db *pgxpool.Pool, beside Beside) *Store {
	return &Store{pool: db, beside: beside}
}

// besides is the pool that open names, and the shared one in a store of New.
func (s *Store) besides(open func(Beside) (*pgxpool.Pool, error)) (*pgxpool.Pool, error) {
	if s.beside == nil {
		return s.pool, nil
	}
	return open(s.beside)
}

type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// findByKeys goes out in one batch with a read that finds its rows by their keys, and ends with their transaction.
// Without it, a plan that was kept while the table was small reads the whole table for each key once it is full.
const findByKeys = `select set_config('enable_seqscan', 'off', true)`

// ReadByKey reads the row that sql finds by key, and its error wraps pgx.ErrNoRows where there is none.
func ReadByKey(ctx context.Context, db Querier, sql, key string, into ...any) error {
	var both pgx.Batch
	var missing error
	both.Queue(findByKeys)
	both.Queue(sql, key).QueryRow(func(row pgx.Row) error {
		err := row.Scan(into...)
		if errors.Is(err, pgx.ErrNoRows) {
			// pgx drops the prepared statements of a batch that fails.
			missing, err = err, nil
		}
		return err
	})
	if err := db.SendBatch(ctx, &both).Close(); err != nil {
		return err
	}
	return missing
}

type txKey struct{}

type txState struct {
	tx    pgx.Tx
	owned bool
	// fence is the issuer fence the transaction took, shared by every context that joins it, so
	// its writes read the generation row once (fenceIssuer). It holds nothing before the first.
	fence *issuerFence
	// held are the counts that the transaction has locked (HoldAccess), shared as fence is.
	held map[accesscount.Name]bool
}

func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, txState{tx: tx, fence: &issuerFence{}, held: map[accesscount.Name]bool{}})
}

func TxFrom(ctx context.Context) (pgx.Tx, bool) {
	state, ok := ctx.Value(txKey{}).(txState)
	return state.tx, ok
}

type shortReadsKey struct{}

// WithShortReads is ctx for a sign-in at the hub, and for a question that one can wait for. What it reads outside a
// transaction goes over the connections for short reads (Beside), here and in the broker's store.
func WithShortReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, shortReadsKey{}, true)
}

// WithSharedPool is ctx for work that goes on after the answer, when nobody waits for it any more.
func WithSharedPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, shortReadsKey{}, false)
}

// HasShortReads says whether ctx is one of WithShortReads.
func HasShortReads(ctx context.Context) bool {
	short, _ := ctx.Value(shortReadsKey{}).(bool)
	return short
}

func (s *Store) db(ctx context.Context) Querier {
	if state, ok := ctx.Value(txKey{}).(txState); ok {
		return state.tx
	}
	if HasShortReads(ctx) {
		// Once the broker's store is closed, the shared pool says so.
		if pool, err := s.besides(Beside.ForShortReads); err == nil {
			return pool
		}
	}
	return s.pool
}

// BeginTX joins the transaction ctx carries, or begins one at read committed, which Commit and
// Rollback of the answered context end.
func (s *Store) BeginTX(ctx context.Context) (context.Context, error) {
	if state, ok := ctx.Value(txKey{}).(txState); ok {
		return context.WithValue(ctx, txKey{}, txState{tx: state.tx, fence: state.fence, held: state.held}), nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return ctx, fmt.Errorf("begin OAuth storage transaction: %w", err)
	}
	return context.WithValue(ctx, txKey{}, txState{tx: tx, owned: true, fence: &issuerFence{}, held: map[accesscount.Name]bool{}}), nil
}

func (s *Store) Commit(ctx context.Context) error {
	state, err := txOf(ctx)
	if err != nil || !state.owned {
		return err
	}
	return state.tx.Commit(ctx)
}

func (s *Store) Rollback(ctx context.Context) error {
	state, err := txOf(ctx)
	if err != nil || !state.owned {
		return err
	}
	return state.tx.Rollback(ctx)
}

func txOf(ctx context.Context) (txState, error) {
	state, ok := ctx.Value(txKey{}).(txState)
	if !ok {
		return txState{}, errors.New("oauthstore: the context carries no transaction")
	}
	return state, nil
}

// storedRequest is a request's JSON in a session row: its oauth2.Request fields, its client's id
// (oauth2.Request does not encode its client), and, for a device code, the device fields the
// library reads back.
type storedRequest struct {
	ClientID string `json:"client_id"`
	*oauth2.Request
	Status      oauth2.DeviceAuthorizeStatus `json:"status,omitempty"`
	LastChecked time.Time                    `json:"last_checked,omitzero"`
}

func sessionOf(request oauth2.Requester) (*oauth2.DefaultSession, error) {
	switch session := request.GetSession().(type) {
	case *ExchangeSession:
		if session != nil && session.DefaultSession != nil {
			if session.actorErr != nil {
				return nil, session.actorErr
			}
			return session.DefaultSession, nil
		}
	case *oauth2.DefaultSession:
		if session != nil {
			return session, nil
		}
	}
	return nil, fmt.Errorf("oauthstore stores *oauth2.DefaultSession and *ExchangeSession sessions, got %T", request.GetSession())
}

var ErrUnstorableText = errors.New("oauthstore: the request holds a control character, or a DPoP proof whose jti and target URI are too long together, which the store does not keep")

func holdsControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

func flatten(request oauth2.Requester) (storedRequest, error) {
	client := request.GetClient()
	if client == nil {
		return storedRequest{}, errors.New("oauthstore: the request names no client")
	}
	for key, values := range request.GetRequestForm() {
		if holdsControl(key) || slices.ContainsFunc(values, holdsControl) {
			return storedRequest{}, ErrUnstorableText
		}
	}
	return storedRequest{
		ClientID: client.GetID(),
		Request: &oauth2.Request{
			ID:                request.GetID(),
			RequestedAt:       request.GetRequestedAt(),
			RequestedScope:    request.GetRequestedScopes(),
			GrantedScope:      request.GetGrantedScopes(),
			Form:              request.GetRequestForm(),
			Session:           request.GetSession(),
			RequestedAudience: request.GetRequestedAudience(),
			GrantedAudience:   request.GetGrantedAudience(),
			RequestedResource: request.GetRequestedResource(),
			GrantedResource:   request.GetGrantedResource(),
		},
	}, nil
}

// ErrStoredRequestMalformed is a stored request that the database answered and that does not read as one.
var ErrStoredRequestMalformed = errors.New("oauthstore: a stored OAuth request is malformed")

func (s *Store) hydrate(ctx context.Context, raw []byte, session oauth2.Session, stored *storedRequest) error {
	switch typed := session.(type) {
	case nil:
		session = &oauth2.DefaultSession{}
	case *oauth2.DefaultSession:
	case *ExchangeSession:
		if typed.DefaultSession == nil {
			typed.DefaultSession = &oauth2.DefaultSession{}
		}
	default:
		return fmt.Errorf("oauthstore reads *oauth2.DefaultSession and *ExchangeSession sessions, got %T", session)
	}
	stored.Session = session
	if err := json.Unmarshal(raw, stored); err != nil {
		return fmt.Errorf("%w: decode stored OAuth request: %w", ErrStoredRequestMalformed, err)
	}
	if stored.Session == nil {
		return fmt.Errorf("%w: its session is null", ErrStoredRequestMalformed)
	}
	client, err := s.GetClient(ctx, stored.ClientID)
	if err != nil {
		return fmt.Errorf("%w: it names client %q, which the provider does not register (%v)", ErrStoredRequestMalformed, stored.ClientID, err)
	}
	stored.Client = client
	return nil
}

func credentialOf(request oauth2.Requester, session *oauth2.DefaultSession) (string, error) {
	claims, err := oauthwire.ReadClaims(session.Extra)
	if claims.CredentialID != "" {
		return claims.CredentialID, nil
	}
	if client := request.GetClient(); client == nil || client.GetID() != oauthwire.ClientID {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("oauthstore: a machine login's token session names no credential id that reads: %w", err)
	}
	return "", fmt.Errorf("oauthstore: a machine login's token session names no %s, want a credential id", oauthwire.ClaimCredentialID)
}

func expiry(session *oauth2.DefaultSession, kind oauth2.TokenType) pgtype.Timestamptz {
	at := session.GetExpiresAt(kind)
	if at.IsZero() {
		return pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	}
	return pgtype.Timestamptz{Time: at, Valid: true}
}

func (s *Store) CreateDeviceCodeSession(ctx context.Context, signature string, request oauth2.DeviceAuthorizeRequester) error {
	raw, session, err := deviceJSON(request)
	if err != nil {
		return err
	}
	return s.issuerWrite(ctx, func(ctx context.Context, signer string) error {
		_, err := s.db(ctx).Exec(ctx, `insert into oauth_device_codes (signature, user_code_signature, request, status, expires_at, signer_key_id)
			values ($1, $2, $3, $4, $5, $6)`,
			signature, request.GetUserCodeSignature(), raw, int(request.GetStatus()), expiry(session, oauth2.DeviceCode), signer)
		if err != nil {
			return fmt.Errorf("store device code: %w", err)
		}
		return nil
	})
}

func (s *Store) UpdateDeviceCodeSession(ctx context.Context, signature string, request oauth2.DeviceAuthorizeRequester) error {
	raw, session, err := deviceJSON(request)
	if err != nil {
		return err
	}
	lastChecked, err := json.Marshal(request.GetLastChecked())
	if err != nil {
		return fmt.Errorf("encode device code poll time: %w", err)
	}
	ctx, err = s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	var extends bool
	var signer string
	err = s.db(ctx).QueryRow(ctx, `select status = $3 and $2 > expires_at, signer_key_id
		from oauth_device_codes where signature = $1 for update`,
		signature, expiry(session, oauth2.DeviceCode), int(oauth2.DeviceAuthorizeStatusNew)).Scan(&extends, &signer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return retryable(fmt.Errorf("update device code: %w", err))
	}
	if extends {
		committed, err := s.fenceIssuer(ctx)
		if err != nil {
			return err
		}
		if committed != signer {
			return &IssuerGenerationError{Stale: true, Cause: fmt.Errorf("the device code was signed by key %s, and key %s signs now, so its expiry is not extended", signer, committed)}
		}
	}
	_, err = s.db(ctx).Exec(ctx, `update oauth_device_codes set
		user_code_signature = case when status = $6 then $2 else user_code_signature end,
		request = case when status = $6 then $3 else request || jsonb_build_object('last_checked', $7::jsonb) end,
		expires_at = case when status = $6 then $5 else expires_at end,
		status = case when status = $6 then $4 else status end
		where signature = $1`,
		signature, request.GetUserCodeSignature(), raw, int(request.GetStatus()), expiry(session, oauth2.DeviceCode),
		int(oauth2.DeviceAuthorizeStatusNew), lastChecked)
	if err != nil {
		return retryable(fmt.Errorf("update device code: %w", err))
	}
	return s.Commit(ctx)
}

func deviceJSON(request oauth2.DeviceAuthorizeRequester) ([]byte, *oauth2.DefaultSession, error) {
	session, err := sessionOf(request)
	if err != nil {
		return nil, nil, err
	}
	flat, err := flatten(request)
	if err != nil {
		return nil, nil, err
	}
	flat.Status, flat.LastChecked = request.GetStatus(), request.GetLastChecked()
	raw, err := json.Marshal(flat)
	if err != nil {
		return nil, nil, fmt.Errorf("encode device code request: %w", err)
	}
	return raw, session, nil
}

func (s *Store) GetDeviceCodeSession(ctx context.Context, signature string, session oauth2.Session) (oauth2.DeviceAuthorizeRequester, error) {
	return s.getDevice(ctx, `where signature = $1`, signature, session)
}

func (s *Store) GetDeviceCodeSessionByUserCode(ctx context.Context, signature string, session oauth2.Session) (oauth2.DeviceAuthorizeRequester, error) {
	return s.getDevice(ctx, `where user_code_signature = $1`, signature, session)
}

func (s *Store) getDevice(ctx context.Context, where, signature string, session oauth2.Session) (oauth2.DeviceAuthorizeRequester, error) {
	var (
		deviceSignature, userSignature string
		raw                            []byte
		status                         int
	)
	err := s.db(ctx).QueryRow(ctx, `select signature, user_code_signature, request, status from oauth_device_codes `+where, signature).
		Scan(&deviceSignature, &userSignature, &raw, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oauth2.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read device code: %w", err)
	}
	request := oauth2.NewDeviceAuthorizeRequest()
	stored := storedRequest{Request: &request.Request}
	if err := s.hydrate(ctx, raw, session, &stored); err != nil {
		return nil, err
	}
	request.DeviceCodeSignature = deviceSignature
	request.UserCodeSignature = userSignature
	request.Status = stored.Status
	request.LastChecked = stored.LastChecked
	if status == deviceInvalidated {
		return nil, oauth2.ErrNotFound
	}
	return request, nil
}

func (s *Store) InvalidateDeviceCodeSession(ctx context.Context, signature string) error {
	db := s.db(ctx)
	tag, err := db.Exec(ctx, `update oauth_device_codes set status = $2 where signature = $1 and status <> $2`, signature, deviceInvalidated)
	if err != nil {
		return fmt.Errorf("invalidate device code: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := db.QueryRow(ctx, `select exists (select 1 from oauth_device_codes where signature = $1)`, signature).Scan(&exists); err != nil {
		return fmt.Errorf("invalidate device code: %w", err)
	}
	if exists {
		return oauth2.ErrInvalidatedDeviceCode
	}
	return oauth2.ErrNotFound
}

func (s *Store) CreateAuthorizeCodeSession(context.Context, string, oauth2.Requester) error {
	return oauth2.ErrInvalidRequest.WithHint("This provider issues no authorization codes.")
}

func (s *Store) GetAuthorizeCodeSession(context.Context, string, oauth2.Session) (oauth2.Requester, error) {
	return nil, oauth2.ErrNotFound
}

func (s *Store) InvalidateAuthorizeCodeSession(context.Context, string) error {
	return oauth2.ErrNotFound
}

func sessionJSON(request oauth2.Requester) ([]byte, *oauth2.DefaultSession, any, error) {
	session, err := sessionOf(request)
	if err != nil {
		return nil, nil, nil, err
	}
	credentialID, err := credentialOf(request, session)
	if err != nil {
		return nil, nil, nil, err
	}
	var credential any
	if credentialID != "" {
		credential = credentialID
	}
	flat, err := flatten(request)
	if err != nil {
		return nil, nil, nil, err
	}
	raw, err := json.Marshal(flat)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encode token request: %w", err)
	}
	return raw, session, credential, nil
}

func (s *Store) CreateAccessTokenSession(ctx context.Context, signature string, request oauth2.Requester) error {
	return s.issuerWrite(ctx, func(ctx context.Context, signer string) error {
		if err := s.holdTokenAccess(ctx, request); err != nil {
			return err
		}
		if !request.GetGrantedScopes().Has(oauthwire.ScopeRead) {
			return s.insertAccessToken(ctx, signature, request, signer)
		}
		session, err := sessionOf(request)
		if err != nil {
			return err
		}
		thumbprint := session.GetDPoPJWKThumbprint()
		if thumbprint == "" {
			return errors.New("oauthstore: a read token's session is bound to no key")
		}
		held, err := keyHoldsLauncherCredential(ctx, s.db(ctx), thumbprint)
		if err != nil {
			return fmt.Errorf("store read token: %w", err)
		}
		narrowed := NarrowedRequest(request)
		if held {
			return launcherKeyRefusal(narrowed)
		}
		if narrowed {
			return s.insertNarrowedToken(ctx, signature, request, session, signer)
		}
		return s.insertAccessToken(ctx, signature, request, signer)
	})
}

// SetAccessTokenClaims writes the claims of request's session in place of the ones that the stored
// token of signature holds, and changes nothing else of its row.
func (s *Store) SetAccessTokenClaims(ctx context.Context, signature string, request oauth2.Requester) error {
	session, err := sessionOf(request)
	if err != nil {
		return err
	}
	claims, err := json.Marshal(session.Extra)
	if err != nil {
		return fmt.Errorf("encode the token's claims: %w", err)
	}
	var tag pgconn.CommandTag
	if NarrowedRequest(request) {
		tag, err = s.db(ctx).Exec(ctx, `update oauth_narrowed_access_tokens set request = jsonb_set(request, '{session,extra}', $2) where signature = $1`, signature, claims)
	} else {
		tag, err = s.db(ctx).Exec(ctx, `update oauth_access_tokens set request = jsonb_set(request, '{session,extra}', $2) where signature = $1`, signature, claims)
	}
	if err != nil {
		return fmt.Errorf("store the token's claims: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("store the token's claims: no row holds the token")
	}
	return nil
}

func NarrowedRequest(request oauth2.Requester) bool {
	return request.GetRequestedScopes().Has(oauthwire.ScopeRead)
}

func launcherKeyRefusal(narrowed bool) error {
	if narrowed {
		return oauth2.ErrInvalidRequest.WithHint("The key this read token would be bound to signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key. Send a DPoP-Holder proof by a key made for the token's holder, and the token is bound to that key.")
	}
	return oauth2.ErrInvalidRequest.WithHint("The key this proof was signed with signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key. Ask for the scope read with a DPoP-Holder proof by a key made for the token's holder, or trade with a key that holds no launcher credential.")
}

func (s *Store) insertAccessToken(ctx context.Context, signature string, request oauth2.Requester, signer string) error {
	raw, session, credential, err := sessionJSON(request)
	if err != nil {
		return err
	}
	origin, err := storedOrigin(request)
	if err != nil {
		return err
	}
	_, err = s.db(ctx).Exec(ctx, `insert into oauth_access_tokens (signature, request_id, credential_id, request, expires_at, signer_key_id)
		values ($1, $2, $3, jsonb_set($4, '{session,origin}', $7), $5, $6)`, signature, request.GetID(), credential, raw, expiry(session, oauth2.AccessToken), signer, origin)
	if err != nil {
		return fmt.Errorf("store access token: %w", err)
	}
	return nil
}

func (s *Store) insertNarrowedToken(ctx context.Context, signature string, request oauth2.Requester, session *oauth2.DefaultSession, signer string) error {
	credential, err := credentialOf(request, session)
	if err != nil {
		return err
	}
	exchanged, _ := request.GetSession().(*ExchangeSession)
	var subject any
	if exchanged != nil && exchanged.SubjectSignature != "" {
		subject = exchanged.SubjectSignature
	}
	if err := s.clampNarrowed(ctx, exchanged, session, credential); err != nil {
		return err
	}
	raw, _, _, err := sessionJSON(request)
	if err != nil {
		return err
	}
	origin, err := storedOrigin(request)
	if err != nil {
		return err
	}
	var named any
	if credential != "" {
		named = credential
	}
	_, err = s.db(ctx).Exec(ctx, `insert into oauth_narrowed_access_tokens
		(signature, request_id, credential_id, request, expires_at, subject_signature, jwk_thumbprint, signer_key_id)
		values ($1, $2, $3, jsonb_set($4, '{session,origin}', $9), $5, $6, $7, $8)`,
		signature, request.GetID(), named, raw, expiry(session, oauth2.AccessToken), subject, session.GetDPoPJWKThumbprint(), signer, origin)
	if err != nil {
		return fmt.Errorf("store narrowed access token: %w", err)
	}
	return nil
}

func (s *Store) clampNarrowed(ctx context.Context, exchanged *ExchangeSession, session *oauth2.DefaultSession, credential string) error {
	bounds := []time.Time{}
	if exchanged != nil && !exchanged.SubjectExpiresAt.IsZero() {
		bounds = append(bounds, exchanged.SubjectExpiresAt)
	}
	if credential != "" {
		var expires time.Time
		if err := s.db(ctx).QueryRow(ctx, `select expires_at from launcher_credentials where id = $1`, credential).Scan(&expires); err != nil {
			return fmt.Errorf("read the expiry of the credential a narrowed token names: %w", err)
		}
		bounds = append(bounds, expires)
	}
	for _, bound := range bounds {
		if expires := session.GetExpiresAt(oauth2.AccessToken); expires.IsZero() || bound.Before(expires) {
			session.SetExpiresAt(oauth2.AccessToken, bound)
		}
	}
	return nil
}

// NarrowedLive is the SQL condition that the row n of oauth_narrowed_access_tokens is a live token: neither it
// nor the access token that it was traded from comes from an authority that has ended.
var NarrowedLive = narrowedLive(`(select origin.live from ` + originSQL("n.request") + ` origin)`)

func narrowedLive(origin string) string {
	return `n.active and n.expires_at > now() and ` + origin + `
	and (n.credential_id is null or exists (select 1 from launcher_credentials c
		where c.id = n.credential_id and c.revoked_at is null and c.expires_at > now()))
	and (n.subject_signature is null or exists (select 1 from oauth_access_tokens subject
		where subject.signature = n.subject_signature and subject.active and subject.expires_at > now()
			and (select origin.live from ` + originSQL("subject.request") + ` origin)))`
}

func (s *Store) GetAccessTokenSession(ctx context.Context, signature string, session oauth2.Session) (oauth2.Requester, error) {
	return s.getToken(ctx, accessTokenRow("$1"), signature, session)
}

// accessTokenRow is the query that reads the row of the access token whose signature is the SQL
// expression signature, from either table: its stored request, whether it is live, by the
// liveness rule of its table (GetAccessTokenSession), and its origin (originSQL). It is the one
// text of that read, which a single token's read (GetAccessTokenSession) and a batch's
// (GetAccessTokenSessions) share. A signature names at most one row: each is the HMAC of a token's
// own random key.
func accessTokenRow(signature string) string {
	return `select a.request, a.active and origin.live as active, origin.origin
		from oauth_access_tokens a cross join lateral ` + originSQL("a.request") + ` origin where a.signature = ` + signature + `
		union all
		select n.request, ` + narrowedLive("origin.live") + `, origin.origin
		from oauth_narrowed_access_tokens n cross join lateral ` + originSQL("n.request") + ` origin where n.signature = ` + signature
}

// TokenSession is what GetAccessTokenSessions reads for one signature: what GetAccessTokenSession
// answers for it alone. Err is oauth2.ErrNotFound for a signature no row holds; the request with
// oauth2.ErrInactiveToken for a row that is no longer live; and the row's own decode error, which
// never wraps oauth2.ErrNotFound (hydrate), for a row the store cannot read back.
type TokenSession struct {
	Request oauth2.Requester
	Err     error
}

// maxTokenDecoders is the most goroutines one GetAccessTokenSessions call decodes its rows on.
const maxTokenDecoders = 8

// GetAccessTokenSessions is GetAccessTokenSession for each of signatures, in one statement: an
// array parameter read with its ordinality, joined to the same read of each signature
// (accessTokenRow), so the rows of both tables and each liveness rule are the ones a single
// token's read reads. Its answer holds one TokenSession for each signature, at the signature's
// position, each row decoded into a session of its own (newSession, called once a row, on the
// caller's goroutine) through the store's one decode (tokenOf), and a row that does not decode is
// that position's own error.
//
// The rows are decoded while the statement is still read, on min(GOMAXPROCS, maxTokenDecoders)
// goroutines, and on no more than there are signatures: one after another, the decode of a call of
// 21,700 tokens took about half a second of CPU. The read hands each row on through a channel that
// holds one row per goroutine, so a call holds few undecoded rows at once however many it reads.
// The statement answers a position with one row at most (its ordinality, and the read's limit 1),
// and the read refuses a position it was already given, so each goroutine writes only the
// TokenSession of the row it took, and no decode writes what another reads: the row's bytes are
// its own copy (pgx copies a jsonb value it scans into a []byte), tokenOf allocates the request
// and the storedRequest it fills, the session is that row's own (newSession), and GetClient builds
// each client afresh from the types ExchangeTypes set before the provider served. No HTTP server
// recovers a panic on these goroutines, so each decode recovers its own (decodeTokenRow): a decode
// that panics is its own position's error, and every other position keeps its answer.
//
// A failure of the statement itself, of reading a row (rows.Scan, rows.Err), or a position the
// statement could not have answered or answered twice, is its error, with no answer: a reader that
// sent many tokens learns of none rather than of some. It returns, either way, only once every
// goroutine has ended.
func (s *Store) GetAccessTokenSessions(ctx context.Context, signatures []string, newSession func() oauth2.Session) ([]TokenSession, error) {
	read := make([]TokenSession, len(signatures))
	for i := range read {
		read[i].Err = oauth2.ErrNotFound
	}
	if len(signatures) == 0 {
		return read, nil
	}
	var both pgx.Batch
	both.Queue(findByKeys)
	both.Queue(`select t.position, state.request, state.active, state.origin
		from unnest($1::text[]) with ordinality as t(signature, position)
		cross join lateral (`+accessTokenRow("t.signature")+` limit 1) state`, signatures).Query(func(rows pgx.Rows) error {
		decoders := min(runtime.GOMAXPROCS(0), maxTokenDecoders, len(signatures))
		undecoded := make(chan tokenRow, decoders)
		var decoding sync.WaitGroup
		for range decoders {
			decoding.Go(func() {
				for row := range undecoded {
					s.decodeTokenRow(ctx, row)
				}
			})
		}
		err := readTokenRows(rows, read, newSession, undecoded)
		decoding.Wait()
		return err
	})
	if err := s.db(ctx).SendBatch(ctx, &both).Close(); err != nil {
		return nil, fmt.Errorf("read token sessions: %w", err)
	}
	return read, nil
}

// tokenRow is one row of GetAccessTokenSessions's statement on its way to a decoder: the
// position's TokenSession it is decoded into, and the row and session it is decoded from.
type tokenRow struct {
	at      *TokenSession
	raw     []byte
	active  bool
	origin  *Origin
	session oauth2.Session
}

// decodeTokenRow decodes row into its position's TokenSession (tokenOf). It runs on one of
// GetAccessTokenSessions's goroutines, where no HTTP server recovers a panic, so it recovers its
// own: a decode that panics is that position's error, naming the panic's value, with no request,
// and wrapping no sentinel the library reads as an answer; the panic is logged once at ERROR with
// its stack.
func (s *Store) decodeTokenRow(ctx context.Context, row tokenRow) {
	defer func() {
		if p := recover(); p != nil {
			err := fmt.Errorf("decode stored OAuth request: the decode panicked: %v", p)
			slog.Error("broker: decoding a stored token row panicked", "error", err, "stack", string(debug.Stack()))
			row.at.Request, row.at.Err = nil, err
		}
	}()
	row.at.Request, row.at.Err = s.tokenOf(ctx, row.raw, row.active, row.origin, row.session)
}

// readTokenRows reads GetAccessTokenSessions's rows into undecoded, each with the TokenSession of
// its position in read and a session of newSession's, and closes undecoded once it stops: at the
// last row, or at the first failure, which is its error. A position it was already given is such a
// failure: two rows of one position would have two goroutines write one TokenSession.
func readTokenRows(rows pgx.Rows, read []TokenSession, newSession func() oauth2.Session, undecoded chan<- tokenRow) error {
	defer close(undecoded)
	given := make([]bool, len(read))
	for rows.Next() {
		var (
			position int64
			raw      []byte
			active   bool
			origin   *Origin
		)
		if err := rows.Scan(&position, &raw, &active, &origin); err != nil {
			return err
		}
		if position < 1 || position > int64(len(read)) {
			return fmt.Errorf("the statement answered position %d of %d signatures", position, len(read))
		}
		if given[position-1] {
			return fmt.Errorf("the statement answered position %d twice", position)
		}
		given[position-1] = true
		undecoded <- tokenRow{at: &read[position-1], raw: raw, active: active, origin: origin, session: newSession()}
	}
	return rows.Err()
}

func (s *Store) DeleteAccessTokenSession(ctx context.Context, signature string) error {
	if _, err := s.db(ctx).Exec(ctx, `with plain as (delete from oauth_access_tokens where signature = $1)
		delete from oauth_narrowed_access_tokens where signature = $1`, signature); err != nil {
		return fmt.Errorf("delete access token: %w", err)
	}
	return nil
}

// RevokeAccessToken ends the access tokens of a request and their connections at the hub (EndedRights).
func (s *Store) RevokeAccessToken(ctx context.Context, requestID string) error {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	if err := s.EndAccessTokens(ctx, requestID); err != nil {
		return err
	}
	if err := writeEndedRight(ctx, s.db(ctx), "token", requestID, "token_revoked"); err != nil {
		return err
	}
	return s.Commit(ctx)
}

// EndAccessTokens ends the access tokens of a request that never had a connection at the hub, so it leaves
// no ended right.
func (s *Store) EndAccessTokens(ctx context.Context, requestID string) error {
	if _, err := s.db(ctx).Exec(ctx, `with plain as (update oauth_access_tokens set active = false where request_id = $1 and active)
		update oauth_narrowed_access_tokens set active = false where request_id = $1 and active`, requestID); err != nil {
		return fmt.Errorf("end access tokens: %w", err)
	}
	return nil
}

func (s *Store) CreateRefreshTokenSession(ctx context.Context, signature string, accessSignature string, request oauth2.Requester) error {
	raw, session, credential, err := sessionJSON(request)
	if err != nil {
		return err
	}
	var access any
	if accessSignature != "" {
		access = accessSignature
	}
	return s.issuerWrite(ctx, func(ctx context.Context, signer string) error {
		_, err := s.db(ctx).Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, access_signature, credential_id, request, expires_at, signer_key_id)
			values ($1, $2, $3, $4, $5, $6, $7)`, signature, request.GetID(), access, credential, raw, expiry(session, oauth2.RefreshToken), signer)
		if err != nil {
			return fmt.Errorf("store refresh token: %w", err)
		}
		return nil
	})
}

func (s *Store) GetRefreshTokenSession(ctx context.Context, signature string, session oauth2.Session) (oauth2.Requester, error) {
	return s.getToken(ctx, `select request, active and (grace_until is null or grace_until >= now()), null::jsonb
		from oauth_refresh_tokens where signature = $1`, signature, session)
}

func (s *Store) getToken(ctx context.Context, query, signature string, session oauth2.Session) (oauth2.Requester, error) {
	var (
		raw    []byte
		active bool
		origin *Origin
	)
	err := ReadByKey(ctx, s.db(ctx), query, signature, &raw, &active, &origin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oauth2.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read token session: %w", err)
	}
	return s.tokenOf(ctx, raw, active, origin, session)
}

// tokenOf decodes one token row and applies its liveness result. Both scalar and batch reads
// hydrate before testing active, so an unreadable stored row is never reported as inactive.
func (s *Store) tokenOf(ctx context.Context, raw []byte, active bool, origin *Origin, session oauth2.Session) (oauth2.Requester, error) {
	request := oauth2.NewRequest()
	if err := s.hydrate(ctx, raw, session, &storedRequest{Request: request}); err != nil {
		return nil, err
	}
	if exchanged, ok := session.(*ExchangeSession); ok && origin != nil {
		exchanged.Origin = *origin
	}
	if !active {
		return request, oauth2.ErrInactiveToken
	}
	return request, nil
}

// DeleteRefreshTokenSession is the library's first step once a used refresh token comes again. It locks
// the token's login before it deletes the token, since each end of a login takes them in that order, and
// RevokeRefreshToken, the library's next step, ends the login.
func (s *Store) DeleteRefreshTokenSession(ctx context.Context, signature string) error {
	if _, err := s.db(ctx).Exec(ctx, `select 1 from launcher_credentials
		where id = (select credential_id from oauth_refresh_tokens where signature = $1) for no key update`, signature); err != nil {
		return fmt.Errorf("lock the refresh token's login: %w", err)
	}
	if _, err := s.db(ctx).Exec(ctx, `delete from oauth_refresh_tokens where signature = $1`, signature); err != nil {
		return fmt.Errorf("delete refresh token: %w", err)
	}
	return nil
}

const (
	refreshFamilyEndOtherBranches = `update oauth_refresh_tokens set active = false where request_id = $1 and signature <> $2 and active`
	refreshFamilyCredentials      = `select distinct credential_id::text from oauth_refresh_tokens where request_id = $1 and credential_id is not null`
	refreshFamilyRevoke           = `update oauth_refresh_tokens set active = false where request_id = $1 and active`
)

func (s *Store) RotateRefreshToken(ctx context.Context, requestID string, signature string) error {
	return s.issuerWrite(ctx, func(ctx context.Context, _ string) error {
		var again bool
		err := s.db(ctx).QueryRow(ctx, `select grace_until is not null from oauth_refresh_tokens where signature = $1 for update`, signature).Scan(&again)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("rotate refresh token: %w", err)
		}
		if again {
			if _, err := s.db(ctx).Exec(ctx, refreshFamilyEndOtherBranches, requestID, signature); err != nil {
				return fmt.Errorf("end the earlier redemption's branch: %w", err)
			}
		}
		if _, err := s.db(ctx).Exec(ctx, `update oauth_refresh_tokens set grace_until = coalesce(grace_until, now() + make_interval(secs => $2))
			where signature = $1`, signature, refreshGrace.Seconds()); err != nil {
			return fmt.Errorf("rotate refresh token: %w", err)
		}
		return s.EndAccessTokens(ctx, requestID)
	})
}

func (s *Store) RevokeRefreshToken(ctx context.Context, requestID string) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	if s.Reused == nil {
		return errors.New("oauthstore: a reused refresh token's credential has no Reused step to end it")
	}
	rows, err := state.tx.Query(ctx, refreshFamilyCredentials, requestID)
	if err != nil {
		return fmt.Errorf("read a reused family's credential: %w", err)
	}
	credentials, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read a reused family's credential: %w", err)
	}
	for _, credentialID := range credentials {
		if err := s.Reused(ctx, state.tx, credentialID); err != nil {
			return fmt.Errorf("end a reused family's credential: %w", err)
		}
	}
	if _, err := state.tx.Exec(ctx, refreshFamilyRevoke, requestID); err != nil {
		return fmt.Errorf("revoke refresh tokens: %w", err)
	}
	return nil
}

var ErrCredentialEnded = errors.New("oauthstore: the launcher credential is revoked or past its expiry")

func LockCredential(ctx context.Context, credentialID string) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	var one int
	err = state.tx.QueryRow(ctx, `select 1 from launcher_credentials
		where id = $1 and revoked_at is null and expires_at > clock_timestamp() for no key update`, credentialID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCredentialEnded
	}
	if err != nil {
		return fmt.Errorf("lock the launcher credential: %w", err)
	}
	return nil
}

var ErrNoCredentialHeld = errors.New("oauthstore: the subject holds no launcher credential")

func LockHeldCredential(ctx context.Context, subject string) (string, error) {
	state, err := txOf(ctx)
	if err != nil {
		return "", err
	}
	var id string
	err = state.tx.QueryRow(ctx, `select id::text from launcher_credentials
		where subject = $1 and pod_uid is null and revoked_at is null`, subject).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoCredentialHeld
	}
	if err != nil {
		return "", fmt.Errorf("find the subject's launcher credential: %w", err)
	}
	if err := LockCredential(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// LockKey keeps each other request that binds a login or a read token to the key waiting until the
// transaction of db ends. A request that makes a login takes it before the lock of any login.
func LockKey(ctx context.Context, db Querier, thumbprint string) error {
	if _, err := db.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('launcher-key ' || $1, 0))`, thumbprint); err != nil {
		return fmt.Errorf("lock the key %s: %w", thumbprint, err)
	}
	return nil
}

func keyHoldsLauncherCredential(ctx context.Context, db Querier, thumbprint string) (bool, error) {
	if err := LockKey(ctx, db, thumbprint); err != nil {
		return false, err
	}
	var held bool
	if err := db.QueryRow(ctx, `select exists (select 1 from launcher_credentials
		where key_thumbprint = $1 and revoked_at is null and expires_at > now())`, thumbprint).Scan(&held); err != nil {
		return false, fmt.Errorf("read the launcher credentials of key %s: %w", thumbprint, err)
	}
	return held, nil
}

func KeyHoldsReadToken(ctx context.Context, db Querier, thumbprint string) (bool, error) {
	if err := LockKey(ctx, db, thumbprint); err != nil {
		return false, err
	}
	var held bool
	if err := db.QueryRow(ctx, `select exists (select 1 from oauth_narrowed_access_tokens n
			where n.jwk_thumbprint = $1 and n.active and n.expires_at > now())
		or exists (select 1 from oauth_access_tokens
			where (request #>> '{session,jwk_thumbprint}') = $1 and active
				and (request #>> '{session,extra,project_scope}') = 'none' and expires_at > now())`, thumbprint).Scan(&held); err != nil {
		return false, fmt.Errorf("read the read tokens of key %s: %w", thumbprint, err)
	}
	return held, nil
}

func EndCredential(ctx context.Context, tx pgx.Tx, credentialID string) (int, error) {
	if _, err := tx.Exec(ctx, `update oauth_refresh_tokens set active = false where credential_id = $1 and active`, credentialID); err != nil {
		return 0, fmt.Errorf("end the credential's refresh tokens: %w", err)
	}
	tag, err := tx.Exec(ctx, EndTokensSQL(`credential_id = $1`), credentialID)
	if err != nil {
		return 0, fmt.Errorf("end the credential's access tokens: %w", err)
	}
	if err := writeEndedCredential(ctx, tx, credentialID, "credential_revoked"); err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// RetireCredentialTokens ends the access tokens of credentials and leaves their rows to the sweep, since a
// later loss names a token by its row. It deletes the refresh tokens: one that has only ended counts as
// reused when it comes again, and revokes the login. Connections can stand on a credential that still runs or
// that had an active token, so those are the ended rights.
func RetireCredentialTokens(ctx context.Context, tx pgx.Tx, credentials []uuid.UUID) error {
	if _, err := tx.Exec(ctx, `delete from oauth_refresh_tokens where credential_id = any($1)`, credentials); err != nil {
		return fmt.Errorf("delete the credentials' refresh tokens: %w", err)
	}
	if _, err := tx.Exec(ctx, `with ended as (`+EndTokensSQL(`credential_id = any($1)`)+` returning t.credential_id)
		insert into ended_rights (kind, record, cause)
		select 'credential', id::text, 'credential_retired' from launcher_credentials
			where id = any($1) and (expires_at > now() or id in (select credential_id from ended)) order by id`, credentials); err != nil {
		return fmt.Errorf("end the credentials' access tokens: %w", err)
	}
	return nil
}

const jtiRetentionMargin = time.Minute

const maxStoredProofKey = 2048

func (s *Store) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, exp time.Time) (bool, error) {
	if holdsControl(jti) || len(jti)+len(htu) > maxStoredProofKey {
		return false, ErrUnstorableText
	}
	var recorded bool
	err := s.db(ctx).QueryRow(ctx, `insert into oauth_dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		where oauth_dpop_proofs.expires_at <= now()
		returning true`, jti, htu, exp.Add(jtiRetentionMargin)).Scan(&recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("record DPoP proof: %w", err)
	}
	return false, nil
}

func (s *Store) CreateDPoPNonce(ctx context.Context, nonce string, exp time.Time) error {
	if _, err := s.db(ctx).Exec(ctx, `insert into oauth_dpop_nonces (nonce, expires_at) values ($1, $2)
		on conflict (nonce) do update set expires_at = excluded.expires_at`, nonce, exp); err != nil {
		return fmt.Errorf("store DPoP nonce: %w", err)
	}
	return nil
}

func (s *Store) IsDPoPNonceValid(ctx context.Context, nonce string) (bool, error) {
	var valid bool
	err := s.db(ctx).QueryRow(ctx, `select expires_at > now() from oauth_dpop_nonces where nonce = $1`, nonce).Scan(&valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read DPoP nonce: %w", err)
	}
	return valid, nil
}

func (s *Store) Secret(ctx context.Context) ([]byte, error) {
	secret, err := s.issuerSigner(ctx)
	if err == nil {
		return secret, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the OAuth issuer signer: %w", err)
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, fmt.Errorf("generate OAuth provider secret: %w", err)
	}
	if err := s.storeProviderSecret(ctx, fresh); err != nil {
		return nil, fmt.Errorf("store OAuth provider secret: %w", err)
	}
	if secret, err = s.issuerSigner(ctx); err != nil {
		return nil, fmt.Errorf("read the OAuth issuer signer: %w", err)
	}
	return secret, nil
}

func (s *Store) storeProviderSecret(ctx context.Context, secret []byte) error {
	const insert = `insert into oauth_provider_secret (secret) values ($1) on conflict do nothing`
	if tx, ok := TxFrom(ctx); ok {
		_, err := tx.Exec(ctx, insert, secret)
		return err
	}
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insert, secret)
		return err
	})
}
