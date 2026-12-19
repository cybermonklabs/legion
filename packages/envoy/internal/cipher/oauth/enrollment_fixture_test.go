package oauth_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The sessions the boxes in these tests are enrolled for: two of the person's boxes, and one of
// another person's.
const (
	boxSession      = "ada-box-session"
	otherBoxSession = "ada-other-box-session"
	strangerSession = "mallory-box-session"
)

// enrollmentHooks run in place of the exchange's calls of the enrollment service, each given the
// call itself, so a test can act before or after one: read for each Enrollments.Enrollment, hold
// for each Enrollments.Hold. A nil hook leaves its calls as they are.
type enrollmentHooks struct {
	read func(ctx context.Context, read func() (oauth.Enrollment, error)) (oauth.Enrollment, error)
	hold func(hold func() (time.Time, error)) (time.Time, error)
}

// hookedEnrollments is the enrollment service of the fixture whose pool it holds, as cmd/cipherd
// wires it (enroll.Service.TradedEnrollments), with hooks around its calls. The fixture's pool
// exists only once the provider is made, so it is stored after, before any request.
type hookedEnrollments struct {
	pool  *atomic.Pointer[pgxpool.Pool]
	hooks enrollmentHooks
}

func (h hookedEnrollments) service() oauth.Enrollments {
	return (&enroll.Service{Store: &store.Store{Pool: h.pool.Load()}}).TradedEnrollments()
}

func (h hookedEnrollments) Enrollment(ctx context.Context, id string) (oauth.Enrollment, error) {
	read := func() (oauth.Enrollment, error) { return h.service().Enrollment(ctx, id) }
	if h.hooks.read != nil {
		return h.hooks.read(ctx, read)
	}
	return read()
}

func (h hookedEnrollments) Hold(ctx context.Context, id string) (time.Time, error) {
	hold := func() (time.Time, error) { return h.service().Hold(ctx, id) }
	if h.hooks.hold != nil {
		return h.hooks.hold(hold)
	}
	return hold()
}

// noEnrollments is an enrollment service that has made no enrollment.
type noEnrollments struct{}

func (noEnrollments) Enrollment(context.Context, string) (oauth.Enrollment, error) {
	return oauth.Enrollment{}, oauth.ErrEnrollmentNotLive
}

func (noEnrollments) Hold(context.Context, string) (time.Time, error) {
	return time.Time{}, oauth.ErrEnrollmentNotLive
}

// readingEnrollments is the fixture build makes, its exchange also taking a box's enrollment key,
// read from the enrollments of the fixture's own database (hookedEnrollments, with hooks), with
// adjust applied after.
func readingEnrollments(adjust func(*oauth.Config), build func(adjust func(*oauth.Config)) *signInFixture, hooks enrollmentHooks) *signInFixture {
	var pool atomic.Pointer[pgxpool.Pool]
	f := build(func(c *oauth.Config) {
		c.Exchange.Enrollments = hookedEnrollments{pool: &pool, hooks: hooks}
		adjust(c)
	})
	pool.Store(f.pool)
	return f
}

// newEnrollmentFixture is a sign-in fixture whose exchange takes a box's enrollment key
// (readingEnrollments).
func newEnrollmentFixture(t *testing.T, adjust func(*oauth.Config)) *signInFixture {
	t.Helper()
	return readingEnrollments(adjust, func(adjust func(*oauth.Config)) *signInFixture { return newSignInFixtureWith(t, adjust) }, enrollmentHooks{})
}

// inTransaction runs act once, on the first enrollment read made in the exchange's transaction
// (oauthstore.TxFrom), before that read when before is set and after it otherwise: a moment
// between the trade's decision and its token's commit, before the token is stored.
func inTransaction(before bool, act func()) func(context.Context, func() (oauth.Enrollment, error)) (oauth.Enrollment, error) {
	var once sync.Once
	return func(ctx context.Context, read func() (oauth.Enrollment, error)) (oauth.Enrollment, error) {
		if _, ok := oauthstore.TxFrom(ctx); !ok {
			return read()
		}
		if before {
			once.Do(act)
			return read()
		}
		enrollment, err := read()
		once.Do(act)
		return enrollment, err
	}
}

// launcherCredential writes the launcher credential a host's machine login holds, as an approval
// mints it: operator's own, approved by operator's record, or for operator "" a service's, one
// that acts for no person. It was made a day ago, so a test reading when the credential behind a
// token was made can tell that moment from the token's own (the column is written once).
func (f *fixture) launcherCredential(t *testing.T, operator string) enroll.Credential {
	t.Helper()
	cred := enroll.Credential{ID: uuid.New(), Host: "example-host"}
	var record *string
	if operator != "" {
		cred.Operator = &operator
		id := strings.ReplaceAll(cred.ID.String(), "-", "")
		if _, err := f.pool.Exec(context.Background(), `insert into credential_requests (id, body, kind, approver, expires_at)
			values ($1, 'body', 'launcher_credential', $2, now() + interval '1 hour')`, id, operator); err != nil {
			t.Fatalf("insert the machine login's record: %v", err)
		}
		record = &id
	} else {
		service := signInFleet
		cred.Service = &service
	}
	if _, err := f.pool.Exec(context.Background(), `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at, record_id, created_at)
		values ($1, $2, $3, $4, $5, '{}'::jsonb, now() + interval '30 days', $6, now() - interval '1 day')`,
		cred.ID, cred.Operator, cred.Service, cred.Host, "thumbprint-"+cred.ID.String(), record); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	return cred
}

