package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWorkPoolReusesFourConnectionsAndKeepsRequestCapacity(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t, "pool_max_conns=6", "pool_min_conns=6", "pool_min_idle_conns=6")
	t.Cleanup(s.Close)
	work, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config := work.Config()
	if config.MaxConns != 4 || config.MinConns != 0 || config.MinIdleConns != 0 {
		t.Fatalf("work pool maximum/minimum/idle minimum = %d/%d/%d, want 4/0/0", config.MaxConns, config.MinConns, config.MinIdleConns)
	}
	var callers sync.WaitGroup
	for range 12 {
		callers.Go(func() {
			again, err := s.WorkPool(ctx)
			if err != nil || again != work {
				t.Errorf("concurrent WorkPool = %p, %v; want %p", again, err, work)
			}
		})
	}
	callers.Wait()
	held := make([]*pgxpool.Conn, 0, 4)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	pids := map[uint32]bool{}
	for range 4 {
		conn, err := work.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		pids[conn.Conn().PgConn().PID()] = true
		var timeout string
		if err := conn.QueryRow(ctx, "show idle_in_transaction_session_timeout").Scan(&timeout); err != nil || timeout != "30s" {
			t.Fatalf("work connection idle-in-transaction timeout = %q, %v; want 30s", timeout, err)
		}
	}
	if len(pids) != 4 || work.Stat().TotalConns() != 4 {
		t.Fatalf("held %d distinct backend pids, pool holds %d connections; want 4 each", len(pids), work.Stat().TotalConns())
	}
	requestCtx, cancelRequest := context.WithTimeout(ctx, time.Second)
	defer cancelRequest()
	var answer int
	if err := s.Pool.QueryRow(requestCtx, "select 42").Scan(&answer); err != nil || answer != 42 {
		t.Fatalf("request query with four work connections held = %d, %v", answer, err)
	}
	fifthCtx, cancelFifth := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelFifth()
	if conn, err := work.Acquire(fifthCtx); !errors.Is(err, context.DeadlineExceeded) {
		if conn != nil {
			conn.Release()
		}
		t.Fatalf("fifth work acquisition = %v, want deadline exceeded", err)
	}
	// ReadGrantLog must acquire work capacity even when request capacity is free.
	readCtx, cancelRead := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelRead()
	if _, err := ReadGrantLog(readCtx, s, GrantLogQuery{Limit: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("grant-log read with work saturated = %v, want deadline exceeded (no request fallback)", err)
	}
	for _, conn := range held {
		conn.Release()
	}
	held = nil
	s.Close()
	if _, err := work.Acquire(ctx); err == nil {
		t.Fatal("work pool still acquires after Store.Close")
	}
	if _, err := s.WorkPool(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("WorkPool after Close = %v, want ErrClosed", err)
	}
	s.Close()
}

func TestWorkPoolKeepsTheURLIdleTransactionOverride(t *testing.T) {
	s := emptySchemaStore(t, "idle_in_transaction_session_timeout=91s")
	t.Cleanup(s.Close)
	pool, err := s.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var timeout string
	if err := pool.QueryRow(context.Background(), "show idle_in_transaction_session_timeout").Scan(&timeout); err != nil || timeout != "91s" {
		t.Fatalf("work timeout = %q, %v; want URL override 91s", timeout, err)
	}
}

