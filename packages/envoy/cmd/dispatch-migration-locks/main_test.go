package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const reportSpare = 8 * time.Second

func TestMain(m *testing.M) {
	code := testwait.Run(m)
	if owned.postgres != nil {
		if err := owned.postgres.close(); err != nil {
			fmt.Fprintf(os.Stderr, "dispatch-migration-locks tests: delete the PostgreSQL clusters: %v\n", err)
			code = cmp.Or(code, 1)
		}
	}
	os.Exit(code)
}

var owned struct {
	once     sync.Once
	postgres *postgres
	err      error
}

func judgingContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 24*time.Hour, reportSpare))
	t.Cleanup(cancel)
	return ctx
}

func runfile(variable string) string {
	path := filepath.FromSlash(os.Getenv(variable))
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), path)
}

func pinnedServer(t *testing.T) string {
	t.Helper()
	server := runfile("DISPATCH_MIGRATION_LOCKS_POSTGRES")
	if server == "" {
		t.Fatal("DISPATCH_MIGRATION_LOCKS_POSTGRES names no pinned PostgreSQL server: run the package's Bazel targets, or set it to the bin/postgres of that tree")
	}
	return server
}

func serverLogs(t *testing.T) string {
	t.Helper()
	if outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); outputs != "" {
		return outputs
	}
	logs, err := os.MkdirTemp("", "migration-locks-logs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the servers' logs stay in %s", logs)
	return logs
}

func testPostgres(t *testing.T) *postgres {
	t.Helper()
	server := pinnedServer(t)
	owned.once.Do(func() { owned.postgres, owned.err = newPostgres(judgingContext(t), server, serverLogs(t)) })
	if owned.err != nil {
		t.Fatal(owned.err)
	}
	return owned.postgres
}

func testChecker(t *testing.T) (*checker, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	t.Cleanup(func() {
		for _, line := range linesWith(out.String(), "stage=") {
			t.Log(line)
		}
	})
	return &checker{postgres: testPostgres(t), out: &out, shares: 1}, &out
}

func fixtureChange(t *testing.T, base fstest.MapFS, added map[string]string) change {
	t.Helper()
	head := migrationSet(added)
	for name, file := range base {
		head[name] = file
	}
	ch, err := readChange(base, head)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func linesWith(output string, parts ...string) []string {
	var found []string
	for line := range strings.SplitSeq(output, "\n") {
		holds := true
		for _, part := range parts {
			holds = holds && strings.Contains(line, part)
		}
		if holds {
			found = append(found, line)
		}
	}
	return found
}

func judgeShare(t *testing.T, share int) {
	in := inputs{baseState: runfile("DISPATCH_MIGRATION_BASE_STATE"), share: share, shares: 4}
	in.server, in.logs = runfile("DISPATCH_MIGRATION_LOCKS_POSTGRES"), serverLogs(t)
	passed, err := checkChange(judgingContext(t), in, os.Stdout)
	if err != nil {
		t.Fatalf("the job could not judge the change: %v", err)
	}
	if !passed {
		t.Error(errNotPassed)
	}
}

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare1(t *testing.T) { judgeShare(t, 0) }

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare2(t *testing.T) { judgeShare(t, 1) }

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare3(t *testing.T) { judgeShare(t, 2) }

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare4(t *testing.T) { judgeShare(t, 3) }
