package oauthstore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testpool"
)

const refreshTokens = "refresh tokens"

type sweptTable struct {
	what, name string
	// insert takes a prefix for the keys, the time at which the rows end and their number.
	insert string
}

func sweptTables() []sweptTable {
	return []sweptTable{
		{"device codes", "oauth_device_codes", `insert into oauth_device_codes (signature, user_code_signature, request, expires_at)
			select '%[1]s'||i, 'user-%[1]s'||i, '{}', %[2]s - interval '1 hour' from generate_series(1, %[3]d) i`},
		{"DPoP proofs", "oauth_dpop_proofs", `insert into oauth_dpop_proofs (jti, htu, expires_at)
			select '%[1]s'||i, 'https://broker.example/v1/oauth/token', %[2]s from generate_series(1, %[3]d) i`},
		{"DPoP nonces", "oauth_dpop_nonces", `insert into oauth_dpop_nonces (nonce, expires_at)
			select '%[1]s'||i, %[2]s from generate_series(1, %[3]d) i`},
		{"access tokens", "oauth_access_tokens", `insert into oauth_access_tokens (signature, request_id, request, expires_at)
			select '%[1]s'||i, '%[1]s'||i, '{}', %[2]s from generate_series(1, %[3]d) i`},
		{"narrowed access tokens", "oauth_narrowed_access_tokens", `insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint)
			select '%[1]s'||i, '%[1]s'||i, '{}', %[2]s, 'k' from generate_series(1, %[3]d) i`},
		{"session bindings", "oauth_session_bindings", `insert into oauth_session_bindings (session, principal, expires_at)
			select '%[1]s'||i, 'p', %[2]s from generate_series(1, %[3]d) i`},
		{"exchanged JWT ids", "oauth_exchange_jtis", `insert into oauth_exchange_jtis (jti, expires_at)
			select '%[1]s'||i, %[2]s from generate_series(1, %[3]d) i`},
		{"pod session registrations", "oauth_pod_sessions", `insert into oauth_pod_sessions (pod_uid, session, expires_at)
			select 'pod-'||i, '%[1]s'||i, %[2]s from generate_series(1, %[3]d) i`},
		{"pane session registrations", "oauth_pane_sessions", `insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at)
			select 'machine-'||(i %% 20), '%[1]s'||i, 'k', 1, %[2]s from generate_series(1, %[3]d) i`},
		{"result grants", "result_grants", `insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at)
			select gen_random_uuid(), md5('%[1]s'||i), 's', 's', 'p', '{}', '{}', repeat('a', 64), %[2]s from generate_series(1, %[3]d) i`},
		{"approve grants", "approve_grants", `insert into approve_grants (id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
			select gen_random_uuid(), md5('%[1]s'||i), (select id from launcher_credentials), 's', 's', 'p', '{}', '{}', repeat('a', 64), %[2]s from generate_series(1, %[3]d) i`},
		{"losses of access", "access_losses", `insert into access_losses (id, recorded_at, expires_at)
			select gen_random_uuid(), now(), %[2]s from generate_series(1, %[3]d) i`},
		{refreshTokens, "oauth_refresh_tokens", `insert into oauth_refresh_tokens (signature, request_id, request, expires_at)
			select '%[1]s'||i, '%[1]s'||i, '{}', %[2]s from generate_series(1, %[3]d) i`},
	}
}

func sweptTableOf(what string) sweptTable {
	for _, table := range sweptTables() {
		if table.what == what {
			return table
		}
	}
	panic("no swept table is named " + what)
}

const (
	stillLive = "now() + interval '1 day'"
	spent     = "now() - interval '1 second'"
)

