package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const claudeSession = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"

type claudeRig struct {
	*rig
	dsnFile    string
	conn       *ompsessions.Conn
	configDir  string
	transcript string
	record     string
}

func newClaudeRig(t *testing.T, cfg Config) *claudeRig {
	t.Helper()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	return claudeRigOn(t, newSessionRig(t, cfg), dsnFile)
}

func claudeRigOn(t *testing.T, g *rig, dsnFile string) *claudeRig {
	t.Helper()
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	configDir := t.TempDir()
	return &claudeRig{rig: g, dsnFile: dsnFile, conn: conn, configDir: configDir,
		transcript: filepath.Join(configDir, "projects", "-legion-workspaces-legion-208", claudeSession+".jsonl"),
		record:     filepath.Join(configDir, "legion-phase-stall-"+claudeSession+".json")}
}

func (c *claudeRig) command(generation uint64, script string, resume bool, extra ...string) shimwire.LauncherStart {
	env := append([]string{"CLAUDE_CONFIG_DIR=" + c.configDir, claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + c.dsnFile}, extra...)
	command := shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{"/bin/sh", "-c", script}, Env: env}
	if resume {
		command.ResumeFile = c.transcript
	}
	return command
}

func (c *claudeRig) launch(generation uint64, script string, resume bool, extra ...string) {
	c.t.Helper()
	if got := c.start(c.command(generation, script, resume, extra...)); !got.OK {
		c.t.Fatalf("start of generation %d = %#v", generation, got)
	}
}

func seeing(path, seen string) string {
	return fmt.Sprintf(`{ cat %q 2>/dev/null || printf missing; } > %q.tmp && mv %q.tmp %q; exec sleep 600`, path, seen, seen, seen)
}

