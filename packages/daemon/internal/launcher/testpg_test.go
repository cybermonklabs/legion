package launcher

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func stubTestPG(t *testing.T) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := "#!/bin/sh\nif [ -f \"$" + testPGLogVariable + "\" ]; then log=present; else log=absent; fi\n" +
		"printf '%s %s %s %s %s\\n' \"$1\" \"$" + TestPGVariable + "\" \"$" + testPGDirVariable + "\" \"$" + testPGLogVariable + "\" \"$log\" >> " + shellprefix.Literal(calls) +
		"\nexit $(cat " + shellprefix.Literal(filepath.Join(dir, "exit")) + ")\n"
	if err := testexec.WriteFile(filepath.Join(dir, testPGProgram), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func (g *rig) toldTestPG(generation uint64, env []string) string {
	g.t.Helper()
	return g.told(generation, "${"+TestPGVariable+"-unset}|${"+TestPGLogVariable+"-unset}", env, "")
}

func TestEveryGenerationIsToldTheDSNItsOwnLauncherServes(t *testing.T) {
	t.Parallel()
	const fromTheDaemon = "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable"
	const fromElsewhere = "/somewhere/else.log"
	carried := []string{TestPGVariable + "=" + fromTheDaemon, TestPGLogVariable + "=" + fromElsewhere}
	want := TestPGDSN + "|" + filepath.Join(roleFixedRoot, RoleTestPGLog)
	serving := newSessionRig(t, Config{TestPostgres: true})
	if got := serving.toldTestPG(1, carried); got != want {
		t.Errorf("a generation whose start command carried %s=%q and %s=%q ran with %s|%s=%q, want this launcher's own %q",
			TestPGVariable, fromTheDaemon, TestPGLogVariable, fromElsewhere, TestPGVariable, TestPGLogVariable, got, want)
	}
	if got := serving.toldTestPG(2, nil); got != want {
		t.Errorf("a generation whose start command named neither ran with %s|%s=%q, want this launcher's own %q",
			TestPGVariable, TestPGLogVariable, got, want)
	}
	none := newSessionRig(t, Config{})
	if got := none.toldTestPG(1, carried); got != "unset|unset" {
		t.Errorf("a generation of a launcher that serves no test database ran with %s|%s=%q, want neither variable",
			TestPGVariable, TestPGLogVariable, got)
	}
}

//nolint:paralleltest // it writes the package variable testPGInterval, which parallel tests read.
func TestTheLauncherServesTheTestDatabaseBeforeAnyRoleAndKeepsAsking(t *testing.T) {
	calls := stubTestPG(t)
	testPGInterval = 20 * time.Millisecond
	t.Cleanup(func() { testPGInterval = 15 * time.Second })
	rolesDir := t.TempDir()
	var log bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := serveTestPG(ctx, Config{RolesDir: rolesDir, TestPostgres: true}, &roleLog{stdout: &log, stderr: &log}, &pidGuard{})
	t.Cleanup(func() { cancel(); testwait.Receive(t, "serveTestPG's loop to return", done) })
	first, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("serveTestPG returned before its first ensure ran: %v", err)
	}
	want := "ensure " + TestPGDSN + " " + filepath.Join(rolesDir, TestPGDirName) + " " + testPGLog(rolesDir) + " present\n"
	if string(first) != want {
		t.Errorf("the first call is %q, want %q", first, want)
	}
	var again []byte
	if !testwait.Holds(waitBound(t), 5*time.Millisecond, func() bool {
		var err error
		again, err = os.ReadFile(calls)
		return err == nil && strings.Count(string(again), "ensure ") > 1
	}) {
		t.Fatalf("the launcher asked once and never again: %q", again)
	}
	if got := strings.ReplaceAll(string(again), want, ""); got != "" {
		t.Errorf("a later call is %q, want every call to be %q", got, want)
	}
}

