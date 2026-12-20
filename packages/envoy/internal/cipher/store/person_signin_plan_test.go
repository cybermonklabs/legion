package store_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type revokeQueryTrace struct {
	sql     string
	args    []any
	started time.Time
	elapsed time.Duration
}

func (tr *revokeQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "with tokens as (") {
		tr.sql, tr.args, tr.started = data.SQL, append([]any(nil), data.Args...), time.Now()
	}
	return ctx
}

func (tr *revokeQueryTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if !tr.started.IsZero() {
		tr.elapsed = time.Since(tr.started)
		tr.started = time.Time{}
	}
}

// TestSignInRevokeUsesTokenLookupIndexes explains the statement actually sent by the revoke,
// not a test copy of its SQL. Removing either lookup index must make this test fail.
func TestSignInRevokeUsesTokenLookupIndexes(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	count := 30000
	if value := os.Getenv("REVOKE_PLAN_SEED_ROWS"); value != "" {
		var err error
		count, err = strconv.Atoi(value)
		if err != nil || count < 30000 {
			t.Fatalf("REVOKE_PLAN_SEED_ROWS must be an integer of at least 30000: %q", value)
		}
	}
	seed := []string{
		`insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at, revoked_at)
		 select md5(i::text)::uuid, 'person-' || i || '@example.com', 'devbox', lpad(i::text, 43, 'A'), '{}'::jsonb,
		 now() + interval '30 days', case when i % 3 = 0 then now() else null end from generate_series(1,600) i`,
		fmt.Sprintf(`insert into oauth_access_tokens (signature, request_id, request, expires_at)
		 select 'signature-' || i, 'request-' || i,
		 jsonb_build_object('id', 'request-' || i, 'client_id', 'token-exchange', 'requested_at', '2026-01-01T00:00:00Z',
		 'requested_scope', array['write'], 'granted_scope', array['write'], 'form', jsonb_build_object('grant_type',array['urn:ietf:params:oauth:grant-type:token-exchange']),
		 'session', jsonb_build_object('subject', 'person-' || (i %% 10000) || '@example.com', 'username', 'person-' || (i %% 10000) || '@example.com',
		 'jwk_thumbprint', lpad((i %% 600 + 1)::text, 43, 'A'), 'extra', jsonb_build_object('person', 'person-' || (i %% 10000) || '@example.com', 'session', 'devbox-session', 'project', 'INFRA'),
		 'subject_token', jsonb_build_object('iss','https://accounts.google.com','sub','123456789012345678901','email','person@example.com','aud','broker'),
		 'actor_token', jsonb_build_object('iss','https://accounts.google.com','sub','machine@example.com','aud','broker'))),
		 now() + interval '1 hour' from generate_series(1,%d) i`, count),
		`insert into oauth_narrowed_access_tokens (signature, request_id, credential_id, request, expires_at, subject_signature, jwk_thumbprint)
		 select 'narrow-' || i, 'narrow-request-' || i, md5((i % 600 + 1)::text)::uuid, '{}'::jsonb,
		 now() + interval '1 hour', case when i % 2 = 0 then 'signature-' || i else null end, 'holder-' || i
		 from generate_series(1,6000) i`,
	}
	for _, sql := range seed {
		if _, err := st.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// Analyzing and vacuuming are the tables' owner's: run as the serving LOGIN they would skip each
	// table with a warning, and the plans would read no statistics.
	admin := storetest.AdminPool(t, st.Pool)
	for _, sql := range []string{`analyze oauth_access_tokens`, `vacuum analyze launcher_credentials`, `analyze oauth_narrowed_access_tokens`} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	const person = "person-42@example.com"
	const key = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA43"
	var id string
	if err := st.Pool.QueryRow(ctx, `insert into person_signins (person, thumbprint, machine_account) values ($1,$2,'machine@example.com') returning id::text`, person, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	tr := &revokeQueryTrace{}
	config := st.Pool.Config()
	config.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, ended, err := store.RevokePersonSignInTx(ctx, tx, id, person)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if tr.sql == "" {
		t.Fatal("revoke did not send its token-ending statement")
	}
	t.Logf("seed: %d access tokens, 600 credentials, 6000 narrowed tokens; revoke token statement: %s; ended: %d", count, tr.elapsed, ended)
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, "explain (analyze, buffers) "+tr.sql, tr.args...)
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("plan:\n%s", plan.String())
	for _, index := range []string{"oauth_access_tokens_signin", "launcher_credentials_thumbprint"} {
		if !strings.Contains(plan.String(), index) {
			t.Errorf("revoke plan does not use %s", index)
		}
	}
	if strings.Contains(plan.String(), "Seq Scan on oauth_access_tokens ") {
		t.Error("revoke plan sequentially scans oauth_access_tokens")
	}
	if strings.Contains(plan.String(), "Seq Scan on launcher_credentials credential ") {
		t.Error("revoke plan sequentially scans credentials by thumbprint")
	}
}
