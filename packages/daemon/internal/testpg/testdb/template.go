package testdb

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/testservicetiming"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Template migrates one database and gives every test a separate file-copy clone. The caller
// supplies the migration because this package must not import internal/store: the store's own
// tests import this package, so that import would be a cycle.
// A file copy avoids writing the schema into WAL for every test; asynchronous drops share
// checkpoints without making the next test wait behind all of its predecessors' drops.
type Template struct {
	prefix    string
	migrate   func(context.Context, string) error
	dropSlots chan struct{}

	once     sync.Once
	err      error
	server   string
	admin    *pgxpool.Pool
	template string

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
}

// Clone returns an isolated database carrying the initial schema, with JIT disabled and the
// test DSN's pool bounds. Main must enclose the package's test run so all cleanup is awaited.
func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	if s.migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(SkipMessage)
	}
	s.once.Do(func() { s.err = s.prepare(dsn) })
	if s.err != nil {
		t.Fatal(s.err)
	}
	name, err := RandomName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := DatabaseURL(s.server, name)
	if err != nil {
		t.Fatal(err)
	}
	if clone, err = PoolBounded(s.server, clone); err != nil {
		t.Fatal(err)
	}
	profStart := time.Now()
	profConn, err := s.admin.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	profAcquired := time.Now()
	if _, err := profConn.Exec(context.Background(), "create database "+name+" template "+s.template+" strategy file_copy"); err != nil {
		profConn.Release()
		t.Fatalf("clone %s from the template: %v", name, err)
	}
	profCreated := time.Now()
	t.Cleanup(func() { s.dropInBackground(name) })
	if _, err := profConn.Exec(context.Background(), WithoutJIT(name)); err != nil {
		profConn.Release()
		t.Fatalf("turn JIT off on the clone %s: %v", name, err)
	}
	profConn.Release()
	if profFirst.CompareAndSwap(false, true) {
		profInit(s.admin, name, "clone")
	}
	fmt.Fprintf(os.Stderr, "PROFILE clone at=%d acquire_us=%d create_us=%d alter_us=%d\n", profStart.UnixMicro(), profAcquired.Sub(profStart).Microseconds(), profCreated.Sub(profAcquired).Microseconds(), time.Since(profCreated).Microseconds())
	return clone
}

// Main runs the tests, waits for their clone drops, then drops the initial schema. A failed
// drop makes a passing run fail instead of leaving a database behind silently.
//
// migrate builds the initial schema. It runs once, lazily at the first Clone, and never when no
// test clones. It gets a URL of the new database that carries the test DSN's pool bounds, and it
// must close every pool it opens before it returns: Postgres does not copy a database that has a
// connection.
func (s *Template) Main(prefix string, migrate func(context.Context, string) error, run func() int) int {
	s.prefix, s.migrate = prefix, migrate
	s.dropSlots = make(chan struct{}, templateAdminConns/2)
	code := run()
	if s.admin == nil {
		return code
	}
	defer s.admin.Close()
	s.drops.Wait()
	profDump(s.admin)
	for _, failure := range s.dropFails {
		fmt.Fprintf(os.Stderr, "testdb: %s\n", failure)
		if code == 0 {
			code = 1
		}
	}
	if s.template == "" {
		return code
	}
	ctx, cancel := templateTeardownContext()
	defer cancel()
	if err := Drop(ctx, s.admin, s.template); err != nil {
		fmt.Fprintf(os.Stderr, "testdb: drop the template database %s: %v\n", s.template, err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// templateAdminConns is the size of each Template's admin pool. At most half of those connections
// drop databases at once (dropSlots), leaving connections for clones. A forced drop waits for a
// checkpoint, so letting drops occupy every connection would move that wait back onto the next
// test's clock.
const templateAdminConns = 4

func (s *Template) dropInBackground(name string) {
	queued := time.Now()
	s.drops.Go(func() {
		s.dropSlots <- struct{}{}
		defer func() { <-s.dropSlots }()
		slotted := time.Now()
		ctx, cancel := templateTeardownContext()
		defer cancel()
		var sessions, commits, hits, reads int64
		var sessionTime, activeTime float64
		if err := s.admin.QueryRow(ctx, "select sessions, xact_commit, blks_hit, blks_read, session_time, active_time from pg_stat_database where datname = $1", name).Scan(&sessions, &commits, &hits, &reads, &sessionTime, &activeTime); err == nil {
			fmt.Fprintf(os.Stderr, "PROFILE dbstat sessions=%d commits=%d hits=%d reads=%d session_ms=%.0f active_ms=%.0f\n", sessions, commits, hits, reads, sessionTime, activeTime)
		}
		if err := Drop(ctx, s.admin, name); err != nil {
			s.dropMu.Lock()
			s.dropFails = append(s.dropFails, fmt.Sprintf("drop the cloned database %s: %v", name, err))
			s.dropMu.Unlock()
		}
		fmt.Fprintf(os.Stderr, "PROFILE drop at=%d slotwait_us=%d drop_us=%d\n", queued.UnixMicro(), slotted.Sub(queued).Microseconds(), time.Since(slotted).Microseconds())
	})
}

func templateTeardownContext() (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), testwait.TeardownDeadline())
}

func profDump(admin *pgxpool.Pool) {
	ctx := context.Background()
	if entries, err := os.ReadDir("/proc"); err == nil {
		for _, entry := range entries {
			cmd, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
			if err != nil || !(strings.HasPrefix(string(cmd), "postgres") || strings.HasSuffix(strings.SplitN(string(cmd), "\x00", 2)[0], "/postgres")) {
				continue
			}
			stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
			if err != nil {
				continue
			}
			fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
			// utime stime cutime cstime are fields 14-17 of stat, 12-15 after pid and comm.
			fmt.Fprintf(os.Stderr, "PROFILE proc pid=%s utime=%s stime=%s cutime=%s cstime=%s cmd=%q\n", entry.Name(), fields[11], fields[12], fields[13], fields[14], strings.ReplaceAll(string(cmd), "\x00", " ")[:min(80, len(cmd))])
		}
	}
	if _, err := admin.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		fmt.Fprintf(os.Stderr, "PROFILE pgss: %v\n", err)
		return
	}
	rows, err := admin.Query(ctx, "select calls, round(total_exec_time::numeric,1), round(total_plan_time::numeric,1), left(regexp_replace(query, '\\s+', ' ', 'g'), 160) from pg_stat_statements order by total_exec_time + total_plan_time desc limit 60")
	if err != nil {
		fmt.Fprintf(os.Stderr, "PROFILE pgss: %v\n", err)
		return
	}
	for rows.Next() {
		var calls int64
		var exec, plan float64
		var q string
		if rows.Scan(&calls, &exec, &plan, &q) == nil {
			fmt.Fprintf(os.Stderr, "PROFILE pgss calls=%d exec_ms=%.1f plan_ms=%.1f q=%s\n", calls, exec, plan, q)
		}
	}
	rows.Close()
	var calls int64
	var exec, plan float64
	if admin.QueryRow(ctx, "select sum(calls)::bigint, sum(total_exec_time), sum(total_plan_time) from pg_stat_statements").Scan(&calls, &exec, &plan) == nil {
		fmt.Fprintf(os.Stderr, "PROFILE pgss_total calls=%d exec_ms=%.0f plan_ms=%.0f\n", calls, exec, plan)
	}
	for _, q := range []string{
		"select format('ckpt num_requested=%s num_done=%s write_ms=%s buffers=%s', num_requested, num_done, write_time, buffers_written) from pg_stat_checkpointer",
		"select string_agg(format('%s/%s/%s reads=%s writes=%s extends=%s', backend_type, object, context, reads, writes, extends), '; ') from pg_stat_io where coalesce(reads,0)+coalesce(writes,0)+coalesce(extends,0) > 0",
	} {
		var line string
		if err := admin.QueryRow(ctx, q).Scan(&line); err != nil {
			fmt.Fprintf(os.Stderr, "PROFILE stat: %v\n", err)
			continue
		}
		fmt.Fprintf(os.Stderr, "PROFILE stat %s\n", line)
	}
}