// TestWorkPoolSignsEachNewConnectionWithItsOwnToken holds the pool's four work connections, each
// signed in with a token minted for it (Open's and theirs make five mints), then makes them redial
// after the token moves on, as an RDS token's expiry moves it: the role's password and the stand-in
// minter's token change, and the first token is refused (28P01) over the work pool's own route.
// After a reset, two replacement work connections, held together so one backend cannot serve both,
// are new backends that each made a fresh mint and signed in by password, after the change, with
// the changed token. A pass logs those facts as one structured line (workPoolRedial). Only a server
// that asks for the password can refuse the first token: where pg_hba trusts the connection the
// test skips at the redial, except on GitHub Actions, where it fails (testdb.SkipOutsideCI).
func TestWorkPoolSignsEachNewConnectionWithItsOwnToken(t *testing.T) {
	ctx := context.Background()
	const firstToken = "work-pool-token"
	role, adminURL, databaseURL := passwordRole(t, firstToken)
	minter := &fakeMinter{token: firstToken}
	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	work, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := make([]*pgxpool.Conn, 0, 4)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range 4 {
		conn, err := work.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		var signedInAs string
		if err := conn.QueryRow(ctx, "select current_user").Scan(&signedInAs); err != nil || signedInAs != role {
			t.Fatalf("work connection signed in as %q, %v; want %s", signedInAs, err, role)
		}
	}
	calls := minter.minted()
	if len(calls) != 5 {
		t.Fatalf("minted %d tokens, want request Open's one and four work connections", len(calls))
	}
	want := mintCall{endpoint: endpointOf(t, databaseURL), user: role}
	for _, call := range calls {
		if call != want {
			t.Fatalf("minted for %+v, want %+v", call, want)
		}
	}

	const changedToken = "work-pool-token-2"
	changedAt := changeRolePassword(t, adminURL, role, changedToken)
	minter.set(changedToken)
	// The work pool's own route, bringing the first token and minting none: its refusal is the
	// password's, and every mint stays the pool's own.
	route := work.Config().ConnConfig.Copy()
	route.Password = firstToken
	var redial workPoolRedial
	if conn, err := pgx.ConnectConfig(ctx, route); err == nil {
		conn.Close(ctx)
		testdb.SkipOutsideCI(t, "the test server signed role %s in with the first token after its password changed (its pg_hba trusts the connection), so it cannot prove the work redial signed in with the changed token", role)
	} else if !refusedPassword(err) {
		t.Fatalf("the first token over the work pool's route after the password change = %v, want SQLSTATE 28P01", err)
	} else {
		var pgErr *pgconn.PgError
		errors.As(err, &pgErr)
		redial.OldTokenRefusal = pgErr.Code
	}
	first := map[uint32]bool{}
	for _, conn := range held {
		first[conn.Conn().PgConn().PID()] = true
		redial.FirstBackends = append(redial.FirstBackends, conn.Conn().PgConn().PID())
	}
	// Reset closes every work connection, each held one as it is released, as the end of its
	// lifetime or a lost server would: the acquisitions below must redial.
	work.Reset()
	for _, conn := range held {
		conn.Release()
	}
	held = held[:0]
	replacement := map[uint32]bool{}
	for i := 1; i <= 2; i++ {
		minted := len(minter.minted())
		conn, err := work.Acquire(ctx)
		if refusedPassword(err) {
			t.Fatalf("replacement work connection %d: sign-in refused after the token change (SQLSTATE 28P01), want it signed in with the changed token: %v", i, err)
		} else if err != nil {
			t.Fatalf("replacement work connection %d: %v", i, err)
		}
		held = append(held, conn)
		if calls := minter.minted(); len(calls) != minted+1 || calls[minted] != want {
			t.Fatalf("replacement work connection %d minted %+v, want one fresh token for %+v", i, calls[minted:], want)
		}
		var pid uint32
		var signedInAs, authenticated string
		var startedAfter bool
		if err := conn.QueryRow(ctx, "select pid, current_user, coalesce(system_user, ''), backend_start > $1 from pg_stat_activity where pid = pg_backend_pid()", changedAt).Scan(&pid, &signedInAs, &authenticated, &startedAfter); err != nil {
			t.Fatalf("read replacement work connection %d's backend: %v", i, err)
		}
		method, identity, _ := strings.Cut(authenticated, ":")
		switch {
		case pid != conn.Conn().PgConn().PID() || first[pid] || replacement[pid]:
			t.Fatalf("replacement work connection %d is backend %d; want a new one (first %v, replacements %v)", i, pid, first, replacement)
		case !startedAfter:
			t.Fatalf("replacement work connection %d is backend %d, which started before the password change", i, pid)
		case signedInAs != role || identity != role || (method != "scram-sha-256" && method != "md5" && method != "password"):
			t.Fatalf("replacement work connection %d signed in as %q, authenticated as %q; want %s by password", i, signedInAs, authenticated, role)
		}
		replacement[pid] = true
		redial.Replacements = append(redial.Replacements, workPoolRedialReplacement{Backend: pid, StartedAfterChange: startedAfter, FreshMints: len(minter.minted()) - minted, SignIn: method})
	}
	if calls = minter.minted(); len(calls) != 7 {
		t.Fatalf("minted %d tokens after the redial, want the first five and one for each replacement", len(calls))
	}
	observation, err := json.Marshal(redial)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s%s", workPoolRedialObservation, observation)
}

