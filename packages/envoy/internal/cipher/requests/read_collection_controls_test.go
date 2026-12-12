package requests

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readControlConnect(t testing.TB, config *pgx.ConnConfig) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(testwait.Context(t), config.Copy())
	if err != nil {
		t.Fatalf("control connection: %s", readObservationError(err))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Errorf("close control: %s", readObservationError(err))
		}
	})
	return conn
}

func readControlConfig(t testing.TB) *pgx.ConnConfig {
	t.Helper()
	config, err := pgx.ParseConfig(storetest.URL(t))
	if err != nil {
		t.Fatal("control URL does not parse")
	}
	return config
}

func readControlExec(t testing.TB, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(testwait.Context(t), sql); err != nil {
		t.Fatalf("control SQL: %s", readObservationError(err))
	}
}

type readControlCommand struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

func readRunControl(t testing.TB, conn *pgx.Conn, sql string) *readControlCommand {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	command := &readControlCommand{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(command.done)
		_, command.err = conn.Exec(ctx, sql)
	}()
	t.Cleanup(func() { cancel(); <-command.done })
	return command
}

func readControlObserver(t testing.TB, config *pgx.ConnConfig, relations []string) *readCollection {
	t.Helper()
	c, err := openReadCollection(t, config, relations)
	if err != nil {
		t.Fatalf("control observer: %s", readObservationError(err))
	}
	t.Cleanup(func() { c.end() }) // controls assert semantic failure reasons themselves
	return c
}

func readHasFailure(failures []readFailure, reason string, pid, relid uint32) bool {
	return slices.ContainsFunc(failures, func(f readFailure) bool {
		return f.Reason == reason && (pid == 0 || f.PID == pid) && (relid == 0 || f.Relid == relid)
	})
}

func readAwaitSample(t testing.TB, c *readCollection, what string, matches func(readObservation) bool) readObservation {
	t.Helper()
	return testwait.Until(t, what, func() (readObservation, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, s := range c.observations {
			if matches(s) {
				return s, true
			}
		}
		select {
		case <-c.done:
			t.Fatal("observer ended before control evidence")
		default:
		}
		return readObservation{}, false
	})
}

func TestReadCollectionLifecyclePostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	c := readControlObserver(t, config, nil)
	for range 2 {
		entered, release := make(chan struct{}), make(chan struct{})
		measured := config.Copy()
		measured.AfterConnect = func(ctx context.Context, _ *pgconn.PgConn) error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		type result struct {
			conn *pgx.Conn
			life *readLifetime
			err  error
		}
		connected := make(chan result, 1)
		var released sync.Once
		unblock := func() { released.Do(func() { close(release) }) }
		received := false
		t.Cleanup(func() {
			unblock()
			if !received {
				r := <-connected
				if r.conn != nil {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = r.conn.Close(ctx)
				}
			}
		})
		go func() { conn, l, err := c.connect(t.Context(), measured); connected <- result{conn, l, err} }()
		select {
		case <-entered:
		case r := <-connected:
			received = true
			t.Fatalf("connection ended before metadata hook: %s", readObservationError(r.err))
		case <-testwait.Context(t).Done():
			t.Fatal("connection metadata hook did not arrive")
		}
		c.mu.Lock()
		pid := c.lifetimes[len(c.lifetimes)-1].PID
		c.mu.Unlock()
		readAwaitSample(t, c, "metadata-confirmed startup before ConnectConfig returns", func(s readObservation) bool {
			return slices.ContainsFunc(s.Actors, func(a readActor) bool { return a.PID == pid })
		})
		unblock()
		r := <-connected
		received = true
		if r.err != nil || r.conn.PgConn().PID() != pid || pid == c.observerPID {
			t.Fatal("startup PID metadata mismatch")
		}
		c.closing(r.life)
		if err := r.conn.Close(t.Context()); err != nil {
			t.Fatal(readObservationError(err))
		}
		c.closed(r.life)
		readAwaitSample(t, c, "backend exit during the continuous collection gap", func(s readObservation) bool {
			return s.Sent.After(r.life.Closed) && !slices.ContainsFunc(s.Actors, func(a readActor) bool { return a.PID == pid })
		})
	}
	if failures := c.end(); len(failures) != 0 {
		t.Fatalf("valid lifecycle rejected: %+v", failures)
	}
	for _, l := range c.lifetimes {
		if l.PID == 0 || l.Connected.Before(l.Began) || l.Closed.Before(l.Connected) || l.Absent.Before(l.Closed) {
			t.Fatalf("invalid measured lifetime: %+v", l)
		}
	}
	if !c.conn.IsClosed() {
		t.Fatal("observer connection leaked")
	}
}

func TestReadCollectionActiveBackendPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	actor := readControlConnect(t, config)
	pid := actor.PgConn().PID()
	c := readControlObserver(t, config, nil)
	idle := readAwaitSample(t, c, "an idle non-exempt client visit", func(s readObservation) bool {
		return slices.ContainsFunc(s.Actors, func(a readActor) bool { return a.PID == pid && a.State != nil && *a.State == "idle" })
	})
	command := readRunControl(t, actor, `select pg_sleep(60)`)
	readAwaitSample(t, c, "the same client active inside a connection gap", func(s readObservation) bool {
		return s.Sent.After(idle.Returned) && slices.ContainsFunc(s.Actors, func(a readActor) bool { return a.PID == pid && a.State != nil && *a.State == "active" })
	})
	failures := c.end()
	command.cancel()
	<-command.done
	if !readHasFailure(failures, "other_active_backend", pid, 0) {
		t.Fatalf("active actor was not rejected: %+v", failures)
	}
	for _, f := range failures {
		if f.Reason == "other_active_backend" && f.Sent.Equal(idle.Sent) {
			t.Fatal("idle visit was mislabeled active")
		}
	}
}

func TestReadCollectionLostObserverPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	killer := readControlConnect(t, config)
	c := readControlObserver(t, config, nil)
	var terminated bool
	if err := killer.QueryRow(t.Context(), `select pg_terminate_backend($1)`, c.observerPID).Scan(&terminated); err != nil || !terminated {
		t.Fatal("could not terminate owned control observer")
	}
	<-c.done
	failures := c.end()
	if !slices.ContainsFunc(failures, func(f readFailure) bool {
		return f.PID == c.observerPID && strings.HasPrefix(f.Reason, "observer_sample_failed/")
	}) {
		t.Fatalf("lost observer not rejected: %+v", failures)
	}
	if !c.conn.IsClosed() {
		t.Fatal("lost observer connection leaked")
	}
}

func TestReadCollectionReadOnlyPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	trace := &accountingTracer{active: map[uint32]bool{}}
	config.Tracer = trace
	c := readControlObserver(t, config, nil)
	if failures := c.end(); len(failures) != 0 {
		t.Fatalf("read-only observer failed: %+v", failures)
	}
	if len(trace.take()) != 0 {
		t.Fatal("observer inherited the measured tracer")
	}
	// A separate disposable control session uses the identical startup settings.
	// The real server must reject a write, not just report a read-only label.
	probe := readControlConnect(t, readObserverConfig(config))
	_, err := probe.Exec(t.Context(), `create table read_only_must_refuse(id int)`)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "25006" {
		t.Fatalf("read-only write control: %s", readObservationError(err))
	}
}

func TestReadCollectionDependencyGapPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	setup := readControlConnect(t, config)
	readControlExec(t, setup, `create table read_unprevented(id int); create function read_hidden_dependency() returns setof int language sql as 'select id from read_unprevented'`)
	c := readControlObserver(t, config, nil)
	if gap := c.dependencyGap(`select * from read_hidden_dependency()`, map[string]bool{}); gap != "read_unprevented" {
		t.Fatalf("function-internal relation was not a prerequisite gap: %q catalog_relations=%d catalog_functions=%d", gap, len(c.inventory.Objects), len(c.inventory.Functions))
	}
	if failures := c.end(); len(failures) != 0 {
		t.Fatalf("catalog audit interfered: %+v", failures)
	}
}