func execute(t *testing.T, db oauthstore.Querier, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (x sweptTable) add(t *testing.T, db oauthstore.Querier, prefix, ends string, rows int) {
	t.Helper()
	execute(t, db, fmt.Sprintf(x.insert, prefix, ends, rows))
}

func poolWith(t *testing.T, url string, change func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	config, err := testpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	change(config)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func oneConnection(config *pgxpool.Config) { config.MinConns, config.MaxConns = 0, 1 }

type planNode struct {
	Rows          float64 `json:"Actual Rows"`
	Loops         float64 `json:"Actual Loops"`
	Filtered      float64 `json:"Rows Removed by Filter"`
	JoinsFiltered float64 `json:"Rows Removed by Join Filter"`
	Plans         []planNode
}

func (n planNode) handled() float64 {
	total := n.Loops * (n.Rows + n.Filtered + n.JoinsFiltered)
	for _, child := range n.Plans {
		total += child.handled()
	}
	return total
}

func rowsHandled(t *testing.T, tx pgx.Tx, statement string, args ...any) float64 {
	t.Helper()
	var raw []byte
	if err := tx.QueryRow(t.Context(), `explain (analyze, timing off, costs off, format json) `+statement,
		append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", statement, err)
	}
	var explained []struct{ Plan planNode }
	if err := json.Unmarshal(raw, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("read the plan %s: %v", raw, err)
	}
	return explained[0].Plan.handled()
}

func TestASweepIsPlannedForTheRowsThatAreThereNow(t *testing.T) {
	t.Parallel()
	statements := oauthstore.SweepStatements()
	statements[refreshTokens] = oauthstore.SweepRefreshPage
	var filled []string
	for _, x := range sweptTables() {
		filled = append(filled, x.what)
	}
	slices.Sort(filled)
	if swept := slices.Sorted(maps.Keys(statements)); !slices.Equal(filled, swept) {
		t.Errorf("this test fills %q; want each table that a sweep cleans: %q", filled, swept)
	}
	for _, x := range sweptTables() {
		live, backlog := []int{1}, 5000
		if x.what == "DPoP proofs" {
			live, backlog = []int{1, 20}, 43400
		}
		for _, rows := range live {
			t.Run(fmt.Sprintf("%s/%d", x.what, rows), func(t *testing.T) {
				t.Parallel()
				pool := poolWith(t, storetest.URL(t), oneConnection)
				s := oauthstore.New(pool)
				newCredential(t, pool)
				execute(t, pool, `alter table `+x.name+` set (autovacuum_enabled = false)`)
				x.add(t, pool, "live-", stillLive, rows)
				execute(t, pool, `analyze `+x.name)
				for range 7 {
					if err := s.Sweep(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				var mode string
				if err := pool.QueryRow(t.Context(), `show plan_cache_mode`).Scan(&mode); err != nil || mode != "auto" {
					t.Errorf("plan_cache_mode after the sweeps is %q (%v); want auto, for the other statements of the connection", mode, err)
				}
				x.add(t, pool, "spent-", spent, backlog)

				var statement string
				var kept, fresh int
				if err := pool.QueryRow(t.Context(), `select name, generic_plans, custom_plans from pg_prepared_statements where statement = $1`,
					statements[x.what]).Scan(&statement, &kept, &fresh); err != nil {
					t.Fatalf("find the sweep's delete on its connection: %v", err)
				}
				if kept != 0 || fresh < 7 {
					t.Errorf("PostgreSQL ran the delete %d times by a plan it had kept and planned it %d times; want no kept plan in at least 7 runs", kept, fresh)
				}
				argument := "1000"
				if x.what == refreshTokens {
					argument = `1000, null, '', null`
				}
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
				execute(t, tx, oauthstore.SweepPlans)
				if handled, most := rowsHandled(t, tx, `execute `+pgx.Identifier{statement}.Sanitize()+`(`+argument+`)`), 10*float64(rows+backlog); handled > most {
					t.Errorf("deleting 1000 of %d rows handled %.0f; want at most %.0f, since no row is compared with each of the 1000", rows+backlog, handled, most)
				}
			})
		}
	}
}

func TestAFailedDeleteOfASweepIsReportedAndLeavesItsConnectionAsItWas(t *testing.T) {
	t.Parallel()
	pool := poolWith(t, storetest.URL(t), oneConnection)
	s := oauthstore.New(pool)
	nonces := sweptTableOf("DPoP nonces")
	nonces.add(t, pool, "spent-", spent, 3)
	planCacheMode := func() (mode string) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `show plan_cache_mode`).Scan(&mode); err != nil {
			t.Fatalf("the connection after a sweep: %v", err)
		}
		return mode
	}
	before := planCacheMode()
	execute(t, pool, `create function refuse() returns trigger language plpgsql as 'begin raise exception ''no delete today''; end'`)
	execute(t, pool, `create trigger refuse before delete on `+nonces.name+` for each row execute function refuse()`)
	if err := s.Sweep(t.Context()); err == nil || !strings.Contains(err.Error(), nonces.what) || !strings.Contains(err.Error(), "no delete today") {
		t.Errorf("a sweep whose delete of %s fails: %v; want the delete's own error", nonces.what, err)
	}
	if after := planCacheMode(); after != before {
		t.Errorf("plan_cache_mode is %s on the connection after the failed delete; want %s, as before", after, before)
	}
	execute(t, pool, `drop trigger refuse on `+nonces.name)
	if err := s.Sweep(t.Context()); err != nil {
		t.Errorf("the next sweep on the same connection: %v", err)
	}
	if after := planCacheMode(); after != before {
		t.Errorf("plan_cache_mode is %s on the connection after a sweep; want %s, as before", after, before)
	}
	if opened := pool.Stat().NewConnsCount(); opened != 1 {
		t.Errorf("the pool opened %d connections; want the first one kept", opened)
	}
}

type countedConn struct {
	net.Conn
	bytes *atomic.Int64
}

func (c countedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.bytes.Add(int64(n))
	return n, err
}

func (c countedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.bytes.Add(int64(n))
	return n, err
}

func TestASweepLeavesTheSignaturesOfRefreshTokensInTheDatabase(t *testing.T) {
	t.Parallel()
	const stored = 2500
	var bytes atomic.Int64
	url := storetest.URL(t)
	pool := poolWith(t, url, func(config *pgxpool.Config) {
		oneConnection(config)
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return countedConn{conn, &bytes}, nil
		}
	})
	s := oauthstore.New(pool)
	signature := strings.Repeat("s", 60)
	tokens := sweptTableOf(refreshTokens)
	tokens.add(t, pool, signature, stillLive, stored)
	for sweep := range 3 {
		before := bytes.Load()
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if sent, most := bytes.Load()-before, int64(stored*len(signature)/10); sweep > 0 && sent > most {
			t.Errorf("a sweep past %d refresh tokens that all stay moved %d bytes; want at most %d, a tenth of their signatures", stored, sent, most)
		}
	}
	var left int
	if err := pool.QueryRow(t.Context(), `select count(*) from `+tokens.name).Scan(&left); err != nil || left != stored {
		t.Errorf("%d refresh tokens are left (%v); want all %d", left, err, stored)
	}
}

func TestASweepFindsTheRowsThatGoWithAnAccessTokenByTheirKey(t *testing.T) {
	const backlog = 5000
	oauthstore.SetSweepMaxBatches(t, 1)
	url := storetest.URL(t)
	pool, seed := poolWith(t, url, oneConnection), poolWith(t, url, oneConnection)
	s := oauthstore.New(pool)
	execute(t, seed, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects)
		values (gen_random_uuid(), 'pilot', 'uid', 1, 'r', 'o', '', '', '', '{}')`)
	tokens := sweptTableOf("access tokens")
	add := func(prefix, ends string, rows int) {
		t.Helper()
		tokens.add(t, seed, prefix, ends, rows)
		execute(t, seed, `insert into oauth_actor_access_tokens (binding_id, signature)
			select (select id from oauth_actor_bindings), $1||i from generate_series(1, $2::int) i`, prefix, rows)
	}
	for _, table := range []string{"oauth_access_tokens", "oauth_actor_access_tokens"} {
		execute(t, seed, `alter table `+table+` set (autovacuum_enabled = false)`)
	}
	add("live-", stillLive, 20)
	execute(t, seed, `analyze oauth_access_tokens, oauth_actor_access_tokens`)
	for i := range 7 {
		add(fmt.Sprintf("early-%d-", i), spent, 3)
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	add("spent-", spent, backlog)

	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	counted := func() (deleted, read int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select n_tup_del, seq_tup_read + coalesce(idx_tup_fetch, 0) from pg_stat_xact_user_tables
			where relname = 'oauth_actor_access_tokens'`).Scan(&deleted, &read); err != nil {
			t.Fatal(err)
		}
		return deleted, read
	}
	deletedBefore, readBefore := counted()
	if err := s.Sweep(oauthstore.WithTx(t.Context(), tx)); err != nil {
		t.Fatal(err)
	}
	deleted, read := counted()
	deleted, read = deleted-deletedBefore, read-readBefore
	if deleted != 1000 || read > 5*deleted {
		t.Errorf("the sweep deleted %d rows that go with an access token and read %d for them; want 1000, each found by its key", deleted, read)
	}
}