// workPoolRedialObservation starts the one line TestWorkPoolSignsEachNewConnectionWithItsOwnToken
// logs once its redial passed. cmd/cipherd's maintenance audit finds that line by this text and
// keeps it (readRedialObservation), and keeps no other output of the test.
const workPoolRedialObservation = "work-pool redial observation: "

// workPoolRedial is that line's JSON: the first work backends' process ids, the SQLSTATE that
// refused the first token, and for each replacement its backend, whether it started after the
// password change, its fresh mints and its sign-in method. It holds no token, password or role.
type workPoolRedial struct {
	FirstBackends   []uint32                    `json:"first_backends"`
	OldTokenRefusal string                      `json:"old_token_refusal"`
	Replacements    []workPoolRedialReplacement `json:"replacements"`
}

type workPoolRedialReplacement struct {
	Backend            uint32 `json:"backend"`
	StartedAfterChange bool   `json:"started_after_change"`
	FreshMints         int    `json:"fresh_mints"`
	SignIn             string `json:"sign_in"`
}

// Authentication needs a rejecting control. A trust-configured development
// server still exercises the mint hook above, but cannot prove the password was
// necessary; CI's password-authenticated server must run this assertion.
func TestWorkPoolCannotConnectWithoutItsMintedToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "work-pool-auth-token")
	if s, err := Open(ctx, databaseURL); err == nil {
		s.Close()
		testdb.SkipOutsideCI(t, "the test server trusts role %s with no password, so it cannot prove token authentication", role)
	} else if !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("connection without a token = %v, want password authentication refusal", err)
	}
	minter := &fakeMinter{token: "work-pool-auth-token"}
	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pool, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("work connection with its minted password: %v", err)
	}
}

// refusedPassword reports whether err is Postgres refusing the password a connection brought
// (invalid_password, SQLSTATE 28P01).
func refusedPassword(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "28P01"
}

// changeRolePassword sets role's password to password over a connection of the server's own login,
// as a token's expiry moves on the token a sign-in needs, and returns the server's clock once the
// change is committed. The role is quoted as an identifier, and the server quotes the password from
// a bound value, so no statement or error this test prints holds the password.
func changeRolePassword(t *testing.T, adminURL, role, password string) time.Time {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer admin.Close(ctx)
	var statement string
	if err := admin.QueryRow(ctx, "select format('alter role %s password %L', $1::text, $2::text)", pgx.Identifier{role}.Sanitize(), password).Scan(&statement); err != nil {
		t.Fatalf("quote the password change of role %s: %v", role, err)
	}
	if _, err := admin.Exec(ctx, statement); err != nil {
		t.Fatalf("change the password of role %s: %v", role, err)
	}
	var changedAt time.Time
	if err := admin.QueryRow(ctx, "select clock_timestamp()").Scan(&changedAt); err != nil {
		t.Fatalf("read the server's clock after the password change: %v", err)
	}
	return changedAt
}

