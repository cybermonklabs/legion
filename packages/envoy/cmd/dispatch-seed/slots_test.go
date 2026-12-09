package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
)

const seedBudgetChildEnv = "DISPATCH_SEED_BUDGET_CHILD"

// seedBudgetChild runs before the test harness, and holds a real process slot until stdin ends.
func seedBudgetChild() int {
	slots, err := testdb.TakeProcessSlot(context.Background(), os.Getenv(storetest.DatabaseURLEnv), "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("seed-budget-holder: ready took=%d dir=%s\n", slots.Took, slots.Dir)
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

func TestTemplateAndCloneCLIBudgetWaitEndsAtTheStepBound(t *testing.T) {
	raw, server := templateServer(t)
	binary := cmdtest.Build(t, "dispatch-seed")
	// The authority is deliberately not the effective endpoint. pgx's query override reaches
	// the test server, so comparing URL spelling or just URL.Host would miss this shared budget.
	config, err := pgx.ParseConfig(raw)
	if err != nil {
		t.Fatal("parse the test server's connection settings")
	}
	server.Host = "not-the-effective-server.invalid"
	// A server that asks for a password gets its own; a test server that asks for none gets a
	// stand-in, so the output check below always has a credential to look for.
	credential := config.Password
	if credential == "" {
		credential = "seed-budget-marker"
	}
	server.User = url.UserPassword(config.User, credential)
	server.RawQuery += "&host=" + url.PathEscape(config.Host) + "&port=" + strconv.Itoa(int(config.Port)) + "&options=-c%20statement_timeout%3D0"
	for _, step := range []string{stepSeed, stepClone} {
		t.Run(step, func(t *testing.T) {
			tmp := t.TempDir()
			env := seedSlotEnvironment(tmp, raw)
			holder, input := startSeedBudgetHolder(t, env)
			target := newDatabaseName(t)
			args := []string{"--clone-from", "dispatch_shape_empty_0123456789abcdef", "--database-url", testdb.DatabaseURL(server, target)}
			bound := shapeBounds["empty"].clone
			if step == stepSeed {
				args = []string{"--counts", emptyCountsPath, "--template-on", server.String(), "--shape", "empty", "--template-out", filepath.Join(tmp, "handoff.json")}
				bound = shapeBounds["empty"].seed
			}
			// Both real entry paths get three seconds from start, including the budget wait.
			env = append(env, boundScaleEnv+"="+strconv.FormatFloat(3/bound.Seconds(), 'g', -1, 64))
			child := startSeedCLI(t, binary, env, args...)
			child.WaitForOutput(t, "testdb: waiting for 1 of 1 test connection slots")
			if strings.Contains(child.Output.String(), "migrated template") || strings.Contains(child.Output.String(), shapeLinePrefix) {
				t.Fatal("the step did database work before its budget reservation")
			}
			child.WaitExit(t, "the step's bound ending its shared-budget wait")
			output := child.Output.String()
			if child.Cmd.ProcessState.ExitCode() != 1 {
				t.Fatalf("CLI exit %d, want 1:\n%s", child.Cmd.ProcessState.ExitCode(), output)
			}
			for _, want := range []string{"shape-seed: empty " + step + " over its bound: seconds", "empty " + step + " connection budget wait", "context deadline exceeded", "requested 1 slots, 0 free at cancellation"} {
				if !strings.Contains(output, want) {
					t.Errorf("CLI output lacks %q:\n%s", want, output)
				}
			}
			if strings.Contains(output, credential) {
				t.Error("CLI printed the credential")
			}
			if _, err := os.Stat(filepath.Join(tmp, "handoff.json")); err == nil {
				t.Error("a bounded-out template wrote its hand-off file")
			}
			input.Close()
			holder.WaitExit(t, "the holder releasing its process slot")
			t.Logf("real %s CLI exit=%d:\n%s", step, child.Cmd.ProcessState.ExitCode(), output)
		})
	}
}

func TestTemplateAndCloneCLIUseALiveHoldersSlot(t *testing.T) {
	raw, server := templateServer(t)
	binary := cmdtest.Build(t, "dispatch-seed")
	migrated := migratedTemplate(t, raw)
	template := expectedTemplate(t, emptyCountsPath, binary, "empty", migrated.Name)
	dropAfter(t, server, template)
	target := newDatabaseName(t)
	dropAfter(t, server, target)
	tmp := t.TempDir()
	env := seedSlotEnvironment(tmp, raw)
	holder, input := startSeedBudgetHolder(t, env)
	defer input.Close()
	env = append(env, testdb.SlotHolderEnv+"="+strconv.Itoa(holder.Cmd.Process.Pid))
	for _, args := range [][]string{
		{"--counts", emptyCountsPath, "--template-on", raw, "--shape", "empty"},
		{"--clone-from", template, "--database-url", testdb.DatabaseURL(server, target)},
	} {
		child := startSeedCLI(t, binary, env, args...)
		child.WaitExit(t, "a copy completing within its existing holder's reservation")
		output := child.Output.String()
		if child.Cmd.ProcessState.ExitCode() != 0 || !strings.Contains(output, "taking none") || strings.Contains(output, "testdb: took ") || strings.Contains(output, "testdb: waiting ") {
			t.Fatalf("CLI copy did not use the existing holder, exit=%d:\n%s", child.Cmd.ProcessState.ExitCode(), output)
		}
		t.Logf("real CLI copy exit=0:\n%s", output)
	}
	input.Close()
	holder.WaitExit(t, "the live holder's exit")
}

// TestTemplateAndCloneCLIPreservePrivateServers: the real template and clone steps run on the
// server DISPATCH_TEST_DATABASE_URL names, which holds pgvector and the migrated template, while
// the child's own DISPATCH_TEST_DATABASE_URL names no server, or the private one: a server of
// another system_identifier, which only answers that comparison. Neither step takes a slot.
func TestTemplateAndCloneCLIPreservePrivateServers(t *testing.T) {
	raw, server := templateServer(t)
	binary := cmdtest.Build(t, "dispatch-seed")
	private := privateSeedServer(t)
	template := expectedTemplate(t, emptyCountsPath, binary, "empty", migratedTemplate(t, raw).Name)
	tmp := t.TempDir()
	for _, tests := range []string{"", private.String()} {
		name := "without a configured test server"
		if tests != "" {
			name = "with a different configured Postgres server"
		}
		t.Run(name, func(t *testing.T) {
			// An invalid shared-budget override would fail a reservation: neither step should
			// read it, even though both use the real template and clone entry paths.
			env := append(seedSlotEnvironment(tmp, tests), testdb.SlotsEnv+"=not-a-slot-count")
			target := newDatabaseName(t)
			dropAfter(t, server, template, target)
			handoff := filepath.Join(t.TempDir(), "handoff.json")
			made := startSeedCLI(t, binary, env, "--counts", emptyCountsPath, "--template-on", raw, "--shape", "empty", "--template-out", handoff)
			made.WaitExit(t, "the template step outside the test budget")
			if made.Cmd.ProcessState.ExitCode() != 0 {
				t.Fatalf("template exit=%d:\n%s", made.Cmd.ProcessState.ExitCode(), made.Output.String())
			}
			if got := readHandOff(t, handoff).Template; got != template {
				t.Fatalf("the template step's hand-off file names %s; want %s", got, template)
			}
			cloned := startSeedCLI(t, binary, env, "--clone-from", template, "--database-url", testdb.DatabaseURL(server, target))
			cloned.WaitExit(t, "the clone step outside the test budget")
			if cloned.Cmd.ProcessState.ExitCode() != 0 {
				t.Fatalf("clone exit=%d:\n%s", cloned.Cmd.ProcessState.ExitCode(), cloned.Output.String())
			}
			for _, child := range []*cmdtest.Process{made, cloned} {
				if strings.Contains(child.Output.String(), "testdb:") {
					t.Errorf("a step outside the test budget used it:\n%s", child.Output.String())
				}
			}
			t.Logf("real template and clone outside the test budget exit=0:\n%s%s", made.Output.String(), cloned.Output.String())
		})
	}
}

func TestTemplateSeedPoolsFitOneProcessSlot(t *testing.T) {
	database := storetest.Open(t)
	bounded, err := openShapeStore(t.Context(), database.Pool.Config().ConnString(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer bounded.Pool.Close()
	rooms, err := bounded.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	appends, err := bounded.Pool.RoomAppends()
	if err != nil {
		t.Fatal(err)
	}
	compaction, err := bounded.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	horizon, err := bounded.Pool.Horizon()
	if err != nil {
		t.Fatal(err)
	}
	// Exercise all of the seed's real pools at capacity. The two connections held by the
	// template step and ServerTemplate are outside them, so leave those two in the slot too.
	connections := int32(2) + bounded.Pool.Config().MaxConns
	for _, pool := range []*pgxpool.Pool{rooms, appends, compaction, horizon} {
		connections += pool.Config().MaxConns
		for range pool.Config().MaxConns {
			conn, err := pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
		}
	}
	for range bounded.Pool.Config().MaxConns {
		conn, err := bounded.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}
	if connections > testdb.SlotConnections {
		t.Fatalf("template seed can hold %d connections, above one slot's %d", connections, testdb.SlotConnections)
	}
	t.Logf("template seed pools plus both held template connections: %d <= %d", connections, testdb.SlotConnections)
}

func seedSlotEnvironment(tmp, tests string) []string {
	env := slices.DeleteFunc(os.Environ(), func(pair string) bool {
		for _, name := range []string{seedBudgetChildEnv, testdb.SlotHolderEnv, testdb.SlotsEnv, storetest.DatabaseURLEnv, "TMPDIR", boundScaleEnv} {
			if strings.HasPrefix(pair, name+"=") {
				return true
			}
		}
		return false
	})
	return append(env, "TMPDIR="+tmp, storetest.DatabaseURLEnv+"="+tests, testdb.SlotsEnv+"=1")
}

func startSeedBudgetHolder(t *testing.T, env []string) (*cmdtest.Process, io.WriteCloser) {
	t.Helper()
	if os.Getenv(seedBudgetChildEnv) != "" {
		t.Fatal("a budget-holder child cannot start another copy of the test binary")
	}
	cmd := exec.Command(os.Args[0], "-h")
	cmd.Env = append(slices.Clone(env), seedBudgetChildEnv+"=hold")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	child := cmdtest.Start(t, "the process holding the shared budget", cmd)
	child.WaitForOutput(t, "seed-budget-holder: ready took=1")
	return child, input
}

func startSeedCLI(t *testing.T, binary string, env []string, args ...string) *cmdtest.Process {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	return cmdtest.Start(t, "the real dispatch-seed CLI", cmd)
}

// privateSeedServer follows storetest's ownServer fixture: real initdb and postgres from one
// bindir, trust authentication and a private unix socket, with no TCP listener.
func privateSeedServer(t *testing.T) url.URL {
	t.Helper()
	if os.Geteuid() == 0 {
		testdb.SkipOutsideCI(t, "initdb and postgres refuse to run as root")
	}
	find := exec.LookPath
	if pgConfig, err := exec.LookPath("pg_config"); err == nil {
		out, err := exec.Command(pgConfig, "--bindir").Output()
		if err != nil {
			t.Fatal(err)
		}
		find = func(name string) (string, error) {
			return exec.LookPath(filepath.Join(strings.TrimSpace(string(out)), name))
		}
	}
	initdb, err := find("initdb")
	if err != nil {
		testdb.SkipOutsideCI(t, "the private server needs initdb: %v", err)
	}
	postgres, err := find("postgres")
	if err != nil {
		testdb.SkipOutsideCI(t, "the private server needs postgres: %v", err)
	}
	data := filepath.Join(t.TempDir(), "data")
	if out, err := exec.Command(initdb, "-D", data, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--no-locale", "--no-sync", "--no-instructions").CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	sockets := testtmp.Dir(t, ".s.PGSQL.5432")
	cmd := exec.Command(postgres, "-D", data, "-p", "5432", "-c", "listen_addresses=", "-c", "unix_socket_directories="+sockets,
		"-c", "shared_buffers=16MB", "-c", "max_connections=30", "-c", "fsync=off")
	child := cmdtest.Start(t, "the private Postgres server", cmd)
	t.Cleanup(func() {
		_ = child.Cmd.Process.Signal(os.Interrupt)
		child.WaitExit(t, "SIGINT shutting down the private Postgres server")
		if !child.Cmd.ProcessState.Success() {
			t.Errorf("private Postgres exited %d:\n%s", child.Cmd.ProcessState.ExitCode(), child.Output.String())
		}
	})
	child.WaitForOutput(t, "database system is ready to accept connections")
	return url.URL{Scheme: "postgres", User: url.User("postgres"), Path: "/postgres", RawQuery: "host=" + url.PathEscape(sockets) + "&port=5432&options=-c%20statement_timeout%3D0"}
}
