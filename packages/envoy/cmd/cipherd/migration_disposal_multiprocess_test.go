//go:build multiprocess

package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var migrationDisposalTargets sync.Map

func migrationDisposalTarget(t *testing.T, module string) string {
	t.Helper()
	entry, _ := migrationDisposalTargets.LoadOrStore(module, &struct {
		sync.Once
		path string
	}{})
	target := entry.(*struct {
		sync.Once
		path string
	})
	target.Do(func() {
		source := cmdtest.TempDir(t, "migration-disposal-target-")
		copyRuntimeModule(t, module, source)
		probe := "create table migration_unlock_probe(id integer); select pg_advisory_xact_lock(712300099)"
		if err := os.WriteFile(filepath.Join(source, "internal/cipher/store/migrations/20261206000010_unlock_probe.up.sql"), []byte(probe), 0o600); err != nil {
			t.Fatal(err)
		}
		target.path = filepath.Join(cmdtest.TempDir(t, "migration-disposal-binary-"), "cipherd-target.test")
		cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", target.path, "./cmd/cipherd")
		cmd.Dir, cmd.Env = source, append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("compile actual migrate target from %s: %v\n%s", module, err, out)
		}
	})
	if target.path == "" {
		t.Fatal("migration disposal target build incomplete")
	}
	return target.path
}

type migrationDisposalObservation struct {
	PID                                                    uint32
	Dropped                                                int64
	ReachedBeforeOuterClose, ReportedUnlockError, Disposed bool
	Error                                                  string
}