//nolint:paralleltest // it writes the package variable testPGInterval, which parallel tests read.
func TestATestDatabaseLogIsKeptAndOneThatCannotBeMadeOnlyLogs(t *testing.T) {
	calls := stubTestPG(t)
	testPGInterval = time.Hour
	t.Cleanup(func() { testPGInterval = 15 * time.Second })
	serve := func(rolesDir string) string {
		t.Helper()
		log := &logtest.Buffer{}
		ctx, cancel := context.WithCancel(context.Background())
		done := serveTestPG(ctx, Config{RolesDir: rolesDir, TestPostgres: true}, &roleLog{stdout: log, stderr: log}, &pidGuard{})
		cancel()
		testwait.Receive(t, "serveTestPG's loop to return", done)
		return log.String()
	}
	rolesDir := t.TempDir()
	const earlier = "an earlier server's line\n"
	if err := os.MkdirAll(testPGDir(rolesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(testPGLog(rolesDir), []byte(earlier), 0o600); err != nil {
		t.Fatal(err)
	}
	if said := serve(rolesDir); strings.Contains(said, "launcher: test database:") {
		t.Errorf("over a log already there the container log holds %q, want no refusal", said)
	}
	if kept, err := os.ReadFile(testPGLog(rolesDir)); err != nil || string(kept) != earlier {
		t.Errorf("the log the launcher found holds %q (%v), want it kept as %q", kept, err, earlier)
	}
	blocked := filepath.Join(t.TempDir(), "roles")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	if said := serve(blocked); !strings.Contains(said, "launcher: test database: make the server's directory:") {
		t.Errorf("over a log that cannot be made the container log holds %q, want the refusal named", said)
	}
	want := "ensure " + TestPGDSN + " " + testPGDir(blocked) + " " + testPGLog(blocked) + " absent\n"
	if ran, err := os.ReadFile(calls); err != nil || string(ran) != want {
		t.Errorf("after a log that could not be made the script ran %q (%v), want %q", ran, err, want)
	}
}

//nolint:paralleltest // it writes the package variable testPGInterval, which parallel tests read.
func TestATestDatabaseThatCannotStartOnlyLogs(t *testing.T) {
	calls := stubTestPG(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "exit"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testPGInterval = time.Hour
	t.Cleanup(func() { testPGInterval = 15 * time.Second })
	log := &logtest.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveTestPG(ctx, Config{RolesDir: t.TempDir(), TestPostgres: true}, &roleLog{stdout: log, stderr: log}, &pidGuard{})
	t.Cleanup(func() { cancel(); testwait.Receive(t, "serveTestPG's loop to return", done) })
	if !strings.Contains(log.String(), "launcher: test database:") {
		t.Errorf("the container log holds %q, want the refusal named", log.String())
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (stubTestPG).
func TestTheGuardForgetsAChildOnceItsWaitHasRead(t *testing.T) {
	calls := stubTestPG(t)
	guard := &pidGuard{}
	if err := runTestPG(context.Background(), Config{RolesDir: t.TempDir(), TestPostgres: true}, &roleLog{}, guard, ensureRun()); err != nil {
		t.Fatalf("runTestPG: %v", err)
	}
	if held := guard.held(); len(held) != 0 {
		t.Errorf("the guard still holds %v", held)
	}
	if _, err := os.Stat(calls); err != nil {
		t.Errorf("the script never ran: %v", err)
	}
}

func TestATestDatabaseRunThatHangsIsBounded(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nsleep 30\n"
	if err := testexec.WriteFile(filepath.Join(dir, testPGProgram), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	testPGBound = 200 * time.Millisecond
	t.Cleanup(func() { testPGBound = 60 * time.Second })
	started := time.Now()
	err := runTestPG(context.Background(), Config{RolesDir: t.TempDir(), TestPostgres: true}, &roleLog{}, &pidGuard{}, ensureRun())
	if err == nil || !strings.Contains(err.Error(), "did not finish within") {
		t.Fatalf("runTestPG = %v, want the bound named", err)
	}
	if waited := time.Since(started); waited > 10*time.Second {
		t.Errorf("runTestPG waited %s on a script that hangs", waited)
	}
}

func TestCheckTestPostgresRunsEveryStepAndStopsTheServer(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	for _, program := range []string{testPGProgram, "psql"} {
		script := "#!/bin/sh\nprintf '%s %s\\n' \"$(basename \"$0\")\" \"$*\" >> " + shellprefix.Literal(calls) + "\nexit $(cat " + shellprefix.Literal(filepath.Join(dir, "exit")) + ")\n"
		if err := testexec.WriteFile(filepath.Join(dir, program), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := CheckTestPostgres(filepath.Join(dir, "cluster")); err != nil {
		t.Fatalf("CheckTestPostgres: %v", err)
	}
	ran, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		testPGProgram + " check\n", testPGProgram + " ensure\n",
		"psql -X -q " + TestPGDSN + " -c create database legion_probe_testpg strategy file_copy\n",
		"psql -X -q " + TestPGDSN + " -c drop database legion_probe_testpg with (force)\n",
		testPGProgram + " stop\n",
	} {
		if !strings.Contains(string(ran), want) {
			t.Errorf("the probe ran %q, want a %q among them", ran, want)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	err = CheckTestPostgres(filepath.Join(dir, "cluster"))
	if err == nil || !strings.Contains(err.Error(), "the pod's own test database") {
		t.Fatalf("CheckTestPostgres on a failing step = %v, want the failure named", err)
	}
	if again, readErr := os.ReadFile(calls); readErr != nil || !strings.Contains(string(again), testPGProgram+" stop\n") {
		t.Errorf("a failed probe ran %q (%v), want the server stopped all the same", again, readErr)
	}
}
