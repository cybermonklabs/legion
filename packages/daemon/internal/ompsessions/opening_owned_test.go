package ompsessions

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func seedOwnedSession(t *testing.T, server leftServer) {
	t.Helper()
	ctx := context.Background()
	admin := connectFor(t, server.admin)
	for _, sql := range createTables {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.Exec(ctx, "GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files, public.omp_session_files_parts TO "+server.names.client); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, $3, $4)",
		podSessionFile, session, podSessionWritten, len(session)); err != nil {
		t.Fatal(err)
	}
}

// pgx preserves DialFunc in Config's copy, so routing the replacement needs no production seam.
func TestOpeningSelectionFollowsAReopenedConnection(t *testing.T) {
	t.Parallel()
	servers := startLeftServers(t, postgres16, postgres18)
	legacy, capable := servers[0], servers[1]
	seedOwnedSession(t, legacy)
	seedOwnedSession(t, capable)
	ctx := context.Background()
	config, err := pgx.ParseConfig(legacy.client)
	if err != nil {
		t.Fatal(err)
	}
	trace := &tracer{}
	config.Tracer, config.DefaultQueryExecMode = trace, pgx.QueryExecModeDescribeExec
	toCapable := false
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if toCapable {
			address = filepath.Join(capable.socketDir, ".s.PGSQL.5432")
			network = "unix"
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	dialled, err := pg.DialSessionStore(ctx, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := &Conn{c: dialled}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	first := raw(conn)
	if conn.openingVersion != openingUnread {
		t.Fatal("a fresh Conn did not start unread")
	}
	for i, server := range []leftServer{legacy, capable} {
		trace.take()
		content, found, err := Read(ctx, conn, podSessionFile)
		sent, connects := trace.take()
		want, version, cache := OpenRead16, postgres16.version, openingLegacy
		if i == 1 {
			want, version, cache = OpenRead17, postgres18.version, openingCapable
		}
		if err != nil || !found || string(content) != session {
			t.Fatalf("Read after physical selection %d = %q, %t, %v; want the original session whole", i, content, found, err)
		}
		if connects != i || len(sent) == 0 || len(openings(sent)) != 1 || sent[0].sql != want || conn.openingVersion != cache || conn.IsClosed() {
			t.Fatalf("selection %d: connects=%d openings=%v statements=%q cache=%d closed=%t", i, connects, openings(sent), texts(sent), conn.openingVersion, conn.IsClosed())
		}
		if got := postgresVersion(t, raw(conn)); got != version {
			t.Fatalf("selection %d reached PostgreSQL %s, want %s", i, got, version)
		}
		if !alive(t, connectFor(t, server.admin), raw(conn).PgConn().PID()) {
			t.Fatal("the selected backend is not alive on its actual server")
		}
		// Another operation reuses the cached capability and the exact same physical backend.
		pid, physical := raw(conn).PgConn().PID(), raw(conn)
		trace.take()
		if at, ok, err := Written(ctx, conn, podSessionFile); err != nil || !ok || at.UnixMilli() != podSessionWritten {
			t.Fatalf("Written on the selected backend = %v, %t, %v", at, ok, err)
		}
		reused, connects := trace.take()
		if connects != 0 || raw(conn) != physical || raw(conn).PgConn().PID() != pid || len(openings(reused)) != 1 || reused[0].sql != want {
			t.Fatal("cached selection did not keep the connection and matching whole opening")
		}
		if i == 0 {
			toCapable = true
			if err := first.Close(ctx); err != nil {
				t.Fatal(err)
			}
		} else if raw(conn) == first || !first.IsClosed() {
			t.Fatal("the Conn still holds the first physical connection, or left it open")
		}
	}
	for _, status := range []string{"", "not-a-version"} {
		name := status
		if name == "" {
			name = "missing"
		}
		t.Run("replacement metadata refused/"+name, func(t *testing.T) {
			refusing := startMetadataBackend(t, status)
			target, err := pgx.ParseConfig(refusing.address)
			if err != nil {
				t.Fatal(err)
			}
			config, err := pgx.ParseConfig(legacy.client)
			if err != nil {
				t.Fatal(err)
			}
			trace := &tracer{}
			config.Tracer, config.DefaultQueryExecMode = trace, pgx.QueryExecModeDescribeExec
			replacing := false
			config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				if replacing {
					network, address = "unix", filepath.Join(target.Host, ".s.PGSQL.5432")
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
			dialled, err := pg.DialSessionStore(ctx, config, nil)
			if err != nil {
				t.Fatal(err)
			}
			conn := &Conn{c: dialled}
			t.Cleanup(func() { _ = conn.Close(ctx) })
			first := raw(conn)
			admin := connectFor(t, legacy.admin)
			trace.take()
			trace.hook(func(c *pgx.Conn, sql string) {
				if !replacing && isWork(sql) {
					replacing = true
					endBackend(t, admin, c.PgConn().PID())
				}
			})
			_, _, err = Read(ctx, conn, podSessionFile)
			trace.hook(nil)
			sent, connects := trace.take()
			if !errors.Is(err, ErrOpeningMetadata) || !replacing || connects != 1 || len(openings(sent)) != 1 ||
				raw(conn) == first || !first.IsClosed() || conn.IsClosed() || conn.openingVersion != openingUnread {
				t.Fatalf("replacement refusal=%v replaced=%t connects=%d openings=%v same=%t old-closed=%t new-closed=%t cache=%d",
					err, replacing, connects, openings(sent), raw(conn) == first, first.IsClosed(), conn.IsClosed(), conn.openingVersion)
			}
			replacement := raw(conn)
			if _, _, err := Read(ctx, conn, podSessionFile); !errors.Is(err, ErrOpeningMetadata) {
				t.Fatalf("the same replacement's next Read = %v, want metadata refusal", err)
			}
			if sent, connects := trace.take(); len(sent) != 0 || connects != 0 || raw(conn) != replacement || conn.IsClosed() || conn.openingVersion != openingUnread {
				t.Fatal("the refusing replacement sent SQL, retried, closed or populated its cache")
			}
			if err := conn.Close(ctx); err != nil {
				t.Fatal(err)
			}
			refusing.holdNoSQL(t)
		})
	}
}

func TestTheOpeningStopsALeftTransactionTimeoutThroughAPool(t *testing.T) {
	t.Parallel()
	server := startLeftServers(t, postgres18)[0]
	startLeftPool(t, &server)
	seedOwnedSession(t, server)
	ctx := context.Background()
	direct := connectFor(t, server.admin)
	leaving := connectFor(t, server.pooled)
	pgBouncerVersion(t, connectFor(t, server.console))
	var actual string
	if err := direct.QueryRow(ctx, "SHOW server_version").Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if reported := leaving.PgConn().ParameterStatus("server_version"); reported != actual {
		t.Fatalf("pool startup server_version=%q, actual backend=%q; the welcome metadata must be refreshed on upgrade", reported, actual)
	}
	const pause = 600 * time.Millisecond
	left := (pause / 2).String()
	if _, err := leaving.Exec(ctx, "SET default_transaction_isolation = 'serializable'; SET default_transaction_read_only = on; SET transaction_timeout = '"+left+"'"); err != nil {
		t.Fatal(err)
	}
	pid, value, err := backendReads(ctx, leaving, "current_setting('transaction_timeout')")
	if err != nil || value != left {
		t.Fatalf("leave pool backend timer: backend=%d value=%q error=%v", pid, value, err)
	}
	if err := leaving.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"Read", "Replace"} {
		t.Run(operation, func(t *testing.T) {
			trace := &tracer{}
			conn := tracedConn(t, server.pooled, trace)
			if got := raw(conn).PgConn().ParameterStatus("server_version"); got != actual {
				t.Fatalf("the next pool client reports %q, actual %q", got, actual)
			}
			before, value, err := backendReads(ctx, raw(conn), "current_setting('transaction_timeout')")
			if err != nil || before != pid || value != left {
				t.Fatalf("pool did not reuse backend %d with timer %s: %d %q %v", pid, left, before, value, err)
			}
			trace.take()
			paused := false
			trace.hook(func(_ *pgx.Conn, sql string) {
				if isWork(sql) && !paused {
					paused = true
					time.Sleep(pause)
				}
			})
			if operation == "Read" {
				content, found, err := Read(ctx, conn, podSessionFile)
				if err != nil || !found || string(content) != session {
					t.Fatalf("pooled Read = %q, %t, %v", content, found, err)
				}
			} else if err := Replace(ctx, conn, podSessionFile, int64(len(session)), []byte(session), leftReplacedAt); err != nil {
				t.Fatal(err)
			}
			trace.hook(nil)
			sent, connects := trace.take()
			after, value, err := backendReads(ctx, raw(conn), "current_setting('transaction_timeout')")
			if err != nil || !paused || connects != 0 || after != pid || value != left || conn.IsClosed() || len(openings(sent)) != 1 {
				t.Fatalf("pooled %s: pause=%t reconnects=%d backend=%d value=%q closed=%t error=%v; want same backend %d and %s",
					operation, paused, connects, after, value, conn.IsClosed(), err, pid, left)
			}
			work := slices.IndexFunc(sent, func(s sentTo) bool { return isWork(s.sql) })
			if work < 0 {
				t.Fatal("the operation sent no work")
			}
			// The last matching completed work record correlates this operation on the reused backend.
			mark := "pooled-opening-complete-" + operation
			if _, err := raw(conn).Exec(ctx, "SELECT '"+mark+"'"); err != nil {
				t.Fatal(err)
			}
			text, err := completedOpening(readOwnedLog(t, server, mark), server.names.database, pid, sent[work].sql)
			if err != nil {
				t.Fatal(err)
			}
			want := OpenRead17
			if operation == "Replace" {
				want = OpenWrite17
			}
			if text != want || sent[0].sql != want {
				t.Fatalf("pooled %s did not use its complete matching message", operation)
			}
			if failure := openingOrderFailure(text); failure != "" {
				t.Fatal(failure)
			}
			for _, read := range []bool{true, false} {
				var isolation, access string
				failure := errors.New("callback refusal")
				err := inTransaction(ctx, conn, read, func(p pinned) error {
					if err := p.queryRow(ctx, testMark+"SELECT current_setting('transaction_isolation'), current_setting('transaction_read_only')").Scan(&isolation, &access); err != nil {
						return err
					}
					return failure
				})
				if err != failure || isolation != "read committed" || (access == "on") != read {
					t.Fatalf("pooled callback: %v isolation=%q access=%q", err, isolation, access)
				}
				assertTimerRestored(t, raw(conn), left)
				tx, err := raw(conn).BeginTx(ctx, pgx.TxOptions{BeginQuery: delayedOpening(t, openingFor(raw(conn), read), pause)})
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				assertTimerRestored(t, raw(conn), left)
			}
		})
	}
	if content, found, err := Read(ctx, mustConnectOwned(t, server.client), podSessionFile); err != nil || !found || string(content) != session {
		t.Fatalf("the pool changed the original content: %q, %t, %v", content, found, err)
	}
}

func mustConnectOwned(t *testing.T, address string) *Conn {
	t.Helper()
	conn, err := ConnectURL(context.Background(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// psqlOnOwned runs the psql of the server's own tree on its socket, as postgres on names.database,
// with PGAPPNAME=psql, and answers what psql wrote.
func psqlOnOwned(server leftServer, args ...string) ([]byte, error) {
	psql := exec.Command(server.psql, append([]string{"-h", server.socketDir, "-p", strconv.Itoa(leftServerPort), "-U", "postgres",
		"-d", server.names.database, "-X", "-q", "-A", "-t"}, args...)...)
	psql.Env = append(os.Environ(), "PGAPPNAME=psql")
	return psql.CombinedOutput()
}

// psql receives each original constant as one -c argument, without interpolating or rewriting it.
// Real reads check the isolation, access mode and pins under hostile defaults; writes prove both
// COMMIT and ROLLBACK by the rows another connection reads afterwards.
func TestTheOpeningsArePlainSQLThatPsqlSendsAsTheyStand(t *testing.T) {
	t.Parallel()
	for _, fixture := range []postgresFixture{postgres16, postgres18} {
		t.Run(fixture.version, func(t *testing.T) {
			t.Parallel()
			server := startLeftServers(t, fixture)[0]
			admin := connectFor(t, server.admin)
			if _, err := admin.Exec(context.Background(), "CREATE TABLE public.psql_opening_result (name text)"); err != nil {
				t.Fatal(err)
			}
			for _, form := range openingForms {
				if form.capable != (fixture == postgres18) {
					continue
				}
				for _, ending := range []string{"COMMIT", "ROLLBACK"} {
					t.Run(form.name+"/"+ending, func(t *testing.T) {
						access, rowSecurity := "off", "on"
						if form.read {
							access, rowSecurity = "on", "off"
						}
						args := []string{"-v", "ON_ERROR_STOP=1", "-c", "SET application_name = 'outside-psql'; SET default_transaction_isolation = 'serializable'; SET default_transaction_read_only = on",
							"-c", form.text,
							"-c", "SELECT 'opening-check', current_setting('transaction_isolation'), current_setting('transaction_read_only'), current_setting('search_path'), current_setting('restrict_nonsystem_relation_kind'), current_setting('row_security'), current_setting('application_name'), current_setting('synchronous_commit'), current_setting('exit_on_error'), current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout')"}
						if !form.read {
							args = append(args, "-c", "INSERT INTO public.psql_opening_result VALUES ('"+form.name+"-"+ending+"')")
						}
						args = append(args, "-c", ending, "-c", "SELECT 'outside-check', current_setting('application_name'), current_setting('transaction_isolation'), current_setting('transaction_read_only')")
						out, err := psqlOnOwned(server, args...)
						want := "opening-check|read committed|" + access + "|pg_catalog, pg_temp|view, foreign-table|" + rowSecurity + "|legion-session-client|on|off|0|0|0"
						if err != nil || !slices.Contains(strings.Split(string(out), "\n"), want) || !strings.Contains(string(out), "outside-check|outside-psql|serializable|on") {
							t.Fatalf("psql -c %s, %s = %v:\n%s\nwant %s and restored outside defaults", form.name, ending, err, out, want)
						}
						var count int
						wantCount := 0
						if !form.read && ending == "COMMIT" {
							wantCount = 1
						}
						if err := admin.QueryRow(context.Background(), "SELECT count(*) FROM public.psql_opening_result WHERE name = $1", form.name+"-"+ending).Scan(&count); err != nil || count != wantCount {
							t.Fatalf("psql %s %s left %d rows: %v", form.name, ending, count, err)
						}
					})
				}
			}
		})
	}
}