// observeMigrationDisposal runs a separately compiled target, not this driver's
// imported Store. A bad-cleanup source therefore runs its actual bad cleanup.
// Before each step that can end the test it records in e the stage it reached,
// with only the backend's pid, the dropped bytes, the target's exit and booleans.
func observeMigrationDisposal(t *testing.T, e *auditEvidence, module string) migrationDisposalObservation {
	t.Helper()
	e.progress(auditProgress{Stage: "disposal-started"})
	if err := migrationDisposalChildRefusal(); err != nil {
		t.Fatal(err)
	}
	target := migrationDisposalTarget(t, module)
	e.progress(auditProgress{Stage: "disposal-target-compiled"})
	dsn := storetest.URL(t)
	db := connectToBroker(t, dsn)
	observer := connectToBroker(t, dsn)
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	if server.Hostname() == "localhost" {
		host := "127.0.0.1"
		if port := server.Port(); port != "" {
			host = net.JoinHostPort(host, port)
		}
		server.Host = host
	}
	query := server.Query()
	query.Set("sslmode", "disable")
	server.RawQuery = query.Encode()
	relay, err := pgrelay.StartCapture(t, server.String(), strings.TrimPrefix(server.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	through, err := relay.URL(runnerDSN(t, server.String(), "migration-disposal-target"))
	if err != nil {
		t.Fatal(err)
	}
	e.progress(auditProgress{Stage: "disposal-relay-started"})
	ctx := testwait.Context(t)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(712300099)"); err != nil {
		t.Fatal(err)
	}
	e.progress(auditProgress{Stage: "disposal-blocker-held"})
	cmd := migrationCommand(t, target, through)
	cmd.Env = append(cmd.Env, migrationDisposalRoleEnv+"=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	process := cmdtest.Start(t, "compiled migrate disposal target", cmd)
	e.progress(auditProgress{Stage: "disposal-target-started"})
	pid := testwait.Until(t, "the actual migrate target held before its last commit", func() (uint32, bool) {
		var pid uint32
		if err := observer.QueryRow(ctx, "select coalesce((select pid from pg_stat_activity where datname=current_database() and application_name='migration-disposal-target' and $1=any(pg_blocking_pids(pid)) limit 1),0)", int32(tx.Conn().PgConn().PID())).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	backend := map[string]int64{"pid": int64(pid)}
	e.progress(auditProgress{Stage: "disposal-target-blocked", Numbers: backend})
	unlock := ""
	for _, class := range advisory.Classes() {
		if class.Name == "migration-runner" {
			unlock = "select pg_advisory_unlock(" + class.Expression + ")"
			break
		}
	}
	if unlock == "" {
		t.Fatal("advisory registry has no migration-runner class")
	}
	// Select the owned runner's canonical unlock before forwarding its client
	// statement. Membership checks and their commits must keep their answers.
	cut, err := relay.ArmOnStatement(pid, pgrelay.NextDataRows, func(sql string) bool { return sql == unlock })
	if err != nil {
		t.Fatal(err)
	}
	e.progress(auditProgress{Stage: "disposal-relay-armed", Numbers: backend})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	e.progress(auditProgress{Stage: "disposal-blocker-released", Numbers: backend})
	fault := testwait.Receive(t, "the target's unlock DataRow suppression", cut)
	e.progress(auditProgress{Stage: "disposal-unlock-rows-dropped", Numbers: map[string]int64{"pid": int64(pid), "cut_pid": int64(fault.PID), "dropped_bytes": fault.Dropped}})
	process.WaitForOutput(t, migrationDisposalWriterReached)
	e.progress(auditProgress{Stage: "disposal-writer-reached", Numbers: map[string]int64{"pid": int64(pid), "dropped_bytes": fault.Dropped}})
	observation, queryFailed := observeMigrationBackendBeforeOuterClose(t, process, db, pid, fault.Dropped, "unlock the migration runner")
	e.progress(auditProgress{Stage: "disposal-backend-observed", Numbers: backend, Flags: map[string]bool{"disposed": observation.Disposed, "query_failed": queryFailed, "alive_at_deadline": !observation.Disposed && !queryFailed}})
	if _, err := fmt.Fprintln(input, "finish outer cleanup"); err != nil {
		t.Fatal(err)
	}
	e.progress(auditProgress{Stage: "disposal-outer-cleanup-released", Numbers: backend})
	process.WaitExit(t, "explicit migrate command")
	e.progress(auditProgress{Stage: "disposal-runner-exited", Numbers: map[string]int64{"pid": int64(pid), "target_exit": int64(process.Cmd.ProcessState.ExitCode())}})
	requireRunnerExit(t, process, 1)
	// The error follows the readback, whose first line held the target during the observation.
	output := process.Output.String()
	observation.ReportedUnlockError = strings.Contains(output, "unlock the migration runner") && strings.Contains(output, "no rows")
	return observation
}

// observeMigrationBackendBeforeOuterClose reads the target's report of its unlock error and whether
// pid's backend ends; queryFailed is a failed read of that backend. The target remains inside
// io.Writer.Write for this entire observation. Neither its deferred Store.Close nor a relay/pgx
// transport close can pass this property for a bad-cleanup target: the suppression keeps sockets
// live.
func observeMigrationBackendBeforeOuterClose(t *testing.T, process *cmdtest.Process, db *pgx.Conn, pid uint32, dropped int64, unlock string) (observation migrationDisposalObservation, queryFailed bool) {
	t.Helper()
	output := process.Output.String()
	observation = migrationDisposalObservation{PID: pid, Dropped: dropped, ReachedBeforeOuterClose: true, ReportedUnlockError: strings.Contains(output, unlock) && strings.Contains(output, "no rows")}
	ctx := testwait.Context(t)
	observe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		var alive bool
		if err := db.QueryRow(observe, "select exists(select from pg_stat_activity where pid=$1)", pid).Scan(&alive); err != nil {
			observation.Error = err.Error()
			queryFailed = true
			break
		}
		if !alive {
			observation.Disposed = true
			break
		}
		select {
		case <-observe.Done():
			observation.Error = "backend still alive before outer cleanup"
		case <-time.After(20 * time.Millisecond):
			continue
		}
		break
	}
	return observation, queryFailed
}

// observeMixedMigrationDisposal runs the same separately compiled target's actual migrate command on
// a database whose closed numbered files 0061 and 0062 are pending. The relay drops only the
// DataRow of the first select pg_advisory_unlock(8330002), after 0061's version record. A target
// that loses that unlock's error goes on to 0062 and hands the backend to DISCARD ALL and its pool,
// so the backend outlives the result writer, and Error names what it sent after the lost unlock.
func observeMixedMigrationDisposal(t *testing.T, module string) migrationDisposalObservation {
	t.Helper()
	if err := migrationDisposalChildRefusal(); err != nil {
		t.Fatal(err)
	}
	target := migrationDisposalTarget(t, module)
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
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	through, err := relay.URL(runnerDSN(t, dsn, "mixed-migration-disposal-target"))
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan struct{}, 1)
	first <- struct{}{}
	// Drop only the first unlock's row: dropping 0062's too would still discard the backend on 0062's uncertainty.
	stop := relay.Steer(func(statement pgrelay.StatementStart) pgrelay.Steering {
		if statement.SQL != "select pg_advisory_unlock(8330002)" {
			return pgrelay.Steering{}
		}
		select {
		case <-first:
		default:
			return pgrelay.Steering{}
		}
		return pgrelay.Steering{Rewrite: func(kind byte, payload []byte) (byte, []byte, bool) {
			return kind, payload, kind == 'D'
		}}
	})
	defer stop()
	cmd := migrationCommand(t, target, through)
	cmd.Env = append(cmd.Env, migrationDisposalRoleEnv+"=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	process := cmdtest.Start(t, "compiled mixed migrate disposal target", cmd)
	process.WaitForOutput(t, migrationDisposalWriterReached)
	steered := relay.Steered()
	if len(steered) != 1 || steered[0].Rows != 1 || steered[0].Tag != "SELECT 1" {
		t.Fatalf("mixed unlock fault=%+v, want one unlock of 8330002 whose one DataRow was dropped", steered)
	}
	lost := steered[0]
	observation, _ := observeMigrationBackendBeforeOuterClose(t, process, db, lost.PID, lost.Bytes, "unlock the mixed migration key")
	problems := []string{observation.Error}
	for _, statement := range relay.Statements() {
		if statement.Conn != lost.Conn || statement.Ordinal <= lost.Ordinal {
			continue
		}
		q := strings.ToLower(statement.SQL)
		continued := strings.Contains(q, "discard all")
		for _, index := range indexes {
			continued = continued || index.Version == 62 && strings.Contains(q, index.index)
		}
		if continued {
			problems = append(problems, fmt.Sprintf("after the uncertain 0061 unlock its backend sent %q", statement.SQL))
		}
	}
	if _, err := fmt.Fprintln(input, "finish outer cleanup"); err != nil {
		t.Fatal(err)
	}
	process.WaitExit(t, "outer cleanup")
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
		problems = append(problems, fmt.Sprintf("migrate exit=%d, want 1", code))
	}
	observation.Error = strings.Join(slices.DeleteFunc(problems, func(p string) bool { return p == "" }), "; ")
	return observation
}
