package store_test

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestTheFirstIssuerIsRecordedOnEachKubernetesRowThatRecordsNone: RecordFirstIssuer writes the URL
// it is given into the issuer of a Kubernetes token login's credential and of a pod's enrollment
// that record none, and answers one of each written. A credential and an enrollment that record
// another issuer keep it; a Google machine's credential, a person's sign-in's, a machine login's,
// which has no subject, and a session's enrollment keep recording none. A second call writes
// nothing and changes no row.
func TestTheFirstIssuerIsRecordedOnEachKubernetesRowThatRecordsNone(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const (
		first  = "https://first.example/issuer"
		second = "https://second.example/issuer"
		fleet  = "fleet@example-project.iam.gserviceaccount.com"
	)
	type row struct {
		name, table, id string
		want            *string
	}
	var rows []row
	// credential writes one launcher credential, as the broker writes the row of its kind, recording
	// issuer (nil for none), and answers its id.
	credential := func(name string, operator, service, subject, issuer *string, want *string) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := st.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, subject, issuer, expires_at)
			values ($1, $2, $3, 'example-host', $4, '{}', $5, $6, now() + interval '1 hour')`, id, operator, service, uuid.NewString(), subject, issuer); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
		rows = append(rows, row{name, "launcher_credentials", id, want})
		return id
	}
	// enrollment writes one enrollment of kind under credentialID, recording issuer (nil for none).
	enrollment := func(name, kind, credentialID string, subject, issuer *string, want *string) {
		t.Helper()
		id := uuid.NewString()
		if _, err := st.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, subject, launcher_credential_id, lease_expires_at, issuer)
			values ($1, $2, $3, $4, $5, $6, now() + interval '1 hour', $7)`, id, kind, uuid.NewString(), uuid.NewString(), subject, credentialID, issuer); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
		rows = append(rows, row{name, "enrollments", id, want})
	}
	daemon := credential("a token login's credential recording no issuer", nil, new("legion-daemon"),
		new("system:serviceaccount:legion-system:legion-daemon"), nil, new(first))
	credential("a token login's credential recording the second issuer", nil, new("legion-daemon"),
		new("system:serviceaccount:legion-system:legion-daemon-b"), new(second), new(second))
	credential("a Google machine's credential", nil, new("example-fleet"),
		new(google.MachineSubject(google.Identity{Account: fleet}, "machine-key")), nil, nil)
	credential("a person's sign-in's credential", new("ada@example.com"), new("example-fleet"),
		new(google.PersonSubject("ada@example.com", fleet, "box-key")), nil, nil)
	machineLogin := credential("a machine login's credential, which has no subject", new("ada@example.com"), nil, nil, nil, nil)
	enrollment("a pod's enrollment recording no issuer", "pod", daemon, new("system:serviceaccount:legion:legion-worker"), nil, new(first))
	enrollment("a pod's enrollment recording the second issuer", "pod", daemon, new("system:serviceaccount:legion:legion-worker"), new(second), new(second))
	enrollment("a session's enrollment", "session", machineLogin, nil, nil, nil)

	for _, call := range []struct {
		name                     string
		credentials, enrollments int64
	}{
		{"the first call", 1, 1},
		{"a second call", 0, 0},
	} {
		credentials, enrollments, err := st.RecordFirstIssuer(ctx, first)
		if err != nil || credentials != call.credentials || enrollments != call.enrollments {
			t.Fatalf("%s of RecordFirstIssuer = %d credentials, %d enrollments, %v; want %d and %d", call.name, credentials, enrollments, err, call.credentials, call.enrollments)
		}
		for _, r := range rows {
			var got *string
			if err := st.Pool.QueryRow(ctx, `select issuer from `+r.table+` where id = $1`, r.id).Scan(&got); err != nil {
				t.Fatalf("read the issuer of %s: %v", r.name, err)
			}
			if !reflect.DeepEqual(got, r.want) {
				t.Errorf("after %s, %s records the issuer %s, want %s", call.name, r.name, printed(got), printed(r.want))
			}
		}
	}
}

// printed is s quoted, or none for nil.
func printed(s *string) string {
	if s == nil {
		return "none"
	}
	return `"` + *s + `"`
}
