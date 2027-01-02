package oauthstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// initialIssuerKey is the id migration 0071 gives the broker's original secret: the key of every
// credential row written before that migration, and of every row a broker build before it writes,
// since such a build leaves signer_key_id to its default.
const initialIssuerKey = "initial"

// issuerRefreshInterval is the snapshot age at which a request that pins the ring also starts a
// reload of it in the background. Every age counts from the start of the primary read that made
// the snapshot.
const issuerRefreshInterval = 30 * time.Second

// issuerMaxAge is the snapshot age at which no request uses the snapshot: the request waits for a
// new read instead, or is answered *IssuerUnavailableError. It is below IssuerActivationDelay, so
// a broker that keeps serving holds a staged key as a verification key before a peer signs with
// it. That is the usual case only: a paused broker resumes with an over-age snapshot, and the
// generation fence, not this timer, keeps it from storing a credential signed by a superseded
// key.
const issuerMaxAge = 60 * time.Second

// IssuerActivationDelay is how long after it was added a staged key may first be activated
// (AddIssuerKey, ActivateIssuerKey): 2 minutes, past issuerMaxAge, so a broker that keeps serving
// has read the key into its ring before a peer signs with it.
const IssuerActivationDelay = 2 * time.Minute

// issuerRetryInterval spaces the background reloads of a snapshot that is still usable, so a
// failing primary costs one ring read in each interval and not one for each request.
const issuerRetryInterval = 5 * time.Second

// IssuerUnavailableError is PinIssuer's answer when it holds no snapshot of the issuer ring
// younger than issuerMaxAge and could not read one: the primary read failed, finished at or past
// that age, or was still running when the caller's context ended. Every caller answers it as the
// broker being unavailable before the OAuth library sees a token, since the library answers a
// failing key getter as an inactive or invalid token.
type IssuerUnavailableError struct {
	Cause error
}

func (e *IssuerUnavailableError) Error() string {
	return fmt.Sprintf("oauthstore: no snapshot of the issuer key ring younger than %d s could be read from the primary: %s",
		issuerMaxAge/time.Second, e.Cause)
}

func (e *IssuerUnavailableError) Unwrap() error { return e.Cause }

// IssuerGenerationError refuses an issuance that could not be shown to sign with the committed
// issuer key, and the transaction that wrote it stored nothing. Stale says why: a key was
// activated after the request pinned its signer, so the signer it pinned is no longer the
// committed one. Otherwise the database refused the write's transaction as a serialization failure
// (SQLSTATE 40001), which a transaction meets that read the generation before an activation it
// then waited behind. The caller answers a server error either way, and its client starts a new
// request with a new DPoP proof. The request itself never retries, since its proof is spent.
type IssuerGenerationError struct {
	Stale bool
	Cause error
}

func (e *IssuerGenerationError) Error() string {
	if e.Stale {
		return "oauthstore: the issuer key changed after this request chose its signer, and the request stored nothing: " + e.Cause.Error()
	}
	return "oauthstore: the database refused the issuance as a serialization failure, and the request stored nothing: " + e.Cause.Error()
}

func (e *IssuerGenerationError) Unwrap() error { return e.Cause }

// ErrIssuerNotPinned is a credential written, or a token generated or checked, under a context
// that carries no ring snapshot of this store: a caller that did not call PinIssuer first. It is a
// defect of that caller, not a state of the ring.
var ErrIssuerNotPinned = errors.New("oauthstore: no snapshot of this store's issuer key ring was pinned for the operation (Store.PinIssuer)")

// retryable is err as an *IssuerGenerationError when the database refused its transaction as a
// serialization failure, and err itself otherwise.
func retryable(err error) error {
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) && pgerr.Code == "40001" {
		return &IssuerGenerationError{Cause: err}
	}
	return err
}

// issuerKey is one key of the ring: its id and its secret, whose first 32 bytes key the library's
// HMAC-SHA512/256.
type issuerKey struct {
	id     string
	secret []byte
}