// The only populated relations vacuumed by these controls live in disposable
// control databases. A file-copy clone preserves both heap and TOAST OIDs.
// Cost delay/limit and disabled page skipping keep real progress observable;
// neither progress rows nor completed maintenance are manufactured.
func TestReadCollectionVacuumAttributionPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	setup := readControlConnect(t, config)
	readControlExec(t, setup, `create table read_vacuum_control(id int, pad text, payload text) with (autovacuum_enabled=false,toast.autovacuum_enabled=false);
		alter table read_vacuum_control alter pad set storage plain;
		alter table read_vacuum_control alter payload set storage external;
		insert into read_vacuum_control select i,repeat('h',6000),repeat(md5(i::text),512) from generate_series(1,32)i`)
	var heap, toast uint32
	if err := setup.QueryRow(t.Context(), `select oid,reltoastrelid from pg_class where oid='read_vacuum_control'::regclass`).Scan(&heap, &toast); err != nil || toast == 0 {
		t.Fatal("missing actual heap/TOAST identities")
	}
	if err := setup.Close(t.Context()); err != nil {
		t.Fatal(readObservationError(err))
	}
	otherURL := testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), config.Database, "read_vacuum_other", "search_path="+config.RuntimeParams["search_path"])
	other, err := pgx.ParseConfig(otherURL)
	if err != nil {
		t.Fatal("other control URL does not parse")
	}
	for _, target := range []struct {
		name   string
		config *pgx.ConnConfig
		own    bool
	}{{"own", config, true}, {"same_oid_other_database", other, false}} {
		for _, relation := range []struct {
			name, options string
			oid           uint32
		}{{"heap", "process_toast false", heap}, {"toast", "process_main false", toast}} {
			t.Run(target.name+"/"+relation.name, func(t *testing.T) {
				vacuum := readControlConnect(t, target.config)
				readControlExec(t, vacuum, `set vacuum_cost_delay='10ms'; set vacuum_cost_limit=1`)
				var gotHeap, gotToast, datid uint32
				if err := vacuum.QueryRow(t.Context(), `select c.oid,c.reltoastrelid,d.oid from pg_class c cross join pg_database d where c.oid='read_vacuum_control'::regclass and d.datname=current_database()`).Scan(&gotHeap, &gotToast, &datid); err != nil {
					t.Fatalf("control clone identity: %s", readObservationError(err))
				}
				if gotHeap != heap || gotToast != toast {
					t.Fatalf("control clone heap=%d toast=%d, source heap=%d toast=%d", gotHeap, gotToast, heap, toast)
				}
				pid := vacuum.PgConn().PID()
				command := readRunControl(t, vacuum, `vacuum (disable_page_skipping,index_cleanup off,`+relation.options+`) read_vacuum_control`)
				c := readControlObserver(t, config, []string{"read_vacuum_control"})
				sample := readAwaitSample(t, c, "actual cost-delayed vacuum progress", func(s readObservation) bool {
					select {
					case <-command.done:
						t.Fatalf("vacuum ended before progress witness: %s", readObservationError(command.err))
					default:
					}
					return slices.ContainsFunc(s.Vacuums, func(v readVacuum) bool { return v.PID == pid && v.Datid == datid && v.Relid == relation.oid })
				})
				failures := c.end()
				// physical provenance is read outside the observer interval, on a
				// separate connection; it cannot become an exempt active actor.
				physical := readControlConnect(t, config)
				var raw []byte
				if err := physical.QueryRow(t.Context(), accountingPhysicalSQL, []string{"read_vacuum_control"}).Scan(&raw); err != nil {
					t.Fatal(readObservationError(err))
				}
				var rows []struct {
					Active int `json:"active_vacuums"`
				}
				if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 || (rows[0].Active > 0) != target.own {
					t.Fatalf("wrong database/heap/TOAST physical attribution: %s", raw)
				}
				if target.own && !readHasFailure(failures, "owned_relation_vacuum", pid, relation.oid) {
					t.Fatalf("own vacuum lacked relation-specific rejection: %+v", failures)
				}
				if !target.own && len(failures) != 0 {
					t.Fatalf("other-database same-OID vacuum contaminated collection: %+v", failures)
				}
				<-command.done
				if command.err != nil {
					t.Fatalf("real vacuum did not complete: %s", readObservationError(command.err))
				}
				t.Logf("real VACUUM completed actor=%d datid=%d heap=%d toast=%d observed_relid=%d own=%t witness=%s physical=%s failures=%+v", pid, datid, heap, toast, relation.oid, target.own, sample.At.Format(time.RFC3339Nano), raw, failures)
			})
		}
	}
}

func TestReadCollectionCatalogVacuumPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	vacuum := readControlConnect(t, config)
	readControlExec(t, vacuum, `set vacuum_cost_delay='10ms'; set vacuum_cost_limit=1`)
	pid := vacuum.PgConn().PID()
	command := readRunControl(t, vacuum, `vacuum (disable_page_skipping,process_toast false,index_cleanup off) pg_catalog.pg_attribute`)
	c := readControlObserver(t, config, nil)
	witness := readAwaitSample(t, c, "real fixture-database system-catalog vacuum", func(s readObservation) bool {
		select {
		case <-command.done:
			t.Fatalf("catalog vacuum ended before witness: %s", readObservationError(command.err))
		default:
		}
		return slices.ContainsFunc(s.Vacuums, func(v readVacuum) bool { return v.PID == pid && v.Datid == c.inventory.Database && v.Catalog })
	})
	failures := c.end()
	if !readHasFailure(failures, "system_catalog_vacuum", pid, 0) {
		t.Fatalf("catalog vacuum lacked catalog-specific rejection: %+v", failures)
	}
	<-command.done
	if command.err != nil {
		t.Fatalf("catalog control VACUUM: %s", readObservationError(command.err))
	}
	t.Logf("real catalog VACUUM completed pid=%d datid=%d progress=%+v failures=%+v", pid, c.inventory.Database, witness.Vacuums, failures)
}

// Gate delivery of the real server's response, not the query or its result.
// No progress row, observation timestamp or catalog content is synthesized.
type readPausedConn struct {
	net.Conn
	paused   *atomic.Bool
	began    chan struct{}
	release  chan struct{}
	signaled *sync.Once
}

func (c *readPausedConn) Read(p []byte) (int, error) {
	if c.paused.Load() {
		c.signaled.Do(func() { close(c.began) })
		<-c.release
	}
	return c.Conn.Read(p)
}

func TestReadCollectionLostIntervalPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	var paused atomic.Bool
	began, release := make(chan struct{}), make(chan struct{})
	var signaled, released sync.Once
	unblock := func() { released.Do(func() { close(release) }) }
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &readPausedConn{Conn: conn, paused: &paused, began: began, release: release, signaled: &signaled}, nil
	}
	c := readControlObserver(t, config, nil)
	t.Cleanup(unblock)
	paused.Store(true)
	select {
	case <-began:
	case <-testwait.Context(t).Done():
		t.Fatal("observer response was not gated")
	}
	timer := time.NewTimer(readObserverLost)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("control observation deadline ended")
	}
	unblock()
	failures := c.end()
	if !readHasFailure(failures, "lost_observation_interval", c.observerPID, 0) {
		t.Fatalf("stalled real catalog read did not record a lost interval: %+v", failures)
	}
}

func TestReadCollectionVisibilityPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	admin := readControlConnect(t, config)
	role, err := testdb.NewDatabaseName("read_observer_visibility")
	if err != nil {
		t.Fatal("make control role identity")
	}
	identifier := pgx.Identifier{role}.Sanitize()
	readControlExec(t, admin, "create role "+identifier)
	readControlExec(t, admin, "grant "+identifier+" to current_user with set true")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "drop role "+identifier); err != nil {
			t.Errorf("drop visibility control role: %s", readObservationError(err))
		}
	})
	restricted := config.Copy()
	restricted.RuntimeParams["role"] = role
	c := readControlObserver(t, restricted, nil)
	failures := c.end()
	if !readHasFailure(failures, "insufficient_statistics_visibility", c.observerPID, 0) {
		t.Fatalf("real restricted role did not fail closed on statistics visibility: %+v", failures)
	}
}
