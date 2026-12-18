package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func readIndependentRetained(c *readCollection, verdict readWorkerOwnershipVerdict, reason string, pid uint32) bool {
	return readHasFailure(c.failures, reason, pid, 0) &&
		readHasFailure(verdict.Independent, reason, pid, 0) &&
		!readHasFailure(verdict.Defeating, reason, pid, 0)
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

// readAuditTable is the fixture schema's audit table as a new read-only
// observer's startup inventory discovers it with the declared
// readFixtureRelations list, checked against the heap and TOAST identities the
// caller read from the catalog.
func readAuditTable(t testing.TB, config *pgx.ConnConfig, heap, toast uint32) readSchemaTable {
	t.Helper()
	c := readControlObserver(t, config, readFixtureRelations)
	failures := c.end()
	i := slices.IndexFunc(c.inventory.Tables, func(r readSchemaTable) bool { return r.OID == heap })
	if i < 0 {
		t.Fatalf("schema %q discovery lacks the audit heap %d", c.inventory.Schema, heap)
	}
	table := c.inventory.Tables[i]
	raw, err := json.Marshal(table)
	if err != nil {
		panic(err)
	}
	if table.Name != c.inventory.Schema+".audit" || table.Kind != "r" || table.Toast != toast ||
		table.ToastName == nil || !strings.HasPrefix(*table.ToastName, "pg_toast.") {
		t.Fatalf("discovered audit does not match heap=%d toast=%d: %s", heap, toast, raw)
	}
	auditDeclared := slices.ContainsFunc(c.inventory.Relations, func(r readRelation) bool {
		return r.Name == "audit" || r.OID == heap
	})
	auditGap := c.dependencyGap(`select kind from audit`, map[string]bool{})
	declaredGap := c.dependencyGap(`select id from credential_requests`, map[string]bool{})
	if len(c.inventory.Relations) != len(readFixtureRelations) || auditDeclared ||
		auditGap != "audit" || declaredGap != "" {
		t.Fatalf("discovered audit became a declared relation or dependency audit drifted: relations=%d audit_declared=%t audit_gap=%q declared_gap=%q table=%s",
			len(c.inventory.Relations), auditDeclared, auditGap, declaredGap, raw)
	}
	t.Logf("discovered audit=%s observer_failures=%+v", raw, failures)
	return table
}

// The audit target is this control's own catalog lookup of the table the
// request writer appends to, never an entry of readPreventionRelations, so a
// prevention list without audit fails here rather than leaving its check out.
// Only options are checked. Nothing here claims that automatic maintenance did
// not run: that would need a real positive witness on a separate unprotected
// control, and missing activity earns no pass.
func TestReadCollectionAuditPreventionPostgres18(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	accountingDisableVacuum(t, st)
	config := st.Pool.Config().ConnConfig
	var heap, toast uint32
	if err := st.Pool.QueryRow(t.Context(), `select oid,reltoastrelid from pg_class where oid='audit'::regclass`).Scan(&heap, &toast); err != nil || toast == 0 {
		t.Fatal("missing actual audit heap/TOAST identities")
	}
	auditGap := func() string { return readPreventionGap(readAuditTable(t, config, heap, toast).readRelation) }
	if gap := auditGap(); gap != "" {
		t.Fatalf("audit %s lacks autovacuum_enabled=false before the first application write", gap)
	}
	m, holder, key, _ := newAppFixtureOn(t, st)
	req, err := m.Create(t.Context(), holder, signRequest(t, m, key, "audit prevention", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("request seed: %+v %v", req, err)
	}
	var written int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='request.created' and request_id=$1::uuid`, req.ID).Scan(&written); err != nil || written != 1 {
		t.Fatalf("request.created audit rows=%d for request %s: %v", written, req.ID, err)
	}
	if gap := auditGap(); gap != "" {
		t.Fatalf("audit %s lacks autovacuum_enabled=false after the request write", gap)
	}
	for _, option := range []struct{ part, enable, restore string }{
		{"heap", "autovacuum_enabled=true", "autovacuum_enabled=false"},
		{"toast", "toast.autovacuum_enabled=true", "toast.autovacuum_enabled=false"},
	} {
		if _, err := st.Pool.Exec(t.Context(), "alter table audit set ("+option.enable+")"); err != nil {
			t.Fatal(err)
		}
		if gap := auditGap(); gap != option.part {
			t.Fatalf("re-enabled audit %s option was not refused: gap=%q", option.part, gap)
		}
		if _, err := st.Pool.Exec(t.Context(), "alter table audit set ("+option.restore+")"); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("audit heap=%d toast=%d held autovacuum_enabled=false before and after the request.created write; options only, no claim that automatic maintenance did not run", heap, toast)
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

// The relation analyzed here lives in a disposable control database and in its
// file-copy clone, which keeps the heap OID, so both progress rows name the
// same relation OID. Cost delay/limit keep real progress observable; neither
// progress rows nor completed ANALYZE are manufactured.
func TestReadCollectionAnalyzeAttributionPostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	setup := readControlConnect(t, config)
	readControlExec(t, setup, `create table read_analyze_control(id int, pad text) with (autovacuum_enabled=false,toast.autovacuum_enabled=false);
		alter table read_analyze_control alter pad set storage plain;
		insert into read_analyze_control select i,repeat('a',6000) from generate_series(1,64)i`)
	var heap uint32
	if err := setup.QueryRow(t.Context(), `select oid from pg_class where oid='read_analyze_control'::regclass`).Scan(&heap); err != nil {
		t.Fatal("missing actual heap identity")
	}
	if err := setup.Close(t.Context()); err != nil {
		t.Fatal(readObservationError(err))
	}
	otherURL := testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), config.Database, "read_analyze_other", "search_path="+config.RuntimeParams["search_path"])
	other, err := pgx.ParseConfig(otherURL)
	if err != nil {
		t.Fatal("other control URL does not parse")
	}
	for _, target := range []struct {
		name   string
		config *pgx.ConnConfig
		own    bool
	}{{"own", config, true}, {"same_oid_other_database", other, false}} {
		t.Run(target.name, func(t *testing.T) {
			analyze := readControlConnect(t, target.config)
			readControlExec(t, analyze, `set vacuum_cost_delay='10ms'; set vacuum_cost_limit=1`)
			var gotHeap, datid uint32
			if err := analyze.QueryRow(t.Context(), `select c.oid,d.oid from pg_class c cross join pg_database d where c.oid='read_analyze_control'::regclass and d.datname=current_database()`).Scan(&gotHeap, &datid); err != nil {
				t.Fatalf("control clone identity: %s", readObservationError(err))
			}
			if gotHeap != heap {
				t.Fatalf("control clone heap=%d, source heap=%d", gotHeap, heap)
			}
			pid := analyze.PgConn().PID()
			command := readRunControl(t, analyze, `analyze read_analyze_control`)
			c := readControlObserver(t, config, []string{"read_analyze_control"})
			progress := func(p readAnalyze) bool {
				return p.PID == pid && p.Datid != nil && *p.Datid == datid && p.Relid == heap
			}
			sample := readAwaitSample(t, c, "actual cost-delayed analyze progress", func(s readObservation) bool {
				select {
				case <-command.done:
					t.Fatalf("analyze ended before progress witness: %s", readObservationError(command.err))
				default:
				}
				return slices.ContainsFunc(s.Analyzes, progress)
			})
			witness := sample.Analyzes[slices.IndexFunc(sample.Analyzes, progress)]
			failures := c.end()
			if target.own {
				if datid != c.inventory.Database || witness.Resolved == nil || !*witness.Resolved || witness.Catalog == nil || *witness.Catalog {
					t.Fatalf("own-database analyze progress lacked its local classification: datid=%d observer_datid=%d", datid, c.inventory.Database)
				}
				if !readHasFailure(failures, "owned_relation_analyze", pid, heap) || readHasFailure(failures, "owned_relation_vacuum", pid, 0) {
					t.Fatalf("own analyze lacked its ANALYZE-specific relation rejection: %+v", failures)
				}
			} else {
				if datid == c.inventory.Database || witness.Resolved != nil || witness.Catalog != nil {
					t.Fatalf("other-database analyze progress was classified against this database: datid=%d observer_datid=%d", datid, c.inventory.Database)
				}
				if len(failures) != 0 {
					t.Fatalf("other-database same-OID analyze contaminated collection: %+v", failures)
				}
			}
			<-command.done
			if command.err != nil {
				t.Fatalf("real analyze did not complete: %s", readObservationError(command.err))
			}
			t.Logf("real ANALYZE completed actor=%d datid=%d heap=%d own=%t phase=%q witness=%s failures=%+v", pid, datid, heap, target.own, witness.Phase, sample.At.Format(time.RFC3339Nano), failures)
		})
	}
}

func TestReadCollectionCatalogAnalyzePostgres18(t *testing.T) {
	t.Parallel()
	config := readControlConfig(t)
	analyze := readControlConnect(t, config)
	readControlExec(t, analyze, `set vacuum_cost_delay='10ms'; set vacuum_cost_limit=1`)
	var attribute uint32
	if err := analyze.QueryRow(t.Context(), `select 'pg_catalog.pg_attribute'::regclass::oid`).Scan(&attribute); err != nil {
		t.Fatalf("catalog control identity: %s", readObservationError(err))
	}
	pid := analyze.PgConn().PID()
	command := readRunControl(t, analyze, `analyze pg_catalog.pg_attribute`)
	c := readControlObserver(t, config, nil)
	witness := readAwaitSample(t, c, "real fixture-database system-catalog analyze", func(s readObservation) bool {
		select {
		case <-command.done:
			t.Fatalf("catalog analyze ended before witness: %s", readObservationError(command.err))
		default:
		}
		return slices.ContainsFunc(s.Analyzes, func(p readAnalyze) bool {
			return p.PID == pid && p.Datid != nil && *p.Datid == c.inventory.Database && p.Relid == attribute && p.Catalog != nil && *p.Catalog
		})
	})
	failures := c.end()
	if !readHasFailure(failures, "system_catalog_analyze", pid, attribute) || readHasFailure(failures, "system_catalog_vacuum", pid, 0) {
		t.Fatalf("catalog analyze lacked its ANALYZE-specific catalog rejection: %+v", failures)
	}
	<-command.done
	if command.err != nil {
		t.Fatalf("catalog control ANALYZE: %s", readObservationError(command.err))
	}
	progress, err := json.Marshal(witness.Analyzes)
	if err != nil {
		panic(err)
	}
	t.Logf("real catalog ANALYZE completed pid=%d datid=%d relid=%d progress=%s failures=%+v", pid, c.inventory.Database, attribute, progress, failures)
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

func readAwaitParallelWorker(t testing.TB, c *readCollection, leaderPID uint32, command *readControlCommand) readObservation {
	t.Helper()
	return testwait.Until(t, "an actual active parallel worker of the control leader", func() (readObservation, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, s := range c.observations {
			if slices.ContainsFunc(s.Actors, func(a readActor) bool {
				return a.BackendType == "parallel worker" && a.LeaderPID != nil && *a.LeaderPID == leaderPID &&
					a.State != nil && (*a.State == "active" || *a.State == "fastpath function call")
			}) {
				return s, true
			}
		}
		select {
		case <-command.done:
			t.Fatalf("parallel statement ended without an observed active worker: %s", readObservationError(command.err))
		case <-c.done:
			t.Fatal("observer ended without an observed active parallel worker")
		default:
		}
		return readObservation{}, false
	})
}

func readIsIndependentCollectionReason(reason string) bool {
	switch reason {
	case "other_active_backend", "ambiguous_backend_activity",
		"system_catalog_vacuum", "owned_relation_vacuum",
		"ambiguous_fixture_vacuum", "ambiguous_vacuum_database",
		"system_catalog_analyze", "owned_relation_analyze",
		"ambiguous_fixture_analyze", "unresolved_fixture_analyze",
		"ambiguous_analyze_database":
		return true
	default:
		return false
	}
}

// readWorkerOwnershipVerdict separates measured-worker ownership from the full
// collection's validity. Independent actor, vacuum or ANALYZE failures stay
// recorded in Independent and keep CollectionValid false; a passing ownership
// control never publishes the collection as valid performance evidence.
type readWorkerOwnershipVerdict struct {
	Witnessed       int
	Problems        []string
	Defeating       []readFailure
	Independent     []readFailure
	CollectionValid bool
}

func (v readWorkerOwnershipVerdict) Owned() bool {
	return v.Witnessed > 0 && len(v.Problems) == 0 && len(v.Defeating) == 0
}

func readAssessMeasuredWorkerOwnership(c *readCollection, leader *readLifetime, failures []readFailure) readWorkerOwnershipVerdict {
	verdict := readWorkerOwnershipVerdict{CollectionValid: len(failures) == 0}
	if leader == nil || leader.PID == 0 || leader.BackendStart == nil || leader.BackendStart.IsZero() ||
		leader.Connected.Before(leader.Began) || leader.Closed.IsZero() || leader.Closed.Before(leader.Connected) ||
		leader.Absent.IsZero() || leader.Absent.Before(leader.Closed) {
		verdict.Problems = append(verdict.Problems, "incomplete_measured_leader_lifetime")
	}
	relatedPIDs := map[uint32]bool{}
	if leader != nil && leader.PID != 0 {
		relatedPIDs[leader.PID] = true
	}
	for _, w := range c.workers {
		if w.PID != 0 {
			relatedPIDs[w.PID] = true
		}
	}
	type workerIncarnation struct {
		pid   uint32
		start time.Time
	}
	var linked []workerIncarnation
	seenLinked := map[workerIncarnation]bool{}
	for _, s := range c.observations {
		if s.Failure != "" {
			continue
		}
		for _, a := range s.Actors {
			if a.BackendType != "parallel worker" || a.LeaderPID == nil || leader == nil || *a.LeaderPID != leader.PID {
				continue
			}
			if a.PID != 0 {
				relatedPIDs[a.PID] = true
			}
			if a.PID == 0 || a.PID == leader.PID || a.BackendStart == nil || a.BackendStart.IsZero() || a.Datid != c.inventory.Database {
				verdict.Problems = append(verdict.Problems, fmt.Sprintf("invalid_witnessed_worker_identity pid=%d datid=%d", a.PID, a.Datid))
				continue
			}
			inc := workerIncarnation{pid: a.PID, start: a.BackendStart.UTC()}
			if !seenLinked[inc] {
				seenLinked[inc] = true
				linked = append(linked, inc)
			}
		}
	}
	verdict.Witnessed = len(linked)
	for _, f := range failures {
		if readIsIndependentCollectionReason(f.Reason) && f.PID != 0 && !relatedPIDs[f.PID] {
			verdict.Independent = append(verdict.Independent, f)
		} else {
			verdict.Defeating = append(verdict.Defeating, f)
		}
	}
	if len(linked) == 0 {
		verdict.Problems = append(verdict.Problems, "no_witnessed_measured_workers")
		return verdict
	}
	for _, w := range c.workers {
		if leader == nil || w.LeaderPID != leader.PID || leader.BackendStart == nil || !w.LeaderBackendStart.Equal(*leader.BackendStart) {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("unexpected_tracked_worker_leader pid=%d leader=%d", w.PID, w.LeaderPID))
		}
		if !seenLinked[workerIncarnation{pid: w.PID, start: w.BackendStart.UTC()}] {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("unwitnessed_tracked_worker pid=%d", w.PID))
		}
	}
	for _, inc := range linked {
		var matches []*readWorkerLifetime
		for _, w := range c.workers {
			if w.PID == inc.pid && w.BackendStart.Equal(inc.start) {
				matches = append(matches, w)
			}
		}
		if len(matches) != 1 {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("missing_or_duplicate_worker_lifetime pid=%d count=%d", inc.pid, len(matches)))
			continue
		}
		w := matches[0]
		if leader == nil || leader.BackendStart == nil || w.LeaderPID != leader.PID || !w.LeaderBackendStart.Equal(*leader.BackendStart) {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("worker_leader_identity_mismatch pid=%d", inc.pid))
		}
		var firstSent, firstReturned, lastSent, lastReturned, firstActiveSent, absent time.Time
		var startupNull bool
		firstIdx, lastIdx := -1, -1
		for i, s := range c.observations {
			if s.Failure != "" {
				continue
			}
			idx := slices.IndexFunc(s.Actors, func(a readActor) bool {
				return a.PID == inc.pid && a.BackendStart != nil && a.BackendStart.Equal(inc.start)
			})
			if idx >= 0 {
				row := s.Actors[idx]
				if firstIdx < 0 {
					firstIdx = i
					firstSent, firstReturned = s.Sent, s.Returned
					startupNull = row.State == nil
				}
				if row.State != nil && (*row.State == "active" || *row.State == "fastpath function call") && firstActiveSent.IsZero() {
					firstActiveSent = s.Sent
				}
				lastIdx = i
				lastSent, lastReturned = s.Sent, s.Returned
			} else if firstIdx >= 0 && absent.IsZero() && s.Sent.After(lastReturned) && !slices.ContainsFunc(s.Actors, func(a readActor) bool {
				return a.PID == inc.pid && a.BackendStart == nil
			}) {
				absent = s.Returned
			}
		}
		if firstIdx < 0 || lastIdx < firstIdx || !w.FirstSent.Equal(firstSent) || !w.FirstReturned.Equal(firstReturned) ||
			!w.LastSent.Equal(lastSent) || !w.LastReturned.Equal(lastReturned) ||
			w.FirstReturned.Before(w.FirstSent) || w.LastSent.Before(w.FirstSent) || w.LastReturned.Before(w.LastSent) {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("worker_observation_bounds_mismatch pid=%d", inc.pid))
		}
		if w.StartupNull != startupNull || !w.FirstActiveSent.Equal(firstActiveSent) {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("worker_activity_state_mismatch pid=%d", inc.pid))
		}
		if absent.IsZero() || w.Absent.IsZero() || !w.Absent.Equal(absent) || !w.Absent.After(w.LastReturned) {
			verdict.Problems = append(verdict.Problems, fmt.Sprintf("worker_absence_bound_mismatch pid=%d", inc.pid))
		}
	}
	return verdict
}

func TestReadCollectionParallelWorkersPostgres18(t *testing.T) {
	t.Parallel()
	for _, measured := range []bool{true, false} {
		name := "unmeasured"
		if measured {
			name = "measured"
		}
		t.Run(name, func(t *testing.T) {
			config := readControlConfig(t)
			setup := readControlConnect(t, config)
			readControlExec(t, setup, `create table read_parallel_control(id int, pad text)
				with (autovacuum_enabled=false,toast.autovacuum_enabled=false,parallel_workers=1);
				insert into read_parallel_control select i,repeat('p',128) from generate_series(1,512)i`)
			if err := setup.Close(t.Context()); err != nil {
				t.Fatal(readObservationError(err))
			}
			// Only these disposable control sessions force parallel execution.
			// The observer and every measured-workload connection keep their settings.
			parallel := config.Copy()
			for key, value := range map[string]string{
				"max_parallel_workers_per_gather": "1",
				"parallel_setup_cost":             "0",
				"parallel_tuple_cost":             "0",
				"min_parallel_table_scan_size":    "0",
				"debug_parallel_query":            "on",
				"parallel_leader_participation":   "off",
			} {
				parallel.RuntimeParams[key] = value
			}
			c := readControlObserver(t, config, []string{"read_parallel_control"})
			var actor *pgx.Conn
			var life *readLifetime
			if measured {
				var err error
				actor, life, err = c.connect(t.Context(), parallel)
				if err != nil {
					t.Fatalf("measured parallel control connection: %s", readObservationError(err))
				}
				t.Cleanup(func() {
					if !actor.IsClosed() {
						c.closing(life)
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						if err := actor.Close(ctx); err != nil {
							t.Errorf("close measured parallel control: %s", readObservationError(err))
						}
						c.closed(life)
					}
				})
			} else {
				actor = readControlConnect(t, parallel) // deliberately not c.connect
			}
			pid := actor.PgConn().PID()
			command := readRunControl(t, actor, `select id,pg_sleep(0.002) from read_parallel_control`)
			witness := readAwaitParallelWorker(t, c, pid, command)
			leaderIndex := slices.IndexFunc(witness.Actors, func(a readActor) bool { return a.PID == pid })
			if leaderIndex < 0 || witness.Actors[leaderIndex].BackendStart == nil {
				t.Fatal("actual parallel worker lacked its visible leader incarnation")
			}
			leader := witness.Actors[leaderIndex]
			if measured && (life.PID != leader.PID || !life.BackendStart.Equal(*leader.BackendStart)) {
				t.Fatal("parallel leader did not match measured metadata and pinned backend_start")
			}
			var workers []readActor
			for _, a := range witness.Actors {
				if a.BackendType == "parallel worker" && a.LeaderPID != nil && *a.LeaderPID == pid &&
					a.State != nil && (*a.State == "active" || *a.State == "fastpath function call") {
					if a.PID == pid || a.PID == 0 || a.BackendStart == nil || a.Datid != c.inventory.Database ||
						leader.Datid != c.inventory.Database {
						t.Fatalf("incomplete actual worker witness: %+v", a)
					}
					workers = append(workers, a)
					t.Logf("parallel worker observation sent=%s returned=%s pid=%d leader_pid=%d backend_type=%q backend_start=%s leader_backend_start=%s measured=%t",
						witness.Sent.Format(time.RFC3339Nano), witness.Returned.Format(time.RFC3339Nano),
						a.PID, *a.LeaderPID, a.BackendType, a.BackendStart.Format(time.RFC3339Nano),
						leader.BackendStart.Format(time.RFC3339Nano), measured)
				}
			}
			if len(workers) == 0 {
				t.Fatal("control recorded no actual active parallel worker")
			}
			if measured {
				<-command.done
				if command.err != nil {
					t.Fatalf("measured parallel statement: %s", readObservationError(command.err))
				}
				c.closing(life)
				if err := actor.Close(t.Context()); err != nil {
					t.Fatal(readObservationError(err))
				}
				c.closed(life)
			}
			failures := c.end()
			if measured {
				// This control proves measured-worker ownership and own observed exit.
				// Report unrelated actor/vacuum failures separately; they keep the
				// collection invalid and never become performance evidence.
				verdict := readAssessMeasuredWorkerOwnership(c, life, failures)
				for _, f := range verdict.Independent {
					t.Logf("independent collection failure retained (collection_valid=false): reason=%s pid=%d datid=%d relid=%d sent=%s returned=%s",
						f.Reason, f.PID, f.Datid, f.Relid, f.Sent.Format(time.RFC3339Nano), f.Returned.Format(time.RFC3339Nano))
				}
				t.Logf("measured parallel-worker control verdict: ownership_valid=%t witnessed_workers=%d defeating_failures=%d independent_failures=%d collection_valid=%t",
					verdict.Owned(), verdict.Witnessed, len(verdict.Defeating), len(verdict.Independent), verdict.CollectionValid)
				if !verdict.Owned() {
					t.Fatalf("measured parallel-worker ownership failed: problems=%v defeating=%+v independent=%+v",
						verdict.Problems, verdict.Defeating, verdict.Independent)
				}
				for _, a := range workers {
					if !slices.ContainsFunc(c.workers, func(w *readWorkerLifetime) bool {
						return w.PID == a.PID && w.BackendStart.Equal(*a.BackendStart) &&
							w.LeaderPID == life.PID && w.LeaderBackendStart.Equal(*life.BackendStart) &&
							!w.FirstSent.After(witness.Sent) && !w.FirstActiveSent.IsZero() && !w.FirstActiveSent.After(witness.Sent) &&
							!w.LastReturned.Before(witness.Returned) && w.Absent.After(w.LastReturned)
					}) {
						t.Fatalf("actual witnessed worker lacked exact attribution, active bound and observed exit: %+v", a)
					}
				}
			} else {
				command.cancel()
				<-command.done
				for _, a := range workers {
					if !readHasFailure(failures, "other_active_backend", a.PID, 0) {
						t.Fatalf("unmeasured worker's own PID was not rejected: worker=%d failures=%+v", a.PID, failures)
					}
				}
				if len(c.workers) != 0 {
					t.Fatal("unmeasured workers gained measured identities")
				}
			}
		})
	}
}

// These impossible or unreliable catalog transitions are plain judge inputs,
// not claims that the real server produced them. Server and Go clocks differ.
func readWorkerJudgeControl() *readCollection {
	at := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	leaderStart := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	workerStart := leaderStart.Add(time.Second)
	enabled, active := true, "active"
	leaderPID := uint32(20)
	observer := readActor{PID: 10, Datid: 1, BackendType: "client backend", State: &active, BackendStart: &leaderStart}
	leader := readActor{PID: leaderPID, Datid: 1, BackendType: "client backend", State: &active, BackendStart: &leaderStart}
	worker := readActor{PID: 30, LeaderPID: &leaderPID, Datid: 1, BackendType: "parallel worker", State: &active, BackendStart: &workerStart}
	c := &readCollection{inventory: readInventory{Database: 1}, observerPID: observer.PID,
		lifetimes: []*readLifetime{{PID: leaderPID, Began: at, Connected: at.Add(time.Millisecond),
			Closed: at.Add(7 * time.Millisecond), BackendStart: &leaderStart}}}
	for i, actors := range [][]readActor{{observer, leader, worker}, {observer, leader, worker}, {observer, leader}, {observer}} {
		c.observations = append(c.observations, readObservation{
			Sent: at.Add(time.Duration(2+2*i) * time.Millisecond), Returned: at.Add(time.Duration(3+2*i) * time.Millisecond),
			ReadOnly: &enabled, StatsVisible: &enabled, TrackActivities: &enabled, TrackCounts: &enabled, Actors: actors,
		})
	}
	return c
}

func readOtherLeaderActor(c *readCollection) readActor {
	idle := "idle"
	start := c.lifetimes[0].BackendStart.Add(2 * time.Second)
	return readActor{PID: 40, Datid: 1, BackendType: "client backend", State: &idle, BackendStart: &start}
}

// readJudgeAnalyze is a plain judge input: ANALYZE progress of pid on relid in
// datid. As the sample SQL does, it classifies the relation only for a row of
// the collection's own database and leaves another database's unclassified.
func readJudgeAnalyze(c *readCollection, pid, datid, relid uint32, resolved, catalog bool) readAnalyze {
	p := readAnalyze{PID: pid, Datid: &datid, Relid: relid, Phase: "acquiring sample rows"}
	if datid == c.inventory.Database {
		p.Resolved, p.Catalog = &resolved, &catalog
	}
	return p
}

func TestReadCollectionParallelWorkerAttribution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*readCollection)
		reason string
		pid    uint32
		check  func(*testing.T, *readCollection)
	}{
		{name: "exact_leader_and_observed_exit"},
		{name: "startup_null_then_active_and_observed_exit", change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 1 || !c.workers[0].StartupNull ||
				!c.workers[0].FirstSent.Equal(c.observations[0].Sent) ||
				!c.workers[0].FirstActiveSent.Equal(c.observations[1].Sent) ||
				!c.workers[0].Absent.Equal(c.observations[2].Returned) {
				t.Fatalf("startup NULL->active worker lifetime mismatch: %+v", c.workers)
			}
		}},
		{name: "startup_null_never_active_and_observed_exit", change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations[1].Actors[2].State = nil
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 1 || !c.workers[0].StartupNull || !c.workers[0].FirstActiveSent.IsZero() ||
				!c.workers[0].FirstSent.Equal(c.observations[0].Sent) ||
				!c.workers[0].LastReturned.Equal(c.observations[1].Returned) ||
				!c.workers[0].Absent.Equal(c.observations[2].Returned) {
				t.Fatalf("never-active startup NULL worker claimed activity or missed exit: %+v", c.workers)
			}
		}},
		{name: "startup_null_single_sample_then_exit", change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations[1].Actors = slices.Delete(slices.Clone(c.observations[1].Actors), 2, 3)
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 1 || !c.workers[0].StartupNull || !c.workers[0].FirstActiveSent.IsZero() ||
				!c.workers[0].Absent.Equal(c.observations[1].Returned) {
				t.Fatalf("single-sample startup NULL worker missed its own absence: %+v", c.workers)
			}
		}},
		{name: "shutdown_missing_leader_pid_continues_verified_pair", change: func(c *readCollection) {
			c.observations[1].Actors[2].LeaderPID = nil
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 1 || c.workers[0].StartupNull ||
				!c.workers[0].FirstActiveSent.Equal(c.observations[0].Sent) ||
				!c.workers[0].LastReturned.Equal(c.observations[1].Returned) ||
				!c.workers[0].Absent.Equal(c.observations[2].Returned) {
				t.Fatalf("shutdown continuity worker lifetime mismatch: %+v", c.workers)
			}
		}},
		{name: "startup_null_other_leader", reason: "parallel_worker_leader_not_measured", pid: 30, change: func(c *readCollection) {
			other := readOtherLeaderActor(c)
			otherPID := other.PID
			for i := range 2 {
				c.observations[i].Actors = append(slices.Clone(c.observations[i].Actors), other)
				c.observations[i].Actors[2].State = nil
				c.observations[i].Actors[2].LeaderPID = &otherPID
			}
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 0 || !readHasFailure(c.failures, "ambiguous_backend_activity", 30, 0) {
				t.Fatalf("other-leader startup NULL worker gained ownership or lost ambiguity failure: workers=%+v failures=%+v", c.workers, c.failures)
			}
		}},
		{name: "startup_null_leader_gone", reason: "parallel_worker_leader_not_visible", pid: 30, change: func(c *readCollection) {
			for i := range 2 {
				c.observations[i].Actors[2].State = nil
				c.observations[i].Actors = slices.Delete(slices.Clone(c.observations[i].Actors), 1, 2)
			}
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 0 || !readHasFailure(c.failures, "ambiguous_backend_activity", 30, 0) {
				t.Fatalf("gone-leader startup NULL worker gained ownership or lost ambiguity failure: workers=%+v failures=%+v", c.workers, c.failures)
			}
		}},
		{name: "startup_null_then_missing_leader_pid_active", reason: "parallel_worker_missing_leader", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations[1].Actors[2].LeaderPID = nil
		}, check: func(t *testing.T, c *readCollection) {
			if !readHasFailure(c.failures, "other_active_backend", 30, 0) {
				t.Fatalf("startup NULL worker waived every-observation link via shutdown continuity: %+v", c.failures)
			}
		}},
		{name: "startup_null_then_missing_leader_pid_null", reason: "parallel_worker_missing_leader", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations[1].Actors[2].State = nil
			c.observations[1].Actors[2].LeaderPID = nil
		}, check: func(t *testing.T, c *readCollection) {
			if !readHasFailure(c.failures, "ambiguous_backend_activity", 30, 0) {
				t.Fatalf("startup NULL worker missing later link lost ambiguity failure: %+v", c.failures)
			}
		}},
		{name: "startup_null_then_active_then_null", reason: "ambiguous_backend_activity", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			worker := c.observations[1].Actors[2]
			worker.State = nil
			c.observations[2].Actors = append(slices.Clone(c.observations[2].Actors), worker)
		}},
		{name: "startup_null_then_idle_then_null", reason: "ambiguous_backend_activity", pid: 30, change: func(c *readCollection) {
			idle := "idle"
			c.observations[0].Actors[2].State = nil
			c.observations[1].Actors[2].State = &idle
			worker := c.observations[1].Actors[2]
			worker.State = nil
			c.observations[2].Actors = append(slices.Clone(c.observations[2].Actors), worker)
		}},
		{name: "startup_null_then_contradictory_leader", reason: "parallel_worker_relationship_changed", pid: 30, change: func(c *readCollection) {
			other := readOtherLeaderActor(c)
			otherPID := other.PID
			c.observations[0].Actors[2].State = nil
			c.observations[1].Actors = append(slices.Clone(c.observations[1].Actors), other)
			c.observations[1].Actors[2].LeaderPID = &otherPID
		}, check: func(t *testing.T, c *readCollection) {
			if !readHasFailure(c.failures, "other_active_backend", 30, 0) {
				t.Fatalf("startup NULL worker with later contradictory leader lost active failure: %+v", c.failures)
			}
		}},
		{name: "earlier_missing_link_invalidates_startup_null", reason: "parallel_worker_startup_link_inconsistent", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations[0].Actors[2].LeaderPID = nil
			c.observations[1].Actors[2].State = nil
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 0 || !readHasFailure(c.failures, "parallel_worker_missing_leader", 30, 0) ||
				!readHasFailure(c.failures, "ambiguous_backend_activity", 30, 0) {
				t.Fatalf("earlier missing link still admitted startup NULL worker: workers=%+v failures=%+v", c.workers, c.failures)
			}
		}},
		{name: "earlier_other_leader_invalidates_startup_null", reason: "parallel_worker_startup_link_inconsistent", pid: 30, change: func(c *readCollection) {
			other := readOtherLeaderActor(c)
			otherPID := other.PID
			c.observations[0].Actors = append(slices.Clone(c.observations[0].Actors), other)
			c.observations[0].Actors[2].State = nil
			c.observations[0].Actors[2].LeaderPID = &otherPID
			c.observations[1].Actors[2].State = nil
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 0 || !readHasFailure(c.failures, "parallel_worker_leader_not_measured", 30, 0) ||
				!readHasFailure(c.failures, "ambiguous_backend_activity", 30, 0) {
				t.Fatalf("earlier other-leader observation still admitted startup NULL worker: workers=%+v failures=%+v", c.workers, c.failures)
			}
		}},
		{name: "startup_null_unobserved_exit", reason: "unobserved_measured_worker_exit", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations = c.observations[:1]
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 1 || !c.workers[0].StartupNull || !c.workers[0].Absent.IsZero() {
				t.Fatalf("never-active startup NULL worker was not tracked for unresolved exit: %+v", c.workers)
			}
		}},
		{name: "startup_null_missing_worker_backend_start", reason: "ambiguous_parallel_worker_identity", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.observations[0].Actors[2].BackendStart = nil
		}},
		{name: "startup_null_leader_before_startup_gate", reason: "parallel_worker_leader_not_measured", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			c.lifetimes[0].Began = c.observations[0].Returned.Add(time.Nanosecond)
		}},
		{name: "startup_null_pid_reuse_missing_link", reason: "parallel_worker_missing_leader", pid: 30, change: func(c *readCollection) {
			c.observations[0].Actors[2].State = nil
			start := c.observations[1].Actors[2].BackendStart.Add(time.Second)
			c.observations[1].Actors[2].BackendStart = &start
			c.observations[1].Actors[2].State = nil
			c.observations[1].Actors[2].LeaderPID = nil
		}, check: func(t *testing.T, c *readCollection) {
			if len(c.workers) != 1 || !c.workers[0].Absent.Equal(c.observations[1].Returned) {
				t.Fatalf("startup NULL PID reuse inherited credit or failed to close the old incarnation: %+v", c.workers)
			}
		}},
		{name: "shutdown_missing_leader_pid_leader_gone", reason: "parallel_worker_leader_not_visible", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors[2].LeaderPID = nil
			c.observations[1].Actors = slices.Delete(slices.Clone(c.observations[1].Actors), 1, 2)
		}, check: func(t *testing.T, c *readCollection) {
			if !readHasFailure(c.failures, "other_active_backend", 30, 0) {
				t.Fatalf("shutdown continuity without visible leader lost active failure: %+v", c.failures)
			}
		}},
		{name: "shutdown_missing_leader_pid_leader_pid_reused", reason: "parallel_worker_relationship_changed", pid: 30, change: func(c *readCollection) {
			start := c.lifetimes[0].BackendStart.Add(time.Second)
			c.observations[1].Actors[1].BackendStart = &start
			c.observations[1].Actors[2].LeaderPID = nil
		}},
		{name: "shutdown_missing_leader_pid_reappears_after_exit", reason: "parallel_worker_reappeared_after_exit", pid: 30, change: func(c *readCollection) {
			worker := c.observations[1].Actors[2]
			worker.LeaderPID = nil
			c.observations[1].Actors = slices.Clone(c.observations[1].Actors[:2])
			c.observations[2].Actors = append(slices.Clone(c.observations[2].Actors), worker)
		}},
		{name: "shutdown_missing_leader_pid_unobserved_exit", reason: "unobserved_measured_worker_exit", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors[2].LeaderPID = nil
			c.observations = c.observations[:2]
		}},
		{name: "leader_backend_start_mismatch", reason: "parallel_worker_leader_not_measured", pid: 30, change: func(c *readCollection) {
			start := c.lifetimes[0].BackendStart.Add(time.Second)
			for i := range 2 {
				c.observations[i].Actors[1].BackendStart = &start
			}
		}},
		{name: "worker_other_database", reason: "parallel_worker_database_mismatch", pid: 30, change: func(c *readCollection) {
			for i := range 2 {
				c.observations[i].Actors[2].Datid = 2
			}
		}},
		{name: "leader_other_database", reason: "parallel_worker_database_mismatch", pid: 30, change: func(c *readCollection) {
			for i := range 2 {
				c.observations[i].Actors[1].Datid = 2
			}
		}},
		{name: "leader_not_visible", reason: "parallel_worker_leader_not_visible", pid: 30, change: func(c *readCollection) {
			for i := range 2 {
				c.observations[i].Actors = slices.Delete(c.observations[i].Actors, 1, 2)
			}
		}},
		{name: "tracked_leader_disappears", reason: "parallel_worker_leader_not_visible", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors = slices.Delete(c.observations[1].Actors, 1, 2)
		}},
		{name: "historical_missing_leader_pid", reason: "parallel_worker_missing_leader", pid: 30, change: func(c *readCollection) {
			for i := range 2 {
				c.observations[i].Actors[2].LeaderPID = nil
			}
		}},
		{name: "changed_leader_pid", reason: "parallel_worker_relationship_changed", pid: 30, change: func(c *readCollection) {
			other := uint32(40)
			c.observations[1].Actors[2].LeaderPID = &other
		}},
		{name: "changed_leader_backend_start", reason: "parallel_worker_relationship_changed", pid: 30, change: func(c *readCollection) {
			start := c.lifetimes[0].BackendStart.Add(time.Second)
			c.observations[1].Actors[1].BackendStart = &start
		}},
		{name: "changed_backend_type", reason: "parallel_worker_relationship_changed", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors[2].BackendType = "client backend"
		}},
		{name: "unobserved_worker_exit", reason: "unobserved_measured_worker_exit", pid: 30, change: func(c *readCollection) {
			c.observations = c.observations[:2]
		}},
		{name: "tracked_idle_does_not_exit", reason: "unobserved_measured_worker_exit", pid: 30, change: func(c *readCollection) {
			idle := "idle"
			c.observations[1].Actors[2].State = &idle
			c.observations = c.observations[:2]
		}},
		{name: "idle_visit_gains_no_identity", change: func(c *readCollection) {
			idle := "idle"
			for i := range 2 {
				c.observations[i].Actors[2].State = &idle
				c.observations[i].Actors[2].LeaderPID = nil
			}
		}},
		{name: "missing_worker_backend_start", reason: "ambiguous_parallel_worker_identity", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors[2].BackendStart = nil
		}},
		{name: "zero_worker_pid", reason: "ambiguous_parallel_worker_identity", change: func(c *readCollection) {
			c.observations[1].Actors[2].PID = 0
		}},
		{name: "duplicate_worker_pid", reason: "ambiguous_parallel_worker_identity", pid: 30, change: func(c *readCollection) {
			other := c.observations[1].Actors[2]
			start := other.BackendStart.Add(time.Second)
			other.BackendStart = &start
			c.observations[1].Actors = append(c.observations[1].Actors, other)
		}},
		{name: "ambiguous_leader_identity", reason: "ambiguous_parallel_worker_leader", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors[1].BackendStart = nil
		}},
		{name: "missing_worker_state", reason: "ambiguous_backend_activity", pid: 30, change: func(c *readCollection) {
			c.observations[1].Actors[2].State = nil
		}},
		{name: "unknown_worker_state", reason: "ambiguous_backend_activity", pid: 30, change: func(c *readCollection) {
			state := "disabled"
			c.observations[1].Actors[2].State = &state
		}},
		{name: "worker_pid_reuse_not_inherited", reason: "parallel_worker_missing_leader", pid: 30, change: func(c *readCollection) {
			start := c.observations[1].Actors[2].BackendStart.Add(time.Second)
			c.observations[1].Actors[2].BackendStart = &start
			c.observations[1].Actors[2].LeaderPID = nil
		}},
		{name: "worker_reappears_after_exit", reason: "parallel_worker_reappeared_after_exit", pid: 30, change: func(c *readCollection) {
			worker := c.observations[1].Actors[2]
			c.observations[1].Actors = c.observations[1].Actors[:2]
			c.observations[2].Actors = append(c.observations[2].Actors, worker)
		}},
		{name: "leader_before_startup_gate", reason: "parallel_worker_leader_not_measured", pid: 30, change: func(c *readCollection) {
			c.lifetimes[0].Began = c.observations[1].Returned.Add(time.Nanosecond)
		}},
		{name: "leader_after_exit_gate", reason: "parallel_worker_leader_not_measured", pid: 30, change: func(c *readCollection) {
			c.lifetimes[0].Closed = c.observations[0].Returned
			worker := c.observations[1].Actors[2]
			start := worker.BackendStart.Add(time.Second)
			worker.BackendStart = &start
			c.observations[1].Actors = c.observations[1].Actors[:1]
			c.observations[2].Actors = append(c.observations[2].Actors, worker)
		}},
		{name: "visibility_failure_is_retained", reason: "insufficient_statistics_visibility", pid: 10, change: func(c *readCollection) {
			disabled := false
			c.observations[1].StatsVisible = &disabled
		}},
		{name: "tracking_failure_is_retained", reason: "disabled_activity_or_statistics_tracking", pid: 10, change: func(c *readCollection) {
			disabled := false
			c.observations[1].TrackActivities = &disabled
		}},
		{name: "observer_visibility_failure_is_retained", reason: "observer_identity_not_visible", pid: 10, change: func(c *readCollection) {
			c.observations[1].Actors = c.observations[1].Actors[1:]
		}},
		{name: "lost_interval_is_retained", reason: "lost_observation_interval", pid: 10, change: func(c *readCollection) {
			c.observations[1].Sent = c.observations[1].Returned.Add(-readObserverLost - time.Nanosecond)
		}},
		{name: "vacuum_failure_is_retained", reason: "system_catalog_vacuum", pid: 30, change: func(c *readCollection) {
			c.observations[1].Vacuums = []readVacuum{{PID: 30, Datid: 1, Relid: 100, Catalog: true}}
		}},
		{name: "analyze_failure_is_retained", reason: "system_catalog_analyze", pid: 30, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 30, 1, 100, true, true)}
		}},
		{name: "failed_sample_is_not_exit", reason: "unobserved_measured_worker_exit", pid: 30, change: func(c *readCollection) {
			c.observations[2].Failure = "control"
			c.observations = c.observations[:3]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := readWorkerJudgeControl()
			if tc.change != nil {
				tc.change(c)
			}
			c.judge()
			if tc.reason == "" {
				if len(c.failures) != 0 {
					t.Fatalf("valid judge control rejected: %+v", c.failures)
				}
				if tc.name == "idle_visit_gains_no_identity" {
					if len(c.workers) != 0 {
						t.Fatal("idle worker visit gained a measured identity")
					}
				} else {
					if len(c.workers) != 1 || c.workers[0].Absent.IsZero() {
						t.Fatal("exact measured worker was not tracked through server absence")
					}
					verdict := readAssessMeasuredWorkerOwnership(c, c.lifetimes[0], c.failures)
					if !verdict.Owned() || !verdict.CollectionValid {
						t.Fatalf("valid judge control failed ownership assessment: %+v", verdict)
					}
				}
			} else if !readHasFailure(c.failures, tc.reason, tc.pid, 0) {
				t.Fatalf("missing %s for pid=%d: %+v", tc.reason, tc.pid, c.failures)
			}
			if tc.name == "worker_pid_reuse_not_inherited" &&
				(len(c.workers) != 1 || !c.workers[0].Absent.Equal(c.observations[1].Returned)) {
				t.Fatal("PID reuse inherited earlier credit or failed to close the old incarnation")
			}
			if tc.check != nil {
				tc.check(t, c)
			}
			t.Logf("judge control failures=%+v", c.failures)
		})
	}
}

// Mixed-observation regressions verify that measured-worker ownership and full
// collection validity stay separate verdicts. Suppressing the unrelated actor,
// catalog-vacuum or ANALYZE guard must fail these regressions, and any
// worker-specific or premise failure, or an ANALYZE on the measured leader or a
// measured worker, must still defeat the ownership verdict.
func TestReadCollectionParallelWorkerMixedCausality(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		change         func(*readCollection)
		wantOwned      bool
		defeatReason   string
		defeatPID      uint32
		wantProblemSub string
		independent    []readFailure
	}{
		{
			name:      "active_worker_owned_while_foreign_actor_and_catalog_vacuum_invalidate_collection",
			wantOwned: true,
		},
		{
			name:      "startup_null_worker_owned_while_foreign_actor_and_catalog_vacuum_invalidate_collection",
			wantOwned: true,
			change: func(c *readCollection) {
				c.observations[0].Actors[2].State = nil
			},
		},
		{
			name:      "never_active_startup_null_worker_owned_while_collection_invalid",
			wantOwned: true,
			change: func(c *readCollection) {
				c.observations[0].Actors[2].State = nil
				c.observations[1].Actors[2].State = nil
			},
		},
		{
			name:      "shutdown_continuity_worker_owned_while_collection_invalid",
			wantOwned: true,
			change: func(c *readCollection) {
				c.observations[1].Actors[2].LeaderPID = nil
			},
		},
		{
			name:           "unresolved_worker_exit_still_fails_ownership",
			defeatReason:   "unobserved_measured_worker_exit",
			defeatPID:      30,
			wantProblemSub: "worker_absence_bound_mismatch",
			change: func(c *readCollection) {
				c.observations = c.observations[:2]
			},
		},
		{
			name:         "missing_visibility_premise_still_fails_ownership",
			defeatReason: "insufficient_statistics_visibility",
			defeatPID:    10,
			change: func(c *readCollection) {
				disabled := false
				c.observations[1].StatsVisible = &disabled
			},
		},
		{
			name:         "missing_tracking_premise_still_fails_ownership",
			defeatReason: "disabled_activity_or_statistics_tracking",
			defeatPID:    10,
			change: func(c *readCollection) {
				disabled := false
				c.observations[1].TrackActivities = &disabled
			},
		},
		{
			name:         "lost_interval_premise_still_fails_ownership",
			defeatReason: "lost_observation_interval",
			defeatPID:    10,
			change: func(c *readCollection) {
				c.observations[1].Sent = c.observations[1].Returned.Add(-readObserverLost - time.Nanosecond)
			},
		},
		{
			name:         "worker_specific_unmeasured_leader_still_fails_ownership",
			defeatReason: "parallel_worker_leader_not_measured",
			defeatPID:    30,
			change: func(c *readCollection) {
				start := c.lifetimes[0].BackendStart.Add(time.Second)
				for i := range 2 {
					c.observations[i].Actors[1].BackendStart = &start
				}
			},
		},
		{
			name:         "startup_null_then_missing_link_still_fails_ownership",
			defeatReason: "parallel_worker_missing_leader",
			defeatPID:    30,
			change: func(c *readCollection) {
				c.observations[0].Actors[2].State = nil
				c.observations[1].Actors[2].LeaderPID = nil
			},
		},
		{
			name:         "vacuum_on_worker_own_pid_still_fails_ownership",
			defeatReason: "system_catalog_vacuum",
			defeatPID:    30,
			change: func(c *readCollection) {
				c.observations[1].Vacuums = append(c.observations[1].Vacuums, readVacuum{PID: 30, Datid: 1, Relid: 100, Catalog: true})
			},
		},
		{
			name:           "missing_measured_leader_lifetime_premise_still_fails_ownership",
			defeatReason:   "incomplete_measured_lifetime",
			defeatPID:      20,
			wantProblemSub: "incomplete_measured_leader_lifetime",
			change: func(c *readCollection) {
				c.lifetimes[0].Closed = time.Time{}
			},
		},
		{
			name:           "no_witnessed_workers_still_fails_ownership",
			wantProblemSub: "no_witnessed_measured_workers",
			change: func(c *readCollection) {
				for i := range 2 {
					c.observations[i].Actors = slices.Clone(c.observations[i].Actors[:2])
				}
			},
		},
		{
			name:        "worker_owned_while_foreign_analyze_invalidates_collection",
			wantOwned:   true,
			independent: []readFailure{{Reason: "system_catalog_analyze", PID: 6752}, {Reason: "unresolved_fixture_analyze", PID: 6753}, {Reason: "ambiguous_analyze_database", PID: 6754}},
			change: func(c *readCollection) {
				c.observations[1].Analyzes = append(slices.Clone(c.observations[1].Analyzes),
					readJudgeAnalyze(c, 6752, 1, 1259, true, true),
					readJudgeAnalyze(c, 6753, 1, 16500, false, false),
					readJudgeAnalyze(c, 6754, 0, 16500, false, false))
			},
		},
		{
			name:        "null_state_autovacuum_refusal_stays_independent",
			wantOwned:   true,
			independent: []readFailure{{Reason: "ambiguous_backend_activity", PID: 614}},
			change: func(c *readCollection) {
				start := c.lifetimes[0].BackendStart.Add(3 * time.Second)
				c.observations[1].Actors = append(slices.Clone(c.observations[1].Actors), readActor{
					PID: 614, Datid: 1, BackendType: "autovacuum worker", BackendStart: &start,
				})
			},
		},
		{
			name:         "analyze_on_worker_own_pid_still_fails_ownership",
			defeatReason: "system_catalog_analyze",
			defeatPID:    30,
			change: func(c *readCollection) {
				c.observations[1].Analyzes = append(slices.Clone(c.observations[1].Analyzes), readJudgeAnalyze(c, 30, 1, 1259, true, true))
			},
		},
		{
			name:         "analyze_on_measured_leader_pid_still_fails_ownership",
			defeatReason: "ambiguous_fixture_analyze",
			defeatPID:    20,
			change: func(c *readCollection) {
				c.observations[1].Analyzes = append(slices.Clone(c.observations[1].Analyzes), readJudgeAnalyze(c, 20, 1, 16500, true, false))
			},
		},
		{
			name:         "worker_analyze_beside_foreign_analyze_retains_every_cause",
			defeatReason: "unresolved_fixture_analyze",
			defeatPID:    30,
			independent:  []readFailure{{Reason: "owned_relation_analyze", PID: 6752}},
			change: func(c *readCollection) {
				c.inventory.Relations = []readRelation{{Name: "read_analyze_owned", OID: 16400, Toast: 16403}}
				c.observations[1].Analyzes = append(slices.Clone(c.observations[1].Analyzes),
					readJudgeAnalyze(c, 30, 1, 16500, false, false),
					readJudgeAnalyze(c, 6752, 1, 16400, true, false))
			},
		},
		{
			name:        "worker_owned_while_undeclared_fixture_maintenance_invalidates_collection",
			wantOwned:   true,
			independent: []readFailure{{Reason: "ambiguous_fixture_vacuum", PID: 6755}, {Reason: "ambiguous_fixture_analyze", PID: 6756}},
			change: func(c *readCollection) {
				c.inventory.Relations = []readRelation{{Name: "read_owned", OID: 16400, Toast: 16403}}
				c.observations[1].Vacuums = append(slices.Clone(c.observations[1].Vacuums), readVacuum{
					PID: 6755, Datid: 1, Relid: 16501, Phase: "scanning heap", Catalog: false,
				})
				c.observations[1].Analyzes = append(slices.Clone(c.observations[1].Analyzes),
					readJudgeAnalyze(c, 6756, 1, 16501, true, false))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := readWorkerJudgeControl()
			if tc.change != nil {
				tc.change(c)
			}
			active := "active"
			foreignStart := c.lifetimes[0].BackendStart.Add(5 * time.Second)
			const foreignPID uint32 = 6751
			const catalogRelid uint32 = 1214
			c.observations[1].Actors = append(slices.Clone(c.observations[1].Actors), readActor{
				PID: foreignPID, Datid: 1, BackendType: "autovacuum worker", State: &active, BackendStart: &foreignStart,
			})
			c.observations[1].Vacuums = append(slices.Clone(c.observations[1].Vacuums), readVacuum{
				PID: foreignPID, Datid: 1, Relid: catalogRelid, Phase: "scanning heap", Catalog: true,
			})
			c.judge()
			verdict := readAssessMeasuredWorkerOwnership(c, c.lifetimes[0], c.failures)
			if verdict.CollectionValid {
				t.Fatalf("independent foreign actor/catalog vacuum must keep collection invalid: %+v", verdict)
			}
			if !readHasFailure(c.failures, "other_active_backend", foreignPID, 0) ||
				!readHasFailure(c.failures, "system_catalog_vacuum", foreignPID, catalogRelid) {
				t.Fatalf("collection failures suppressed independent guard verdicts: %+v", c.failures)
			}
			if !readHasFailure(verdict.Independent, "other_active_backend", foreignPID, 0) ||
				!readHasFailure(verdict.Independent, "system_catalog_vacuum", foreignPID, catalogRelid) {
				t.Fatalf("ownership verdict suppressed independent guard verdicts: %+v", verdict.Independent)
			}
			if verdict.Owned() != tc.wantOwned {
				t.Fatalf("ownership verdict=%t, want %t: problems=%v defeating=%+v independent=%+v",
					verdict.Owned(), tc.wantOwned, verdict.Problems, verdict.Defeating, verdict.Independent)
			}
			if tc.defeatReason != "" && !readHasFailure(verdict.Defeating, tc.defeatReason, tc.defeatPID, 0) {
				t.Fatalf("missing defeating failure %s pid=%d in %+v", tc.defeatReason, tc.defeatPID, verdict.Defeating)
			}
			if tc.wantProblemSub != "" && !slices.ContainsFunc(verdict.Problems, func(p string) bool { return strings.Contains(p, tc.wantProblemSub) }) {
				t.Fatalf("missing problem %q in %v", tc.wantProblemSub, verdict.Problems)
			}
			for _, f := range tc.independent {
				if !readIndependentRetained(c, verdict, f.Reason, f.PID) {
					t.Fatalf("independent cause %s pid=%d was not retained apart from ownership: failures=%+v independent=%+v defeating=%+v",
						f.Reason, f.PID, c.failures, verdict.Independent, verdict.Defeating)
				}
			}
		})
	}
}

func TestReadCollectionParallelWorkerEndpoint(t *testing.T) {
	t.Parallel()
	c := readWorkerJudgeControl()
	c.lifetimes[0].Closed = c.observations[0].Returned
	c.observations[1].Actors = slices.Delete(c.observations[1].Actors, 1, 2)
	endpoint := c.observations[3]
	c.observations = c.observations[:2]
	if !c.measuredPresent() || c.lifetimes[0].Absent.IsZero() {
		t.Fatal("endpoint stopped with a measured worker still visible after its leader exited")
	}
	c.observations = append(c.observations, endpoint)
	if c.measuredPresent() || len(c.workers) != 1 || !c.workers[0].Absent.Equal(endpoint.Returned) {
		t.Fatal("endpoint did not cover the worker's own later server absence")
	}
	c.judge()
	if !readHasFailure(c.failures, "parallel_worker_leader_not_visible", 30, 0) ||
		readHasFailure(c.failures, "unobserved_measured_worker_exit", 30, 0) {
		t.Fatalf("endpoint erased relationship failure or lost the worker's observed exit: %+v", c.failures)
	}
}

// These are plain judge inputs, not claims that the real server produced them.
// ANALYZE progress only adds refusals beside the measured worker's valid base:
// another database's row adds none, even with a fixture relation's OID, and no
// progress row, nor an empty progress view, accepts an actor.
func TestReadCollectionAnalyzeClassification(t *testing.T) {
	t.Parallel()
	owned := []readRelation{{Name: "read_analyze_owned", OID: 16400, Toast: 16403}}
	check := func(t *testing.T, c *readCollection, pid uint32, reasons []string) {
		t.Helper()
		for _, f := range c.failures {
			if f.PID != pid || !slices.Contains(reasons, f.Reason) {
				t.Fatalf("unexpected failure %+v; want only %v for pid=%d", f, reasons, pid)
			}
		}
		verdict := readAssessMeasuredWorkerOwnership(c, c.lifetimes[0], c.failures)
		for _, reason := range reasons {
			if !readIndependentRetained(c, verdict, reason, pid) {
				t.Fatalf("missing independent %s for pid=%d: failures=%+v independent=%+v defeating=%+v",
					reason, pid, c.failures, verdict.Independent, verdict.Defeating)
			}
		}
		if !verdict.Owned() || verdict.CollectionValid != (len(reasons) == 0) {
			t.Fatalf("ANALYZE evidence changed the measured worker's ownership or the collection's validity: %+v", verdict)
		}
		t.Logf("judge control failures=%+v", c.failures)
	}
	own, other := uint32(1), uint32(2)
	yes := true
	for _, tc := range []struct {
		name    string
		change  func(*readCollection)
		reasons []string
	}{
		{name: "owned_relation", reasons: []string{"owned_relation_analyze"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 1, 16400, true, false)}
		}},
		{name: "system_catalog", reasons: []string{"system_catalog_analyze"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 1, 1249, true, true)}
		}},
		{name: "unattributed_fixture_relation", reasons: []string{"ambiguous_fixture_analyze"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 1, 16500, true, false)}
		}},
		{name: "unresolved_fixture_relation", reasons: []string{"unresolved_fixture_analyze"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 1, 16500, false, false)}
		}},
		{name: "hidden_fixture_relation", reasons: []string{"unresolved_fixture_analyze"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 1, 0, false, false)}
		}},
		{name: "unclassified_fixture_row", reasons: []string{"unresolved_fixture_analyze"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{{PID: 70, Datid: &own, Relid: 16500, Phase: "acquiring sample rows"}}
		}},
		{name: "zero_database", reasons: []string{"ambiguous_analyze_database"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 0, 16400, true, true)}
		}},
		{name: "unknown_database", reasons: []string{"ambiguous_analyze_database"}, change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{{PID: 70, Relid: 16400, Phase: "acquiring sample rows"}}
		}},
		{name: "same_oid_other_database", change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{readJudgeAnalyze(c, 70, 2, 16400, true, true)}
		}},
		{name: "other_database_is_judged_before_a_local_classification", change: func(c *readCollection) {
			c.observations[1].Analyzes = []readAnalyze{{PID: 70, Datid: &other, Relid: 16400, Phase: "acquiring sample rows", Resolved: &yes, Catalog: &yes}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := readWorkerJudgeControl()
			c.inventory.Relations = owned
			tc.change(c)
			c.judge()
			check(t, c, 70, tc.reasons)
		})
	}
	// An autovacuum worker of the fixture database whose state is NULL, decoded
	// from the sample's JSON shape. With both progress views empty, or with only
	// another database's row, its refusal stays as it was; its own ANALYZE row
	// adds a refusal beside it and replaces none.
	const autovacuum = `{"pid":614,"leader_pid":null,"datid":1,"backend_type":"autovacuum worker","state":null,"wait_type":null,"wait":null,"query_id":null,"backend_start":"2001-01-01T00:00:05Z","xact_start":null,"query_start":null,"state_change":null}`
	for _, tc := range []struct {
		name, progress string
		reasons        []string
	}{
		{"both_progress_views_empty", `{"vacuums":[],"analyzes":[]}`, []string{"ambiguous_backend_activity"}},
		{"other_database_analyze_only", `{"vacuums":[],"analyzes":[{"pid":614,"datid":2,"relid":16400,"phase":"acquiring sample rows","resolved":null,"catalog":null}]}`, []string{"ambiguous_backend_activity"}},
		{"own_relation_analyze_beside", `{"vacuums":[],"analyzes":[{"pid":614,"datid":1,"relid":16400,"phase":"acquiring sample rows","resolved":true,"catalog":false}]}`, []string{"ambiguous_backend_activity", "owned_relation_analyze"}},
	} {
		t.Run("null_state_autovacuum/"+tc.name, func(t *testing.T) {
			c := readWorkerJudgeControl()
			c.inventory.Relations = owned
			var actor readActor
			if err := json.Unmarshal([]byte(autovacuum), &actor); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.progress), &c.observations[1]); err != nil {
				t.Fatal(err)
			}
			if actor.State != nil || actor.BackendStart == nil || c.observations[1].Vacuums == nil || c.observations[1].Analyzes == nil {
				t.Fatal("decoded control lost its NULL state, its backend_start or a progress view")
			}
			c.observations[1].Actors = append(slices.Clone(c.observations[1].Actors), actor)
			c.judge()
			check(t, c, 614, tc.reasons)
		})
	}
}
