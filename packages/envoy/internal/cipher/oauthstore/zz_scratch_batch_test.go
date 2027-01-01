package oauthstore_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

const scratchMainRow = `select a.request, a.active from oauth_access_tokens a where a.signature = %[1]s
	union all
	select n.request, n.active and n.expires_at > now()
	and (n.credential_id is null or exists (select 1 from launcher_credentials c
		where c.id = n.credential_id and c.revoked_at is null and c.expires_at > now()))
	and (n.subject_signature is null or exists (select 1 from oauth_access_tokens subject
		where subject.signature = n.subject_signature and subject.active and subject.expires_at > now()))
	from oauth_narrowed_access_tokens n where n.signature = %[1]s`

func TestScratchBatch(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	liveTokenRows(t, s, pool, newCredential(t, pool), 1)
	must := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const tokens = 21700
	must(`insert into oauth_access_tokens (signature, request_id, credential_id, request, expires_at, signer_key_id)
		select 'load-' || n, 'load-' || n, a.credential_id, jsonb_set(jsonb_set(jsonb_set(a.request, '{session,origin}', jsonb_build_object('pod', gen_random_uuid()::text)),
			'{session,subject_token}', jsonb_build_object('kubernetes.io', jsonb_build_object('pod', jsonb_build_object('uid', gen_random_uuid()::text)), 'iat', 1798800000, 'aud', 'broker')),
			'{session,extra,padding}', to_jsonb((select string_agg(md5(n::text || p::text), '') from generate_series(1, 50) p))), now() + interval '1 hour', a.signer_key_id
		from oauth_access_tokens a, generate_series(1, $1::int) n where a.signature = 'access-1'`, tokens)
	must(`insert into service_ends (kind, record, ended_at, reason, ended_by)
		select case when n % 2 = 0 then 'pod' else 'service' end, case when n % 2 = 0 then gen_random_uuid()::text else 'sa-' || n || '@example.iam.gserviceaccount.com' end, now(), 'load', 'operator'
		from generate_series(1, 2000) n`)
	must(`vacuum analyze`)
	signatures := make([]string, tokens)
	for i := range signatures {
		signatures[i] = fmt.Sprintf("load-%d", i+1)
	}
	var version, available, jit, size string
	if err := pool.QueryRow(ctx, `select version(), pg_jit_available()::text, current_setting('jit'), (select avg(pg_column_size(request))::int::text from oauth_access_tokens)`).Scan(&version, &available, &jit, &size); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("SCRATCH version %s | jit available %s, default %s | stored request %s bytes\n", version, available, jit, size)
	batch := func(row, more string) string {
		return `select t.position, state.request, state.active` + more + ` from unnest($1::text[]) with ordinality as t(signature, position) cross join lateral (` + row + ` limit 1) state`
	}
	texts := []struct{ name, sql string }{
		{"main", batch(fmt.Sprintf(scratchMainRow, "t.signature"), "")},
		{"ours", batch(oauthstore.ScratchRow("t.signature"), ", state.origin")},
	}
	for range 3 {
		for _, text := range texts {
			for _, jit := range []string{"on", "off"} {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `select set_config('enable_seqscan', 'off', true), set_config('jit', $1, true)`, jit); err != nil {
					t.Fatal(err)
				}
				rows, err := tx.Query(ctx, `explain (analyze, timing off) `+text.sql, signatures)
				if err != nil {
					t.Fatal(err)
				}
				var plan []string
				for rows.Next() {
					var line string
					if err := rows.Scan(&line); err != nil {
						t.Fatal(err)
					}
					plan = append(plan, line)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				_ = tx.Rollback(ctx)
				var kept []string
				for i, line := range plan {
					if i == 0 || strings.Contains(line, "Time:") || strings.Contains(line, "JIT") || strings.Contains(line, "Options:") || strings.Contains(line, "Timing:") {
						kept = append(kept, strings.TrimSpace(line))
					}
				}
				fmt.Printf("SCRATCH plan %s jit=%s | %s\n", text.name, jit, strings.Join(kept, " | "))
			}
		}
	}
	for range 12 {
		began := time.Now()
		read, err := s.GetAccessTokenSessions(ctx, signatures, func() oauth2.Session { return oauthstore.NewExchangeSession() })
		if err != nil || len(read) != tokens || read[0].Err != nil {
			t.Fatalf("read %d, %v, %v", len(read), err, read[0].Err)
		}
		fmt.Printf("SCRATCH GetAccessTokenSessions %s\n", time.Since(began).Round(time.Millisecond))
	}
}
