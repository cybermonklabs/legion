package enrolltest

import (
	"context"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func NewService(t testing.TB, subjects identity.Subjects, policy *exchange.Set, pods identity.PodVerifier) *enroll.Service {
	t.Helper()
	st := storetest.Open(t)
	svc, err := enroll.New(&enroll.Service{Store: st, Lease: time.Hour, Subjects: subjects, Policy: policy, Pod: pods}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	svc.Sessions = oauthstore.New(st.Pool)
	return svc
}

func TokenLogin(t testing.TB, svc *enroll.Service, login enroll.TokenLogin) enroll.Credential {
	t.Helper()
	ctx := context.Background()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := (jose.JSONWebKey{Key: &key.PublicKey}).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	login.Thumbprint, login.JWK = thumbprint, jwk
	if login.Expires.IsZero() {
		login.Expires = time.Now().Add(time.Hour)
	}
	if login.TokenExpires.IsZero() {
		login.TokenExpires = login.Expires
	}
	id, err := svc.IssueTokenLogin(ctx, login)
	if err != nil {
		t.Fatalf("IssueTokenLogin(%s): %v", login.Subject, err)
	}
	cred, err := svc.CredentialForKey(ctx, id.String(), thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", id, err)
	}
	return cred
}

func InsertLiveGrant(t testing.TB, svc *enroll.Service, enrollment uuid.UUID) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	requestID, grantID := uuid.New(), uuid.New()
	if _, err := svc.Store.Pool.Exec(ctx, `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds)
		values ($1,$2,'test fixture','granted','v1',3600)`, requestID, enrollment); err != nil {
		t.Fatalf("insert request fixture: %v", err)
	}
	if _, err := svc.Store.Pool.Exec(ctx, `insert into grants (id, request_id, enrollment_id, expires_at) values ($1,$2,$3, now() + interval '1 hour')`,
		grantID, requestID, enrollment); err != nil {
		t.Fatalf("insert grant fixture: %v", err)
	}
	return grantID
}

func GrantHolder(t testing.TB, svc *enroll.Service, grant uuid.UUID) uuid.UUID {
	t.Helper()
	var holder uuid.UUID
	if err := svc.Store.Pool.QueryRow(context.Background(), `select enrollment_id from grants where id=$1`, grant).Scan(&holder); err != nil {
		t.Fatalf("read the enrollment of grant %s: %v", grant, err)
	}
	return holder
}

func CarryPrincipal(t testing.TB, svc *enroll.Service, enrollment uuid.UUID) string {
	t.Helper()
	return column(t, svc, "carry_principal", enrollment)
}

func Owner(t testing.TB, svc *enroll.Service, enrollment uuid.UUID) string {
	t.Helper()
	return column(t, svc, "owner", enrollment)
}

func SetCarryPrincipal(t testing.TB, svc *enroll.Service, enrollment uuid.UUID, value string) {
	t.Helper()
	if _, err := svc.Store.Pool.Exec(context.Background(), `update enrollments set carry_principal=$2 where id=$1`, enrollment, value); err != nil {
		t.Fatalf("write the carry principal of %s: %v", enrollment, err)
	}
}

func column(t testing.TB, svc *enroll.Service, name string, enrollment uuid.UUID) string {
	t.Helper()
	var value *string
	if err := svc.Store.Pool.QueryRow(context.Background(), `select `+name+` from enrollments where id=$1`, enrollment).Scan(&value); err != nil {
		t.Fatalf("read the %s of %s: %v", name, enrollment, err)
	}
	if value == nil {
		return ""
	}
	return *value
}