func TestWorkPoolConnectionFailureNeverUsesTheRequestPool(t *testing.T) {
	ctx := context.Background()
	fail := errors.New("work sign-in refused")
	// Open a request connection first, then make only new connections fail.
	var refuse atomic.Bool
	s, err := Open(ctx, testDatabaseURL(t), func(config *pgxpool.Config) {
		config.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
			if refuse.Load() {
				return fail
			}
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	refuse.Store(true)
	if _, err := ReadGrantLog(ctx, s, GrantLogQuery{Limit: 1}); !errors.Is(err, fail) {
		t.Fatalf("grant-log sign-in failure = %v, want original work error", err)
	}
	if err := s.Pool.Ping(ctx); err != nil {
		t.Fatalf("existing request connection after work failure: %v", err)
	}
}

// TestContractAcquisitionsUseTheWorkPool is the inventory of the grant-log contract's database
// acquisitions: the period marks' tick, their pruning and the closure read before a page, the
// legacy page, and the bounded page, its size classification of an event and an event part's fill.
// Each takes its connection from Store.WorkPool and its lock, where it takes one, from the
// store/advisory registry, and none moves to the request pool when its work acquisition is
// saturated, fails or is cancelled. The inventory does not by itself classify refusal
// reconciliation.
//
// The private bounded-page, classification and exact-event part sources run here without a
// handler. Their canonical wire/envelope integration remains a separate skipped member until
// that integration exists; the source runs prove no HTTP response or complete-envelope budget.
func TestContractAcquisitionsUseTheWorkPool(t *testing.T) {
	const boundedPages = "bounded-pages canonical wire/envelope integration (after wire)"
	for _, member := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"mark tick", markTickAcquiresOnlyTheWorkPool},
		{"pruning", markPruningAcquiresOnlyTheWorkPool},
		{"closure read", periodClosureAcquiresOnlyTheWorkPool},
		{"legacy page", legacyPageAcquiresOnlyTheWorkPool},
		{"bounded page", publicPageAcquisition.run},
		{"classification", publicClassificationAcquisition.run},
		{"part-fill", publicPartAcquisition.run},
		{"bounded wire/envelope integration", acquisitionNotWritten(boundedPages, "canonical bounded response construction and complete-envelope sizing")},
	} {
		t.Run(member.name, member.run)
	}
}

// acquisitionNotWritten is an inventory member whose acquisition this head does not have: it
// skips, naming the acquisition and the plan task that writes it on Store.WorkPool and makes the
// member run.
func acquisitionNotWritten(task, acquisition string) func(t *testing.T) {
	return func(t *testing.T) {
		t.Skipf("first-written inventory member, not run: %s is not written at this head; plan task %s writes it on Store.WorkPool, with no request-pool fallback, and makes this member run", acquisition, task)
	}
}

type publicSourceAcquisition uint8

const (
	publicPageAcquisition publicSourceAcquisition = iota
	publicClassificationAcquisition
	publicPartAcquisition
)

