package launcher

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// claudeSession is the session a Claude Code generation under test starts or resumes.
const claudeSession = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"

// claudeRig is a launcher under test that runs Claude Code generations, as the sandbox runtime
// starts them, against a session table of the test's own. The test plays Claude Code and its
// plugin: it writes the transcript and the phase-reminder record where they would, while the
// generation's child stands in for the harness's process.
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

// command is the start of a Claude Code generation running script: the environment the sandbox
// runtime gives it (its configuration directory, the session, and Oh My Pi's two session
// variables), resuming the transcript when resume is set.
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

// seeing is a child that publishes to seen what was at path when it started, "missing" for
// nothing, then waits.
func seeing(path, seen string) string {
	return fmt.Sprintf(`{ cat %q 2>/dev/null || printf missing; } > %q.tmp && mv %q.tmp %q; exec sleep 600`, path, seen, seen, seen)
}

// seen is what a seeing child published.
func seen(t *testing.T, file string) string {
	t.Helper()
	waitForFile(t, file)
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// row is the session the table holds at path.
func (c *claudeRig) row(path string) (string, bool) {
	c.t.Helper()
	content, ok, err := ompsessions.Read(context.Background(), c.conn, path)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(content), ok
}

// awaitRow waits for the table to hold want at path. The keeper saves every saveInterval, and no
// case reads how many saves that takes, so the wait is for the row under the test's hang guard; a
// database read a time, at a pace of its own.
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

// seed saves content at path as an earlier generation's launcher would have.
func (c *claudeRig) seed(path, content string, written time.Time) {
	c.t.Helper()
	if err := ompsessions.Replace(context.Background(), c.conn, path, ompsessions.Absent, []byte(content), written); err != nil {
		c.t.Fatal(err)
	}
}

// write writes content to path whole, as Claude Code and its plugin first write each file: aside,
// with mtime, then renamed into place, so no save sees it half-made.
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

// appendTo appends text to path, as Claude Code appends to its transcript.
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

// A Claude Code resume restores the session's files from their rows before its child starts, so
// the child finds the transcript the table holds whatever the pod's disk lost: a missing file is
// written, as is one that holds only part of the row. A file longer than its row, which a relaunch
// into the same pod leaves when the last save missed its last lines, is never shortened: the child
// finds it whole, and the next save adds what the row lacked.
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

// A Claude Code resume restores the bridge's journal from the row its store keeps before the
// child starts, as it restores the session's own files: a file the pod's disk lost, or an older
// copy the row extends, is written, owner-only in an owner-only directory. A file the row is no
// prefix of holds lines the store has not confirmed, or another rewrite of the journal, which the
// bridge joins with the row by seq; it is left as it is.
func TestAClaudeResumeRestoresTheBridgeJournalOverAMissingOrOlderFile(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	journal := claudelaunch.JournalPath(c.configDir, claudeSession)
	store, err := ompsessions.OpenJournalStore([]string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage,
		ompsessions.DSNFileVariable + "=" + c.dsnFile}, journal)
	if err != nil || store == nil {
		t.Fatalf("OpenJournalStore = %v, %v", store, err)
	}
	first, second := "{\"seq\":1,\"kind\":\"handover\"}\n", "{\"seq\":2,\"kind\":\"take\"}\n"
	if err := store.Append(context.Background(), []byte(first+second)); err != nil {
		t.Fatal(err)
	}
	c.seed(c.transcript, "{\"n\":1}\n", time.Now())
	unconfirmed := first + second + "{\"seq\":3,\"kind\":\"owed\"}\n"
	for generation, tc := range []struct {
		name, local, want string
	}{
		{"a lost disk", "", first + second},
		{"an older copy the row extends", first, first + second},
		{"lines the store has not confirmed", unconfirmed, unconfirmed},
		{"another rewrite of the journal", second, second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(filepath.Dir(journal))
			if tc.local != "" {
				write(t, journal, tc.local, time.Now())
			}
			told := filepath.Join(t.TempDir(), "seen")
			c.launch(uint64(generation+1), seeing(journal, told), true)
			if got := seen(t, told); got != tc.want {
				t.Errorf("the child found the journal %q at its start, want %q", got, tc.want)
			}
			if tc.local == "" {
				for path, want := range map[string]os.FileMode{journal: 0o600, filepath.Dir(journal): 0o700} {
					info, err := os.Stat(path)
					if err != nil {
						t.Error(err)
					} else if info.Mode().Perm() != want {
						t.Errorf("%s restored with mode %v, want %v", path, info.Mode().Perm(), want)
					}
				}
			}
			c.stop(uint64(generation + 1))
		})
	}
}

