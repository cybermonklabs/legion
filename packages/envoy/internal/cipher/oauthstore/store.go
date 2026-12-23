package oauthstore

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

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

// selects its batch by primary key through 0016's, 0018's, 0021's, 0042's or 0070's *_expires
// index, 0046's approve_grants_expires or 0052's result_grants_expires, on the predicate it sweeps
// by, oldest first, so a table of mostly live rows is never read whole.
var sweepStatements = []struct{ what, sql string }{
	{"device codes", `delete from oauth_device_codes where signature in (select signature from oauth_device_codes
		where expires_at < now() - interval '1 hour' order by expires_at limit $1)`},
	{"DPoP proofs", `delete from oauth_dpop_proofs where (jti, htu) in (select jti, htu from oauth_dpop_proofs
		where expires_at <= now() order by expires_at limit $1)`},
	{"DPoP nonces", `delete from oauth_dpop_nonces where nonce in (select nonce from oauth_dpop_nonces
		where expires_at <= now() order by expires_at limit $1)`},
	{"access tokens", `delete from oauth_access_tokens where signature in (select signature from oauth_access_tokens
		where expires_at <= now() order by expires_at limit $1)`},
	{"narrowed access tokens", `delete from oauth_narrowed_access_tokens where signature in (select signature from oauth_narrowed_access_tokens
		where expires_at <= now() order by expires_at limit $1)`},
	{"session bindings", `delete from oauth_session_bindings where session in (select session from oauth_session_bindings
		where expires_at <= now() order by expires_at limit $1)`},
	{"exchanged JWT ids", `delete from oauth_exchange_jtis where jti in (select jti from oauth_exchange_jtis
		where expires_at <= now() order by expires_at limit $1)`},
	{"pod session registrations", `delete from oauth_pod_sessions where (pod_uid, session) in (select pod_uid, session from oauth_pod_sessions
		where expires_at <= now() order by expires_at limit $1)`},
	{"pane session registrations", `delete from oauth_pane_sessions where (machine, session) in (select machine, session from oauth_pane_sessions
		where expires_at <= now() order by expires_at limit $1)`},
	{"result grants", `delete from result_grants where id in (select id from result_grants
		where expires_at <= now() order by expires_at limit $1)`},
	{"approve grants", `delete from approve_grants where id in (select id from approve_grants
		where expires_at <= now() order by expires_at limit $1)`},
}

const sweepRefreshCandidates = `select signature, expires_at from oauth_refresh_tokens
	where (expires_at, signature) > ($2, $3) order by expires_at, signature limit $1`

const sweepRefreshDelete = `delete from oauth_refresh_tokens t where signature = any($1)
	and (not t.active or t.expires_at <= now() or t.grace_until < now())
	and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
		and coalesce(r.grace_until, 'infinity') >= now() and r.active and r.expires_at > now())`

type sweepCursor struct {
	expiresAt time.Time
	signature string
}

func (s *Store) Sweep(ctx context.Context) error {
	db := s.db(ctx)
	for _, q := range sweepStatements {
		for range sweepMaxBatches {
			tag, err := db.Exec(ctx, q.sql, sweepBatch)
			if err != nil {
				return fmt.Errorf("sweep %s: %w", q.what, err)
			}
			if tag.RowsAffected() < int64(sweepBatch) {
				break
			}
		}
	}
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	for range sweepMaxBatches {
		rows, err := db.Query(ctx, sweepRefreshCandidates, sweepBatch, s.sweepAt.expiresAt, s.sweepAt.signature)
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
			if _, err := db.Exec(ctx, sweepRefreshDelete, signatures); err != nil {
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
	pool *pgxpool.Pool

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

func New(db *pgxpool.Pool) *Store {
	return &Store{pool: db}
}

type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type txKey struct{}

type txState struct {
	tx    pgx.Tx
	owned bool
}

func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, txState{tx: tx})
}

func TxFrom(ctx context.Context) (pgx.Tx, bool) {
	state, ok := ctx.Value(txKey{}).(txState)
	return state.tx, ok
}

func (s *Store) db(ctx context.Context) Querier {
	if state, ok := ctx.Value(txKey{}).(txState); ok {
		return state.tx
	}
	return s.pool
}

func (s *Store) BeginTX(ctx context.Context) (context.Context, error) {
	if state, ok := ctx.Value(txKey{}).(txState); ok {
		return context.WithValue(ctx, txKey{}, txState{tx: state.tx}), nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ctx, fmt.Errorf("begin OAuth storage transaction: %w", err)
	}
	return context.WithValue(ctx, txKey{}, txState{tx: tx, owned: true}), nil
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
		return fmt.Errorf("decode stored OAuth request: %w", err)
	}
	client, err := s.GetClient(ctx, stored.ClientID)
	if err != nil {
		return fmt.Errorf("stored OAuth request names client %q, which the provider does not register (%v)", stored.ClientID, err)
	}
	stored.Client = client
	return nil
}