// run uses the actual public source for an ordinary event, a bounded classification/replay,
// or an exact unfinished event's reconstruction and partial fill. Each has its own migrated
// store and a row from the canonical writer, not a fixture INSERT or a fake page source.
func (mode publicSourceAcquisition) run(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	event := loginEvent("workpool-public-source")
	window := 4096
	if mode != publicPageAcquisition {
		event.Service = strings.Repeat("s", 4<<20)
		window = 2 << 20
		if mode == publicClassificationAcquisition {
			window = 4 << 20
		}
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := AppendAudit(ctx, tx, event); err != nil {
		t.Fatalf("write the public source's audit row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var identity audit.ProjectionIdentity
	if err := s.Pool.QueryRow(ctx, `select source_generation, at, id from audit where actor = $1`, event.Actor).
		Scan(&identity.SourceGeneration, &identity.At, &identity.AuditID); err != nil {
		t.Fatalf("read the written public identity: %v", err)
	}
	q := PublicEventQuery{Since: identity.At, Until: identity.At.Add(time.Hour), Limit: 1}
	if mode == publicPartAcquisition {
		q.Unfinished, q.Limit = &identity, MaxGrantLogPage
	}
	hold := holdContractWorkPool(t, s)
	called := 0
	read := func(call context.Context) (int, error) {
		called = 0
		return ReadPublicEvents(call, s, q, func(p *PublicEvent) (bool, error) {
			called++
			if !sameIdentity(p.Identity(), identity) {
				t.Fatalf("public work source selected %+v, want full identity %+v", p.Identity(), identity)
			}
			if mode == publicPartAcquisition {
				// Reconstruct a prior output prefix before filling the next partial window.
				prefix := make([]byte, 1024)
				n, done, err := p.Window(call, prefix)
				if err != nil {
					return false, err
				}
				if done || n != len(prefix) {
					t.Fatalf("exact-event reconstruction: %d bytes, done %t", n, done)
				}
			}
			buf := make([]byte, window)
			n, done, err := p.Window(call, buf)
			if err != nil {
				return false, err
			}
			if mode == publicPageAcquisition {
				var got GrantLogEvent
				if !done || n == 0 || json.Unmarshal(buf[:n], &got) != nil || got.ID != identity.AuditID ||
					!got.At.Equal(identity.At) || got.SourceGeneration != audit.SourceGeneration(identity.SourceGeneration).String() ||
					got.Kind != "launcher_credential.token_login" || got.Actor != event.Actor {
					t.Fatalf("ordinary public work source returned %d bytes, done %t, event %+v", n, done, got)
				}
			} else {
				if done || n != len(buf) {
					t.Fatalf("bounded public source fill: %d bytes, done %t; want a full unfinished window", n, done)
				}
				if mode == publicClassificationAcquisition {
					// This is the private codec prefix budget, not an HTTP-envelope claim.
					if err := p.Rewind(); err != nil {
						return false, err
					}
					part := make([]byte, 2<<20)
					n, done, err := p.Window(call, part)
					if err != nil {
						return false, err
					}
					if done || n != len(part) || !bytes.Equal(part, buf[:n]) {
						t.Fatal("classification and replay did not share the selected public event")
					}
				}
			}
			hold.requireRequestUntouched("during the native public source fill")
			return mode == publicPageAcquisition, nil
		})
	}
	call, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	selected, err := read(call)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || selected != 0 || called != 0 {
		t.Fatalf("public source with every work connection held: selected %d, callbacks %d, %v; want the work acquisition's deadline and no output",
			selected, called, err)
	}
	hold.requireBlocked()
	hold.release()
	selected, err = read(ctx)
	if err != nil || selected != 1 || called != 1 {
		t.Fatalf("public source after work release: selected %d, callbacks %d, %v; want the period's one event", selected, called, err)
	}
	hold.requireUsed()
}

// legacyPageAcquiresOnlyTheWorkPool is the inventory's legacy page, the numeric-cursor page
// ReadGrantLog reads, on a migrated store of its own. With every work connection held and request
// capacity free, the read waits for a work connection until its context's deadline and fails with
// that deadline, and the request pool counts no acquisition of it, granted or given up. Once the
// work connections are released the same read answers the period's row, through the work pool
// again and still not the request pool. A work connection that fails to sign in is
// TestWorkPoolConnectionFailureNeverUsesTheRequestPool's case.
func legacyPageAcquiresOnlyTheWorkPool(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	const actor = "launcher:6f1d3c2e-8a4b-4f5e-9c7d-0b1a2e3f4d5c"
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := AppendAudit(ctx, tx, loginEvent(strings.TrimPrefix(actor, "launcher:"))); err != nil {
		t.Fatalf("write the period's audit row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var since time.Time
	if err := s.Pool.QueryRow(ctx, `select at from audit where actor = $1`, actor).Scan(&since); err != nil {
		t.Fatalf("read the period's database timestamp: %v", err)
	}
	page := GrantLogQuery{Since: since, Until: since.Add(time.Hour), Limit: 1}
	work, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := make([]*pgxpool.Conn, 0, WorkPoolSize)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range WorkPoolSize {
		conn, err := work.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold work connection %d of %d: %v", len(held)+1, WorkPoolSize, err)
		}
		held = append(held, conn)
	}
	// Request capacity is free: a request statement runs while every work connection is held,
	// and gives its connection back.
	var one int
	if err := s.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("request statement with every work connection held = %d, %v", one, err)
	}
	request, saturated := s.Pool.Stat(), work.Stat()
	if request.AcquiredConns() != 0 || saturated.AcquiredConns() != WorkPoolSize {
		t.Fatalf("request pool holds %d of %d connections and work pool %d of %d; want request capacity free and every work connection held",
			request.AcquiredConns(), request.MaxConns(), saturated.AcquiredConns(), saturated.MaxConns())
	}
	untouched := func(when string) {
		t.Helper()
		if now := s.Pool.Stat(); now.AcquireCount() != request.AcquireCount() || now.CanceledAcquireCount() != request.CanceledAcquireCount() {
			t.Fatalf("legacy page %s acquired %d request connections and gave up %d; want the request pool untouched",
				when, now.AcquireCount()-request.AcquireCount(), now.CanceledAcquireCount()-request.CanceledAcquireCount())
		}
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 100*time.Millisecond)
	events, err := ReadGrantLog(readCtx, s, page)
	cancelRead()
	if !errors.Is(err, context.DeadlineExceeded) || events != nil {
		t.Fatalf("legacy page with every work connection held = %d events, %v; want the work acquisition's deadline (no request fallback)", len(events), err)
	}
	if gaveUp := work.Stat().CanceledAcquireCount() - saturated.CanceledAcquireCount(); gaveUp != 1 {
		t.Fatalf("legacy page with every work connection held gave up %d work acquisitions at its deadline, want 1", gaveUp)
	}
	untouched("with every work connection held")
	for _, conn := range held {
		conn.Release()
	}
	held = nil
	events, err = ReadGrantLog(ctx, s, page)
	if err != nil {
		t.Fatalf("legacy page after the work connections were released: %v", err)
	}
	if len(events) != 1 || events[0].Kind != "launcher_credential.token_login" || events[0].Actor != actor || !events[0].At.Equal(since) {
		t.Fatalf("legacy page after the work connections were released = %+v, want the period's one launcher_credential.token_login row", events)
	}
	if work.Stat().AcquireCount() <= saturated.AcquireCount() {
		t.Fatal("legacy page after the work connections were released acquired no work connection")
	}
	untouched("after the work connections were released")
}

// contractWorkPoolHold keeps every work connection until release. Its snapshots distinguish a
// cancelled work acquisition from any request-pool fallback, including a fallback that fails.
type contractWorkPoolHold struct {
	t                  *testing.T
	store              *Store
	work               *pgxpool.Pool
	request, saturated *pgxpool.Stat
	held               []*pgxpool.Conn
}

func holdContractWorkPool(t *testing.T, s *Store) *contractWorkPoolHold {
	t.Helper()
	ctx := testwait.Context(t)
	work, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hold := &contractWorkPoolHold{t: t, store: s, work: work}
	t.Cleanup(hold.release)
	for range WorkPoolSize {
		conn, err := work.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold work connection %d of %d: %v", len(hold.held)+1, WorkPoolSize, err)
		}
		hold.held = append(hold.held, conn)
	}
	var one int
	if err := s.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("request statement with every work connection held = %d, %v", one, err)
	}
	hold.request, hold.saturated = s.Pool.Stat(), work.Stat()
	if hold.request.AcquiredConns() != 0 || hold.saturated.AcquiredConns() != WorkPoolSize {
		t.Fatalf("request pool holds %d connections and work pool %d; want free request capacity and %d held work connections",
			hold.request.AcquiredConns(), hold.saturated.AcquiredConns(), WorkPoolSize)
	}
	return hold
}

func (hold *contractWorkPoolHold) release() {
	for _, conn := range hold.held {
		conn.Release()
	}
	hold.held = nil
}

func (hold *contractWorkPoolHold) requireRequestUntouched(when string) {
	hold.t.Helper()
	now := hold.store.Pool.Stat()
	if now.AcquireCount() != hold.request.AcquireCount() || now.CanceledAcquireCount() != hold.request.CanceledAcquireCount() {
		hold.t.Fatalf("%s acquired %d request connections and gave up %d; want the request pool untouched",
			when, now.AcquireCount()-hold.request.AcquireCount(), now.CanceledAcquireCount()-hold.request.CanceledAcquireCount())
	}
}

func (hold *contractWorkPoolHold) requireBlocked() {
	hold.t.Helper()
	if gaveUp := hold.work.Stat().CanceledAcquireCount() - hold.saturated.CanceledAcquireCount(); gaveUp != 1 {
		hold.t.Fatalf("with every work connection held, gave up %d work acquisitions; want one at the call's deadline", gaveUp)
	}
	hold.requireRequestUntouched("with every work connection held")
}

func (hold *contractWorkPoolHold) requireUsed() {
	hold.t.Helper()
	now := hold.work.Stat()
	if now.AcquireCount() <= hold.saturated.AcquireCount() || now.AcquiredConns() != 0 {
		hold.t.Fatalf("after release, work acquisitions grew by %d and %d connections remain held; want a completed work acquisition",
			now.AcquireCount()-hold.saturated.AcquireCount(), now.AcquiredConns())
	}
	hold.requireRequestUntouched("after the work connections were released")
}

func markTickAcquiresOnlyTheWorkPool(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	generation := readGenerations(t, s).Active
	before := auditMarkDatabaseTime(t, s)
	hold := holdContractWorkPool(t, s)
	call, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	written, err := WriteAuditMark(call, s)
	cancel()
	if written || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("mark tick with every work connection held = %t, %v; want false and the work acquisition's deadline", written, err)
	}
	hold.requireBlocked()
	hold.release()
	if written, err := WriteAuditMark(ctx, s); err != nil || !written {
		t.Fatalf("mark tick after work release = %t, %v; want a committed mark", written, err)
	}
	hold.requireUsed()
	after := auditMarkDatabaseTime(t, s)
	marks := readAuditMarks(t, s)
	if len(marks) != 1 || marks[0].Generation != generation || marks[0].At.Before(before) || marks[0].At.After(after) {
		t.Fatalf("mark tick committed %+v; want one mark in generation %s at [%s, %s]", marks, generation, before, after)
	}
}