// issuerSnapshot is one read of the ring, never changed once read: the committed generation and
// its signer; every key that still verifies (the signer, each key staged after it and each key it
// replaced that is still verifying); the secrets of all but the signer, in the order the library
// tries them; and the start of the read, with the monotonic clock reading time.Now gives it. Its
// age counts from that start and never from the read's end, so a slow read does not make what it
// read seem newer than it is.
type issuerSnapshot struct {
	store      *Store
	generation int64
	signer     issuerKey
	retained   []issuerKey
	rotated    [][]byte
	readAt     time.Time
}

// issuerRing is a store's copy of the committed ring. mu guards snapshot, reading and tried, and
// no one holds it across a database read. now and read are set before the ring's first read and
// never change after it, so they are read without mu.
type issuerRing struct {
	mu sync.Mutex
	// snapshot is the last snapshot a read made, nil before the first and after this store
	// changed the ring itself (dropIssuer).
	snapshot *issuerSnapshot
	// reading is the one read in flight, nil when none is.
	reading *issuerRead
	// tried is when the last read started.
	tried time.Time
	// now and read are test seams: the clock that snapshot ages are counted on, and a step each
	// read runs before its statement, whose error fails the read (export_test.go).
	now  func() time.Time
	read func(context.Context) error
}

// issuerRead is one primary read of the ring, which every request that waits for it shares. done
// closes once snapshot or err is set.
type issuerRead struct {
	done     chan struct{}
	snapshot *issuerSnapshot
	err      error
}

type issuerContextKey struct{}

// PinIssuer returns ctx carrying this store's snapshot of the issuer ring: the signer of every
// token and code generated under ctx, and the keys a presented one is verified against. Each entry
// that issues or verifies calls it once, before the library reads a key, and every credential
// write under ctx checks that signer against the committed generation (fenceIssuer). A ctx that
// already carries this store's snapshot is returned as it is, so one operation keeps one signer.
//
// A snapshot younger than issuerMaxAge is used at once, and the caller never waits for a read.
// From issuerRefreshInterval on, such a call also starts a reload in the background: one at a
// time, and no sooner than issuerRetryInterval after the last one started. With no snapshot, or
// one at or past issuerMaxAge, the caller waits for the read in flight, starting it if none is, for
// as long as ctx lasts. A failed read, a read that ends at or past issuerMaxAge, and the end of
// ctx are each *IssuerUnavailableError.
func (s *Store) PinIssuer(ctx context.Context) (context.Context, error) {
	if held, ok := ctx.Value(issuerContextKey{}).(*issuerSnapshot); ok && held.store == s {
		return ctx, nil
	}
	snapshot, err := s.currentIssuer(ctx)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, issuerContextKey{}, snapshot), nil
}

// currentIssuer is the snapshot PinIssuer pins, by the rules PinIssuer states.
func (s *Store) currentIssuer(ctx context.Context) (*issuerSnapshot, error) {
	r := &s.issuers
	r.mu.Lock()
	now := s.issuerNow()
	if snapshot := r.snapshot; snapshot != nil && now.Sub(snapshot.readAt) < issuerMaxAge {
		if now.Sub(snapshot.readAt) >= issuerRefreshInterval && r.reading == nil && now.Sub(r.tried) >= issuerRetryInterval {
			s.startIssuerRead(now)
		}
		r.mu.Unlock()
		return snapshot, nil
	}
	read := r.reading
	if read == nil {
		read = s.startIssuerRead(now)
	}
	r.mu.Unlock()
	select {
	case <-read.done:
	case <-ctx.Done():
		return nil, &IssuerUnavailableError{Cause: fmt.Errorf("the request ended while it waited for the ring read: %w", context.Cause(ctx))}
	}
	if read.err != nil {
		return nil, &IssuerUnavailableError{Cause: read.err}
	}
	if s.issuerNow().Sub(read.snapshot.readAt) >= issuerMaxAge {
		return nil, &IssuerUnavailableError{Cause: errors.New("the ring read the request waited for is past the maximum age")}
	}
	return read.snapshot, nil
}

