package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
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
	sources    string
	record     string
	claim      string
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
	configDir := realTempDir(t)
	return &claudeRig{rig: g, dsnFile: dsnFile, conn: conn, configDir: configDir, claim: claudelaunch.NewSessionID(),
		transcript: filepath.Join(configDir, "projects", "-legion-workspaces-legion-208", claudeSession+".jsonl"),
		sources:    filepath.Join(configDir, "projects", "-legion-workspaces-legion-208", claudeSession+".envoy-sources.ndjson"),
		record:     filepath.Join(configDir, "legion-phase-stall-"+claudeSession+".json")}
}

func (c *claudeRig) command(generation uint64, script string, resume bool, extra ...string) shimwire.LauncherStart {
	env := append([]string{"CLAUDE_CONFIG_DIR=" + c.configDir, claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + c.dsnFile}, extra...)
	command := shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation, Claim: c.claim,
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
	saved := "{\"type\":\"user\",\"n\":1}\n{\"type\":\"user\",\"n\":2}\n"
	c.seed(c.transcript, saved, time.Now())
	for generation, tc := range []struct {
		name, local, want string
	}{
		{"a lost disk", "", saved},
		{"a file holding part of the row", "{\"type\":\"user\",\"n\":1}\n", saved},
		{"a file longer than the row", saved + "{\"type\":\"user\",\"n\":3}\n", saved + "{\"type\":\"user\",\"n\":3}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(filepath.Join(c.configDir, "projects"))
			if tc.local != "" {
				write(t, c.transcript, tc.local, time.Now())
			}
			told := filepath.Join(t.TempDir(), "seen")
			c.launch(uint64(generation+1), seeing(c.transcript, told), true)
			if got := seen(t, told); semanticTranscript(got) != semanticTranscript(tc.want) {
				t.Errorf("the child found the transcript %q at its start, want %q", got, tc.want)
			}
			c.stopSaving(uint64(generation + 1))
			if got, _ := c.row(c.transcript); semanticTranscript(got) != semanticTranscript(tc.want) {
				t.Errorf("after the stop's last save the table holds %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAClaudeResumeNamedByTheLinkOfItsWorkspaceRestoresTheTranscriptOfTheRealDirectory(t *testing.T) {
	t.Parallel()
	real := realTempDir(t)
	link := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	saved := "{\"type\":\"user\",\"n\":1}\n{\"type\":\"user\",\"n\":2}\n"
	for generation, tc := range []struct {
		name  string
		saved bool
	}{
		{"a saved conversation", true},
		{"a conversation no store holds", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newClaudeRig(t, Config{})
			transcript := claudelaunch.TranscriptPath(c.configDir, real, claudeSession)
			if tc.saved {
				c.seed(transcript, saved, time.Now())
			}
			told := filepath.Join(t.TempDir(), "seen")
			command := c.command(uint64(generation+1), seeing(transcript, told), false, "LEGION_WORKSPACE="+link)
			command.ResumeFile = claudelaunch.TranscriptPath(c.configDir, link, claudeSession)
			got := c.start(command)
			if !tc.saved {
				if got.OK || got.Session != shimwire.SessionGone {
					t.Fatalf("the start that resumes %s, which no store holds = %#v, want its refusal as %q", command.ResumeFile, got, shimwire.SessionGone)
				}
				return
			}
			if !got.OK {
				t.Fatalf("the start that resumes %s through the link %s of its workspace = %#v", command.ResumeFile, link, got)
			}
			if found := seen(t, told); semanticTranscript(found) != semanticTranscript(saved) {
				t.Errorf("the child found %q at %s, where Claude Code reads the conversation of %s; want %q", found, transcript, real, saved)
			}
			c.stopSaving(uint64(generation + 1))
			if row, _ := c.row(transcript); semanticTranscript(row) != semanticTranscript(saved) {
				t.Errorf("after the stop's last save the table holds %q at %s, want %q", row, transcript, saved)
			}
		})
	}
}

func TestAClaudeResumeWithoutALineThatClaudeCodeResumesIsGone(t *testing.T) {
	t.Parallel()
	const queued, user = "{\"type\":\"queue-operation\",\"n\":1}\n", "{\"type\":\"user\",\"n\":2}\n"
	for name, tc := range map[string]struct {
		saved, local string
		gone         bool
	}{
		"a row with a message":                         {saved: queued + user},
		"a row without one":                            {saved: queued, gone: true},
		"a row without one, and a file without one":    {saved: queued, local: queued, gone: true},
		"a row without one, and a file with a message": {saved: queued, local: queued + user},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newClaudeRig(t, Config{})
			c.seed(c.transcript, tc.saved, time.Now())
			if tc.local != "" {
				write(t, c.transcript, tc.local, time.Now())
			}
			ran := filepath.Join(t.TempDir(), "ran")
			got := c.start(c.command(1, seeing(c.transcript, ran), true))
			if !tc.gone {
				if !got.OK {
					t.Fatalf("the start that resumes the conversation = %#v", got)
				}
				if found := seen(t, ran); semanticTranscript(found) != semanticTranscript(queued+user) {
					t.Errorf("the child found the transcript %q at its start, want %q", found, queued+user)
				}
				c.stopSaving(1)
				return
			}
			if got.OK || got.Session != shimwire.SessionGone || !strings.Contains(got.Error, c.transcript) {
				t.Errorf("the start = %#v, want its refusal as %q, with %s named", got, shimwire.SessionGone, c.transcript)
			}
			if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused start ran its child: %v", err)
			}
			if row, _ := c.row(c.transcript); semanticTranscript(row) != semanticTranscript(tc.saved) {
				t.Errorf("the refused start left the row %q, want %q", row, tc.saved)
			}
			next := c.command(2, seeing(c.transcript, ran), false)
			if got := c.start(next); !got.OK {
				t.Fatalf("the next start, of a new conversation = %#v", got)
			}
			c.stopSaving(2)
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
	c.seed(c.transcript, "{\"type\":\"user\",\"n\":1}\n", time.Now())
	record := `{"state":"open","count":2,"reported":false}`
	c.seed(c.record, record, time.Now())
	told := filepath.Join(t.TempDir(), "seen")
	c.launch(1, seeing(c.record, told), true)
	if got := seen(t, told); strings.TrimSpace(got) != record {
		t.Fatalf("the child found the phase-reminder record %q, want %q", got, record)
	}
	next := `{"state":"open","count":3,"reported":false}`
	write(t, c.record, next, time.Now())
	c.stopSaving(1)
	if got, _ := c.row(c.record); strings.TrimSpace(got) != next {
		t.Errorf("after the stop's last save the table holds the record %q, want %q", got, next)
	}
}

func TestAClaudeAgentInANewPodFindsTheSavedRecordsAndTheSocketThatSavesThem(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	records := filepath.Join(c.configDir, "envoy-host-records-"+claudeSession+".ndjson")
	c.seed(c.transcript, "{\"type\":\"user\",\"n\":1}\n", time.Now())
	c.seed(records, "{\"r\":1}\n", time.Now())
	told := filepath.Join(t.TempDir(), "seen")
	c.launch(1, `printf '%s\n' "$LEGION_CLAUDE_SAVE_SOCKET" > `+told+`.socket; `+seeing(records, told), true)
	if got := seen(t, told); semanticTranscript(got) != `{"r":1}` {
		t.Errorf("the agent found the records %q at its start, want the saved ones", got)
	}
	socket := strings.TrimSpace(seen(t, told+".socket"))
	capability := askKeeper(t, socket, keeperRequest{RequestID: "cap", SessionID: claudeSession, Operation: keeperCapability})
	if capability.Kind != keeperReady || capability.RecordsFile != records {
		t.Errorf("the keeper behind the agent's socket answers %+v, want it ready for %s", capability, records)
	}
	c.stopSaving(1)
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
	sources    string
	record     string
	env        []string
	fault      rowFault
}

func newKeeperRig(t *testing.T, dsnFile string) *keeperRig {
	t.Helper()
	return keeperRigWithOwnership(t, dsnFile, true)
}

func keeperRigWithOwnership(t *testing.T, dsnFile string, owned bool) *keeperRig {
	t.Helper()
	ctx := context.Background()
	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	configDir := realTempDir(t)
	c := &keeperRig{t: t, conn: conn, log: &lockedBuffer{},
		transcript: filepath.Join(configDir, "projects", "-legion-workspaces-legion-220", claudeSession+".jsonl"),
		sources:    filepath.Join(configDir, "projects", "-legion-workspaces-legion-220", claudeSession+".envoy-sources.ndjson"),
		record:     filepath.Join(configDir, "legion-phase-stall-"+claudeSession+".json")}
	c.env = []string{"CLAUDE_CONFIG_DIR=" + configDir, claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
	if c.k, err = newClaudeKeeper(c.env, "", "", c.log); err != nil {
		t.Fatal(err)
	}
	if owned {
		c.k.own(claudelaunch.NewSessionID(), 1, claudelaunch.NewSessionID())
	}
	c.k.appendRow, c.k.replaceRow = c.faulty(c.k.appendRow), c.faulty(c.k.replaceRow)
	if err := c.k.open(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.k.close)
	return c
}

func (c *keeperRig) seed(path, content string) {
	c.t.Helper()
	if err := ompsessions.Replace(context.Background(), c.conn, path, ompsessions.Absent, []byte(content), time.Now()); err != nil {
		c.t.Fatal(err)
	}
}

func (c *keeperRig) resumed() *claudeKeeper {
	c.t.Helper()
	k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
	if err != nil {
		c.t.Fatal(err)
	}
	k.appendRow, k.replaceRow = c.faulty(ompsessions.Append), c.faulty(ompsessions.Replace)
	return k
}

func (c *keeperRig) open(k *claudeKeeper) {
	c.t.Helper()
	if err := k.open(context.Background(), nil); err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(k.close)
	c.k = k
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
	if !ok || (path == c.record && strings.TrimSpace(string(got)) != strings.TrimSpace(want)) || (path != c.record && string(got) != want) {
		c.t.Fatalf("%s the table holds %q (row %t) at %s, want %q; the keeper logged %q", when, got, ok, path, want, c.log.String())
	}
}

func (c *keeperRig) wantNoRow(path, when string) {
	c.t.Helper()
	if got, ok, err := ompsessions.Read(context.Background(), c.conn, path); err != nil || ok {
		c.t.Fatalf("%s the table holds %q (row %t, %v) at %s, want no row", when, got, ok, err, path)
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
		if err := ompsessions.Replace(context.Background(), c.conn, c.record, c.k.record.saved, []byte(other), time.Now()); err != nil {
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
		f := &keptFile{path: filepath.Join(realTempDir(t), claudeSession+".jsonl"), lines: true, keptState: keptState{saved: ompsessions.Absent}}
		k.root = filepath.Dir(f.path)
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

const nextClaudeSession = "5d1f0a3c-7b62-4e0f-8a55-0c9b1e2d3f40"

type runKeeperRig struct {
	t         *testing.T
	dsnFile   string
	conn      *ompsessions.Conn
	log       *lockedBuffer
	state     string
	directory string
	env       []string
}

func newRunKeeperRig(t *testing.T) *runKeeperRig {
	t.Helper()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	state := realTempDir(t)
	return &runKeeperRig{t: t, dsnFile: dsnFile, conn: conn, log: &lockedBuffer{}, state: state, directory: "/legion/workspaces/acme_co/widget.js/ACME-208",
		env: []string{"XDG_STATE_HOME=" + state, "CLAUDE_CONFIG_DIR=" + filepath.Join(state, agentConfigDir),
			claudelaunch.SessionVariable + "=" + claudelaunch.NewSessionID(),
			ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}}
}

func (r *runKeeperRig) order(conversation string) shimwire.LauncherStart {
	return shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/true"}, Env: r.env,
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester",
			Directory: r.directory, Conversation: conversation}}
}

func (r *runKeeperRig) file(session string) string {
	return filepath.Join(r.state, agentConfigDir, "projects", "-legion-workspaces-acme-co-widget-js-ACME-208", session+".jsonl")
}

func (r *runKeeperRig) keeper(conversation string) *claudeKeeper {
	r.t.Helper()
	k, err := agentKeeper(r.order(conversation), r.env, "", r.log)
	if err != nil {
		r.t.Fatal(err)
	}
	if k == nil {
		r.t.Fatal("a run of the launcher's own has no keeper")
	}
	r.t.Cleanup(k.close)
	if err := k.open(context.Background(), nil); err != nil {
		r.t.Fatal(err)
	}
	return k
}

func (r *runKeeperRig) opens(k *claudeKeeper) func(conversation string) {
	daemon := &agentDaemon{m: &manager{role: "tester"}, generation: 1,
		active: &child{generation: 1, keeper: k, runEnded: make(chan struct{})}}
	return func(conversation string) { daemon.Changed(agentrun.State{Conversation: conversation}) }
}

func (r *runKeeperRig) save(k *claudeKeeper) {
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	k.save(ctx)
}

func (r *runKeeperRig) row(path string) string {
	r.t.Helper()
	got, _, err := ompsessions.Read(context.Background(), r.conn, path)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(got)
}

func (r *runKeeperRig) wantRow(path, want, when string) {
	r.t.Helper()
	got, ok, err := ompsessions.Read(context.Background(), r.conn, path)
	if err != nil {
		r.t.Fatal(err)
	}
	if !ok || string(got) != want {
		r.t.Fatalf("%s the table holds %q (row %t) at %s, want %q; the keeper logged %q", when, got, ok, path, want, r.log.String())
	}
}

func (r *runKeeperRig) seed(path, content string) {
	r.t.Helper()
	if err := ompsessions.Replace(context.Background(), r.conn, path, ompsessions.Absent, []byte(content), time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

func TestTheConversationThatTheAdapterOpensIsSavedAndTheNextOneToo(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.keeper("")
	opens := r.opens(k)
	r.save(k)
	first, second := r.file(claudeSession), r.file(nextClaudeSession)
	write(t, first, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n", "once the adapter opened the conversation")
	if _, err := os.Stat(first + SavedMarkerSuffix); err != nil {
		t.Errorf("the saved conversation is not marked saved: %v", err)
	}
	if log := r.log.String(); log != "" {
		t.Errorf("the keeper logged %q while it followed to a conversation, want nothing", log)
	}

	appendTo(t, first, "{\"n\":2}\n")
	write(t, second, "{\"m\":1}\n", time.Now())
	appended := k.appendRow
	k.appendRow = func(context.Context, *ompsessions.Conn, string, int64, []byte, time.Time) error {
		return errors.New("the database is away")
	}
	opens(nextClaudeSession)
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n", "while the database takes nothing")
	k.appendRow = appended
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n{\"n\":2}\n", "once the keeper left the first conversation")
	r.wantRow(second, "{\"m\":1}\n", "once the keeper followed to the second conversation")

	record := filepath.Join(r.state, agentConfigDir, "legion-phase-stall-"+nextClaudeSession+".json")
	write(t, record, `{"count":1}`, time.Now())
	appendTo(t, second, "{\"m\":2}\n")
	go k.run()
	k.finish(time.Now().Add(saveTimeout))
	r.wantRow(second, "{\"m\":1}\n{\"m\":2}\n", "after the run's last save")
	r.wantRow(record, `{"count":1}`, "after the run's last save")
}

func TestTwoConversationsThatOpenBetweenTwoSavesAreBothSaved(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.keeper("")
	opens := r.opens(k)
	record := filepath.Join(r.state, agentConfigDir, "legion-phase-stall-"+claudeSession+".json")
	write(t, r.file(claudeSession), "{\"n\":1}\n", time.Now())
	write(t, record, `{"count":1}`, time.Now())
	opens(claudeSession)
	write(t, r.file(nextClaudeSession), "{\"m\":1}\n", time.Now())
	opens(nextClaudeSession)
	r.save(k)
	r.wantRow(r.file(claudeSession), "{\"n\":1}\n", "after the one save of both conversations")
	r.wantRow(record, `{"count":1}`, "after the one save of both conversations")
	r.wantRow(r.file(nextClaudeSession), "{\"m\":1}\n", "after the one save of both conversations")
}

func TestTheLastSaveOfARunTakesAConversationThatNoSaveHasSeen(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.keeper("")
	opens := r.opens(k)
	k.clock = clocktest.New(time.Now())
	go k.run()
	write(t, r.file(claudeSession), "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	k.finish(time.Now().Add(saveTimeout))
	r.wantRow(r.file(claudeSession), "{\"n\":1}\n", "after the run's last save")
}

func TestAnOrderedConversationIsRestoredBeforeAnythingOfTheRunStartsAndNeverShortened(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	r := &runKeeperRig{t: t, conn: c.conn, log: c.stderr, state: realTempDir(t), directory: t.TempDir()}
	real, err := filepath.EvalSymlinks(r.directory)
	if err != nil {
		t.Fatal(err)
	}
	transcript := claudelaunch.TranscriptPath(filepath.Join(r.state, agentConfigDir), real, claudeSession)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	role := filepath.Join(r.state, "role.md")
	write(t, role, "the role", time.Now())
	saved := "{\"n\":1}\n{\"n\":2}\n"
	r.seed(transcript, saved)
	for index, tc := range []struct{ name, directory, local, want string }{
		{"a lost disk", real, "", saved},
		{"a lost disk, and a directory that is a link", link, "", saved},
		{"a file holding part of the row", real, "{\"n\":1}\n", saved},
		{"a file longer than the row", real, saved + "{\"n\":3}\n", saved + "{\"n\":3}\n"},
		{"a file that went another way", real, "{\"n\":9}\n", "{\"n\":9}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(filepath.Join(r.state, agentConfigDir))
			if tc.local != "" {
				write(t, transcript, tc.local, time.Now())
			}
			told := filepath.Join(t.TempDir(), "seen")
			installer := filepath.Join(t.TempDir(), "activate-role")
			if err := os.WriteFile(installer, []byte(fmt.Sprintf("#!/bin/sh\ncat %q > %q || printf missing > %q\nexit 1\n", transcript, told, told)), 0o755); err != nil {
				t.Fatal(err)
			}
			r.directory = tc.directory
			order := r.order(claudeSession)
			order.ID, order.Generation = "start-"+strconv.Itoa(index+1), uint64(index+1)
			order.Env = []string{"XDG_STATE_HOME=" + r.state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + c.dsnFile}
			order.Agent.RoleTextFile, order.Agent.SkillInstaller = role, installer
			got := c.start(order)
			if got.OK || !strings.Contains(got.Error, "skills") {
				t.Fatalf("the start with a skill installer that fails = %#v, want its refusal", got)
			}
			if found := seen(t, told); found != tc.want {
				t.Errorf("the first command of the run found the conversation %q, want %q", found, tc.want)
			}
			if found := local(t, transcript); found != tc.want {
				t.Errorf("after the start the conversation is %q, want %q", found, tc.want)
			}
		})
	}
}

func TestARestoredConversationGoesOnInItsRow(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	transcript := r.file(claudeSession)
	r.seed(transcript, "{\"n\":1}\n")
	k := r.keeper(claudeSession)
	if got := local(t, transcript); got != "{\"n\":1}\n" {
		t.Fatalf("the restored conversation is %q", got)
	}
	r.opens(k)(claudeSession)
	appendTo(t, transcript, "{\"n\":2}\n")
	r.save(k)
	r.wantRow(transcript, "{\"n\":1}\n{\"n\":2}\n", "once the restored conversation went on")
	if log := r.log.String(); log != "" {
		t.Errorf("the keeper logged %q, want nothing", log)
	}
}

func TestAnOrderedConversationWithoutACopyIsLeftToTheProgram(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.keeper(claudeSession)
	transcript := r.file(claudeSession)
	if entries, err := os.ReadDir(filepath.Join(r.state, agentConfigDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a conversation without a copy left %v (%v) in Claude Code's directory, want nothing", entries, err)
	}
	if log := r.log.String(); !strings.Contains(log, claudeSession) || !strings.Contains(log, transcript) {
		t.Errorf("the launcher logged %q, want the conversation without a copy and its path", log)
	}
	write(t, transcript, "{\"n\":1}\n", time.Now())
	r.opens(k)(claudeSession)
	r.save(k)
	r.wantRow(transcript, "{\"n\":1}\n", "once the program wrote the conversation after all")
}

func TestAnOrderedConversationIsNotGivenUpWhileTheDatabaseIsAway(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, conversation string
		away               bool
	}{
		{"an ordered conversation", claudeSession, true},
		{"a new conversation", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			r := &runKeeperRig{t: t, state: state, directory: "/legion/workspaces/acme_co/widget.js/ACME-208"}
			env := []string{"XDG_STATE_HOME=" + state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}
			k, err := agentKeeper(r.order(tc.conversation), env, "postgres://legion:unused@127.0.0.1:1/none?sslmode=disable&connect_timeout=1", io.Discard)
			if err != nil || k == nil {
				t.Fatalf("the keeper of a run: %v, %v", k != nil, err)
			}
			defer k.close()
			k.sessions.lookup = resumeLookup{timeout: 50 * time.Millisecond, backoff: []time.Duration{time.Millisecond}}
			err = k.open(context.Background(), nil)
			if err == nil || errors.Is(err, shimwire.SessionStoreUnreachable) != tc.away {
				t.Fatalf("the opening without a database = %v, want an error that is %q: %t", err, shimwire.SessionStoreUnreachable, tc.away)
			}
		})
	}
}

func TestClaudeCodeAndCodexHaveAKeeper(t *testing.T) {
	t.Parallel()
	for _, program := range agentPrograms {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			r := &runKeeperRig{t: t, state: t.TempDir(), directory: "/legion/work"}
			command := r.order(claudeSession)
			command.Agent.Program = program
			env := []string{"XDG_STATE_HOME=" + r.state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}
			k, err := agentKeeper(command, env, "postgres://legion:unused@127.0.0.1:1/none?sslmode=disable", io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			defer k.close()
			if got, want := k != nil, program != shimwire.AgentProgramOhMyPi; got != want {
				t.Errorf("a run of %s has a keeper of its conversation: %t, want %t", program, got, want)
			}
		})
	}
}

func TestAConversationThatIsNoSessionIDNamesNoFile(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	secret := filepath.Join(r.state, agentConfigDir, "secret.jsonl")
	write(t, secret, "{\"secret\":1}\n", time.Now())
	if err := os.MkdirAll(filepath.Dir(r.file(claudeSession)), 0o700); err != nil {
		t.Fatal(err)
	}
	k := r.keeper("")
	opens := r.opens(k)
	opens("../../secret")
	r.save(k)
	var rows int
	if err := pgxRows(t, r).QueryRow(context.Background(), "SELECT count(*) FROM public.omp_session_files WHERE path LIKE '%secret%'").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("%d rows of a file outside the conversations (%v), want none", rows, err)
	}
	if log := r.log.String(); !strings.Contains(log, `"../../secret"`) {
		t.Errorf("the launcher logged %q, want the refused conversation", log)
	}
	write(t, r.file(claudeSession), "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	r.wantRow(r.file(claudeSession), "{\"n\":1}\n", "once the adapter names a real conversation")
}

func pgxRows(t *testing.T, r *runKeeperRig) *pgx.Conn {
	t.Helper()
	dsn, err := ompsessions.ReadDSN(shimwire.EnvValue(r.env, ompsessions.DSNFileVariable))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (r *runKeeperRig) claimedKeeper(conversation, claim string, generation uint64) *claudeKeeper {
	r.t.Helper()
	command := r.order(conversation)
	command.Claim, command.Generation = claim, generation
	k, err := agentKeeper(command, r.env, "", r.log)
	if err != nil || k == nil {
		r.t.Fatalf("the keeper of a run under a claim: %v, %v", k != nil, err)
	}
	k.own(claim, generation, fmt.Sprintf("the launcher of generation %d", generation))
	r.t.Cleanup(k.close)
	if err := k.open(context.Background(), nil); err != nil {
		r.t.Fatal(err)
	}
	return k
}

func (r *runKeeperRig) wantNoRow(path, when string) {
	r.t.Helper()
	got, ok, err := ompsessions.Read(context.Background(), r.conn, path)
	if err != nil {
		r.t.Fatal(err)
	}
	if ok {
		r.t.Fatalf("%s the table holds %q at %s, want no row of it; the keeper logged %q", when, got, path, r.log.String())
	}
}

func TestAClaimTakenBeforeTheFirstConversationPreventsEverySave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		opened, saved bool
	}{
		{name: "no conversation opened"},
		{name: "first conversation opened but not saved", opened: true},
		{name: "first conversation saved but not reported", opened: true, saved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRunKeeperRig(t)
			k := r.claimedKeeper("", "role-before-first", 1)
			first := r.file(claudeSession)
			write(t, first, "{\"n\":1}\n", time.Now())
			if tc.opened {
				r.opens(k)(claudeSession)
			}
			if tc.saved {
				r.save(k)
				r.wantRow(first, "{\"n\":1}\n", "before the other launcher opens")
			}
			r.claimedKeeper("", "role-before-first", 2)
			held := r.row(first)
			if !tc.opened {
				r.opens(k)(claudeSession)
			}
			for range 2 {
				appendTo(t, first, "{\"n\":2}\n")
				r.save(k)
				if tc.saved {
					r.wantRow(first, held, "after an independent launcher opened the higher generation")
				} else {
					r.wantNoRow(first, "after an independent launcher opened the higher generation")
				}
			}
			if !k.stale {
				t.Error("the keeper did not stop saving for the rest of the generation")
			}
		})
	}
}

func TestAnOrderedConversationOfANewLauncherTakesTheWholeClaim(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	old := r.claimedKeeper("", "ordered-takeover", 1)
	write(t, r.file(claudeSession), "{\"old\":1}\n", time.Now())
	r.opens(old)(claudeSession)
	r.save(old)
	next := r.claimedKeeper(nextClaudeSession, "ordered-takeover", 2)
	write(t, r.file(nextClaudeSession), "{\"new\":1}\n", time.Now())
	r.save(next)
	r.wantRow(r.file(nextClaudeSession), "{\"new\":1}\n", "after the ordered replacement saves")
	held := r.row(r.file(claudeSession))
	appendTo(t, r.file(claudeSession), "{\"old\":2}\n")
	r.save(old)
	r.wantRow(r.file(claudeSession), held, "after the replacement opened a different ordered conversation")
}

func TestAHigherGenerationInTheSamePodSavesItsOwnConversation(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	first := r.claimedKeeper("", "same-pod", 1)
	write(t, r.file(claudeSession), "{\"old\":1}\n", time.Now())
	r.opens(first)(claudeSession)
	r.save(first)
	next := r.claimedKeeper("", "same-pod", 2)
	write(t, r.file(nextClaudeSession), "{\"new\":1}\n", time.Now())
	r.opens(next)(nextClaudeSession)
	r.save(next)
	r.wantRow(r.file(nextClaudeSession), "{\"new\":1}\n", "after the higher generation starts in the same pod")
}

func TestTheSameGenerationAndOwnerCanOpenTheClaimAgain(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	first := r.claimedKeeper("", "same-opening", 1)
	write(t, r.file(claudeSession), "{\"n\":1}\n", time.Now())
	r.opens(first)(claudeSession)
	r.save(first)
	again := r.claimedKeeper("", "same-opening", 1)
	write(t, r.file(nextClaudeSession), "{\"n\":2}\n", time.Now())
	r.opens(again)(nextClaudeSession)
	r.save(again)
	r.wantRow(r.file(nextClaudeSession), "{\"n\":2}\n", "after the same generation and owner open again")
}

func TestALauncherWhoseClaimWasTakenKeepsNoConversationTheAdapterOpensAfterwards(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.claimedKeeper("", "role-c", 1)
	opens := r.opens(k)
	first, second := r.file(claudeSession), r.file(nextClaudeSession)
	write(t, first, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n", "while the launcher holds the claim")

	r.claimedKeeper("", "role-c", 2)
	held := r.row(first)
	appendTo(t, first, "{\"n\":2}\n")
	write(t, second, "{\"m\":1}\n", time.Now())
	opens(nextClaudeSession)
	for _, when := range []string{"at the first save after a later generation took the claim", "at the save after that"} {
		r.save(k)
		r.wantNoRow(second, when)
		r.wantRow(first, held, when)
	}
	if log := r.log.String(); !strings.Contains(log, "stops saving") {
		t.Errorf("the keeper logged %q, want that it stops saving for the rest of the generation", log)
	}
}

func TestALauncherWhoseClaimWasTakenReturnsToNoConversationItLeft(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.claimedKeeper("", "role-d", 1)
	opens := r.opens(k)
	first, second := r.file(claudeSession), r.file(nextClaudeSession)
	write(t, first, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	write(t, second, "{\"m\":1}\n", time.Now())
	opens(nextClaudeSession)
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n", "while the launcher holds the claim")
	r.wantRow(second, "{\"m\":1}\n", "while the launcher holds the claim")

	r.claimedKeeper("", "role-d", 2)
	held := map[string]string{first: r.row(first), second: r.row(second)}
	appendTo(t, first, "{\"n\":2}\n")
	opens(claudeSession)
	r.save(k)
	for path, row := range held {
		r.wantRow(path, row, "after a later generation took the claim")
	}
}

func TestUnderAClaimTheConversationTheAdapterOpensAndTheNextOneAreBothSaved(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.claimedKeeper("", "role-a", 1)
	opens := r.opens(k)
	first, second := r.file(claudeSession), r.file(nextClaudeSession)
	write(t, first, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n", "once the adapter opened the first conversation under the claim")
	appendTo(t, first, "{\"n\":2}\n")
	write(t, second, "{\"m\":1}\n", time.Now())
	opens(nextClaudeSession)
	r.save(k)
	r.wantRow(second, "{\"m\":1}\n", "once the adapter opened the second conversation under the claim")
	r.wantRow(first, "{\"n\":1}\n{\"n\":2}\n", "once the keeper left the first conversation under the claim")
}

func (r *runKeeperRig) wantList(transcript, want, when string) {
	r.t.Helper()
	got, ok, err := ompsessions.Read(context.Background(), r.conn, ompsessions.KeeperSourcesPath(transcript))
	if err != nil {
		r.t.Fatal(err)
	}
	if !ok || semanticTranscript(string(got)) != semanticTranscript(want) {
		r.t.Fatalf("%s the table holds the source list %q (row %t) beside %s, want %q; the keeper logged %q", when, got, ok, transcript, want, r.log.String())
	}
}

func TestUnderAClaimEachConversationKeepsTheSourceListOfItsOwnTranscript(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.claimedKeeper("", "role-e", 1)
	opens := r.opens(k)
	first, second := r.file(claudeSession), r.file(nextClaudeSession)
	firstList, secondList := ompsessions.KeeperSourcesPath(first), ompsessions.KeeperSourcesPath(second)
	write(t, firstList, keeperOrderSourceLine(1), time.Now())
	write(t, first, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	r.wantList(first, keeperOrderSourceLine(1), "once the adapter opened the first conversation")

	appendTo(t, firstList, keeperOrderSourceLine(2))
	appendTo(t, first, "{\"n\":2}\n")
	write(t, second, "{\"m\":1}\n", time.Now())
	opens(nextClaudeSession)
	r.save(k)
	ofFirst := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	r.wantRow(first, "{\"n\":1}\n{\"n\":2}\n", "once the keeper left the first conversation")
	r.wantList(first, ofFirst, "once the keeper left the first conversation")
	r.wantRow(second, "{\"m\":1}\n", "before a start of the second conversation named its sources")
	r.wantList(second, "", "before a start of the second conversation named its sources")

	write(t, secondList, keeperOrderSourceLine(3), time.Now())
	r.save(k)
	r.wantList(second, keeperOrderSourceLine(3), "once a start of the second conversation named its sources")
	r.wantList(first, ofFirst, "once a start of the second conversation named its sources")

	opens(claudeSession)
	appendTo(t, firstList, keeperOrderSourceLine(4))
	r.save(k)
	r.wantList(first, ofFirst+keeperOrderSourceLine(4), "once the keeper returned to the first conversation")
	r.wantList(second, keeperOrderSourceLine(3), "once the keeper returned to the first conversation")
}

func (r *runKeeperRig) keptEarlier(claim, list string) (transcript string) {
	r.t.Helper()
	transcript = r.file(claudeSession)
	if list != "" {
		write(r.t, ompsessions.KeeperSourcesPath(transcript), list, time.Now())
	}
	write(r.t, transcript, "{\"n\":1}\n", time.Now())
	k := r.claimedKeeper("", claim, 1)
	r.opens(k)(claudeSession)
	r.save(k)
	r.wantRow(transcript, "{\"n\":1}\n", "after the earlier generation")
	r.wantList(transcript, list, "after the earlier generation")
	return transcript
}

func TestUnderAClaimTheSourceListOfAConversationThatAnEarlierGenerationSavedStillGrows(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	first := r.keptEarlier("role-f", keeperOrderSourceLine(1))
	list := ompsessions.KeeperSourcesPath(first)

	k := r.claimedKeeper("", "role-f", 2)
	appendTo(t, list, keeperOrderSourceLine(2))
	appendTo(t, first, "{\"n\":2}\n")
	r.opens(k)(claudeSession)
	r.save(k)
	r.wantList(first, keeperOrderSourceLine(1)+keeperOrderSourceLine(2), "once the next generation turned to the conversation")
	if got := semanticTranscript(r.row(first)); got != `{"n":1}` {
		t.Errorf("the transcript's row holds %q, want the saved words alone", got)
	}
	if log := r.log.String(); !strings.Contains(log, "does not save "+first+":") || strings.Contains(log, "does not save "+list) {
		t.Errorf("the keeper logged %q, want that it does not save the transcript and nothing of the kind about its list", log)
	}
}

func TestUnderAClaimATurnToASavedConversationPutsItsMissingSourcesBackOnTheDisk(t *testing.T) {
	t.Parallel()
	saved := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	for _, tc := range []struct{ name, local, unsaved, want string }{
		{"no list", "", "", saved},
		{"a list without its last entry", keeperOrderSourceLine(1), "", saved},
		{"no list beside words that were not saved", "", "{\"n\":2}\n", saved + string(ompsessions.KeeperIncompleteSources(claudeSession))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRunKeeperRig(t)
			first := r.keptEarlier("role-h", saved)
			list := ompsessions.KeeperSourcesPath(first)
			if err := os.Remove(list); err != nil {
				t.Fatal(err)
			}
			if tc.local != "" {
				write(t, list, tc.local, time.Now())
			}
			appendTo(t, first, tc.unsaved)
			k := r.claimedKeeper("", "role-h", 2)
			r.opens(k)(claudeSession)
			r.save(k)
			r.wantList(first, tc.want, "once the next generation turned to the conversation")
		})
	}
}

func TestUnderAClaimATurnToASavedConversationKeepsTheSourceThatThePluginIsWriting(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	saved := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	first := r.keptEarlier("role-i", saved)
	list := ompsessions.KeeperSourcesPath(first)
	write(t, list, keeperOrderSourceLine(1), time.Now())
	plugin, err := os.OpenFile(list, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer plugin.Close()
	k := r.claimedKeeper("", "role-i", 2)
	r.opens(k)(claudeSession)
	r.save(k)
	r.wantList(first, saved, "once the next generation turned to the conversation")
	if _, err := plugin.WriteString(keeperOrderSourceLine(3)); err != nil {
		t.Fatal(err)
	}
	r.save(k)
	r.wantList(first, saved+keeperOrderSourceLine(3), "once the plugin wrote to the list that it had opened before the turn")
}

func TestUnderAClaimASavedConversationWhoseSourcesNoStartNamedIsNotMarkedIncomplete(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	first := r.keptEarlier("role-j", "")
	k := r.claimedKeeper("", "role-j", 2)
	r.opens(k)(claudeSession)
	r.save(k)
	r.wantList(first, "", "once the next generation turned to the conversation")
	write(t, ompsessions.KeeperSourcesPath(first), keeperOrderSourceLine(1), time.Now())
	r.save(k)
	r.wantList(first, keeperOrderSourceLine(1), "once a start of the conversation named its sources")
}

func (r *runKeeperRig) loseSecondSource(transcript string) {
	r.t.Helper()
	list := ompsessions.KeeperSourcesPath(transcript)
	if err := ompsessions.Replace(context.Background(), r.conn, list, int64(len(r.row(list))), []byte(keeperOrderSourceLine(1)), time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

func TestANewConnectionReadsTheSourceListOfAConversationTheKeeperLeftAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		reopened, returns bool
	}{
		{"the keeper dials another connection", false, false},
		{"the server ends the connection", true, false},
		{"the server ends the connection and the keeper returns", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRunKeeperRig(t)
			k := r.claimedKeeper("", "role-g", 1)
			opens := r.opens(k)
			first, second := r.file(claudeSession), r.file(nextClaudeSession)
			ofFirst := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
			write(t, ompsessions.KeeperSourcesPath(first), ofFirst, time.Now())
			write(t, first, "{\"n\":1}\n", time.Now())
			opens(claudeSession)
			write(t, ompsessions.KeeperSourcesPath(second), keeperOrderSourceLine(3), time.Now())
			write(t, second, "{\"m\":1}\n", time.Now())
			opens(nextClaudeSession)
			r.save(k)
			r.wantList(first, ofFirst, "before the connection ended")

			r.loseSecondSource(first)
			held := k.conn
			if tc.reopened {
				endOtherConnections(t, pgxRows(t, r))
			} else if err := k.conn.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if tc.returns {
				opens(claudeSession)
			}
			r.save(k)
			r.wantList(first, ofFirst, "after the keeper reached a database that had lost a line")
			r.wantList(second, keeperOrderSourceLine(3), "after the keeper reached a database that had lost a line")
			if (k.conn == held) != tc.reopened {
				t.Errorf("the keeper still holds the connection that ended: %t, want %t", k.conn == held, tc.reopened)
			}
		})
	}
}

func TestAConversationLeftAfterItsConnectionWasReopenedReadsItsSourceListAgain(t *testing.T) {
	t.Parallel()
	const records = "{\"r\":1}\n"
	for _, tc := range []struct {
		name    string
		reopens func(r *runKeeperRig, k *claudeKeeper)
	}{
		{"by the save of another file", func(r *runKeeperRig, k *claudeKeeper) {
			write(r.t, k.record.path, `{"count":1}`, time.Now())
			r.save(k)
		}},
		{"by the answer to a requested save", func(r *runKeeperRig, k *claudeKeeper) {
			if reply := k.answer(context.Background(), recordRequest(k, records)); reply.Kind != keeperCommitted {
				r.t.Fatalf("the saved records after the server ended the connection = %+v", reply)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRunKeeperRig(t)
			k := r.claimedKeeper("", "role-k", 1)
			opens := r.opens(k)
			first := r.file(claudeSession)
			ofFirst := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
			write(t, ompsessions.KeeperSourcesPath(first), ofFirst, time.Now())
			write(t, first, "{\"n\":1}\n", time.Now())
			write(t, r.records(claudeSession), records, time.Now())
			opens(claudeSession)
			r.save(k)
			r.wantList(first, ofFirst, "before the connection ended")

			r.loseSecondSource(first)
			endOtherConnections(t, pgxRows(t, r))
			tc.reopens(r, k)
			if k.conn.Reopened() == 0 {
				t.Fatal("the connection was not opened again before the keeper left the conversation")
			}
			write(t, r.file(nextClaudeSession), "{\"m\":1}\n", time.Now())
			opens(nextClaudeSession)
			r.save(k)
			r.wantList(first, ofFirst, "once the keeper left the conversation")
		})
	}
}

func (r *runKeeperRig) records(session string) string {
	return filepath.Join(r.state, agentConfigDir, "envoy-host-records-"+session+".ndjson")
}

func TestAConversationTheKeeperReturnsToReadsItsRecordsBackOnAReopenedConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRunKeeperRig(t)
	k := r.claimedKeeper("", "role-l", 1)
	opens := r.opens(k)
	const saved = "{\"r\":1}\n"
	for _, session := range []string{claudeSession, nextClaudeSession} {
		write(t, r.file(session), "{\"n\":1}\n", time.Now())
		write(t, r.records(session), saved, time.Now())
		opens(session)
		r.save(k)
		if reply := k.answer(ctx, recordRequest(k, saved)); reply.Kind != keeperCommitted {
			t.Fatalf("the saved records of the conversation %s = %+v", session, reply)
		}
	}
	path := r.records(claudeSession)
	row := r.row(path)
	if err := ompsessions.Replace(ctx, r.conn, path, int64(len(row)), []byte(strings.Replace(row, "1", "9", 1)), time.Now()); err != nil {
		t.Fatal(err)
	}
	endOtherConnections(t, pgxRows(t, r))
	if reply := k.answer(ctx, recordRequest(k, saved)); reply.Kind != keeperCommitted {
		t.Fatalf("the saved records of the current conversation after the server ended the connection = %+v", reply)
	}
	opens(claudeSession)
	r.save(k)
	if reply := k.answer(ctx, recordRequest(k, saved)); reply.Kind != keeperUnavailable {
		t.Errorf("records that the table no longer holds, once the keeper returned to their conversation = %+v, want them refused", reply)
	}
}

func TestALauncherWhoseClaimWasTakenWritesNothingOfEitherConversation(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.claimedKeeper("", "role-b", 1)
	opens := r.opens(k)
	first, second := r.file(claudeSession), r.file(nextClaudeSession)
	write(t, first, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	write(t, second, "{\"m\":1}\n", time.Now())
	opens(nextClaudeSession)
	r.save(k)
	r.wantRow(first, "{\"n\":1}\n", "while the launcher holds the claim")
	r.wantRow(second, "{\"m\":1}\n", "while the launcher holds the claim")

	r.claimedKeeper("", "role-b", 2)
	held := map[string]string{first: r.row(first), second: r.row(second)}
	appendTo(t, first, "{\"n\":2}\n")
	appendTo(t, second, "{\"m\":2}\n")
	r.save(k)
	r.wantRow(second, held[second], "after a later generation took the claim")
	r.wantRow(first, held[first], "after a later generation took the claim")
	if log := r.log.String(); !strings.Contains(log, "stops saving") {
		t.Errorf("the keeper logged %q, want that it stops saving for the rest of the generation", log)
	}
}

func semanticTranscript(body string) string {
	return strings.Join(strings.FieldsFunc(body, func(r rune) bool { return r == '\n' }), "\n")
}

type claudeStarts struct {
	*claudeRig
	ordered                              bool
	slot, directory, roleText, installer string
	workspace                            string
}

func newClaudeStarts(t *testing.T, ordered bool) *claudeStarts {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &claudeStarts{claudeRig: newClaudeRig(t, Config{}), ordered: ordered, directory: directory,
		slot:     filepath.Join(realTempDir(t), "scratch", "state", "slot"),
		roleText: filepath.Join(t.TempDir(), "role.md"), installer: filepath.Join(t.TempDir(), "activate-role")}
	s.configDir = filepath.Join(s.slot, agentConfigDir)
	s.transcript = filepath.Join(s.configDir, "projects", "-legion-workspaces-legion-208", claudeSession+".jsonl")
	if ordered {
		s.transcript = claudelaunch.TranscriptPath(s.configDir, directory, claudeSession)
	}
	s.sources = ompsessions.KeeperSourcesPath(s.transcript)
	s.record = filepath.Join(s.configDir, "legion-phase-stall-"+claudeSession+".json")
	write(t, s.roleText, "the role", time.Now())
	if err := os.WriteFile(s.installer, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *claudeStarts) start(generation uint64) string {
	s.t.Helper()
	if !s.ordered {
		got := s.rig.start(s.command(generation, "exec sleep 600", true))
		if got.OK {
			s.stopSaving(generation)
		}
		return got.Error
	}
	got := s.rig.start(shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{"/bin/true"},
		Env: []string{"XDG_STATE_HOME=" + s.slot, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage,
			ompsessions.DSNFileVariable + "=" + s.dsnFile, "LEGION_WORKSPACE=" + s.workspace},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester",
			Directory: s.directory, Conversation: claudeSession, RoleTextFile: s.roleText, SkillInstaller: s.installer}})
	if got.OK || strings.Contains(got.Error, "skills") {
		return ""
	}
	return got.Error
}

func claudeStartWays() map[string]bool {
	return map[string]bool{"an agent order": true, "a command with a claim": false}
}

func TestAClaudeStartFollowsNoSymlinkOnTheWayToItsConversation(t *testing.T) {
	t.Parallel()
	for way, ordered := range claudeStartWays() {
		for _, position := range []string{"the conversation's project directory", "projects", "Claude Code's directory", "a directory above the slot"} {
			t.Run(way+", a symlink at "+position, func(t *testing.T) {
				t.Parallel()
				s := newClaudeStarts(t, ordered)
				s.seed(s.transcript, "{\"type\":\"user\",\"n\":1}\n", time.Now())
				if refused := s.start(1); refused != "" {
					t.Fatalf("the first start, in directories of its own, was refused: %s", refused)
				}
				at := map[string]string{
					"the conversation's project directory": filepath.Dir(s.transcript),
					"projects":                             filepath.Dir(filepath.Dir(s.transcript)),
					"Claude Code's directory":              s.configDir,
					"a directory above the slot":           filepath.Dir(s.slot),
				}[position]
				apart := filepath.Join(t.TempDir(), "launcher-only")
				if err := os.Rename(at, apart); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(apart, at); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(apart, strings.TrimPrefix(s.transcript, at)), "{\"kept\":\"apart\"}\n", time.Now().Add(-time.Hour))
				before := tree(t, apart)
				if refused := s.start(2); !strings.Contains(refused, at+" is a symlink") {
					t.Errorf("the second start was refused with %q, want a sentence that names the symlink %s", refused, at)
				}
				if after := tree(t, apart); !maps.Equal(after, before) {
					t.Errorf("the directory that the symlink points to holds\n%q\nafter the start, want\n%q\nas before it; the launcher logged %q", after, before, s.stderr.String())
				}
				for _, path := range []string{s.transcript, s.sources, s.record} {
					if row, _ := s.row(path); strings.Contains(row, "apart") {
						t.Errorf("the table holds %q at %s, which the symlink's directory holds", row, path)
					}
				}
			})
		}
	}
}

func TestAClaudeStartAnswersOverAFifoAtTheNameOfItsConversation(t *testing.T) {
	t.Parallel()
	for way, ordered := range claudeStartWays() {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			s := newClaudeStarts(t, ordered)
			s.seed(s.transcript, "{\"n\":1}\n", time.Now())
			if err := os.MkdirAll(filepath.Dir(s.transcript), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(s.transcript, 0o600); err != nil {
				t.Fatal(err)
			}
			if refused := s.start(1); !strings.Contains(refused, s.transcript+" is a fifo") {
				t.Errorf("the start was refused with %q, want a sentence that names the fifo %s", refused, s.transcript)
			}
			if info, err := os.Lstat(s.transcript); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
				t.Errorf("after the start %s is %v (%v), want the fifo it was", s.transcript, info, err)
			}
		})
	}
}

func TestAClaudeKeeperRefusesATranscriptPathOutsideTheConfigDirectory(t *testing.T) {
	t.Parallel()
	for _, caller := range []string{"a start under a claim", "a conversation that the adapter opens"} {
		for _, row := range []string{"its own transcript", "a path outside that is not there", "a path outside that is there"} {
			t.Run(caller+", a row that names "+row, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				apart := filepath.Join(realTempDir(t), "launcher-only")
				outside := filepath.Join(apart, "projects", "-elsewhere", claudeSession+".jsonl")
				if err := os.MkdirAll(filepath.Dir(outside), 0o700); err != nil {
					t.Fatal(err)
				}
				if row == "a path outside that is there" {
					write(t, outside, "{\"kept\":\"apart\"}\n", time.Now().Add(-time.Hour))
				}
				var c *claudeRig
				var r *runKeeperRig
				var configDir, claim, own, dsnFile string
				var conn *ompsessions.Conn
				if caller == "a start under a claim" {
					c = newClaudeRig(t, Config{})
					configDir, claim, own, conn, dsnFile = c.configDir, c.claim, c.transcript, c.conn, c.dsnFile
				} else {
					r = newRunKeeperRig(t)
					configDir, claim, own, conn, dsnFile = filepath.Join(r.state, agentConfigDir), "role-row", r.file(claudeSession), r.conn, r.dsnFile
				}
				named := outside
				if row == "its own transcript" {
					named = own
				}
				state, err := json.Marshal(ompsessions.KeeperState{
					Fence: ompsessions.KeeperFence{Claim: claim, Session: claudeSession},
					Files: ompsessions.KeeperFiles{Transcript: named, Sources: ompsessions.KeeperSourcesPath(named),
						Phase:   filepath.Join(configDir, "legion-phase-stall-"+claudeSession+".json"),
						Records: filepath.Join(configDir, "envoy-host-records-"+claudeSession+".ndjson")},
					TranscriptBytes: ompsessions.Absent})
				if err != nil {
					t.Fatal(err)
				}
				insertRow(t, dsnFile, ompsessions.KeeperMetadataPrefix+claim+"/"+claudeSession, state)
				before := tree(t, apart)
				if c != nil {
					if named == own {
						c.seed(own, "{\"n\":1}\n", time.Now())
					}
					got := c.start(c.command(1, "exec sleep 600", false))
					if got.OK {
						c.stopSaving(1)
					}
					switch {
					case named == own && !got.OK:
						t.Fatalf("the start under a claim whose row names its own transcript = %#v; the launcher logged %q", got, c.stderr.String())
					case named == own && semanticTranscript(local(t, own)) != semanticTranscript("{\"n\":1}\n"):
						t.Errorf("the start restored %q, want the row", local(t, own))
					case named != own && (got.OK || !strings.Contains(got.Error, outside)):
						t.Errorf("the start = %#v, want its refusal with a sentence that names %s", got, outside)
					}
				} else {
					k := r.claimedKeeper("", claim, 1)
					if named == own {
						write(t, own, "{\"n\":1}\n", time.Now())
					}
					r.opens(k)(claudeSession)
					r.save(k)
					if named == own {
						r.wantRow(own, "{\"n\":1}\n", "once the adapter opened the conversation whose row names its own transcript")
					} else if !strings.Contains(r.log.String(), outside) {
						t.Errorf("the keeper logged %q, want a sentence that names %s", r.log.String(), outside)
					}
				}
				if after := tree(t, apart); !maps.Equal(after, before) {
					t.Errorf("the directory of %s holds\n%q\nafterwards, want\n%q", outside, after, before)
				}
				for _, path := range []string{outside, ompsessions.KeeperSourcesPath(outside)} {
					if got, ok, err := ompsessions.Read(ctx, conn, path); err != nil || ok {
						t.Errorf("the table holds %q (row %t, %v) at %s, want no row", got, ok, err, path)
					}
				}
			})
		}
	}
}

func TestAClaudeKeeperLogsALinkAtProjectsAndSavesTheConversationOnceItIsGone(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_projects_link")
	c := keeperRigWithOwnership(t, dsnFile, false)
	projects := filepath.Dir(filepath.Dir(c.transcript))
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	apart := filepath.Join(realTempDir(t), "projects")
	if err := os.Rename(projects, apart); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(apart, projects); err != nil {
		t.Fatal(err)
	}
	c.save()
	c.save()
	if log := c.log.String(); !strings.Contains(log, projects+" is a symlink") {
		t.Errorf("the keeper logged %q, want a sentence that names the symlink %s", log, projects)
	}
	c.wantNoRow(c.transcript, "while projects is a symlink")
	if err := os.Remove(projects); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(apart, projects); err != nil {
		t.Fatal(err)
	}
	c.save()
	c.wantRow(c.transcript, "{\"n\":1}\n", "once projects is a directory again")
}

func TestAClaudeStartUnderAClaimRefusesALinkWhereItLooksForItsConversation(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"projects", "a project directory"} {
		t.Run("a symlink at "+at, func(t *testing.T) {
			t.Parallel()
			c := newClaudeRig(t, Config{})
			projects := filepath.Join(c.configDir, "projects")
			apart := filepath.Join(realTempDir(t), "launcher-only")
			write(t, filepath.Join(apart, "-elsewhere", claudeSession+".jsonl"), "{\"kept\":\"apart\"}\n", time.Now().Add(-time.Hour))
			linked, target := projects, apart
			if at != "projects" {
				if err := os.MkdirAll(projects, 0o700); err != nil {
					t.Fatal(err)
				}
				linked, target = filepath.Join(projects, "-elsewhere"), filepath.Join(apart, "-elsewhere")
			}
			if err := os.Symlink(target, linked); err != nil {
				t.Fatal(err)
			}
			before := tree(t, apart)
			got := c.start(c.command(1, "exec sleep 600", false))
			if got.OK {
				c.stopSaving(1)
			}
			if want := linked + " is a symlink"; got.OK || !strings.Contains(got.Error, want) {
				t.Errorf("the start = %#v, want its refusal with a sentence that says %q", got, want)
			}
			if after := tree(t, apart); !maps.Equal(after, before) {
				t.Errorf("the directory that the symlink points to holds\n%q\nafterwards, want\n%q", after, before)
			}
			if row, _ := c.row(filepath.Join(projects, "-elsewhere", claudeSession+".jsonl")); strings.Contains(row, "apart") {
				t.Errorf("the table holds %q, which the symlink's directory holds", row)
			}
		})
	}
}

func insertRow(t *testing.T, dsnFile, path string, content []byte) {
	t.Helper()
	dsn, err := os.ReadFile(dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := pgx.Connect(ctx, strings.TrimSpace(string(dsn)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	if _, err := db.Exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, 0, $3)",
		path, string(content), len(content)); err != nil {
		t.Fatal(err)
	}
}

func TestAFreshAgentStartLooksForNoConversation(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	other := filepath.Join(filepath.Dir(filepath.Dir(r.file(claudeSession))), "-other-project")
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realTempDir(t), other); err != nil {
		t.Fatal(err)
	}
	k := r.claimedKeeper("", "fresh-start", 1)
	write(t, r.file(claudeSession), "{\"n\":1}\n", time.Now())
	r.opens(k)(claudeSession)
	r.save(k)
	r.wantRow(r.file(claudeSession), "{\"n\":1}\n", "after the save of the conversation that the fresh start opened")
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func workspaceMadeAt(t *testing.T, made time.Time) string {
	t.Helper()
	dir := newWorkspace(t)
	if err := workspace.RecordCreated(dir, made); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnOrderedConversationIsOlderThanAWorkspaceThatWasMadeAfterItsLastLine(t *testing.T) {
	t.Parallel()
	saved := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	made := saved.Add(time.Hour)
	unread := newWorkspace(t)
	write(t, filepath.Join(unread, ".jj", "legion-created"), "yesterday\n", time.Now())
	for name, tc := range map[string]struct {
		workspace, conversation string
		row                     bool
		want                    time.Time
		says                    string
	}{
		"a workspace from after its last line":  {workspaceMadeAt(t, made), claudeSession, true, made, ""},
		"a workspace from before its last line": {workspaceMadeAt(t, saved.Add(-time.Hour)), claudeSession, true, time.Time{}, ""},
		"a workspace that names no time":        {newWorkspace(t), claudeSession, true, time.Time{}, ""},
		"a workspace whose time cannot be read": {unread, claudeSession, true, time.Time{}, "not recreated"},
		"no workspace, as for the controller":   {"", claudeSession, true, time.Time{}, ""},
		"a conversation without a copy":         {workspaceMadeAt(t, made), claudeSession, false, time.Time{}, "holds no copy"},
		"a new conversation":                    {workspaceMadeAt(t, made), "", true, time.Time{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRunKeeperRig(t)
			if tc.row {
				if err := ompsessions.Replace(t.Context(), r.conn, r.file(claudeSession), ompsessions.Absent, []byte("{\"n\":1}\n"), saved); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.keeper(tc.conversation).newWorkspace(t.Context(), append(slices.Clip(r.env), "LEGION_WORKSPACE="+tc.workspace), r.log)
			if err != nil || !got.Equal(tc.want) {
				t.Errorf("the workspace is new since %s, %v; want %s", got, err, tc.want)
			}
			if log := r.log.String(); !strings.Contains(log, tc.says) || (tc.says == "" && log != "") {
				t.Errorf("the launcher logged %q, want %q", log, tc.says)
			}
		})
	}
}

func TestAConversationOfOhMyPiIsOlderThanAWorkspaceThatWasMadeAfterItsLastLine(t *testing.T) {
	t.Parallel()
	const conversation = "01a2c60b-8715-702f-93ab-4bafffc372fb"
	saved := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	made := saved.Add(time.Hour)
	for name, tc := range map[string]struct {
		workspace, conversation string
		row                     bool
		without                 string
		want                    time.Time
		refuses                 bool
	}{
		"a workspace from after its last line":    {workspaceMadeAt(t, made), conversation, true, "", made, false},
		"a workspace from before its last line":   {workspaceMadeAt(t, saved.Add(-time.Hour)), conversation, true, "", time.Time{}, false},
		"a conversation that is not in the store": {workspaceMadeAt(t, made), conversation, false, "", time.Time{}, false},
		"a new conversation":                      {workspaceMadeAt(t, made), "", true, "", time.Time{}, false},
		"conversations in files":                  {workspaceMadeAt(t, made), conversation, true, ompsessions.StorageVariable, time.Time{}, false},
		"a store that cannot be reached":          {workspaceMadeAt(t, made), conversation, true, ompsessions.DSNFileVariable, time.Time{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRunKeeperRig(t)
			if tc.row {
				file := "/home/legion/.omp/agent/sessions/--work--/2026-12-30T05-36-54-907Z_" + conversation + ".jsonl"
				line := `{"type":"session","version":3,"id":"` + conversation + `","timestamp":"2026-12-30T05:36:54.907Z","cwd":"/work"}` + "\n"
				if err := ompsessions.Replace(t.Context(), r.conn, file, ompsessions.Absent, []byte(line), saved); err != nil {
					t.Fatal(err)
				}
			}
			command := r.order(tc.conversation)
			command.Agent.Program = shimwire.AgentProgramOhMyPi
			env := mergeEnv(r.env, []string{"LEGION_WORKSPACE=" + tc.workspace})
			if tc.without != "" {
				env = mergeEnv(env, []string{tc.without + "="})
			}
			keeper, err := agentKeeper(command, env, "", r.log)
			if err != nil {
				t.Fatal(err)
			}
			got, err := newWorkspaceOf(t.Context(), command, env, "", shortResumeLookup, keeper, r.log)
			if !got.Equal(tc.want) || (err != nil) != tc.refuses || err != nil && !errors.Is(err, shimwire.SessionStoreUnreachable) {
				t.Errorf("the workspace is new since %s, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestARunKeepsThatItsWorkspaceIsNewerThanItsConversation(t *testing.T) {
	t.Parallel()
	s := newClaudeStarts(t, true)
	saved := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	made := saved.Add(time.Hour)
	s.seed(s.transcript, "{\"n\":1}\n", saved)
	s.workspace = workspaceMadeAt(t, made)
	if refused := s.start(1); refused != "" {
		t.Fatalf("the start was refused: %s", refused)
	}
	var kept struct {
		Held []journal.Held `json:"held"`
	}
	if err := json.Unmarshal([]byte(local(t, filepath.Join(s.slot, agentJournalDir, "state.json"))), &kept); err != nil {
		t.Fatal(err)
	}
	want := agentrun.NewWorkspaceNote + made.UTC().Format(time.RFC3339) + ". "
	if len(kept.Held) != 1 || kept.Held[0].State != journal.HeldWorkspace || !strings.HasPrefix(kept.Held[0].Name, want) || !strings.HasSuffix(kept.Held[0].Name, " before you go on.") {
		t.Errorf("the journal of the run holds %+v, want one note that begins with %q and is whole", kept.Held, want)
	}
}

func directorySyncs(t *testing.T, file string) *[]string {
	t.Helper()
	var synced []string
	fsync := syncDirectory
	t.Cleanup(func() { syncDirectory = fsync })
	syncDirectory = func(directory *os.File) error {
		got, err := directory.Stat()
		if err != nil {
			return err
		}
		which := directory.Name()
		if named, err := os.Stat(which); err != nil || !os.SameFile(got, named) {
			which = "a directory that is not " + which
		}
		which += pathMark(directory.Name(), file)
		body, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			body = []byte("no file")
		} else if err != nil {
			return err
		}
		synced = append(synced, fmt.Sprintf("%s, with %q", which, body))
		return fsync(directory)
	}
	return &synced
}

func pathMark(directory, file string) string {
	rel, err := filepath.Rel(directory, file)
	if err != nil || !filepath.IsLocal(rel) {
		return " off the path"
	}
	if _, err := os.Lstat(filepath.Join(directory, strings.Split(rel, string(filepath.Separator))[0])); err != nil {
		return " before the next entry on the path existed"
	}
	return ""
}

func syncOf(dir, body string) string { return fmt.Sprintf("%s, with %q", dir, body) }

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreSyncsItsDirectoryOnceTheRestoredFileHasItsName(t *testing.T) {
	root := realTempDir(t)
	dir := filepath.Join(root, agentConfigDir)
	path := filepath.Join(dir, "envoy-host-records-"+claudeSession+".ndjson")
	write(t, path, "{\"older\":1}\n", time.Now())
	synced := directorySyncs(t, path)
	if err := writeRestored(path, []byte("{\"row\":1}\n"), []byte("{\"rest\":1}\n"), root); err != nil {
		t.Fatal(err)
	}
	want := []string{syncOf(root, "{\"older\":1}\n"), syncOf(dir, "{\"row\":1}\n{\"rest\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the restore synced %q, want %q", *synced, want)
	}
}

func TestARestoreThatCannotOpenItsDirectoryLeavesTheOlderFile(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("as root a directory without read permission still opens")
	}
	dir := realTempDir(t)
	path := filepath.Join(dir, "envoy-host-records-"+claudeSession+".ndjson")
	write(t, path, "{\"older\":1}\n", time.Now())
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	restored := writeRestored(path, []byte("{\"row\":1}\n"), nil, dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := local(t, path); restored == nil || got != "{\"older\":1}\n" || len(entries) != 1 {
		t.Errorf("the restore answered %v and left %q among %d entries, want a refusal and the older file alone", restored, got, len(entries))
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreSyncsTheDirectoryAboveEachDirectoryItMakes(t *testing.T) {
	root := realTempDir(t)
	projects := filepath.Join(root, "projects")
	project := filepath.Join(projects, "-legion-workspaces-legion-220")
	path := filepath.Join(project, claudeSession+".jsonl")
	synced := directorySyncs(t, path)
	if err := writeRestored(path, []byte("{\"n\":1}\n"), nil, root); err != nil {
		t.Fatal(err)
	}
	want := []string{syncOf(projects, "no file"), syncOf(root, "no file"), syncOf(project, "{\"n\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the restore synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreRetriedAfterAFailedSyncSyncsEachDirectoryAboveItsFile(t *testing.T) {
	root := realTempDir(t)
	projects := filepath.Join(root, "projects")
	project := filepath.Join(projects, "-legion-workspaces-legion-220")
	path := filepath.Join(project, claudeSession+".jsonl")
	fsync := syncDirectory
	t.Cleanup(func() { syncDirectory = fsync })
	syncDirectory = func(*os.File) error { return errors.New("the disk refused the sync") }
	if err := writeRestored(path, []byte("{\"n\":1}\n"), nil, root); err == nil {
		t.Fatal("a restore whose sync failed went on")
	}
	if _, err := os.Stat(project); err != nil {
		t.Fatalf("a restore whose sync failed left no %s: %v", project, err)
	}
	syncDirectory = fsync
	synced := directorySyncs(t, path)
	if err := writeRestored(path, []byte("{\"n\":1}\n"), nil, root); err != nil {
		t.Fatal(err)
	}
	want := []string{syncOf(projects, "no file"), syncOf(root, "no file"), syncOf(project, "{\"n\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the second restore synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreRefusesAFileOutsideItsRootAndMakesOrSyncsNothing(t *testing.T) {
	root := filepath.Join(realTempDir(t), "state")
	outside := filepath.Join(realTempDir(t), agentConfigDir)
	path := filepath.Join(outside, claudeSession+".jsonl")
	synced := directorySyncs(t, path)
	err := writeRestored(path, []byte("{\"n\":1}\n"), nil, root)
	if _, there := os.Stat(outside); err == nil || len(*synced) != 0 || !errors.Is(there, os.ErrNotExist) {
		t.Errorf("a restore of %s with the root %s answered %v, synced %q and left %s with %v, want a refusal, no sync and no directory made", path, root, err, *synced, outside, there)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreThatMakesItsRootSyncsTheDirectoryThatHoldsTheHighestDirectoryItMade(t *testing.T) {
	base := realTempDir(t)
	scratch := filepath.Join(base, "scratch")
	root := filepath.Join(scratch, "state")
	config := filepath.Join(root, agentConfigDir)
	path := filepath.Join(config, "envoy-host-records-"+claudeSession+".ndjson")
	synced := directorySyncs(t, path)
	if err := writeRestored(path, []byte("{\"row\":1}\n"), nil, root); err != nil {
		t.Fatal(err)
	}
	want := []string{syncOf(scratch, "no file"), syncOf(base, "no file"), syncOf(root, "no file"), syncOf(config, "{\"row\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the restore synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreThatCannotSyncTheDirectoryThatHoldsTheHighestDirectoryItMadeFails(t *testing.T) {
	base := realTempDir(t)
	scratch := filepath.Join(base, "scratch")
	root := filepath.Join(scratch, "state")
	path := filepath.Join(root, agentConfigDir, "envoy-host-records-"+claudeSession+".ndjson")
	fsync := syncDirectory
	t.Cleanup(func() { syncDirectory = fsync })
	syncDirectory = func(directory *os.File) error {
		if directory.Name() == base {
			return errors.New("the disk refused the sync")
		}
		return fsync(directory)
	}
	err := writeRestored(path, []byte("{\"row\":1}\n"), nil, root)
	if _, there := os.Stat(path); err == nil || !errors.Is(there, os.ErrNotExist) {
		t.Errorf("a restore that could not sync %s answered %v and left %s with %v, want a refusal and no file", base, err, path, there)
	}
}

func slashRootRefusal(t *testing.T) string {
	t.Helper()
	parent, _, err := rolefile.OpenParent("/")
	if err == nil {
		rolefile.CloseWalked(parent)
		t.Fatal("rolefile opened the parent of /, want the refusal it gives for the filesystem root")
	}
	return err.Error()
}

func TestAStartWithAClaimAndSlashAsItsConfigDirectoryFailsToRestoreItsFiles(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	got := c.start(c.command(1, "exec sleep 600", false, "CLAUDE_CONFIG_DIR=/"))
	if got.OK {
		c.stopSaving(1)
	}
	refusal := slashRootRefusal(t)
	if got.OK || !strings.HasSuffix(got.Error, ": "+refusal) || !strings.Contains(got.Error, claudeSession) {
		t.Errorf("a start with a claim and CLAUDE_CONFIG_DIR=/ = %#v, want a failed restore that names the session and ends in %q, as on main", got, refusal)
	}
}

func TestAStartWithoutAClaimRefusesSlashAsItsConfigDirectory(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	command := c.command(1, "exec sleep 600", false, "CLAUDE_CONFIG_DIR=/")
	command.Claim = ""
	got := c.start(command)
	if got.OK {
		c.stopSaving(1)
	}
	refusal := slashRootRefusal(t)
	if got.OK || !strings.Contains(got.Error, "CLAUDE_CONFIG_DIR") || strings.HasSuffix(got.Error, ": "+refusal) {
		t.Errorf("a start without a claim and with CLAUDE_CONFIG_DIR=/ = %#v, want a refusal that names CLAUDE_CONFIG_DIR and not the failure %q of a restore under /", got, refusal)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreWithoutAClaimTakesNoSlashStateHomeAsItsRoot(t *testing.T) {
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_slash_state_home")
	c := keeperRigWithOwnership(t, dsnFile, false)
	c.seed(c.transcript, "{\"n\":1}\n")
	c.env = append(c.env, "XDG_STATE_HOME=/")
	synced := directorySyncs(t, c.transcript)
	c.open(c.resumed())
	dir := filepath.Dir(c.transcript)
	projects := filepath.Dir(dir)
	want := []string{syncOf(projects, "no file"), syncOf(filepath.Dir(projects), "no file"), syncOf(dir, "{\"n\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the start synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreWithoutAClaimSyncsTheStateHomeThatHoldsItsConfigDirectory(t *testing.T) {
	r := newRunKeeperRig(t)
	transcript := r.file(claudeSession)
	r.seed(transcript, "{\"n\":1}\n")
	synced := directorySyncs(t, transcript)
	r.keeper(claudeSession)
	config := filepath.Join(r.state, agentConfigDir)
	projects := filepath.Join(config, "projects")
	want := []string{syncOf(projects, "no file"), syncOf(config, "no file"), syncOf(r.state, "no file"), syncOf(filepath.Dir(transcript), "{\"n\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the start synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreWithoutAClaimSyncsTheDirectoryOfAFileThatAlreadyHoldsItsRow(t *testing.T) {
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_unfenced_matching_sync")
	c := keeperRigWithOwnership(t, dsnFile, false)
	c.seed(c.transcript, "{\"n\":1}\n")
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.env = append(c.env, "XDG_STATE_HOME="+realTempDir(t))
	synced := directorySyncs(t, c.transcript)
	c.open(c.resumed())
	dir := filepath.Dir(c.transcript)
	projects := filepath.Dir(dir)
	want := []string{syncOf(projects, "{\"n\":1}\n"), syncOf(filepath.Dir(projects), "{\"n\":1}\n"), syncOf(dir, "{\"n\":1}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the start synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreWithoutAClaimSyncsTheDirectoryOfALocalFileThatWins(t *testing.T) {
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_unfenced_local_winner_sync")
	c := keeperRigWithOwnership(t, dsnFile, false)
	if err := ompsessions.Replace(context.Background(), c.conn, c.transcript, ompsessions.Absent, []byte("{\"n\":1}\n"), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	write(t, c.transcript, "{\"n\":2}\n{\"torn", time.Now())
	fsync := syncDirectory
	t.Cleanup(func() { syncDirectory = fsync })
	syncDirectory = func(directory *os.File) error {
		if body, err := os.ReadFile(c.transcript); err == nil && string(body) == "{\"n\":2}\n" && directory.Name() == filepath.Dir(c.transcript) {
			return errors.New("the disk refused the sync")
		}
		return fsync(directory)
	}
	first := c.resumed()
	t.Cleanup(first.close)
	if err := first.open(context.Background(), nil); err == nil {
		t.Fatal("a start whose sync failed went on")
	}
	if got := local(t, c.transcript); got != "{\"n\":2}\n" {
		t.Fatalf("a start whose sync failed left %q, want the local conversation without its torn end", got)
	}
	syncDirectory = fsync
	synced := directorySyncs(t, c.transcript)
	c.open(c.resumed())
	dir := filepath.Dir(c.transcript)
	projects := filepath.Dir(dir)
	want := []string{syncOf(projects, "{\"n\":2}\n"), syncOf(filepath.Dir(projects), "{\"n\":2}\n"), syncOf(dir, "{\"n\":2}\n")}
	if !slices.Equal(*synced, want) {
		t.Errorf("the second start synced %q, want %q", *synced, want)
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreWithoutAClaimThatKeepsItsLocalFileFailsWhenASyncFails(t *testing.T) {
	for name, tc := range map[string]struct {
		local   string
		written time.Time
	}{
		"the file already holds its row": {local: "{\"n\":1}\n", written: time.Now()},
		"a newer local file wins":        {local: "{\"n\":2}\n", written: time.Now().Add(-time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			_, dsnFile := testdb.DSNFile(t, "legion_keeper_unfenced_kept_sync_fails")
			c := keeperRigWithOwnership(t, dsnFile, false)
			if err := ompsessions.Replace(context.Background(), c.conn, c.transcript, ompsessions.Absent, []byte("{\"n\":1}\n"), tc.written); err != nil {
				t.Fatal(err)
			}
			write(t, c.transcript, tc.local, time.Now())
			fsync := syncDirectory
			t.Cleanup(func() { syncDirectory = fsync })
			syncDirectory = func(*os.File) error { return errors.New("the disk refused the sync") }
			k := c.resumed()
			t.Cleanup(k.close)
			if err := k.open(context.Background(), nil); err == nil {
				t.Error("a start whose sync failed went on")
			}
			if got := local(t, c.transcript); got != tc.local {
				t.Errorf("a start whose sync failed left %q, want %q", got, tc.local)
			}
		})
	}
}

//nolint:paralleltest // it replaces the package variable syncDirectory.
func TestARestoreWithAClaimSyncsNoDirectory(t *testing.T) {
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_claimed_restore_sync")
	old := newKeeperRig(t, dsnFile)
	write(t, old.transcript, "{\"n\":1}\n", time.Now())
	old.save()
	old.wantConversation("after the first save", `{"n":1}`)
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(old.transcript))); err != nil {
		t.Fatal(err)
	}
	synced := directorySyncs(t, old.transcript)
	keeperOnDisk(t, old, dsnFile, 2)
	if got := local(t, old.transcript); got != "{\"n\":1}\n\n" || len(*synced) != 0 {
		t.Errorf("a start with a claim restored %q and synced %q, want the saved row with the claim's blank line and no directory synced", got, *synced)
	}
}

const codexThread = "01a2c97f-6971-7421-a771-a933065b12fb"

func (r *runKeeperRig) codexKeeper(conversation string, generation uint64) *claudeKeeper {
	r.t.Helper()
	k, err := r.openCodexKeeper(conversation, generation)
	if err != nil {
		r.t.Fatal(err)
	}
	return k
}

func (r *runKeeperRig) openCodexKeeper(conversation string, generation uint64) (*claudeKeeper, error) {
	r.t.Helper()
	command := r.order(conversation)
	command.Agent.Program, command.Claim, command.Generation = shimwire.AgentProgramCodex, "role-on-codex", generation
	k, err := agentKeeper(command, r.env, "", r.log)
	if err != nil || k == nil {
		r.t.Fatalf("the keeper of a Codex run: %v, %v", k != nil, err)
	}
	k.own(command.Claim, generation, fmt.Sprintf("the launcher of generation %d", generation))
	r.t.Cleanup(k.close)
	return k, k.open(context.Background(), nil)
}

func TestACodexConversationIsSavedAndEachNewPodGoesOnWithIt(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	home := filepath.Join(r.state, codexHomeDir)
	rollout := filepath.Join(home, "sessions", "2026", "12", "31", "rollout-2026-12-31T00-41-25-"+codexThread+".jsonl")
	k := r.codexKeeper("", 1)
	r.opens(k)(codexThread)
	r.save(k)
	saved := "{\"n\":1}\n"
	write(t, rollout, saved, time.Now())
	write(t, filepath.Join(filepath.Dir(rollout), "rollout-2026-12-31T00-50-00-01a2c97f-7000-7421-a771-a933065b12fb.jsonl"), "{\"subagent\":1}\n", time.Now())
	r.save(k)
	r.wantRow(rollout, saved, "once Codex wrote the conversation in its first turn")
	k.close()

	for generation := uint64(2); generation <= 3; generation++ {
		if err := os.RemoveAll(home); err != nil {
			t.Fatal(err)
		}
		next := r.codexKeeper(codexThread, generation)
		got := local(t, rollout)
		if !slices.Equal(strings.Fields(got), strings.Fields(saved)) {
			t.Fatalf("generation %d starts in an empty home with the conversation %q, want the lines of %q", generation, got, saved)
		}
		r.opens(next)(codexThread)
		added := fmt.Sprintf("{\"n\":%d}\n", generation)
		appendTo(t, rollout, added)
		saved = got + added
		r.save(next)
		r.wantRow(rollout, saved, fmt.Sprintf("after generation %d went on", generation))
		next.close()
	}
	if log := r.log.String(); log != "" {
		t.Errorf("the keeper logged %q, want nothing", log)
	}
}

func TestACodexConversationThatNoTurnHasWrittenIsLeftToTheProgram(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.codexKeeper("", 1)
	r.opens(k)(codexThread)
	r.save(k)
	k.close()
	r.codexKeeper(codexThread, 2)
	if files, err := codex.Files(filepath.Join(r.state, codexHomeDir), codexThread); err != nil || len(files) != 0 {
		t.Errorf("a conversation without a copy left %v (%v), want no file that Codex would take for it", files, err)
	}
}

func TestTheKeeperOfCodexTakesOnlyAFileOfItsConversationInTheHomeOfCodex(t *testing.T) {
	t.Parallel()
	const name = "rollout-2026-12-31T00-41-25-" + codexThread + ".jsonl"
	for where, tc := range map[string]struct {
		file  func(home, apart string) string
		taken bool
	}{
		"in the home": {func(home, _ string) string { return filepath.Join(home, "sessions", "2026", "12", "31", name) }, true},
		"outside it":  {func(_, apart string) string { return filepath.Join(apart, "sessions", "2026", "12", "31", name) }, false},
		"of another conversation": {func(home, _ string) string {
			return filepath.Join(home, "sessions", "2026", "12", "31", strings.ReplaceAll(name, codexThread, "01a2c97f-7000-7421-a771-a933065b12fb"))
		}, false},
		"where Claude Code keeps one": {func(home, _ string) string { return filepath.Join(home, "projects", "-work", codexThread+".jsonl") }, false},
	} {
		t.Run("a saved file "+where, func(t *testing.T) {
			t.Parallel()
			r, apart := newRunKeeperRig(t), realTempDir(t)
			home := filepath.Join(r.state, codexHomeDir)
			file := tc.file(home, apart)
			state, err := json.Marshal(ompsessions.KeeperState{
				Fence: ompsessions.KeeperFence{Claim: "role-on-codex", Session: codexThread},
				Files: ompsessions.KeeperFiles{Transcript: file, Sources: ompsessions.KeeperSourcesPath(file),
					Phase:   filepath.Join(home, "legion-phase-stall-"+codexThread+".json"),
					Records: filepath.Join(home, "envoy-host-records-"+codexThread+".ndjson")},
				TranscriptBytes: ompsessions.Absent})
			if err != nil {
				t.Fatal(err)
			}
			insertRow(t, r.dsnFile, ompsessions.KeeperMetadataPrefix+"role-on-codex/"+codexThread, state)
			r.seed(file, "{\"n\":1}\n")
			_, err = r.openCodexKeeper(codexThread, 2)
			_, there := os.Lstat(file)
			switch {
			case tc.taken && (err != nil || there != nil):
				t.Errorf("the start = %v, and the file is not there (%v), want the saved conversation in %s", err, there, file)
			case !tc.taken && (!errors.Is(err, ompsessions.ErrKeeperFiles) || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "Codex")):
				t.Errorf("the start = %v, want its refusal with %s and the name of Codex", err, file)
			case !tc.taken && !errors.Is(there, os.ErrNotExist):
				t.Errorf("the refused start made %s (%v)", file, there)
			}
		})
	}
}

func TestTheKeeperNamesTheProgramOfTheOrder(t *testing.T) {
	t.Parallel()
	for program, name := range map[string]string{
		shimwire.AgentProgramClaudeCode: "Claude Code",
		shimwire.AgentProgramCodex:      "Codex",
	} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			state, log := t.TempDir(), &lockedBuffer{}
			r := &runKeeperRig{t: t, state: state, directory: "/legion/workspaces/acme_co/widget.js/ACME-208"}
			env := []string{"XDG_STATE_HOME=" + state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}
			away := "postgres://legion:unused@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
			command := r.order(codexThread)
			command.Agent.Program = program
			k, err := agentKeeper(command, env, away, log)
			if err != nil || k == nil {
				t.Fatalf("the keeper of a run: %v, %v", k != nil, err)
			}
			defer k.close()
			k.sessions.lookup = resumeLookup{timeout: 50 * time.Millisecond, backoff: []time.Duration{time.Millisecond}}
			want := "keep " + name + " session " + codexThread + ": "
			if err := k.open(context.Background(), nil); err == nil || !strings.HasPrefix(err.Error(), want) || !errors.Is(err, shimwire.SessionStoreUnreachable) {
				t.Errorf("the opening without a database = %v, want %q and an error that is %q", err, want, shimwire.SessionStoreUnreachable)
			}
			if err := k.startSocket(filepath.Join(state, "absent", "save.sock")); err == nil || !strings.Contains(err.Error(), name+" session "+codexThread) {
				t.Errorf("the save socket without its directory = %v, want it to name %s", err, name)
			}
			k.logf("says something")
			if said := log.String(); !strings.Contains(said, name+" session "+codexThread) {
				t.Errorf("the keeper logged %q, want it to name %s", said, name)
			}
			command.Agent.Conversation = "no-session"
			if _, err := agentKeeper(command, env, away, log); err == nil || !strings.HasPrefix(err.Error(), "keep "+name+" session no-session: ") {
				t.Errorf("the keeper of a conversation that is no session id = %v, want a refusal that names %s", err, name)
			}
		})
	}
}

func TestEachNewPodGetsTheWritersOfTheEarlierMessagesBackWhereTheRunnerReadsThem(t *testing.T) {
	t.Parallel()
	for program, session := range map[string]string{shimwire.AgentProgramClaudeCode: claudeSession, shimwire.AgentProgramCodex: codexThread} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			r := newRunKeeperRig(t)
			keeper := func(conversation string, generation uint64) *claudeKeeper {
				t.Helper()
				command := r.order(conversation)
				command.Agent.Program, command.Claim, command.Generation = program, "role-writers", generation
				k, err := agentKeeper(command, r.env, "", r.log)
				if err != nil || k == nil {
					t.Fatalf("the keeper of a run of %s: %v, %v", program, k != nil, err)
				}
				k.own(command.Claim, generation, fmt.Sprintf("the launcher of generation %d", generation))
				t.Cleanup(k.close)
				if err := k.open(context.Background(), nil); err != nil {
					t.Fatal(err)
				}
				return k
			}
			dir := shortTempDir(t)
			role := filepath.Join(dir, "role.md")
			write(t, role, "", time.Now())
			start := r.order(session)
			start.Agent.Program, start.Agent.RoleTextFile = program, role
			settings, _, err := agentManager(t).agentSettings(start, r.env, dir, "")
			if err != nil {
				t.Fatal(err)
			}
			if settings.Writers == nil {
				t.Fatalf("the runner of %s gets no file for the writers of its messages", program)
			}
			file := settings.Writers(session)
			other := filepath.Join(filepath.Dir(file), "legion-other-"+session+".ndjson")

			k := keeper("", 1)
			r.opens(k)(session)
			r.save(k)
			if k.writers.path != file {
				t.Fatalf("the keeper of %s keeps the writers in %s, and the runner writes them to %s", program, k.writers.path, file)
			}
			saved := "\n{\"message\":\"u-1\",\"delivery\":\"m-1\",\"actor\":\"user:ana\"}\n\n{\"message\":\"u-2\",\"delivery\":\"m-2\",\"actor\":\"agent:leg-9-implementer\"}\n"
			write(t, file, saved, time.Now())
			write(t, other, saved, time.Now())
			r.save(k)
			if got := r.row(file); !slices.Equal(strings.Fields(got), strings.Fields(saved)) {
				t.Fatalf("the table holds the writers %q, want the lines of %q; the keeper logged %q", got, saved, r.log.String())
			}
			k.close()

			for generation := uint64(2); generation <= 3; generation++ {
				if err := errors.Join(os.RemoveAll(r.state), os.Mkdir(r.state, 0o700)); err != nil {
					t.Fatal(err)
				}
				next := keeper(session, generation)
				if _, err := os.Lstat(other); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("control: generation %d finds %s, a file that no keeper saves (%v), so its pod is not new", generation, other, err)
				}
				got := local(t, file)
				if !slices.Equal(strings.Fields(got), strings.Fields(saved)) {
					t.Fatalf("generation %d of %s starts in an empty state directory with the writers %q, want the lines of %q; the keeper logged %q",
						generation, program, got, saved, r.log.String())
				}
				added := fmt.Sprintf("\n{\"message\":\"u-%d\",\"delivery\":\"m-%d\",\"actor\":\"user:ana\"}\n", generation+1, generation+1)
				appendTo(t, file, added)
				saved = got + added
				r.save(next)
				if got := r.row(file); !slices.Equal(strings.Fields(got), strings.Fields(saved)) {
					t.Fatalf("after generation %d went on the table holds the writers %q, want the lines of %q; the keeper logged %q", generation, got, saved, r.log.String())
				}
				next.close()
			}
		})
	}
}
