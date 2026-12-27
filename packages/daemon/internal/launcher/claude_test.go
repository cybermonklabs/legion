package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func (c *claudeRig) stopSaving(generation uint64) {
	c.t.Helper()
	id := "stop-" + strconv.FormatUint(generation, 10)
	grace := int((saveTimeout + sessionDrain).Milliseconds())
	if got, ok := c.answer(shimwire.LauncherStop{ID: id, Generation: generation, GraceMs: grace}).(shimwire.LauncherStopResult); !ok || !got.OK || got.ID != id {
		c.t.Fatalf("stop result = %#v", got)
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
			c.stopSaving(uint64(generation + 1))
			if got, _ := c.row(c.transcript); got != tc.want {
				t.Errorf("after the stop's last save the table holds %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClaudeReplacementChecksLocalRestorePathsWithoutWriting(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, dsn := testdb.DSNFile(t, "legion_claude_replacement_paths")
	for _, test := range []struct {
		name, refused string
		alter         func(*keeperRig) error
		lateFault     bool
	}{
		{name: "a directory in the transcript's place", refused: "transcript", alter: func(c *keeperRig) error {
			if err := os.Remove(c.transcript); err != nil {
				return err
			}
			return os.Mkdir(c.transcript, 0o700)
		}},
		{name: "an unreadable transcript", refused: "transcript", alter: func(c *keeperRig) error {
			if os.Geteuid() == 0 {
				c.t.Skip("root bypasses the transcript read permission control")
			}
			if err := os.Chmod(c.transcript, 0); err != nil {
				return err
			}
			c.t.Cleanup(func() { _ = os.Chmod(c.transcript, 0o600) })
			return nil
		}},
		{name: "a symlink in the phase record's place", refused: "record", alter: func(c *keeperRig) error {
			return os.Symlink(c.transcript, c.record)
		}},
		{name: "a fifo at the saved marker", refused: "marker", alter: func(c *keeperRig) error {
			return syscall.Mkfifo(c.transcript+SavedMarkerSuffix, 0o600)
		}},
		{name: "an unwritable existing marker", refused: "marker", alter: func(c *keeperRig) error {
			if os.Geteuid() == 0 {
				c.t.Skip("root bypasses the marker write permission control")
			}
			marker := c.transcript + SavedMarkerSuffix
			if err := os.WriteFile(marker, []byte("saved"), 0o400); err != nil {
				return err
			}
			c.t.Cleanup(func() { _ = os.Chmod(marker, 0o600) })
			return nil
		}},
		{name: "a readable transcript and an existing marker", alter: func(c *keeperRig) error {
			return os.WriteFile(c.transcript+SavedMarkerSuffix, []byte("saved"), 0o600)
		}},
		{name: "a readable partial transcript and absent marker"},
		{name: "a refused restore after the previous writer stops", lateFault: true},
		{name: "a missing local directory that the SQL transcript can restore", alter: func(c *keeperRig) error {
			if err := os.Remove(c.transcript); err != nil {
				return err
			}
			return os.Remove(filepath.Dir(c.transcript))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := newKeeperRig(t, dsn)
			c.k.transcript.path = c.transcript
			const partial = "{\"n\":1}\n"
			const row = partial + "{\"n\":2}\n"
			write(t, c.transcript, partial, time.Now())
			for path, content := range map[string]string{c.transcript: row, c.record: `{"step":1}`} {
				if err := ompsessions.Replace(ctx, c.conn, path, ompsessions.Absent, []byte(content), time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if test.alter != nil {
				if err := test.alter(c); err != nil {
					t.Fatal(err)
				}
			}
			paths := map[string]string{"transcript": c.transcript, "record": c.record, "marker": c.transcript + SavedMarkerSuffix}
			before := map[string]os.FileInfo{}
			for kind, path := range paths {
				info, err := os.Lstat(path)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				before[kind] = info
			}
			err := c.k.openForStart(ctx, c.k.conn, false)
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), paths[test.refused]) {
					t.Fatalf("preparing the replacement returned %v, want refusal of %s", err, paths[test.refused])
				}
			} else if err != nil {
				t.Fatalf("preparing valid restore paths: %v", err)
			}
			for kind, path := range paths {
				info, err := os.Lstat(path)
				if want := before[kind]; want == nil {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("preparing the replacement created %s: %v", path, err)
					}
				} else if err != nil || !os.SameFile(want, info) || want.Size() != info.Size() || want.ModTime() != info.ModTime() {
					t.Fatalf("preparing the replacement changed %s: %v", path, err)
				}
			}
			if test.refused == "" {
				const finalLine = "{\"n\":3}\n"
				if err := ompsessions.Append(ctx, c.conn, c.transcript, int64(len(row)), []byte(finalLine), time.Now()); err != nil {
					t.Fatal(err)
				}
				if test.lateFault {
					if err := os.Remove(c.transcript); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(c.record, c.transcript); err != nil {
						t.Fatal(err)
					}
					if err := c.k.restoreForStart(ctx); err == nil {
						t.Fatal("restore followed a transcript link after preparation")
					}
					c.wantRow(c.transcript, row+finalLine, "after failed local restore")
					if err := os.Remove(c.transcript); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.k.restoreForStart(ctx); err != nil {
					t.Fatal(err)
				}
				if got := local(t, c.transcript); got != row+finalLine {
					t.Fatalf("the final restore read %q, want the row with the last save %q", got, row+finalLine)
				}
			}
		})
	}
}

func TestAClaudeSaveEndsAtANewline(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	c := newKeeperRig(t, dsnFile)
	clk := clocktest.New(time.Now())
	c.k.clock = clk
	saved := make(chan struct{}, 1)
	c.k.takeSeams(Config{keeperSaved: func() { saved <- struct{}{} }})
	write(t, c.transcript, "{\"n\":1}\n{\"n\":", time.Now())
	go c.k.run()
	finish := sync.OnceFunc(func() { c.k.finish(time.Now().Add(saveTimeout)) })
	t.Cleanup(finish)
	clk.AwaitArmed(t, "the keeper's periodic save ticker", 1)
	clk.Advance(saveInterval)
	testwait.Receive(t, "the first periodic save", saved)
	c.wantRow(c.transcript, "{\"n\":1}\n", "with a line half written")
	clk.Advance(saveInterval + saveInterval/2)
	testwait.Receive(t, "the next periodic save across the half-line absence window", saved)
	c.wantRow(c.transcript, "{\"n\":1}\n", "after the half-line absence window")
	appendTo(t, c.transcript, "2}\n")
	clk.Advance(saveInterval)
	testwait.Receive(t, "the periodic save after the newline", saved)
	c.wantRow(c.transcript, "{\"n\":1}\n{\"n\":2}\n", "once the line was finished")
	finish()
}

func TestAClaudeSaveStopsWhenAnotherWriterMovedTheRow(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	c.wantRow(c.transcript, "{\"n\":1}\n", "after the first save")
	other := "{\"writer\":\"other\"}\n"
	if err := ompsessions.Append(context.Background(), c.conn, c.transcript, int64(len("{\"n\":1}\n")), []byte(other), time.Now()); err != nil {
		t.Fatal(err)
	}
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.save()
	c.finish()
	c.wantRow(c.transcript, "{\"n\":1}\n"+other, "after the other writer's append")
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
	c.stopSaving(1)
	if got, _ := c.row(c.record); got != next {
		t.Errorf("after the stop's last save the table holds the record %q, want %q", got, next)
	}
}

func TestAClaudeSaveRecordsTheTranscriptsMtimeAsItsRows(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	c := newKeeperRig(t, dsnFile)
	written := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	write(t, c.transcript, "{\"n\":1}\n", written)
	c.save()
	if at, ok, err := ompsessions.Written(context.Background(), c.conn, c.transcript); err != nil || !ok || !at.Equal(written) {
		t.Fatalf("the transcript's row was last written %v (%t, %v), want the file's mtime %v", at, ok, err, written)
	}
	c.finish()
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
		if err := tx.QueryRow(ctx, `select exists(select from pg_locks where database = (select oid from pg_database where datname = current_database()) and relation = 'omp_session_files'::regclass and locktype = 'relation' and not granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if testwait.Holds(saveInterval+saveInterval/2, testwait.Poll, func() bool {
		_, err := os.Stat(marker)
		return !errors.Is(err, os.ErrNotExist)
	}) {
		t.Fatal("the transcript was marked saved during the blocked-save absence window")
	}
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
	c.stopSaving(1)
	if got, _ := c.row(c.transcript); got != "{\"n\":1}\n" {
		t.Errorf("after the stop's last save the table holds %q, want %q", got, "{\"n\":1}\n")
	}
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

func TestClaudeKeeperRespectsCreationOffAtOpenAndReconnect(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_no_create")
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	owner, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSessions(owner) })
	if err := ompsessions.CreateTables(ctx, owner); err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CONFIG_DIR=" + t.TempDir(), claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile,
		ompsessions.CreateTableVariable + "=0"}
	k, err := newClaudeKeeper(env, "", "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		k.interrupt()
		closeSessions(k.conn)
	})
	if err := k.open(ctx, nil); err != nil {
		t.Fatalf("open with both owner-created tables: %v", err)
	}
	closeSessions(k.conn)
	if _, err := admin.Exec(ctx, "DROP TABLE public.omp_session_files_parts"); err != nil {
		t.Fatal(err)
	}
	if err := k.connect(ctx); err == nil || !strings.Contains(err.Error(), ompsessions.CreateTableVariable) ||
		!strings.Contains(err.Error(), "public.omp_session_files_parts") {
		t.Fatalf("reconnect with creation off: %v, want refusal naming the missing parts table", err)
	}
	var missing bool
	if err := admin.QueryRow(ctx, "SELECT pg_catalog.to_regclass('public.omp_session_files_parts') IS NULL").Scan(&missing); err != nil || !missing {
		t.Fatalf("reconnect made a missing table: absent %t, %v", missing, err)
	}
}

func TestClaudeKeeperFreshStartDoesNotCreateTablesWhenOff(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		off   bool
		reuse bool
	}{
		{name: "creation off with a fresh connection", off: true},
		{name: "creation off with a reused connection", off: true, reuse: true},
		{name: "creation defaults to on"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			dsn, file := testdb.DSNFile(t, "legion_keeper_creation")
			admin, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = admin.Close(context.Background()) })
			env := []string{"CLAUDE_CONFIG_DIR=" + t.TempDir(), claudelaunch.SessionVariable + "=" + claudeSession,
				ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + file}
			if c.off {
				env = append(env, ompsessions.CreateTableVariable+"=0")
			}
			k, err := newClaudeKeeper(env, "", "", io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				k.interrupt()
				closeSessions(k.conn)
			})
			var existing *ompsessions.Conn
			if c.reuse {
				existing, err = ompsessions.Connect(ctx, file)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { closeSessions(existing) })
			}
			want := 2
			if c.off {
				want = 0
				clock := clocktest.New(time.Now())
				k.sessions.clock = clock
				start, cancel := context.WithCancel(ctx)
				defer cancel()
				opened := make(chan error, 1)
				go func() { opened <- k.open(start, existing) }()
				clock.AwaitArmed(t, "the keeper to reach its first retry without creating tables", 2)
				cancel()
				err := testwait.Receive(t, "the keeper's startup refusal", opened)
				if err == nil || !strings.Contains(err.Error(), ompsessions.CreateTableVariable) ||
					!strings.Contains(err.Error(), "public.omp_session_files and public.omp_session_files_parts") {
					t.Fatalf("start with creation off = %v, want both missing tables named", err)
				}
			} else if err := k.open(ctx, existing); err != nil {
				t.Fatalf("start with creation unset: %v", err)
			}
			var count int
			if err := admin.QueryRow(ctx, "SELECT (pg_catalog.to_regclass('public.omp_session_files') IS NOT NULL)::int + "+
				"(pg_catalog.to_regclass('public.omp_session_files_parts') IS NOT NULL)::int").Scan(&count); err != nil || count != want {
				t.Fatalf("session table count after startup = %d, %v; want %d", count, err, want)
			}
		})
	}
}

func TestClaudeInitializeCannotApproveAnotherSessionsTranscript(t *testing.T) {
	t.Parallel()
	_, dsn := testdb.DSNFile(t, "legion_claude_confirm_resume")
	const saved = `{"type":"user","sessionId":"` + claudeSession + `","message":{"role":"user","content":"original"}}` + "\n"
	other := strings.Replace(saved, claudeSession, claudelaunch.NewSessionID(), 1)
	rewritten := strings.Replace(saved, "original", "tampered", 1)
	for _, tc := range []struct {
		name, local string
		accepted    bool
	}{
		{"wrong conversation under the requested filename", other, false},
		{"equal length same session rewrite", rewritten, false},
		{"rewritten prefix before a valid append", rewritten + saved, false},
		{"matching conversation append", saved + saved, true},
		{"a different conversation appended after restore", saved + other, false},
		{"no conversation", `{"type":"file-history-snapshot"}` + "\n", false},
		{"matching conversation and metadata", saved + `{"type":"file-history-snapshot"}` + "\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newKeeperRig(t, dsn)
			c.k.transcript.path = c.transcript
			if err := ompsessions.Replace(t.Context(), c.conn, c.transcript, ompsessions.Absent, []byte(saved), time.Now()); err != nil {
				t.Fatal(err)
			}
			c.k.confirming.Store(true)
			if err := c.k.restoreForStart(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(c.transcript, []byte(tc.local), 0o600); err != nil {
				t.Fatal(err)
			}
			c.save()
			c.wantRow(c.transcript, saved, "while initialization is unconfirmed")
			if err := c.k.confirmResume(t.Context()); (err == nil) != tc.accepted {
				t.Fatalf("confirm resume: %v; want accepted=%v", err, tc.accepted)
			}
			const finalWrite = `{"type":"last-prompt"}` + "\n"
			if !tc.accepted {
				appendTo(t, c.transcript, finalWrite)
			}
			c.finish()
			want := saved
			if tc.accepted {
				want = tc.local
			}
			c.wantRow(c.transcript, want, "after the last save")
			if !tc.accepted {
				retry := newKeeperRig(t, dsn)
				retry.k.session, retry.k.transcript.path = c.k.session, c.transcript
				retry.k.confirming.Store(true)
				retry.k.rejected = c.k.stoppedTranscript()
				if err := retry.k.restoreForStart(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := retry.k.confirmResume(t.Context()); err != nil {
					t.Fatal(err)
				}
				preserved, err := filepath.Glob(filepath.Join(filepath.Dir(c.transcript), ".legion-rejected-*"))
				if err != nil || len(preserved) != 1 || local(t, preserved[0]) != tc.local+finalWrite || local(t, c.transcript) != saved {
					t.Fatalf("the two transcripts were not preserved independently: %v, %v", preserved, err)
				}
			}
		})
	}
}

func TestClaudeRestoreNeverReplacesAnOccupiedRecoveryPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	name := "session.jsonl"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installRestored(int(file.Fd()), name, []byte("restored"), true); !errors.Is(err, os.ErrExist) {
		t.Fatalf("occupied path returned %v", err)
	}
	if got := local(t, filepath.Join(dir, name)); got != "occupied" {
		t.Fatal("restore overwrote the existing file")
	}
	target := filepath.Join(t.TempDir(), "external")
	if err := os.WriteFile(target, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "redirected")); err != nil {
		t.Fatal(err)
	}
	if err := installRestored(int(file.Fd()), "redirected", []byte("restored"), true); !errors.Is(err, os.ErrExist) {
		t.Fatalf("occupied link returned %v", err)
	}
	if link, err := os.Readlink(filepath.Join(dir, "redirected")); err != nil || link != target || local(t, target) != "unchanged" {
		t.Fatal("restore changed the link or its target")
	}
}

func TestClaudeRecoveryRefusesARedirectedProjectDirectory(t *testing.T) {
	t.Parallel()
	_, dsn := testdb.DSNFile(t, "legion_claude_redirect")
	c := newKeeperRig(t, dsn)
	c.k.transcript.path = c.transcript
	c.k.confirming.Store(true)
	const original = `{"type":"user","sessionId":"` + claudeSession + `"}` + "\n"
	if err := ompsessions.Replace(t.Context(), c.conn, c.transcript, ompsessions.Absent, []byte(original), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.k.restoreForStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	rejected := strings.Replace(original, claudeSession, claudelaunch.NewSessionID(), 1)
	if err := os.WriteFile(c.transcript, []byte(rejected), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.k.confirmResume(t.Context()); err == nil || c.k.stoppedTranscript() == nil {
		t.Fatal("control: the candidate's wrong conversation was not detected")
	}
	project := filepath.Dir(c.transcript)
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(project, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, project); err != nil {
		t.Fatal(err)
	}
	if err := c.k.restoreForStart(t.Context()); err == nil {
		t.Error("recovery followed a symlink to the rejected file")
	}
	other := filepath.Join(project, "new.jsonl")
	if err := writeRestored(other, []byte(original)); err == nil {
		t.Error("restore wrote through a symlinked parent")
	}
	if err := writeMarker(other); err == nil {
		t.Error("marker followed a symlinked parent")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 2 || local(t, filepath.Join(outside, filepath.Base(c.transcript))) != rejected {
		t.Fatalf("recovery changed the external directory: %v, %v", files, err)
	}
	c.wantRow(c.transcript, original, "after refusing a redirected directory")
}

func TestClaudeRecoveryLeavesUnprovenDivergenceAlone(t *testing.T) {
	t.Parallel()
	_, dsn := testdb.DSNFile(t, "legion_claude_conflict")
	const row = `{"type":"assistant","sessionId":"` + claudeSession + `"}` + "\n"
	for _, fault := range []string{"preexisting", "changed after refusal", "authoritative row moved", "no authoritative row"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			c := newKeeperRig(t, dsn)
			c.k.transcript.path = c.transcript
			c.k.confirming.Store(true)
			if fault != "no authoritative row" {
				if err := ompsessions.Replace(t.Context(), c.conn, c.transcript, ompsessions.Absent, []byte(row), time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			wrong := strings.Replace(row, claudeSession, claudelaunch.NewSessionID(), 1)
			if fault == "preexisting" || fault == "no authoritative row" {
				write(t, c.transcript, wrong, time.Now())
			} else {
				if err := c.k.restoreForStart(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(c.transcript, []byte(wrong), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := c.k.confirmResume(t.Context()); err == nil || c.k.rejected == nil {
					t.Fatalf("unrecognized conflict: %v", err)
				}
				c.k.rejected = c.k.stoppedTranscript()
				if fault == "changed after refusal" {
					wrong += "new data\n"
					if err := os.WriteFile(c.transcript, []byte(wrong), 0o600); err != nil {
						t.Fatal(err)
					}
				} else if err := ompsessions.Append(t.Context(), c.conn, c.transcript, int64(len(row)), []byte(row), time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.k.restoreForStart(t.Context()); err == nil || local(t, c.transcript) != wrong {
				t.Fatalf("unproven local file was moved or accepted: %v", err)
			}
		})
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
	log        *lockedBuffer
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
