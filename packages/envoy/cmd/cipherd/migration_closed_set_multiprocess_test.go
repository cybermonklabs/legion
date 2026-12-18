//go:build multiprocess

package main

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/migrationid"
)

// closedIndex is one concurrent file of the closed numbered set, with the table its build locks
// and the index it creates.
type closedIndex struct {
	pgmigrate.Migration
	table, index string
}

// closedIndexes reads module's own migrations and answers the concurrent files at or below the
// series' migrationid.ClosedAt, the set both releases' boots build.
func closedIndexes(t *testing.T, module string) []closedIndex {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(module, "internal/cipher/store")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		names[migration.Version] = migration.Name
	}
	closing, err := migrationid.ClosedAt(names)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[int]closedIndex{
		61: {table: "oauth_access_tokens", index: "oauth_access_tokens_signin"},
		62: {table: "launcher_credentials", index: "launcher_credentials_thumbprint"},
	}
	var indexes []closedIndex
	for _, migration := range migrations {
		if !migration.NonTransactional || migration.Version > closing {
			continue
		}
		index, ok := targets[migration.Version]
		fields := strings.Fields(migration.SQL)
		builds := false
		for i := 0; ok && i+2 < len(fields); i++ {
			builds = builds || fields[i] == index.index && fields[i+1] == "on" && fields[i+2] == index.table
		}
		if !builds {
			t.Fatalf("closed numbered concurrent file %s is not the shared sign-in index the predecessor builds", migration.Name)
		}
		index.Migration = migration
		indexes = append(indexes, index)
	}
	if len(indexes) != len(targets) {
		t.Fatalf("closed numbered set at %d holds %d concurrent files; want 0061 and 0062", closing, len(indexes))
	}
	return indexes
}

type mixedPredecessor struct {
	build    releaseBuild
	identity map[string]any
}

// maintenancePredecessor is the serving broker of the release this change rolls beside, from the
// one baseline builder (releaseBuilds): BASELINE_SHA's archived source and the binary built from
// it, whose version stamp names that commit. CI's shallow checkout holds no history to prove
// ancestry, so the source proves it carries the #9293 runner by holding 0061/0062 byte for byte as
// non-transactional files of its closed numbered set: a runner without the mixed path refuses them.
func maintenancePredecessor(t *testing.T, module string) mixedPredecessor {
	t.Helper()
	base := releaseBuilds(t).Base
	head, prior := closedIndexes(t, module), closedIndexes(t, base.Module)
	files := make([]map[string]any, len(head))
	for i := range head {
		if head[i].Version != prior[i].Version || head[i].Name != prior[i].Name || head[i].Checksum != prior[i].Checksum {
			t.Fatalf("the predecessor's closed file %s differs from the head's", prior[i].Name)
		}
		files[i] = map[string]any{"version": prior[i].Version, "name": prior[i].Name, "checksum": prior[i].Checksum}
	}
	stamp, err := stampedCommit(base.Broker)
	if err != nil || stamp != base.Commit {
		t.Fatalf("the predecessor binary's main.buildCommit is %q (%v), not its source %s", stamp, err, base.Commit)
	}
	return mixedPredecessor{build: base, identity: map[string]any{
		"source_commit":        base.Commit,
		"runner_source_sha256": runtimeBinaryDigest(t, filepath.Join(base.Module, "internal/cipher/store/store.go")),
		"closed_files":         files,
		"binary":               map[string]any{"path": base.Broker, "sha256": runtimeBinaryDigest(t, base.Broker), "source_root": base.Module, "head": base.Commit, "stamped_commit": stamp, "flags": []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + base.Commit}},
	}}
}

// stampedCommit reads the string main.buildCommit holds in the executable at path, which the
// build's -X set. The build info cannot answer: Go records no -ldflags for a -trimpath build
// (go.dev/issue/52372).
func stampedCommit(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	symbols, err := f.Symbols()
	if err != nil {
		return "", err
	}
	for _, symbol := range symbols {
		if symbol.Name != "main.buildCommit" {
			continue
		}
		header, err := loadedBytes(f, symbol.Value, 16)
		if err != nil {
			return "", fmt.Errorf("main.buildCommit's string header: %w", err)
		}
		value, err := loadedBytes(f, f.ByteOrder.Uint64(header[:8]), f.ByteOrder.Uint64(header[8:]))
		if err != nil {
			return "", fmt.Errorf("main.buildCommit's bytes: %w", err)
		}
		return string(value), nil
	}
	return "", errors.New("the executable has no symbol main.buildCommit")
}

// loadedBytes reads n bytes at virtual address addr from the file bytes of f's loaded segments. An
// unstamped string variable lies past its segment's file bytes, in zeroed memory, and is refused.
func loadedBytes(f *elf.File, addr, n uint64) ([]byte, error) {
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && addr >= p.Vaddr && addr+n <= p.Vaddr+p.Filesz {
			b := make([]byte, n)
			_, err := p.ReadAt(b, int64(addr-p.Vaddr))
			return b, err
		}
	}
	return nil, fmt.Errorf("%d bytes at %#x lie in no loaded segment's file bytes", n, addr)
}