// startIssuerRead starts the ring's read at started, in a goroutine of its own, and returns it.
// The caller holds s.issuers.mu. The read is bounded by issuerMaxAge and by no caller's context: a
// read that runs that long can make no snapshot young enough to use, and each caller that waits
// for it waits only as long as its own context lasts.
func (s *Store) startIssuerRead(started time.Time) *issuerRead {
	read := &issuerRead{done: make(chan struct{})}
	s.issuers.reading, s.issuers.tried = read, started
	go s.runIssuerRead(read, started)
	return read
}

// runIssuerRead runs read, which started at started, and publishes what it read. What it read
// becomes the store's snapshot only while read is still the read in flight: a read dropIssuer
// detached may have read the ring before the change dropIssuer was called for, so it answers its
// own waiters and stores nothing.
func (s *Store) runIssuerRead(read *issuerRead, started time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), issuerMaxAge)
	snapshot, err := s.readIssuerSnapshot(ctx)
	cancel()
	r := &s.issuers
	r.mu.Lock()
	if err == nil && s.issuerNow().Sub(started) >= issuerMaxAge {
		err = errors.New("the primary read of the ring finished at or past the maximum snapshot age")
	}
	if err == nil {
		snapshot.store, snapshot.readAt = s, started
	} else {
		snapshot = nil
	}
	if r.reading == read {
		r.reading = nil
		if snapshot != nil {
			r.snapshot = snapshot
		}
	}
	r.mu.Unlock()
	read.snapshot, read.err = snapshot, err
	close(read.done)
}

// reloadIssuer starts a read of the ring now, for a write whose fence found a newer generation
// committed than stale, the snapshot it pinned, holds: every write under stale fails the same way
// until a read replaces it, so this read does not wait for issuerRefreshInterval. It starts nothing
// while a read is in flight, or once another read has replaced stale. Requests go on with the
// snapshot they hold until the read completes, and none of them waits for it.
func (s *Store) reloadIssuer(stale *issuerSnapshot) {
	r := &s.issuers
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snapshot == stale && r.reading == nil {
		s.startIssuerRead(s.issuerNow())
	}
}

// dropIssuer discards this store's snapshot, and the read in flight, after this store itself
// committed a change of the ring (ActivateIssuerKey, RetireIssuerKeys), so its next request reads
// the ring as that change left it.
func (s *Store) dropIssuer() {
	r := &s.issuers
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot, r.reading = nil, nil
}

func (s *Store) issuerNow() time.Time {
	if s.issuers.now != nil {
		return s.issuers.now()
	}
	return time.Now()
}