// credentialMade is when launcher credential id was made, as its row records it.
func (f *fixture) credentialMade(t *testing.T, id string) int64 {
	t.Helper()
	var made time.Time
	if err := f.pool.QueryRow(context.Background(), `select created_at from launcher_credentials where id = $1`, id).Scan(&made); err != nil {
		t.Fatalf("read when the credential %s was made: %v", id, err)
	}
	return made.Unix()
}

// dayOldCredential is newCredential for a launcher credential made a day ago (launcherCredential
// says why).
func (f *fixture) dayOldCredential(t *testing.T) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := f.pool.Exec(context.Background(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at, created_at)
		values ($1, 'ada@example.com', 'example-host', $2, '{}'::jsonb, now() + interval '30 days', now() - interval '1 day')`, id, "thumbprint-"+id); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	return id
}

// enrol enrols box's key under cred for session ("" for none), as `agent-secrets enroll --helper`
// does through the host's machine login, binding the session's name under the exchange's own
// claim (enroll.Service.Sessions) as cmd/cipherd wires it, and answers the enrollment's id.
func (f *fixture) enrol(t *testing.T, cred enroll.Credential, box *ecdsa.PrivateKey, session string) string {
	t.Helper()
	in := enroll.Enrollment{Kind: "session", RuntimeID: "session-" + uuid.NewString(), Thumbprint: thumbprint(t, box)}
	if session != "" {
		in.SessionID = &session
	}
	service := &enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store}
	enrollment, err := service.Create(context.Background(), cred, in)
	if err != nil {
		t.Fatalf("enrol the box for %q: %v", session, err)
	}
	return enrollment.ID.String()
}

// enrolledRow writes an enrollment of kind under cred for session straight into the table, for a
// launcher Create admits only with an identity this fixture does not run: a machine's own session,
// whose credential acts for no person, and a pod.
func (f *fixture) enrolledRow(t *testing.T, cred enroll.Credential, kind string, box *ecdsa.PrivateKey, session string) string {
	t.Helper()
	id := uuid.New()
	if _, err := f.pool.Exec(context.Background(), `insert into enrollments (id, kind, runtime_id, thumbprint, session_id, launcher_credential_id, lease_expires_at)
		values ($1, $2, $3, $4, $5, $6, now() + interval '1 hour')`,
		id, kind, kind+"-"+id.String(), thumbprint(t, box), session, cred.ID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return id.String()
}

// assertion is a box's enrollment assertion as cipher-client's EnrollmentIdentity signs one: the
// protected header typ enrollment+jwt, alg ES256 and the public JWK of embedded, and the claims
// iss and sub enrollment, aud the token endpoint as the fixture's DPoP proofs spell it, iat five
// seconds ago, exp a minute after iat and a fresh jti; change spoils the header or the claims, and
// signer signs it.
func (f *fixture) assertion(t *testing.T, signer, embedded crypto.Signer, enrollment string, change func(header, claims map[string]any)) string {
	t.Helper()
	jwk, err := json.Marshal(jose.JSONWebKey{Key: embedded.Public()})
	if err != nil {
		t.Fatal(err)
	}
	issued := time.Now().Add(-5 * time.Second).Unix()
	header := map[string]any{"typ": "enrollment+jwt", "alg": "ES256", "jwk": json.RawMessage(jwk)}
	claims := map[string]any{
		"iss": enrollment, "sub": enrollment, "aud": f.url + "/token",
		"iat": issued, "exp": issued + 60, "jti": uuid.NewString(),
	}
	if change != nil {
		change(header, claims)
	}
	return signCompact(t, signer, header, claims)
}

// signCompact is the compact JWS of header and claims signed by signer, an ECDSA key of P-256 or
// P-384, with the digest of its curve and its signature as the two coordinates JWS writes.
func signCompact(t *testing.T, signer crypto.Signer, header, claims map[string]any) string {
	t.Helper()
	encode := func(part map[string]any) string {
		raw, err := json.Marshal(part)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	input := encode(header) + "." + encode(claims)
	key, ok := signer.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("signCompact signs with an ECDSA key, not a %T", signer)
	}
	hash, size := crypto.SHA256, 32
	if key.Curve == elliptic.P384() {
		hash, size = crypto.SHA384, 48
	}
	digest := hash.New()
	digest.Write([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	signature := make([]byte, 2*size)
	r.FillBytes(signature[:size])
	s.FillBytes(signature[size:])
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// enrollmentForm is the trade cipher-client's EnrollmentIdentity sends: the assertion under the
// enrollment's subject token type, the session, and launcher_credential=false, since a box's
// session holds a key and no launcher credential.
func enrollmentForm(assertion, session string) url.Values {
	form := exchangeForm(assertion, oauthwire.SubjectTokenTypeEnrollment, session)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	return form
}

// holderOf is the principal oauth_session_bindings records as session's holder.
func (f *fixture) holderOf(t *testing.T, session string) string {
	t.Helper()
	var holder string
	if err := f.pool.QueryRow(context.Background(), `select principal from oauth_session_bindings where session = $1`, session).Scan(&holder); err != nil {
		t.Fatalf("read the claim on %s: %v", session, err)
	}
	return holder
}

// newEnrollmentFixtureActing is newEnrollmentFixture, with an access lifetime of an hour, whose
// exchange runs act once, on the first enrollment read in its transaction, before that read when
// before is set and after it otherwise (inTransaction).
func newEnrollmentFixtureActing(t *testing.T, before bool, act func(f *signInFixture)) *signInFixture {
	t.Helper()
	var f *signInFixture
	f = newEnrollmentFixtureHooked(t, func(*signInFixture) enrollmentHooks {
		return enrollmentHooks{read: inTransaction(before, func() { act(f) })}
	})
	return f
}

// newEnrollmentFixtureHooked is newEnrollmentFixture, with an access lifetime of an hour, whose
// exchange calls its enrollment service through the hooks hooks answers, given the fixture.
func newEnrollmentFixtureHooked(t *testing.T, hooks func(f *signInFixture) enrollmentHooks) *signInFixture {
	t.Helper()
	var f *signInFixture
	var hooked enrollmentHooks
	f = readingEnrollments(func(c *oauth.Config) { c.AccessLifetime = time.Hour },
		func(adjust func(*oauth.Config)) *signInFixture { return newSignInFixtureWith(t, adjust) },
		enrollmentHooks{
			read: func(ctx context.Context, read func() (oauth.Enrollment, error)) (oauth.Enrollment, error) {
				if hooked.read == nil {
					return read()
				}
				return hooked.read(ctx, read)
			},
			hold: func(hold func() (time.Time, error)) (time.Time, error) {
				if hooked.hold == nil {
					return hold()
				}
				return hooked.hold(hold)
			},
		})
	hooked = hooks(f)
	return f
}

// notLive fails the test unless token introspects as not live, to this release and to the release
// before it alike (olderReplicaLive).
func (f *exchangeFixture) notLive(t *testing.T, what, token string) {
	t.Helper()
	if answer, err := f.provider.Introspect(context.Background(), token); err != nil || answer.Active {
		t.Errorf("Introspect of %s = %+v, %v, want it not live", what, answer, err)
	}
	if f.olderReplicaLive(t, token) {
		t.Errorf("%s reads live to the release before migration 0064, want it not live: its row is still active", what)
	}
}

// olderReplicaLive is whether token is live to a broker of the release before migration 0064,
// which serves beside this one during a rolling update. Its reader, oauthstore's
// GetAccessTokenSession with NarrowedLive in it, is copied here word for word from that release
// (689380f45814a): it knows no enrollment_id and answers a token by its own row's columns, its
// credential and its subject token. A token in neither table is not live to it.
func (f *exchangeFixture) olderReplicaLive(t *testing.T, token string) bool {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	var request []byte
	var live bool
	err := f.pool.QueryRow(context.Background(), `select request, active from oauth_access_tokens where signature = $1
		union all
		select n.request, `+`n.active and n.expires_at > now()
	and (n.credential_id is null or exists (select 1 from launcher_credentials c
		where c.id = n.credential_id and c.revoked_at is null and c.expires_at > now()))
	and (n.subject_signature is null or exists (select 1 from oauth_access_tokens subject
		where subject.signature = n.subject_signature and subject.active and subject.expires_at > now()))`+` from oauth_narrowed_access_tokens n where n.signature = $1`, signature).Scan(&request, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		t.Fatalf("read the token as the release before migration 0064 reads it: %v", err)
	}
	return live
}

// waitForAWait returns once a backend of the fixture's database other than the caller's runs a
// statement matching like and waits on a lock, failing at once if returned reports that the
// operation expected to wait has already returned.
func waitForAWait(t *testing.T, pool *pgxpool.Pool, like string, returned func() bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a statement matching %s to wait on a lock", like), func() (int, bool) {
		if returned() {
			t.Fatalf("the operation returned before it waited on a lock in a statement matching %s", like)
		}
		var waiting int
		if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and `+lockwaittest.Waiting+` and query like $1`, like).Scan(&waiting); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return waiting, waiting > 0
	})
}
