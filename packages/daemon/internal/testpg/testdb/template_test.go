package testdb

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Template writes the pilot's timing line of its template (timing.go) once, however many clones
// its tests take, with the seconds the template took to make, which hold its migration's.
//
// Not parallel: it calls t.Setenv, for the outputs directory Bazel gives a test.
func TestATemplateWritesItsTimingLineOnce(t *testing.T) {
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	outputs := os.Getenv(outputsVariable)
	if outputs == "" {
		outputs = t.TempDir()
		t.Setenv(outputsVariable, outputs)
	}
	path := filepath.Join(outputs, timingFile)
	before := templateTimingLines(t, path)
	config, err := templateAdminConfig(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	server := net.JoinHostPort(config.ConnConfig.Host, strconv.FormatUint(uint64(config.ConnConfig.Port), 10))
	const migration = 50 * time.Millisecond
	var fixture Template
	code := fixture.Main("legion_testdb_timing", func(context.Context, string) error {
		time.Sleep(migration)
		return nil
	}, func() int {
		t.Run("two clones", func(t *testing.T) {
			fixture.Clone(t, "legion_testdb_timing_clone")
			fixture.Clone(t, "legion_testdb_timing_clone")
		})
		return 0
	})
	if code != 0 {
		t.Fatalf("template lifecycle returned %d, want 0", code)
	}
	lines := templateTimingLines(t, path)
	matched := 0
	for _, line := range lines[len(before):] {
		var got struct {
			Service string  `json:"service"`
			Part    string  `json:"part"`
			Seconds float64 `json:"seconds"`
			PID     int     `json:"pid"`
			Server  string  `json:"server"`
		}
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("decode a timing line: %v", err)
		}
		if got.Service != "postgres" || got.Part != "template" || got.PID != os.Getpid() || got.Server != server {
			continue
		}
		matched++
		if got.Seconds < migration.Seconds() {
			t.Errorf("the template's line holds %v seconds, less than its migration's %v", got.Seconds, migration.Seconds())
		}
	}
	if matched != 1 {
		t.Errorf("the template appended %d lines for pid %d and server %q, want 1", matched, os.Getpid(), server)
	}
}

func templateTimingLines(t *testing.T, path string) []string {
	t.Helper()
	text, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.FieldsFunc(string(text), func(r rune) bool { return r == '\n' })
}