// A fresh transcript is saved as it grows, and only up to its last newline: a line Claude Code has
// begun and not finished is never in the table, and joins it once finished.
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

// A launcher saves over only what it last saved: once another writer has moved the row, a writer
// the pod's replacement holds, this launcher stops saving that file and says so, and neither its
// periodic saves nor its last one overwrite what the other wrote.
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
	// The keeper says so at its next save; when that comes is not the claim.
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

// The phase reminder's record comes back with its count on a resume, so a worker in a new pod is
// reminded where its last one left off, and a record the plugin replaces is saved again.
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

// A resume is told its workspace was recreated from the transcript's last save: the row's
// mtime_ms is the transcript's mtime when it was saved, so a workspace created after it was
// recreated since and one created before it was not.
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

// A fresh transcript is marked saved only once the table holds it, which is what claude-envoy
// waits for before the daemon records it: while the session database refuses the save, here by
// holding a lock the save waits on, no marker is written; once the save commits the marker
// follows. The saved length beside the transcript follows each commit the same
// way, naming the transcript's file and the bytes the table holds, and never a save that waits:
// a bridge whose pod's disk dies with the pod counts no row past it.
func TestAClaudeSaveMarksAFreshTranscriptOnlyAfterItsFirstCommit(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	c := newKeeperRig(t, dsnFile)
	marker := c.transcript + SavedMarkerSuffix
	ctx := context.Background()
	// The lock is the test's own statement, on a connection of its own: the rig's is the package's
	// Conn, on which no statement but the package's runs.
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
	if _, err := os.Stat(c.transcript + claudelaunch.SavedLengthSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the transcript has a saved length while no save could commit (%v)", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	<-saved
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the transcript is not marked saved once its save committed: %v; the keeper logged %q", err, c.log.String())
	}
	c.wantRow(c.transcript, "{\"n\":1}\n", "once the transcript is marked saved")
	requireSavedLength(t, c.transcript, 8)
	// A second line whose save waits leaves the saved length at the first; its commit moves it.
	if tx, err = locker.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE omp_session_files IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	appendTo(t, c.transcript, "{\"n\":2}\n")
	saved = make(chan struct{})
	go func() {
		defer close(saved)
		c.save()
	}()
	testwait.Eventually(t, "the second save to wait on the test's lock", func() bool {
		var waiting bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_locks where relation = 'omp_session_files'::regclass and not granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	requireSavedLength(t, c.transcript, 8)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	<-saved
	requireSavedLength(t, c.transcript, 16)
	c.finish()
}

func requireSavedLength(t *testing.T, transcript string, saved int64) {
	t.Helper()
	info, err := os.Stat(transcript)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	want := claudelaunch.SavedLength{Dev: uint64(stat.Dev), Ino: stat.Ino, Saved: saved}
	var got claudelaunch.SavedLength
	data, err := os.ReadFile(transcript + claudelaunch.SavedLengthSuffix)
	if err != nil || json.Unmarshal(data, &got) != nil || got != want {
		t.Fatalf("the saved length beside the transcript is %+v (%q, %v), want %+v", got, data, err, want)
	}
}

// sleeping is a child that writes its pid to file, then waits.
func sleeping(file string) string {
	return fmt.Sprintf(`printf '%%s' "$$" > %q.tmp && mv %q.tmp %q; exec sleep 600`, file, file, file)
}

// pidOf is the pid a sleeping child wrote.
func pidOf(t *testing.T, file string) int {
	t.Helper()
	pid, err := strconv.Atoi(seen(t, file))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// The last save runs once the child has exited, inside the stop's grace at the configuration's
// floor (shim.MinStopGrace) less the proxy's drain, after a child that spent its whole agent grace
// (shim.DefaultGrace) and wrote a last line on its way out: the table then holds either that line,
// the last save having landed, or exactly what the last periodic save left. Nothing else, and
// never a line cut short.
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

// Under a session database of the pod's own the launcher keeps the session through its
// generation's proxy socket, the one the child's URL file names in the agent's spelling.
//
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

// TestLauncherProcess runs a launcher in a process of its own, so a test can kill it with
// SIGKILL as a node does a pod's. Its stdin is a pipe only the test binary that started it holds
// (processRig), so the end of that pipe, whether the binary returned, panicked at its deadline or
// was killed, ends the launcher too: no launcher outlives its test to redial the next listener on
// its port with a hello the daemon end takes.
//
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

// processRig is a launcher in a process of its own, and kill its SIGKILL.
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
	// The launcher's output goes to a file rather than a pipe: its child inherits it, and a pipe
	// would hold the launcher's Wait open for as long as the child outlives the launcher.
	output, err := os.Create(filepath.Join(t.TempDir(), "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	command.Stdout, command.Stderr = output, output
	// The pipe stays open as long as this binary holds it, and Wait closes it (TestLauncherProcess).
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
	g = &rig{t: t, listener: listener, private: private, result: make(chan error, 1), stderr: &lockedBuffer{}}
	g.accept()
	return g, kill
}

// A pod killed outright, after a save, makes no last save: the table holds what its last save
// committed, a prefix of the transcript ending at a newline. A resume in the pod that replaces it,
// on a disk that holds nothing of the session, restores exactly that.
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
	// The kill takes the whole pod; the child, in a process group of its own, goes with it.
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

// The session id names both kept files, so a fresh launch whose id is no uuid — one with a
// separator or a dot that would lead either file outside CLAUDE_CONFIG_DIR — is refused before
// anything is kept, the refusal naming the variable; a uuid is kept.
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

// rowFault is what the next row write of a keeper under test meets.
type rowFault int

const (
	// noFault is the session table answering the write.
	noFault rowFault = iota
	// answerLost is a write that commits whose answer never reaches the keeper, as when its save's
	// timeout runs out during COMMIT.
	answerLost
	// connectionLost is a write that fails before the row's lock answers, writing nothing.
	connectionLost
)

// keeperRig is a Claude Code session's keeper driven one save at a time, as its periodic saves
// would drive it, against a session table of the test's own, with its row writes meeting the
// test's faults. The test plays Claude Code, writing the transcript and the phase-reminder record.
type keeperRig struct {
	t          *testing.T
	k          *claudeKeeper
	conn       *ompsessions.Conn
	log        *lockedBuffer
	transcript string
	record     string
	// fault is what the next row write meets; every write after it meets none.
	fault rowFault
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
	c := &keeperRig{t: t, conn: conn, log: &lockedBuffer{},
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

// faulty is write meeting the rig's fault.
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

// save is one of the keeper's periodic saves.
func (c *keeperRig) save() {
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	c.k.save(ctx)
}

// finish ends the keeping as the child's exit does, its last save included.
func (c *keeperRig) finish() {
	go c.k.run()
	c.k.finish(time.Now().Add(saveTimeout))
}

// wantRow fails the test unless the table holds want at path.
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

// local is the file at path.
func local(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// A save that commits unanswered and a later save that fails outright are both saves that may have
// landed, and the next save is refused because the first did. The keeper takes the row the first
// left as saved and saves on from it, so the table ends holding the file whole, the last save
// included: for a transcript it appends to, for a fresh transcript, whose marker the adopted save
// is owed, and for a record replaced at the length its last committed save left. A row another
// writer moved to the length a failed save would have left, with bytes of its own, is not one of
// the keeper's, and the keeper stops saving that file rather than overwrite it.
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

// A Claude Code session's files are the role's, and the keeper that restores and saves them runs
// in the launcher, its container's PID 1, so it never waits on what a role put at their paths and
// never reads more of them than it needs. A fifo where a resume restores the transcript, where a
// save opens it, or at the transcript's .legion-saved marker (SavedMarkerSuffix), which a fresh
// transcript's first save writes, is refused in words naming it and left a fifo (refusesFifo),
// where a plain open would wait for a writer (a reader, for the marker's write-only open) for as
// long as none comes. A file longer than its row, here the row, one more line and a 64 MiB hole,
// is taken as an extension of the row and left as it is, with no more of it read than one byte
// past the row: the restore allocates a small fraction of what a read of the whole file would
// hold in memory.
//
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
	// transcript is a transcript at a path of the subtest's own, nothing saved of it yet, whose
	// row the table holds as row when seeded.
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
		// No row: the save meets the file before it asks the table anything.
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
		// A hole costs the disk nothing, and a whole read of the file 64 MiB of memory.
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

// refusesFifo makes a fifo at path and fails the test unless call, the keeper's step that opens
// path (what names it in the failures), refuses it in words naming it and leaves it a fifo. The
// verdict is that refusal, which it waits for with testwait.Receive: a call that waits on the fifo,
// as a plain open of one waits for a writer (a write-only one for a reader), fails the test by name
// before the test binary's deadline, left blocked in that open, where it touches nothing a later
// row uses.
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