func markPruningAcquiresOnlyTheWorkPool(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	generation := readGenerations(t, s).Active
	mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation) values
		(statement_timestamp() - interval '72 hours', '1'::xid8, $1),
		(statement_timestamp() - interval '49 hours', '2'::xid8, $1),
		(statement_timestamp() - interval '25 hours', '3'::xid8, $1)`, generation)
	marksBefore := readAuditMarks(t, s)
	// Keep real audit and frozen-facts rows beside the disposable marks. Pruning must leave
	// both present and byte-for-byte unchanged, not merely delete the right mark count.
	const credential = "workpool-mark-pruning"
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := AppendAudit(ctx, tx, loginEvent(credential)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
		select source_generation, id, at, '{}'::jsonb, statement_timestamp() from audit where actor = $1`, "launcher:"+credential)
	const preservedRows = `select to_jsonb(a)::text, to_jsonb(b)::text
		from audit a join audit_facts_backfill b
		on b.source_generation = a.source_generation and b.audit_id = a.id and b.at = a.at
		where a.actor = $1`
	var auditBefore, factsBefore string
	if err := s.Pool.QueryRow(ctx, preservedRows, "launcher:"+credential).Scan(&auditBefore, &factsBefore); err != nil {
		t.Fatal(err)
	}
	hold := holdContractWorkPool(t, s)
	call, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	deleted, err := PruneAuditMarks(call, s)
	cancel()
	if deleted != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pruning with every work connection held = %d, %v; want zero and the work acquisition's deadline", deleted, err)
	}
	hold.requireBlocked()
	hold.release()
	if deleted, err := PruneAuditMarks(ctx, s); err != nil || deleted != 2 {
		t.Fatalf("pruning after work release = %d, %v; want two deleted expired marks", deleted, err)
	}
	hold.requireUsed()
	if marks := readAuditMarks(t, s); !slices.Equal(marks, marksBefore[2:]) {
		t.Fatalf("pruning kept %+v; want only the newest expired mark %+v", marks, marksBefore[2:])
	}
	var auditAfter, factsAfter string
	if err := s.Pool.QueryRow(ctx, preservedRows, "launcher:"+credential).Scan(&auditAfter, &factsAfter); err != nil {
		t.Fatalf("read audit and frozen facts after pruning: %v", err)
	}
	if auditAfter != auditBefore || factsAfter != factsBefore {
		t.Fatalf("pruning changed audit or frozen facts: audit %q -> %q, facts %q -> %q", auditBefore, auditAfter, factsBefore, factsAfter)
	}
}

func periodClosureAcquiresOnlyTheWorkPool(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	until := auditMarkDatabaseTime(t, s)
	auditMarkTimeAfter(t, s, until)
	requireAuditPeriodClosed(t, s, until, false)
	hold := holdContractWorkPool(t, s)
	call, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	closed, err := AuditPeriodClosed(call, s, until)
	cancel()
	if closed || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("closure with every work connection held = %t, %v; want false and the work acquisition's deadline", closed, err)
	}
	hold.requireBlocked()
	hold.release()
	requireAuditPeriodClosed(t, s, until, false)
	if written, err := WriteAuditMark(ctx, s); err != nil || !written {
		t.Fatalf("write the closure proof after work release = %t, %v", written, err)
	}
	waitForAuditPeriodClosure(t, s, until)
	hold.requireUsed()
	marks := readAuditMarks(t, s)
	if len(marks) != 1 {
		t.Fatalf("closure fixture has %+v; want the one committed mark", marks)
	}
	requireAuditPeriodClosed(t, s, marks[0].At, false)
}