func TestTemplateClonesOneInitialSchemaAndWaitsForCleanup(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	var fixture Template
	migrations := 0
	var databases []string
	slotsHeld := make(chan struct{})
	releaseDrops := sync.OnceFunc(func() {
		<-slotsHeld
		for range cap(fixture.dropSlots) {
			<-fixture.dropSlots
		}
	})
	t.Cleanup(releaseDrops)
	clonesClosed := make(chan struct{})
	completed := make(chan int, 1)
	go func() {
		completed <- fixture.Main("legion_testdb_template", func(ctx context.Context, dsn string) error {
			migrations++
			pool, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return err
			}
			defer pool.Close()
			_, err = pool.Exec(ctx, "create table template_marker (value integer); insert into template_marker values (1)")
			return err
		}, func() int {
			for range cap(fixture.dropSlots) {
				fixture.dropSlots <- struct{}{}
			}
			close(slotsHeld)
			t.Run("independent clones", func(t *testing.T) {
				ctx := context.Background()
				for range 2 {
					pool, err := pgxpool.New(ctx, fixture.Clone(t, "legion_testdb_template_clone"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(pool.Close)
					databases = append(databases, pool.Config().ConnConfig.Database)
					var value int
					if err := pool.QueryRow(ctx, "select value from template_marker").Scan(&value); err != nil || value != 1 {
						t.Fatalf("clone's initial value = %d, error = %v; want 1", value, err)
					}
					if _, err := pool.Exec(ctx, "update template_marker set value = 2"); err != nil {
						t.Fatal(err)
					}
					var setting, source string
					if err := pool.QueryRow(ctx, "select setting, source from pg_settings where name = 'jit'").Scan(&setting, &source); err != nil {
						t.Fatal(err)
					}
					if setting != "off" || source != "database" {
						t.Errorf("clone has jit = %s from %s, want off from database", setting, source)
					}
				}
				var templateOff bool
				if err := fixture.admin.QueryRow(ctx, `
				select coalesce(bool_or(setting = 'jit=off'), false)
				from pg_database d
				join pg_db_role_setting s on s.setdatabase = d.oid and s.setrole = 0, unnest(s.setconfig) setting
				where d.datname = $1`, fixture.template).Scan(&templateOff); err != nil {
					t.Fatal(err)
				}
				if !templateOff {
					t.Error("the template has no database-local jit = off setting")
				}
			})
			close(clonesClosed)
			return 0
		})
	}()
	ctx := testwait.Context(t)
	select {
	case <-clonesClosed:
	case code := <-completed:
		t.Fatalf("template lifecycle returned %d before its clones closed", code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var code int
	returned := false
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case code = <-completed:
		returned = true
		t.Error("template lifecycle returned while both clone-drop slots were held")
	case <-timer.C:
	}
	releaseDrops()
	if !returned {
		code = testwait.Receive(t, "template lifecycle after releasing clone-drop slots", completed)
	}
	if code != 0 {
		t.Errorf("template lifecycle returned %d, want 0", code)
	}
	if migrations != 1 {
		t.Errorf("two clones ran %d migrations, want 1", migrations)
	}
	databases = append(databases, fixture.template)
	config, err := templateAdminConfig(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var remaining int
	if err := pool.QueryRow(context.Background(), "select count(*) from pg_database where datname = any($1)", databases).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Errorf("template lifecycle left %d databases, want none", remaining)
	}
}

// Each Template bounds the drops on its own admin pool: a Template whose drop slots are all held
// does not hold another Template's drops, which run on that other's pool.
func TestATemplateWaitsOnlyForItsOwnDropSlots(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	noSchema := func(context.Context, string) error { return nil }
	var holder, other Template
	slotsHeld, released, holderDone := make(chan struct{}), make(chan struct{}), make(chan int, 1)
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	go func() {
		holderDone <- holder.Main("legion_testdb_holder", noSchema, func() int {
			for range cap(holder.dropSlots) {
				holder.dropSlots <- struct{}{}
			}
			close(slotsHeld)
			<-released
			for range cap(holder.dropSlots) {
				<-holder.dropSlots
			}
			return 0
		})
	}()
	testwait.Receive(t, "the first Template holding its drop slots", slotsHeld)
	otherDone := make(chan int, 1)
	go func() {
		otherDone <- other.Main("legion_testdb_other", noSchema, func() int {
			t.Run("one clone", func(t *testing.T) {
				other.Clone(t, "legion_testdb_other_clone")
			})
			return 0
		})
	}()
	if code := testwait.Receive(t, "the second Template's Main, its clone dropped, while the first holds its own drop slots", otherDone); code != 0 {
		t.Errorf("the second Template's Main returned %d, want 0", code)
	}
	release()
	if code := testwait.Receive(t, "the first Template's Main", holderDone); code != 0 {
		t.Errorf("the first Template's Main returned %d, want 0", code)
	}
}

// Drops can occupy at most half the admin connections, regardless of the test pool's size.
func TestTheAdminPoolHoldsTwiceTheDropsInFlightWhateverTheDSNSets(t *testing.T) {
	// Not parallel: it changes the process's PGPORT and PGUSER with t.Setenv.
	t.Setenv("PGPORT", "")
	t.Setenv("PGUSER", "legion_test")
	var fixture Template
	fixture.Main("legion_testdb_unused", func(context.Context, string) error { return nil }, func() int { return 0 })
	drops := cap(fixture.dropSlots)
	for _, dsn := range []string{
		"postgres://legion_test@127.0.0.1:5433/legion?sslmode=disable",
		"postgres://legion_test@127.0.0.1:5433/legion?pool_max_conns=2&sslmode=disable",
		"postgres://legion_test@127.0.0.1:5433/legion?pool_max_conns=64&pool_min_conns=8&sslmode=disable",
	} {
		config, err := templateAdminConfig(dsn)
		if err != nil {
			t.Fatalf("templateAdminConfig(%s): %v", dsn, err)
		}
		if config.MaxConns != int32(2*drops) || config.MinConns != 0 {
			t.Errorf("the admin pool on %s holds %d connections (at least %d), want %d: twice the %d drops in flight, and none held open",
				dsn, config.MaxConns, config.MinConns, 2*drops, drops)
		}
	}
}