// readIssuerSnapshot reads the committed generation and every key that still verifies in one statement,
// and never from a transaction a caller holds. It always goes over the connections for short reads
// (Beside): each sign-in at the hub waits for it once the snapshot is too old, whoever started it.
func (s *Store) readIssuerSnapshot(ctx context.Context) (*issuerSnapshot, error) {
	if s.issuers.read != nil {
		if err := s.issuers.read(ctx); err != nil {
			return nil, err
		}
	}
	pool, err := s.besides(Beside.ForShortReads)
	if err != nil {
		return nil, fmt.Errorf("read the issuer key ring: %w", err)
	}
	rows, err := pool.Query(ctx, `select g.generation, g.signer_key_id, k.id, k.secret
		from oauth_issuer_generation g cross join oauth_issuer_keys k
		where k.state <> 'retired' and k.secret is not null order by k.id`)
	if err != nil {
		return nil, fmt.Errorf("read the issuer key ring: %w", err)
	}
	defer rows.Close()
	snapshot := &issuerSnapshot{}
	for rows.Next() {
		var signer string
		var key issuerKey
		if err := rows.Scan(&snapshot.generation, &signer, &key.id, &key.secret); err != nil {
			return nil, fmt.Errorf("read the issuer key ring: %w", err)
		}
		if len(key.secret) < 32 {
			return nil, fmt.Errorf("read the issuer key ring: key %s holds %d bytes, fewer than 32", key.id, len(key.secret))
		}
		snapshot.retained = append(snapshot.retained, key)
		if key.id == signer {
			snapshot.signer = key
		} else {
			snapshot.rotated = append(snapshot.rotated, key.secret)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the issuer key ring: %w", err)
	}
	if snapshot.signer.id == "" {
		return nil, errors.New("read the issuer key ring: it has no committed signer yet (Store.Secret makes the first)")
	}
	return snapshot, nil
}

// pinned is the snapshot ctx carries, of whichever store pinned it.
func pinned(ctx context.Context) (*issuerSnapshot, error) {
	if snapshot, ok := ctx.Value(issuerContextKey{}).(*issuerSnapshot); ok {
		return snapshot, nil
	}
	return nil, ErrIssuerNotPinned
}

// IssuerSecret and RotatedIssuerSecrets are the library's context-backed key getters
// (GetGlobalSecret and GetRotatedGlobalSecrets): the signer of the snapshot ctx carries, and every
// other key of it that still verifies. The bytes belong to that snapshot, and no caller changes
// them.
func IssuerSecret(ctx context.Context) ([]byte, error) {
	snapshot, err := pinned(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.signer.secret, nil
}

func RotatedIssuerSecrets(ctx context.Context) ([][]byte, error) {
	snapshot, err := pinned(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.rotated, nil
}

// SignWithEveryIssuerKey calls sign once for each key of the snapshot ctx carries, signer
// included, with a context under which that key is the one IssuerSecret answers, and answers the
// signatures in ring order. It is for the user-code lookup, which matches a typed code under every
// key that still verifies. The contexts it hands sign carry no fence: a credential written under
// one of them names that key's generation, and its fence refuses any key but the committed signer.
func SignWithEveryIssuerKey(ctx context.Context, sign func(context.Context) (string, error)) ([]string, error) {
	snapshot, err := pinned(ctx)
	if err != nil {
		return nil, err
	}
	signatures := make([]string, 0, len(snapshot.retained))
	for _, key := range snapshot.retained {
		under := *snapshot
		under.signer = key
		signature, err := sign(context.WithValue(ctx, issuerContextKey{}, &under))
		if err != nil {
			return nil, err
		}
		signatures = append(signatures, signature)
	}
	return signatures, nil
}

// issuerFence is what fenceIssuer read in one transaction, shared by every context that joins that
// transaction (txState.fence): the committed generation and signer, which its shared lock on the
// generation row keeps committed until the transaction ends. A zero generation is a fence not yet
// taken; every committed generation is at least 1.
type issuerFence struct {
	generation int64
	signer     string
}

// fenceIssuer takes the issuer fence in the transaction ctx carries and answers the key id the
// caller's row names: a shared lock on the generation row, then the check that the signer ctx
// pinned is the committed one. Activation takes the conflicting exclusive lock, so it waits for
// every transaction that took the fence, and no transaction that took the fence waits for
// another. The lock lasts until the transaction ends, so the fence is read once in each
// transaction: a later write in it is checked, in memory, against what the first write read.
//
// A pinned signer that is not the committed one is *IssuerGenerationError, and starts a reload of
// the ring (reloadIssuer). A serialization failure of the fence's read is *IssuerGenerationError
// too. A ctx with no pinned snapshot of this store is ErrIssuerNotPinned: no write is relabelled
// with the committed signer at insert time, which would store a delayed old signer's credential
// under a key that did not sign it.
func (s *Store) fenceIssuer(ctx context.Context) (string, error) {
	snapshot, err := pinned(ctx)
	if err != nil {
		return "", err
	}
	if snapshot.store != s {
		return "", fmt.Errorf("%w: the context carries another store's snapshot", ErrIssuerNotPinned)
	}
	state, err := txOf(ctx)
	if err != nil {
		return "", fmt.Errorf("oauthstore: a credential write takes the issuer fence in its own transaction: %w", err)
	}
	fence := state.fence
	if fence.generation == 0 {
		var generation int64
		var signer string
		err := state.tx.QueryRow(ctx, `select generation, signer_key_id from oauth_issuer_generation where id for share`).Scan(&generation, &signer)
		if err != nil {
			return "", retryable(fmt.Errorf("take the issuer fence: %w", err))
		}
		fence.generation, fence.signer = generation, signer
	}
	if fence.generation != snapshot.generation || fence.signer != snapshot.signer.id {
		s.reloadIssuer(snapshot)
		return "", &IssuerGenerationError{Stale: true, Cause: fmt.Errorf("the request pinned generation %d, signed by key %s, and generation %d, signed by key %s, is committed",
			snapshot.generation, snapshot.signer.id, fence.generation, fence.signer)}
	}
	return fence.signer, nil
}

// issuerWrite runs write in the transaction ctx carries, or in one of its own that it commits,
// after fenceIssuer, and hands write the key id of the verified signer for the row it writes. A
// transaction it joined stays its caller's to commit or roll back. A serialization failure of
// write is *IssuerGenerationError.
func (s *Store) issuerWrite(ctx context.Context, write func(ctx context.Context, signer string) error) error {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	signer, err := s.fenceIssuer(ctx)
	if err != nil {
		return err
	}
	if err := write(ctx, signer); err != nil {
		return retryable(err)
	}
	return s.Commit(ctx)
}

// issuerSigner is the committed signer's secret, or pgx.ErrNoRows on a database whose ring has no
// signer yet.
func (s *Store) issuerSigner(ctx context.Context) ([]byte, error) {
	var secret []byte
	err := s.db(ctx).QueryRow(ctx, `select k.secret from oauth_issuer_generation g
		join oauth_issuer_keys k on k.id = g.signer_key_id where g.id`).Scan(&secret)
	return secret, err
}

// IssuerKeyInfo is what ListIssuerKeys answers of one key: its lifecycle, never its bytes.
type IssuerKeyInfo struct {
	// ID is the key's id, which the signer_key_id of each credential row it signed names.
	ID string
	// State is staged, active, verifying or retired.
	State string
	// CreatedAt is when the key was added, and EligibleAt the first moment it may be activated.
	CreatedAt  time.Time
	EligibleAt time.Time
	// ActivatedAt is when it became the signer, and RetiredAt when its secret was deleted; nil for
	// a key that has not.
	ActivatedAt *time.Time
	RetiredAt   *time.Time
	// VerifyUntil is, for a verifying key, the latest expiry among the credentials it signed that
	// may still be presented, as the last activation or retirement pass read it, and infinity
	// while one of them has no expiry; for a retired key, when it was retired.
	VerifyUntil pgtype.Timestamptz
}

// AddIssuerKey adds a staged key of 32 random bytes, eligible for activation IssuerActivationDelay
// from now, and answers its id. A staged key verifies at once, in every broker's next ring read,
// and signs nothing until ActivateIssuerKey makes it the signer.
func (s *Store) AddIssuerKey(ctx context.Context) (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("generate an issuer key: %w", err)
	}
	id := uuid.NewString()
	if _, err := s.pool.Exec(ctx, `insert into oauth_issuer_keys (id, secret, state, eligible_at)
		values ($1, $2, 'staged', clock_timestamp() + make_interval(secs => $3))`, id, secret, IssuerActivationDelay.Seconds()); err != nil {
		return "", fmt.Errorf("add an issuer key: %w", err)
	}
	return id, nil
}

// outstandingIssuerUsage is the latest moment a credential signed by key $1 may still be
// presented and verified under that key: NULL where none may, and infinity where one has no
// expiry. Each credential counts on its own row, until its own end:
//
//   - an access token, while active and unexpired, until its expiry. Neither its launcher
//     credential's state nor an end of the authority that it comes from takes it out of the count;
//   - a narrowed token, while active and unexpired, while the launcher credential it names is not
//     revoked and the access token it was traded from, where it names one, is stored, active and
//     unexpired, until its own expiry;
//   - a device code pending or approved and not yet redeemed, until its expiry;
//   - a refresh token, while active, unexpired and in its grace or never rotated, until the
//     earlier of its expiry and its grace's end: GetRefreshTokenSession answers it usable only
//     then.
//
// A rotated refresh token past its grace does not count, though its row stays stored while its
// family lives (Sweep): the library sends a row the store answers inactive to its reuse response
// before it checks the token's HMAC, and the signature it reads that row by is the token's second
// half, so a reuse is detected from the row with no key, and retiring the key weakens no reuse
// detection. No launcher credential's expiry ends a count, not even for a narrowed token, which
// NarrowedLive ends at it: a renewal can move that expiry later, after a key retired on it, and
// make a token live that no key verifies. A revoke ends a count at once, since it deactivates the
// credential's access and refresh rows (EndCredential) and sets the revoked_at a narrowed token's
// term reads.
const outstandingIssuerUsage = `select max(until) from (
	select a.expires_at as until from oauth_access_tokens a
	where a.signer_key_id = $1 and a.active and a.expires_at > clock_timestamp()
	union all
	select n.expires_at from oauth_narrowed_access_tokens n
	where n.signer_key_id = $1 and n.active and n.expires_at > clock_timestamp()
	and (n.credential_id is null or exists (select 1 from launcher_credentials c
		where c.id = n.credential_id and c.revoked_at is null))
	and (n.subject_signature is null or exists (select 1 from oauth_access_tokens subject
		where subject.signature = n.subject_signature and subject.active and subject.expires_at > clock_timestamp()))
	union all
	select d.expires_at from oauth_device_codes d
	where d.signer_key_id = $1 and d.status in (0, 1) and d.expires_at > clock_timestamp()
	union all
	select least(r.expires_at, coalesce(r.grace_until, 'infinity')) from oauth_refresh_tokens r
	where r.signer_key_id = $1 and r.active and r.expires_at > clock_timestamp()
	and (r.grace_until is null or r.grace_until >= clock_timestamp())
) usage`

// issuerUsage reads outstandingIssuerUsage for key id in one statement on q. A failed read is an
// error, and its caller changes nothing on it.
func issuerUsage(ctx context.Context, q Querier, id string) (pgtype.Timestamptz, error) {
	var until pgtype.Timestamptz
	if err := q.QueryRow(ctx, outstandingIssuerUsage, id).Scan(&until); err != nil {
		return pgtype.Timestamptz{}, fmt.Errorf("read the outstanding usage of issuer key %s: %w", id, err)
	}
	return until, nil
}

// ActivateIssuerKey makes the staged key id the signer, once it is eligible. In one read committed
// transaction, which it names so that the server's default isolation cannot change what it reads,
// it first takes the generation row's exclusive lock, which waits for every transaction that holds
// the fence and stops every later one at its fence. Only then does it read the old signer's
// outstanding usage, in a statement of its own, so the usage includes every issuance that committed
// while activation waited. The old signer becomes verifying until that usage ends, the new key
// active, and the generation one more. A failed read or write changes nothing.
func (s *Store) ActivateIssuerKey(ctx context.Context, id string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("activate issuer key %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var old string
	err = tx.QueryRow(ctx, `select signer_key_id from oauth_issuer_generation where id for update`).Scan(&old)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("oauthstore: the issuer key ring has no signer yet, and a broker's first start makes it")
	}
	if err != nil {
		return fmt.Errorf("activate issuer key %s: take the generation lock: %w", id, err)
	}
	var state string
	var eligible bool
	err = tx.QueryRow(ctx, `select state, secret is not null and eligible_at <= clock_timestamp()
		from oauth_issuer_keys where id = $1`, id).Scan(&state, &eligible)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("oauthstore: no issuer key has the id %q", id)
	case err != nil:
		return fmt.Errorf("activate issuer key %s: %w", id, err)
	case state != "staged":
		return fmt.Errorf("oauthstore: issuer key %s is %s, and only a staged key can be activated", id, state)
	case !eligible:
		return fmt.Errorf("oauthstore: issuer key %s is not eligible yet: a key can be activated no sooner than %d minutes after it was added", id, IssuerActivationDelay/time.Minute)
	}
	until, err := issuerUsage(ctx, tx, old)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update oauth_issuer_keys set state = 'verifying', verify_until = coalesce($2, clock_timestamp())
		where id = $1`, old, until); err != nil {
		return fmt.Errorf("activate issuer key %s: keep key %s for verification: %w", id, old, err)
	}
	if _, err := tx.Exec(ctx, `update oauth_issuer_keys set state = 'active', activated_at = clock_timestamp() where id = $1`, id); err != nil {
		return fmt.Errorf("activate issuer key %s: %w", id, err)
	}
	if _, err := tx.Exec(ctx, `update oauth_issuer_generation set generation = generation + 1, signer_key_id = $1 where id`, id); err != nil {
		return fmt.Errorf("activate issuer key %s: advance the generation: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("activate issuer key %s: %w", id, err)
	}
	s.dropIssuer()
	return nil
}

// RetireIssuerKeys reads again, on the primary, the outstanding usage of each verifying key. A key
// with usage left keeps verifying, and its verify_until moves to where that usage ends now, which
// is earlier than activation read where a credential it signed was revoked or redeemed since. A
// key with none is retired, and its secret deleted, only after retireIssuerKeys has taken the
// exclusive fence and read its usage again under it. So a sweep reads the verifying keys and their
// usage without a lock, and holds issuance up only for the moment a key retires. A failed read
// retires nothing.
func (s *Store) RetireIssuerKeys(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `select id from oauth_issuer_keys where state = 'verifying' order by id`)
	if err != nil {
		return fmt.Errorf("read the verifying issuer keys: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the verifying issuer keys: %w", err)
	}
	var unused []string
	for _, id := range ids {
		until, err := issuerUsage(ctx, s.pool, id)
		if err != nil {
			return err
		}
		if !until.Valid {
			unused = append(unused, id)
			continue
		}
		if err := keepIssuerKey(ctx, s.pool, id, until); err != nil {
			return err
		}
	}
	if len(unused) == 0 {
		return nil
	}
	return s.retireIssuerKeys(ctx, unused)
}

// keepIssuerKey records until as verifying key id's verify_until, writing nothing where it is
// already that.
func keepIssuerKey(ctx context.Context, q Querier, id string, until pgtype.Timestamptz) error {
	if _, err := q.Exec(ctx, `update oauth_issuer_keys set verify_until = $2
		where id = $1 and state = 'verifying' and verify_until is distinct from $2`, id, until); err != nil {
		return fmt.Errorf("record how long issuer key %s verifies: %w", id, err)
	}
	return nil
}

// retireIssuerKeys retires each of ids that still has no outstanding usage once the generation
// row's exclusive lock is held, in one read committed transaction. Retiring the initial key also
// deletes the legacy singleton secret it was copied from, so no copy of a retired key's bytes
// stays in the database.
func (s *Store) retireIssuerKeys(ctx context.Context, ids []string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("retire issuer keys: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select 1 from oauth_issuer_generation where id for update`); err != nil {
		return fmt.Errorf("retire issuer keys: take the generation lock: %w", err)
	}
	retired := false
	for _, id := range ids {
		until, err := issuerUsage(ctx, tx, id)
		if err != nil {
			return err
		}
		if until.Valid {
			if err := keepIssuerKey(ctx, tx, id, until); err != nil {
				return err
			}
			continue
		}
		tag, err := tx.Exec(ctx, `update oauth_issuer_keys set state = 'retired', secret = null,
			retired_at = clock_timestamp(), verify_until = clock_timestamp() where id = $1 and state = 'verifying'`, id)
		if err != nil {
			return fmt.Errorf("retire issuer key %s: %w", id, err)
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		retired = true
		if id == initialIssuerKey {
			if _, err := tx.Exec(ctx, `delete from oauth_provider_secret`); err != nil {
				return fmt.Errorf("retire issuer key %s: delete the singleton it was copied from: %w", id, err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("retire issuer keys: %w", err)
	}
	if retired {
		s.dropIssuer()
	}
	return nil
}

// ListIssuerKeys answers every key of the ring, retired ones included, oldest first.
func (s *Store) ListIssuerKeys(ctx context.Context) ([]IssuerKeyInfo, error) {
	rows, err := s.pool.Query(ctx, `select id, state, created_at, eligible_at, activated_at, retired_at, verify_until
		from oauth_issuer_keys order by created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list the issuer keys: %w", err)
	}
	defer rows.Close()
	var keys []IssuerKeyInfo
	for rows.Next() {
		var key IssuerKeyInfo
		if err := rows.Scan(&key.ID, &key.State, &key.CreatedAt, &key.EligibleAt, &key.ActivatedAt, &key.RetiredAt, &key.VerifyUntil); err != nil {
			return nil, fmt.Errorf("list the issuer keys: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the issuer keys: %w", err)
	}
	return keys, nil
}

// MatchUserCodeSignature answers which of signatures, one typed user code's HMAC under each key
// of the ring, a device code row holds, among rows not yet redeemed: the one live row's, else the
// one expired row's, so the library answers that code expired; oauth2.ErrNotFound where no row
// holds any, as getDevice answers a code it does not find. Two live rows, or no live row and two
// expired ones, approve neither: the code is refused invalid_grant rather than matched to an
// arbitrary authorization. Both lookups of an approval then read this one match
// (oauth.Provider.ApproveDevice).
func (s *Store) MatchUserCodeSignature(ctx context.Context, signatures []string) (string, error) {
	rows, err := s.db(ctx).Query(ctx, `select user_code_signature, expires_at > clock_timestamp()
		from oauth_device_codes where user_code_signature = any($1) and status <> $2`, signatures, deviceInvalidated)
	if err != nil {
		return "", fmt.Errorf("match the user code: %w", err)
	}
	defer rows.Close()
	var live, expired []string
	for rows.Next() {
		var signature string
		var unexpired bool
		if err := rows.Scan(&signature, &unexpired); err != nil {
			return "", fmt.Errorf("match the user code: %w", err)
		}
		if unexpired {
			live = append(live, signature)
		} else {
			expired = append(expired, signature)
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("match the user code: %w", err)
	}
	switch {
	case len(live) == 1:
		return live[0], nil
	case len(live) > 1, len(expired) > 1:
		return "", oauth2.ErrInvalidGrant.WithHint("The user code matches more than one device authorization, so it approves none of them.")
	case len(expired) == 1:
		return expired[0], nil
	}
	return "", oauth2.ErrNotFound
}

// ReserveUserCode reports whether code, a user code as oauth.NewUserCode prints it, is free to
// issue: no device code row holds any of signatures, its HMAC under each key of the ring snapshot
// ctx carries. It runs in the transaction ctx carries, after fenceIssuer, and first takes a
// transaction-level advisory lock keyed by code. So a second generation of the same code waits
// until the first's transaction ends, and then its check, a statement of its own under read
// committed, the broker's isolation, reads the row the first committed. A row of any status
// counts until the sweep deletes it, an hour past its expiry. The lock is held until the caller's
// transaction ends, after its device code row is written.
func (s *Store) ReserveUserCode(ctx context.Context, code string, signatures []string) (bool, error) {
	if _, err := s.fenceIssuer(ctx); err != nil {
		return false, err
	}
	q := s.db(ctx)
	if _, err := q.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('user-code ' || $1, 0))`, code); err != nil {
		return false, retryable(fmt.Errorf("lock the user code: %w", err))
	}
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from oauth_device_codes where user_code_signature = any($1))`, signatures).Scan(&held); err != nil {
		return false, retryable(fmt.Errorf("read the user code's device codes: %w", err))
	}
	return !held, nil
}
