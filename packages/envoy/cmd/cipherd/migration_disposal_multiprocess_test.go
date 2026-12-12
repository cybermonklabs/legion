//go:build multiprocess

package main

//ci:builds packages/envoy ./cmd/cipherd migrationDisposalTarget compiles the real migrate command and its test-only result-writer role from the tested source, including mutant sources
//ci:reads packages/envoy/internal/cipher/store/migrations/* migrationDisposalTarget copies the tested module and adds one isolated transactional barrier migration

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
	observation := migrationDisposalObservation{PID: pid, Dropped: fault.Dropped, ReachedBeforeOuterClose: true}
	// The target remains inside io.Writer.Write for this entire observation.
	// Neither its deferred Store.Close nor a relay/pgx transport close can pass
	// this property for a bad-cleanup target: the suppression keeps sockets live.
	observe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	queryFailed := false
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