func (s *Template) prepare(dsn string) error {
	s.server = dsn
	config, err := templateAdminConfig(dsn)
	if err != nil {
		return err
	}
	ctx := context.Background()
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("open the admin pool: %w", err)
	}
	s.admin = admin
	started := time.Now()
	name, err := RandomName(s.prefix + "_template")
	if err != nil {
		return err
	}
	templateURL, err := DatabaseURL(dsn, name)
	if err != nil {
		return err
	}
	if templateURL, err = PoolBounded(dsn, templateURL); err != nil {
		return err
	}
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		return fmt.Errorf("create the template database: %w", err)
	}
	s.template = name
	if _, err := admin.Exec(ctx, WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off on the template database: %w", err)
	}
	if err := s.migrate(ctx, templateURL); err != nil {
		return fmt.Errorf("migrate the template database: %w", err)
	}
	took := time.Since(started)
	fmt.Fprintf(os.Stderr, "testdb: migrated template %s in %s\n", s.prefix, took.Round(time.Millisecond))
	server := ""
	if config.ConnConfig.Host != "" {
		server = net.JoinHostPort(config.ConnConfig.Host, strconv.FormatUint(uint64(config.ConnConfig.Port), 10))
	}
	if err := testservicetiming.Template(took, server); err != nil {
		return err
	}
	warm, err := pgxpool.New(ctx, templateURL)
	if err != nil {
		return err
	}
	if _, err := warm.Exec(ctx, "select 1"); err != nil {
		warm.Close()
		return err
	}
	warm.Close()
	profInit(admin, name, "template")
	// Refuse every later connection, so no session holds the template when a test clones it.
	if _, err := admin.Exec(ctx, "alter database "+name+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the template database to connections: %w", err)
	}
	return nil
}

func templateAdminConfig(dsn string) (*pgxpool.Config, error) {
	adminURL, err := DatabaseURL(dsn, "postgres")
	if err != nil {
		return nil, err
	}
	config, err := pgxpool.ParseConfig(adminURL)
	if err != nil {
		return nil, fmt.Errorf("parse the admin database URL: %w", err)
	}
	config.MaxConns = templateAdminConns
	return config, nil
}

var profFirst atomic.Bool

func profInit(admin *pgxpool.Pool, name, what string) {
	var size int64
	err := admin.QueryRow(context.Background(), "select coalesce((pg_stat_file('base/' || oid || '/pg_internal.init', true)).size, -1) from pg_database where datname = $1", name).Scan(&size)
	fmt.Fprintf(os.Stderr, "PROFILE init %s %s size=%v err=%v\n", what, name, size, err)
}