func seen(t *testing.T, file string) string {
	t.Helper()
	waitForFile(t, file)
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (c *claudeRig) row(path string) (string, bool) {
	c.t.Helper()
	content, ok, err := ompsessions.Read(context.Background(), c.conn, path)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(content), ok
}

func (c *claudeRig) awaitRow(path, want string) {
	c.t.Helper()
	var got string
	var ok bool
	if !testwait.Holds(waitBound(c.t), 20*time.Millisecond, func() bool {
		got, ok = c.row(path)
		return ok && got == want
	}) {
		c.t.Fatalf("the table holds %q (row %t) at %s, want %q", got, ok, path, want)
	}
}

func (c *claudeRig) seed(path, content string, written time.Time) {
	c.t.Helper()
	if err := ompsessions.Replace(context.Background(), c.conn, path, ompsessions.Absent, []byte(content), written); err != nil {
		c.t.Fatal(err)
	}
}

func write(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	aside := path + ".aside"
	if err := os.WriteFile(aside, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(aside, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, path); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAClaudeResumeRestoresBeforeTheChildStartsAndNeverShortensALongerFile(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	saved := "{\"n\":1}\n{\"n\":2}\n"
	c.seed(c.transcript, saved, time.Now())
	for generation, tc := range []struct {
		name, local, want string
	}{
		{"a lost disk", "", saved},
		{"a file holding part of the row", "{\"n\":1}\n", saved},
		{"a file longer than the row", saved + "{\"n\":3}\n", saved + "{\"n\":3}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(filepath.Join(c.configDir, "projects"))
			if tc.local != "" {
				write(t, c.transcript, tc.local, time.Now())
			}
			told := filepath.Join(t.TempDir(), "seen")
			c.launch(uint64(generation+1), seeing(c.transcript, told), true)
			if got := seen(t, told); got != tc.want {
				t.Errorf("the child found the transcript %q at its start, want %q", got, tc.want)
			}
			c.awaitRow(c.transcript, tc.want)
			c.stop(uint64(generation + 1))
		})
	}
}

func TestAClaudeSaveEndsAtANewline(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n{\"n\":", time.Now())
	c.save()
	c.wantRow(c.transcript, "{\"n\":1}\n", "with a line half written")
	c.save()
	c.wantRow(c.transcript, "{\"n\":1}\n", "after a second save with the line still half written")
	appendTo(t, c.transcript, "2}\n")
	c.save()
	c.wantRow(c.transcript, "{\"n\":1}\n{\"n\":2}\n", "once the line was finished")
	c.finish()
}

func TestAClaudeSaveStopsWhenAnotherWriterMovedTheRow(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	c.launch(1, "exec sleep 600", false)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.awaitRow(c.transcript, "{\"n\":1}\n")
	other := "{\"writer\":\"other\"}\n"
	if err := ompsessions.Append(context.Background(), c.conn, c.transcript, int64(len("{\"n\":1}\n")), []byte(other), time.Now()); err != nil {
		t.Fatal(err)
	}
	appendTo(t, c.transcript, "{\"n\":2}\n")
	if !testwait.Holds(waitBound(t), 20*time.Millisecond, func() bool {
		return strings.Contains(c.stderr.String(), "stops saving "+c.transcript)
	}) {
		t.Fatalf("the launcher logged %q, want it to say it stops saving %s", c.stderr.String(), c.transcript)
	}
	c.stop(1)
	if got, _ := c.row(c.transcript); got != "{\"n\":1}\n"+other {
		t.Errorf("the table holds %q, want the other writer's row %q untouched", got, "{\"n\":1}\n"+other)
	}
}

func TestAClaudeResumeRestoresThePhaseReminderRecordWithItsCount(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	c.seed(c.transcript, "{\"n\":1}\n", time.Now())
	record := `{"state":"open","count":2,"reported":false}`
	c.seed(c.record, record, time.Now())
	told := filepath.Join(t.TempDir(), "seen")
	c.launch(1, seeing(c.record, told), true)
	if got := seen(t, told); got != record {
		t.Fatalf("the child found the phase-reminder record %q, want %q", got, record)
	}
	next := `{"state":"open","count":3,"reported":false}`
	write(t, c.record, next, time.Now())
	c.awaitRow(c.record, next)
	c.stop(1)
}

func TestAClaudeResumeIsToldWhetherItsWorkspaceWasRecreatedSinceTheLastSave(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	dir := newWorkspace(t)
	c.launch(1, "exec sleep 600", false)
	written := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	write(t, c.transcript, "{\"n\":1}\n", written)
	c.awaitRow(c.transcript, "{\"n\":1}\n")
	c.stop(1)
	if at, ok, err := ompsessions.Written(context.Background(), c.conn, c.transcript); err != nil || !ok || !at.Equal(written) {
		t.Fatalf("the transcript's row was last written %v (%t, %v), want the file's mtime %v", at, ok, err, written)
	}
	told := func(generation uint64) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "told")
		script := `printf '%s' "$` + WorkspaceRecreatedVariable + `" > "$TOLD.tmp" && mv "$TOLD.tmp" "$TOLD"; exec sleep 600`
		c.launch(generation, script, true, "LEGION_WORKSPACE="+dir, "TOLD="+file)
		value := seen(t, file)
		c.stop(generation)
		return value
	}
	if err := workspace.RecordCreated(dir, written.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := told(2); got != "true" {
		t.Errorf("a resume in a workspace created after the last save was told %q, want true", got)
	}
	if err := workspace.RecordCreated(dir, written.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := told(3); got != "false" {
		t.Errorf("a resume in a workspace created before the last save was told %q, want false", got)
	}
}

func TestAClaudeSaveMarksAFreshTranscriptOnlyAfterItsFirstCommit(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	c := newKeeperRig(t, dsnFile)
	marker := c.transcript + SavedMarkerSuffix
	ctx := context.Background()
	dsn, err := ompsessions.ReadDSN(dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	locker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE omp_session_files IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	saved := make(chan struct{})
	go func() {
		defer close(saved)
		c.save()
	}()
	testwait.Eventually(t, "the save to wait on the test's lock", func() bool {
		var waiting bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_locks where relation = 'omp_session_files'::regclass and not granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the transcript was marked saved while no save could commit (%v)", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	<-saved
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the transcript is not marked saved once its save committed: %v; the keeper logged %q", err, c.log.String())
	}
	c.wantRow(c.transcript, "{\"n\":1}\n", "once the transcript is marked saved")
	c.finish()
}

func sleeping(file string) string {
	return fmt.Sprintf(`printf '%%s' "$$" > %q.tmp && mv %q.tmp %q; exec sleep 600`, file, file, file)
}

func pidOf(t *testing.T, file string) int {
	t.Helper()
	pid, err := strconv.Atoi(seen(t, file))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestAClaudeFinalSaveAtTheFloorGraceLandsOrKeepsTheLastPeriodicSave(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{StopGrace: shim.MinStopGrace})
	script := "trap " + shellprefix.Literal(fmt.Sprintf(`sleep %d; printf "{\"n\":\"last\"}\n" >> %s; exit 0`,
		int(shim.DefaultGrace/time.Second), shellprefix.Literal(c.transcript))) + " TERM; sleep 600 & wait"
	c.launch(1, script, false)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.awaitRow(c.transcript, "{\"n\":1}\n")
	got, ok := c.answer(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: int(shim.MinStopGrace.Milliseconds())}).(shimwire.LauncherStopResult)
	if !ok || !got.OK {
		t.Fatalf("stop result = %#v", got)
	}
	switch row, _ := c.row(c.transcript); row {
	case "{\"n\":1}\n{\"n\":\"last\"}\n":
		t.Log("the last save landed")
	case "{\"n\":1}\n":
		t.Log("the last save did not land; the last periodic save stands")
	default:
		t.Errorf("after the stop the table holds %q, want the last line saved or the last periodic save's %q", row, "{\"n\":1}\n")
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (sessionDatabaseAt).
func TestAClaudeSaveReachesTheTableThroughTheGenerationsProxy(t *testing.T) {
	dsn := testdb.PlainDatabase(t, "legion_launcher_claude_proxy_test")
	database, dialer := sessionDatabaseAt(t, dsn)
	g := newSessionRig(t, Config{SessionDatabase: database, SessionDialer: dialer.build})
	file := filepath.Join(t.TempDir(), "OMP_SESSION_SQL_DSN")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	c := claudeRigOn(t, g, file)
	command := c.command(1, "exec sleep 600", false)
	command.Env = append(command.Env, ompsessions.DSNFileVariable+"="+filepath.Join(g.generationDir(1), ompsessions.DSNFileName))
	if got := c.start(command); !got.OK {
		t.Fatalf("start = %#v", got)
	}
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.awaitRow(c.transcript, "{\"n\":1}\n")
	c.stop(1)
}

const launcherProcessEnv = "LEGION_LAUNCHER_TEST_PROCESS"

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLauncherProcess(t *testing.T) {
	if os.Getenv(launcherProcessEnv) != "1" {
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
	err := Run(ctx, Config{
		Connect: os.Getenv("LEGION_LAUNCHER_TEST_ADDRESS"), PrivateDir: os.Getenv("LEGION_LAUNCHER_TEST_PRIVATE"),
		Token: os.Getenv("LEGION_LAUNCHER_TEST_TOKEN"), Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", Stderr: os.Stderr,
	})
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
}

func processRig(t *testing.T) (g *rig, kill func()) {
	t.Helper()
	token := ownToken("launcher-token")
	listener := listenForLauncher(t, token)
	private := shortTempDir(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(self, reentry(t, "TestLauncherProcess")...)
	command.Env = append(os.Environ(), launcherProcessEnv+"=1", "LEGION_LAUNCHER_TEST_ADDRESS=tcp://"+listener.Addr().String(),
		"LEGION_LAUNCHER_TEST_PRIVATE="+private, "LEGION_LAUNCHER_TEST_TOKEN="+token)
	output, err := os.Create(filepath.Join(t.TempDir(), "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	command.Stdout, command.Stderr = output, output
	if _, err := command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		err := command.Wait()
		listener.codeReturned(err)
		close(exited)
	}()
	kill = func() {
		_ = command.Process.Signal(syscall.SIGKILL)
		<-exited
	}
	t.Cleanup(kill)
	g = &rig{t: t, listener: listener, private: private, result: make(chan error, 1), stderr: &logtest.Buffer{}}
	g.accept()
	return g, kill
}

func TestAClaudeResumeAfterASIGKILLRestoresExactlyTheSavedPrefix(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_kill_test")
	killed, kill := processRig(t)
	c := claudeRigOn(t, killed, dsnFile)
	pidFile := filepath.Join(t.TempDir(), "pid")
	c.launch(1, sleeping(pidFile), false)
	pid := pidOf(t, pidFile)
	saved := "{\"n\":1}\n{\"n\":2}\n"
	write(t, c.transcript, saved, time.Now())
	c.awaitRow(c.transcript, saved)
	appendTo(t, c.transcript, "{\"n\":3}\n{\"n\":")
	kill()
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	held, _ := c.row(c.transcript)
	if held != saved && held != saved+"{\"n\":3}\n" {
		t.Fatalf("after the kill the table holds %q, want a newline-ended prefix of what was written", held)
	}
	if err := os.RemoveAll(c.configDir); err != nil {
		t.Fatal(err)
	}
	c.rig = newRig(t)
	told := filepath.Join(t.TempDir(), "seen")
	c.launch(1, seeing(c.transcript, told), true)
	if got := seen(t, told); got != held {
		t.Errorf("the replacement's child found the transcript %q, want exactly the saved %q", got, held)
	}
	c.stop(1)
}

func TestClaudeKeeperRefusesASessionIDThatIsNoUUID(t *testing.T) {
	t.Parallel()
	configDir := t.TempDir()
	env := func(session string) []string {
		return []string{"CLAUDE_CONFIG_DIR=" + configDir, claudelaunch.SessionVariable + "=" + session,
			ompsessions.StorageVariable + "=" + ompsessions.SQLStorage,
			ompsessions.DSNFileVariable + "=" + filepath.Join(t.TempDir(), ompsessions.DSNFileName)}
	}
	for _, session := range []string{
		"../../../../x/projects/y/" + claudeSession,
		"x/../" + claudeSession,
		"../" + claudeSession,
		"/" + claudeSession,
		claudeSession + "/..",
		"..",
	} {
		if _, err := newClaudeKeeper(env(session), "", "", io.Discard); err == nil || !strings.Contains(err.Error(), claudelaunch.SessionVariable) {
			t.Errorf("newClaudeKeeper(session %q) refused with %v, want a refusal naming %s", session, err, claudelaunch.SessionVariable)
		}
	}
	k, err := newClaudeKeeper(env(claudeSession), "", "", io.Discard)
	if err != nil || k == nil {
		t.Fatalf("newClaudeKeeper(session %q) made a keeper: %v, err %v; want a keeper", claudeSession, k != nil, err)
	}
	if want := filepath.Join(configDir, "legion-phase-stall-"+claudeSession+".json"); k.record.path != want {
		t.Errorf("the kept record is %s, want %s", k.record.path, want)
	}
}

type rowFault int

const (
	noFault rowFault = iota
	answerLost
	connectionLost
)

type keeperRig struct {
	t          *testing.T
	k          *claudeKeeper
	conn       *ompsessions.Conn
	log        *logtest.Buffer
	transcript string
	record     string
	fault      rowFault
}

func newKeeperRig(t *testing.T, dsnFile string) *keeperRig {
	t.Helper()
	ctx := context.Background()
	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	configDir := t.TempDir()
	c := &keeperRig{t: t, conn: conn, log: &logtest.Buffer{},
		transcript: filepath.Join(configDir, "projects", "-legion-workspaces-legion-220", claudeSession+".jsonl"),
		record:     filepath.Join(configDir, "legion-phase-stall-"+claudeSession+".json")}
	env := []string{"CLAUDE_CONFIG_DIR=" + configDir, claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
	if c.k, err = newClaudeKeeper(env, "", "", c.log); err != nil {
		t.Fatal(err)
	}
	c.k.appendRow, c.k.replaceRow = c.faulty(ompsessions.Append), c.faulty(ompsessions.Replace)
	if err := c.k.open(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.k.close)
	return c
}

func (c *keeperRig) faulty(write rowWrite) rowWrite {
	return func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error {
		fault := c.fault
		c.fault = noFault
		switch fault {
		case answerLost:
			if err := write(ctx, conn, path, saved, content, mtime); err != nil {
				c.t.Errorf("the write meant to commit unanswered was refused: %v", err)
				return err
			}
			return fmt.Errorf("write session %s: %w", path, context.DeadlineExceeded)
		case connectionLost:
			return fmt.Errorf("write session %s: %w", path, io.ErrUnexpectedEOF)
		}
		return write(ctx, conn, path, saved, content, mtime)
	}
}

func (c *keeperRig) save() {
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	c.k.save(ctx)
}

func (c *keeperRig) finish() {
	go c.k.run()
	c.k.finish(time.Now().Add(saveTimeout))
}

func (c *keeperRig) wantRow(path, want, when string) {
	c.t.Helper()
	got, ok, err := ompsessions.Read(context.Background(), c.conn, path)
	if err != nil {
		c.t.Fatal(err)
	}
	if !ok || string(got) != want {
		c.t.Fatalf("%s the table holds %q (row %t) at %s, want %q; the keeper logged %q", when, got, ok, path, want, c.log.String())
	}
}

func local(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestAClaudeSaveTakesEverySaveThatMayHaveLandedAsSavedWhenTheRowMovedToIt(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_keeper_test")

	t.Run("an appended transcript", func(t *testing.T) {
		c := newKeeperRig(t, dsnFile)
		write(t, c.transcript, "{\"n\":1}\n", time.Now())
		c.save()
		c.wantRow(c.transcript, "{\"n\":1}\n", "after the first save")
		c.fault = answerLost
		appendTo(t, c.transcript, "{\"n\":2}\n")
		c.save()
		c.wantRow(c.transcript, "{\"n\":1}\n{\"n\":2}\n", "after the save that committed unanswered")
		c.fault = connectionLost
		appendTo(t, c.transcript, "{\"n\":3}\n")
		c.save()
		c.save()
		c.wantRow(c.transcript, local(t, c.transcript), "after the save that followed both")
		appendTo(t, c.transcript, "{\"n\":4}\n")
		c.finish()
		c.wantRow(c.transcript, local(t, c.transcript), "after the last save")
	})

	t.Run("a fresh transcript", func(t *testing.T) {
		c := newKeeperRig(t, dsnFile)
		marker := c.transcript + SavedMarkerSuffix
		c.fault = answerLost
		write(t, c.transcript, "{\"n\":1}\n", time.Now())
		c.save()
		c.fault = connectionLost
		appendTo(t, c.transcript, "{\"n\":2}\n")
		c.save()
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the transcript was marked saved before any save was answered (%v)", err)
		}
		c.save()
		c.wantRow(c.transcript, local(t, c.transcript), "after the save that followed both")
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("the transcript the table holds is not marked saved: %v; the keeper logged %q", err, c.log.String())
		}
		c.finish()
	})

	t.Run("a record replaced at its saved length", func(t *testing.T) {
		c := newKeeperRig(t, dsnFile)
		write(t, c.record, `{"count":1}`, time.Now())
		c.save()
		c.fault = answerLost
		write(t, c.record, `{"count":12}`, time.Now())
		c.save()
		c.fault = connectionLost
		write(t, c.record, `{"count":3}`, time.Now())
		c.save()
		c.save()
		c.wantRow(c.record, `{"count":3}`, "after the save that followed both")
		c.finish()
	})

	t.Run("a row another writer moved to a failed save's length", func(t *testing.T) {
		c := newKeeperRig(t, dsnFile)
		write(t, c.record, `{"count":1}`, time.Now())
		c.save()
		c.fault = connectionLost
		write(t, c.record, `{"count":12}`, time.Now())
		c.save()
		other := `{"other":12}`
		if err := ompsessions.Replace(context.Background(), c.conn, c.record, int64(len(`{"count":1}`)), []byte(other), time.Now()); err != nil {
			t.Fatal(err)
		}
		c.save()
		write(t, c.record, `{"count":4}`, time.Now())
		c.save()
		c.finish()
		c.wantRow(c.record, other, "after the other writer's save")
		if !strings.Contains(c.log.String(), "stops saving "+c.record) {
			t.Errorf("the keeper logged %q, want it to say it stops saving %s", c.log.String(), c.record)
		}
	})
}

//nolint:paralleltest // it measures the whole process's heap, which parallel tests allocate on.
func TestAClaudeRestoreAndSaveRefuseAFifoAndReadNoFurtherThanTheRow(t *testing.T) {
	ctx := context.Background()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_keeper_test")
	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	k := &claudeKeeper{log: io.Discard, session: claudeSession, conn: conn,
		appendRow: ompsessions.Append, replaceRow: ompsessions.Replace}
	row := "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n"
	transcript := func(t *testing.T, seeded bool) *keptFile {
		t.Helper()
		f := &keptFile{path: filepath.Join(t.TempDir(), claudeSession+".jsonl"), lines: true, keptState: keptState{saved: ompsessions.Absent}}
		if seeded {
			if err := ompsessions.Replace(ctx, conn, f.path, ompsessions.Absent, []byte(row), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}

	t.Run("a fifo where the transcript should be", func(t *testing.T) {
		f := transcript(t, true)
		refusesFifo(t, f.path, "the restore", func() error { return k.restore(ctx, f) })
	})

	t.Run("a fifo the save opens", func(t *testing.T) {
		f := transcript(t, false)
		refusesFifo(t, f.path, "the save", func() error { return k.saveChanges(ctx, f) })
	})

	t.Run("a fifo at the transcript's .legion-saved marker", func(t *testing.T) {
		f := transcript(t, false)
		refusesFifo(t, f.path+SavedMarkerSuffix, "the marker's write", func() error { return writeMarker(f.path) })
	})

	t.Run("a file longer than the row", func(t *testing.T) {
		f := transcript(t, true)
		head := row + "{\"n\":4}\n"
		write(t, f.path, head, time.Now())
		size := int64(len(head)) + 64<<20
		if err := os.Truncate(f.path, size); err != nil {
			t.Fatal(err)
		}
		allocated := func() uint64 {
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			return stats.TotalAlloc
		}
		before := allocated()
		err := k.restore(ctx, f)
		spent := allocated() - before
		t.Logf("the restore over a file of %d bytes and a row of %d allocated %d bytes", size, len(row), spent)
		if err != nil {
			t.Fatalf("the restore over a file longer than its row: %v", err)
		}
		if !f.extends || f.saved != int64(len(row)) {
			t.Errorf("the restore left extends %t and %d bytes saved, want the file taken as an extension of the row's %d", f.extends, f.saved, len(row))
		}
		file, err := os.Open(f.path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		first := make([]byte, len(head))
		if _, err := io.ReadFull(file, first); err != nil {
			t.Fatal(err)
		}
		if info.Size() != size || string(first) != head {
			t.Errorf("after the restore the file is %d bytes beginning %q, want it left at %d bytes beginning %q", info.Size(), first, size, head)
		}
		if spent >= 1<<20 {
			t.Errorf("the restore allocated %d bytes over a file of %d and a row of %d: it read the file further than one byte past the row", spent, size, len(row))
		}
	})
}

func refusesFifo(t *testing.T, path, what string, call func() error) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	go func() { answer <- call() }()
	err := testwait.Receive(t, what+" over the fifo "+path, answer)
	if want := path + " is a fifo"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s answered %v, want a refusal saying %q", what, err, want)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("after %s %s is %v, want the fifo it was", what, path, info.Mode())
	}
}