func credentialOf(request oauth2.Requester, session *oauth2.DefaultSession) (string, error) {
	if id, ok := session.Extra[oauthwire.ExtraCredentialID].(string); ok && id != "" {
		return id, nil
	}
	if client := request.GetClient(); client == nil || client.GetID() != oauthwire.ClientID {
		return "", nil
	}
	return "", fmt.Errorf("oauthstore: a machine login's token session has %s %#v, want a credential id", oauthwire.ExtraCredentialID, session.Extra[oauthwire.ExtraCredentialID])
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
	_, err = s.db(ctx).Exec(ctx, `insert into oauth_device_codes (signature, user_code_signature, request, status, expires_at)
		values ($1, $2, $3, $4, $5)`,
		signature, request.GetUserCodeSignature(), raw, int(request.GetStatus()), expiry(session, oauth2.DeviceCode))
	if err != nil {
		return fmt.Errorf("store device code: %w", err)
	}
	return nil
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
	_, err = s.db(ctx).Exec(ctx, `update oauth_device_codes set
		user_code_signature = case when status = $6 then $2 else user_code_signature end,
		request = case when status = $6 then $3 else request || jsonb_build_object('last_checked', $7::jsonb) end,
		expires_at = case when status = $6 then $5 else expires_at end,
		status = case when status = $6 then $4 else status end
		where signature = $1`,
		signature, request.GetUserCodeSignature(), raw, int(request.GetStatus()), expiry(session, oauth2.DeviceCode),
		int(oauth2.DeviceAuthorizeStatusNew), lastChecked)
	if err != nil {
		return fmt.Errorf("update device code: %w", err)
	}
	return nil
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
	if !request.GetGrantedScopes().Has(oauthwire.ScopeRead) {
		return s.insertAccessToken(ctx, signature, request)
	}
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return fmt.Errorf("store read token: %w", err)
	}
	defer s.Rollback(ctx)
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
		err = s.insertNarrowedToken(ctx, signature, request, session)
	} else {
		err = s.insertAccessToken(ctx, signature, request)
	}
	if err != nil {
		return err
	}
	if err := s.Commit(ctx); err != nil {
		return fmt.Errorf("store read token: %w", err)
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

func (s *Store) insertAccessToken(ctx context.Context, signature string, request oauth2.Requester) error {
	raw, session, credential, err := sessionJSON(request)
	if err != nil {
		return err
	}
	_, err = s.db(ctx).Exec(ctx, `insert into oauth_access_tokens (signature, request_id, credential_id, request, expires_at)
		values ($1, $2, $3, $4, $5)`, signature, request.GetID(), credential, raw, expiry(session, oauth2.AccessToken))
	if err != nil {
		return fmt.Errorf("store access token: %w", err)
	}
	return nil
}

func (s *Store) insertNarrowedToken(ctx context.Context, signature string, request oauth2.Requester, session *oauth2.DefaultSession) error {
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
	var named any
	if credential != "" {
		named = credential
	}
	_, err = s.db(ctx).Exec(ctx, `insert into oauth_narrowed_access_tokens
		(signature, request_id, credential_id, request, expires_at, subject_signature, jwk_thumbprint)
		values ($1, $2, $3, $4, $5, $6, $7)`,
		signature, request.GetID(), named, raw, expiry(session, oauth2.AccessToken), subject, session.GetDPoPJWKThumbprint())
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

const NarrowedLive = `n.active and n.expires_at > now()
	and (n.credential_id is null or exists (select 1 from launcher_credentials c
		where c.id = n.credential_id and c.revoked_at is null and c.expires_at > now()))
	and (n.subject_signature is null or exists (select 1 from oauth_access_tokens subject
		where subject.signature = n.subject_signature and subject.active and subject.expires_at > now()))`

func (s *Store) GetAccessTokenSession(ctx context.Context, signature string, session oauth2.Session) (oauth2.Requester, error) {
	return s.getToken(ctx, `select request, active from oauth_access_tokens where signature = $1
		union all
		select n.request, `+NarrowedLive+` from oauth_narrowed_access_tokens n where n.signature = $1`, signature, session)
}

func (s *Store) DeleteAccessTokenSession(ctx context.Context, signature string) error {
	if _, err := s.db(ctx).Exec(ctx, `with plain as (delete from oauth_access_tokens where signature = $1)
		delete from oauth_narrowed_access_tokens where signature = $1`, signature); err != nil {
		return fmt.Errorf("delete access token: %w", err)
	}
	return nil
}

func (s *Store) RevokeAccessToken(ctx context.Context, requestID string) error {
	if _, err := s.db(ctx).Exec(ctx, `with plain as (update oauth_access_tokens set active = false where request_id = $1 and active)
		update oauth_narrowed_access_tokens set active = false where request_id = $1 and active`, requestID); err != nil {
		return fmt.Errorf("revoke access tokens: %w", err)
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
	_, err = s.db(ctx).Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, access_signature, credential_id, request, expires_at)
		values ($1, $2, $3, $4, $5, $6)`, signature, request.GetID(), access, credential, raw, expiry(session, oauth2.RefreshToken))
	if err != nil {
		return fmt.Errorf("store refresh token: %w", err)
	}
	return nil
}

func (s *Store) GetRefreshTokenSession(ctx context.Context, signature string, session oauth2.Session) (oauth2.Requester, error) {
	return s.getToken(ctx, `select request, active and (grace_until is null or grace_until >= now())
		from oauth_refresh_tokens where signature = $1`, signature, session)
}

func (s *Store) getToken(ctx context.Context, query, signature string, session oauth2.Session) (oauth2.Requester, error) {
	var (
		raw    []byte
		active bool
	)
	err := s.db(ctx).QueryRow(ctx, query, signature).Scan(&raw, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oauth2.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read token session: %w", err)
	}
	request := oauth2.NewRequest()
	if err := s.hydrate(ctx, raw, session, &storedRequest{Request: request}); err != nil {
		return nil, err
	}
	if !active {
		return request, oauth2.ErrInactiveToken
	}
	return request, nil
}

func (s *Store) DeleteRefreshTokenSession(ctx context.Context, signature string) error {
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
	return s.RevokeAccessToken(ctx, requestID)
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

func lockKey(ctx context.Context, db Querier, thumbprint string) error {
	if _, err := db.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('launcher-key ' || $1, 0))`, thumbprint); err != nil {
		return fmt.Errorf("lock the key %s: %w", thumbprint, err)
	}
	return nil
}

func keyHoldsLauncherCredential(ctx context.Context, db Querier, thumbprint string) (bool, error) {
	if err := lockKey(ctx, db, thumbprint); err != nil {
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
	if err := lockKey(ctx, db, thumbprint); err != nil {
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
	tag, err := tx.Exec(ctx, `update oauth_access_tokens set active = false where credential_id = $1 and active`, credentialID)
	if err != nil {
		return 0, fmt.Errorf("end the credential's access tokens: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func DeleteCredentialTokens(ctx context.Context, tx pgx.Tx, credentialID string) error {
	if _, err := tx.Exec(ctx, `delete from oauth_refresh_tokens where credential_id = $1`, credentialID); err != nil {
		return fmt.Errorf("delete the credential's refresh tokens: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from oauth_access_tokens where credential_id = $1`, credentialID); err != nil {
		return fmt.Errorf("delete the credential's access tokens: %w", err)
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
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, fmt.Errorf("generate OAuth provider secret: %w", err)
	}
	db := s.db(ctx)
	if _, err := db.Exec(ctx, `insert into oauth_provider_secret (secret) values ($1) on conflict do nothing`, fresh); err != nil {
		return nil, fmt.Errorf("store OAuth provider secret: %w", err)
	}
	var secret []byte
	if err := db.QueryRow(ctx, `select secret from oauth_provider_secret`).Scan(&secret); err != nil {
		return nil, fmt.Errorf("read OAuth provider secret: %w", err)
	}
	return secret, nil
}
