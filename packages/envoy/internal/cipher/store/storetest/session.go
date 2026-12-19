package storetest

import (
	"context"
	"crypto/ecdsa"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// Execer is what InsertSession writes through: a pool or connection on a broker's own database.
type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// InsertSession writes a live session under a launcher credential of its own and returns the
// session's signing key. It is for tests that need a session's proof, not the enrollment route.
// Keeping it beside the database fixture lets the proxy's own tests use it without importing a
// broker rig that starts that proxy.
func InsertSession(t *testing.T, db Execer, operator string) (enrollmentID string, key *ecdsa.PrivateKey) {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, credentialID := context.Background(), uuid.New()
	enrollmentID = uuid.NewString()
	if _, err := db.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'test-host',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, operator, thumbprint); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	if _, err := db.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + interval '1 hour')`, enrollmentID, "session-"+enrollmentID, operator, thumbprint, credentialID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return enrollmentID, key
}