// pendingClosedSet is a migrated test database whose two closed numbered indexes and their
// versions are gone, so the next run finds 0061 pending right after a complete transactional
// prefix, and its tables exist for a test to lock before any build starts.
func pendingClosedSet(t *testing.T, module string) (string, approvalFixture, *pgx.Conn, []closedIndex) {
	t.Helper()
	dsn := storetest.URL(t)
	db := connectToBroker(t, dsn)
	indexes := closedIndexes(t, module)
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		for _, index := range indexes {
			if _, err := tx.Exec(ctx, "drop index "+pgx.Identifier{index.index}.Sanitize()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from broker_schema_migrations where version=$1", int64(index.Version)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("make the closed numbered set pending: %v", err)
	}
	return dsn, newApprovalFixture(t), db, indexes
}

func startClosedServing(t *testing.T, binary, dsn, app string, f approvalFixture) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append(f.baseEnv(runnerDSN(t, dsn, app), "http://127.0.0.1:0"), f.signInEnv()...)})
}

// holdIndexTable holds table in mode in an open transaction of its own until the caller rolls it
// back: row exclusive keeps a started build waiting for writers, and share update exclusive keeps
// any CREATE INDEX CONCURRENTLY on that table from starting.
func holdIndexTable(t *testing.T, dsn, table, mode string) pgx.Tx {
	t.Helper()
	conn := connectToBroker(t, dsn)
	tx, err := conn.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(testwait.Context(t), "lock table "+pgx.Identifier{table}.Sanitize()+" in "+mode+" mode"); err != nil {
		t.Fatal(err)
	}
	return tx
}

// closedSession is one reading of a process's backend (application_name): what it runs and which
// advisory keys it holds or waits on.
type closedSession struct {
	PID    int32  `json:"pid"`
	State  string `json:"state"`
	Idle   bool   `json:"no_transaction_or_snapshot"`
	Waiter bool   `json:"advisory_waiter"`
	Mixed  bool   `json:"holds_8330002"`
	Boot   bool   `json:"holds_8330001"`
	Runner bool   `json:"holds_migration_runner"`
	Build  bool   `json:"shared_index_statement"`

	query   string
	started time.Time
}

// readClosedSession reads app's backend that runs a concurrent statement, else the one whose last
// statement was an advisory try, else its latest. Build is a running CREATE or DROP INDEX
// CONCURRENTLY of index, waiting on a lock or not.
func readClosedSession(t *testing.T, db *pgx.Conn, app, index string) closedSession {
	t.Helper()
	var s closedSession
	err := db.QueryRow(testwait.Context(t), `select a.pid, coalesce(a.state,''), coalesce(a.query,''), coalesce(a.query_start,'epoch'),
		a.xact_start is null and a.backend_xid is null and a.backend_xmin is null,
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and not l.granted),
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.classid=0 and l.objid=8330002 and l.objsubid=1),
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.classid=0 and l.objid=8330001 and l.objsubid=1),
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.objsubid=1
			and l.classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295)
			and l.objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295))
		from pg_stat_activity a where a.datname=current_database() and a.application_name=$1
		order by coalesce(a.state='active' and (a.query ilike '%create index concurrently%' or a.query ilike '%drop index concurrently%'), false) desc,
			coalesce(a.query like 'select pg_try_advisory_lock(%', false) desc, a.query_start desc nulls last limit 1`, app).
		Scan(&s.PID, &s.State, &s.query, &s.started, &s.Idle, &s.Waiter, &s.Mixed, &s.Boot, &s.Runner)
	if err != nil && err != pgx.ErrNoRows {
		t.Fatalf("read %s's backend: %v", app, err)
	}
	query := strings.ToLower(s.query)
	s.Build = s.State == "active" && strings.Contains(query, index) &&
		(strings.Contains(query, "create index concurrently") || strings.Contains(query, "drop index concurrently"))
	return s
}

// runClosedSetBuilderExclusion runs the explicit-first order for closed-set-builder-exclusion and
// the boot-first order for it and for closed-set-idle-retry. A control must fail the exclusion in
// each order, so orders that disagree leave it UNKNOWN.
func runClosedSetBuilderExclusion(t *testing.T, module, binary string, prior mixedPredecessor, e *auditEvidence, selected map[string]bool) {
	t.Helper()
	if selected["closed-set-builder-exclusion"] {
		explicitFirst := runClosedBuilderOrder(t, module, binary, prior, false, e, selected)
		bootFirst := runClosedBuilderOrder(t, module, binary, prior, true, e, selected)
		if explicitFirst != bootFirst {
			e.unknown("closed-set-builder-exclusion", "both-start-orders", "the explicit-first and boot-first orders reach the same verdict", fieldsOf(map[string]any{"explicit_first": explicitFirst, "boot_first": bootFirst}))
		}
		return
	}
	runClosedBuilderOrder(t, module, binary, prior, true, e, selected)
}