func TestASweepLeavesRowsThatAreHeldToALaterOne(t *testing.T) {
	const rows = 5
	for _, c := range []struct {
		name string
		held int
		hold func(t *testing.T, s *oauthstore.Store, tx pgx.Tx)
	}{
		{"another broker", 2, func(t *testing.T, s *oauthstore.Store, tx pgx.Tx) {
			t.Helper()
			oauthstore.SetSweepMaxBatches(t, 1)
			if err := s.Sweep(oauthstore.WithTx(t.Context(), tx)); err != nil {
				t.Fatal(err)
			}
			oauthstore.SetSweepMaxBatches(t, 10)
		}},
		{"a request", 1, func(t *testing.T, _ *oauthstore.Store, tx pgx.Tx) {
			t.Helper()
			for _, x := range sweptTables() {
				execute(t, tx, `select 1 from `+x.name+` limit 1 for update`)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			oauthstore.SetSweepBatch(t, 2)
			url := storetest.URL(t)
			pool := poolWith(t, url, func(*pgxpool.Config) {})
			impatient := poolWith(t, url, func(config *pgxpool.Config) { config.ConnConfig.RuntimeParams["lock_timeout"] = "1s" })
			newCredential(t, pool)
			for _, x := range sweptTables() {
				x.add(t, pool, "spent-", spent, rows)
			}
			wantLeft := func(when string, want int) {
				t.Helper()
				for _, x := range sweptTables() {
					var left int
					if err := pool.QueryRow(t.Context(), `select count(*) from `+x.name).Scan(&left); err != nil || left != want {
						t.Errorf("%s: %d %s are left (%v); want %d", when, left, x.what, err, want)
					}
				}
			}
			holder, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
			c.hold(t, oauthstore.New(pool), holder)

			s := oauthstore.New(impatient)
			if err := s.Sweep(t.Context()); err != nil {
				t.Fatalf("the sweep beside the held rows: %v", err)
			}
			wantLeft("after the sweep beside the held rows", c.held)
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := s.Sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantLeft("after the next sweep", 0)
		})
	}
}

func TestASweepComesBackToAHeldRefreshTokenWhileNewOnesComeIn(t *testing.T) {
	oauthstore.SetSweepBatch(t, 10)
	oauthstore.SetSweepMaxBatches(t, 1)
	url := storetest.URL(t)
	pool, other := poolWith(t, url, oneConnection), poolWith(t, url, oneConnection)
	s, tokens := oauthstore.New(pool), sweptTableOf(refreshTokens)
	sweep := func() {
		t.Helper()
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	tokens.add(t, other, "held-", spent, 1)
	tokens.add(t, other, "live-", stillLive, 9)
	holder, err := other.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, holder, `select 1 from oauth_refresh_tokens where signature = 'held-1' for update`)
	sweep()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		tokens.add(t, other, fmt.Sprintf("new-%d-", i), stillLive, 10)
		sweep()
	}
	var left int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_refresh_tokens where signature = 'held-1'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Error("a spent refresh token that was held at the first sweep is still there after five more; want each pass to end at the tokens that were there when it began")
	}
}
