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

func TestClaudePreflightLeavesTheServingKeeperInControl(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, dsn := testdb.DSNFile(t, "legion_claude_preflight_owner")
	old := newKeeperRig(t, dsn)
	const first = `{"type":"user","sessionId":"` + claudeSession + `"}` + "\n"
	const last = `{"type":"assistant","sessionId":"` + claudeSession + `"}` + "\n"
	write(t, old.transcript, first, time.Now())
	old.save()
	env := []string{"CLAUDE_CONFIG_DIR=" + old.k.configDir, claudelaunch.SessionVariable + "=" + claudeSession,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsn}
	next, err := newClaudeKeeper(env, old.transcript, "", old.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(next.close)
	next.own(old.k.fence.Claim, 2, claudelaunch.NewSessionID())
	next.confirming.Store(true)
	if err := next.openForStart(ctx, nil, false); err != nil {
		t.Fatal(err)
	}
	request := keeperRequest{RequestID: "owner", SessionID: claudeSession, Operation: keeperCapability}
	if reply := old.k.answer(ctx, request); reply.Kind != keeperReady {
		t.Fatalf("preflight displaced the serving owner: %+v", reply)
	}
	appendTo(t, old.transcript, last)
	old.save()
	old.wantRow(old.transcript, first+last, "after the last serving save")
	if err := next.open(ctx, next.conn); err != nil {
		t.Fatal(err)
	}
	if reply := old.k.answer(ctx, request); reply.Kind != keeperStaleOwner {
		t.Fatalf("retired owner still accepted: %+v", reply)
	}
	if err := next.confirmResume(ctx); err != nil {
		t.Fatal(err)
	}
	if reply := next.answer(ctx, request); reply.Kind != keeperReady || reply.Generation != "2" || reply.RecordsFile != old.k.hostRecords.path {
		t.Fatalf("the new writer did not take over the same records: %+v", reply)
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
			c := keeperRigWithFence(t, dsn, false)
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

func TestAnUnreadyClaudeCannotCommitAnAppendOrLoseTheServingTranscript(t *testing.T) {
	t.Parallel()
	_, dsn := testdb.DSNFile(t, "legion_claude_confirm_resume")
	const saved = `{"type":"user","sessionId":"` + claudeSession + `","message":{"role":"user","content":"original"}}` + "\n"
	for _, failure := range []string{"exit", "canceled", "deadline", "changed prefix", "swapped file", "later edit"} {
		t.Run(failure, func(t *testing.T) {
			c := keeperRigWithFence(t, dsn, false)
			c.seed(c.transcript, saved)
			claim := claudelaunch.NewSessionID()
			k := c.resumed()
			k.own(claim, 1, claudelaunch.NewSessionID())
			k.confirming.Store(true)
			c.open(k)
			original := local(t, c.transcript)
			wrong := strings.Replace(saved, claudeSession, claudelaunch.NewSessionID(), 1)
			if failure == "swapped file" {
				if err := os.Rename(c.transcript, c.transcript+".old"); err != nil {
					t.Fatal(err)
				}
				write(t, c.transcript, original, time.Now())
			}
			if failure == "changed prefix" {
				write(t, c.transcript, wrong, time.Now())
			}
			appendTo(t, c.transcript, wrong)
			before := local(t, c.transcript)
			active := &child{keeper: k, dir: t.TempDir(), done: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch failure {
			case "canceled":
				cancel()
			case "deadline":
				expired, end := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer end()
				ctx = expired
			default:
				close(active.done)
			}
			if err := (&manager{}).awaitHarness(ctx, active, startMark{}, true); err == nil || !k.confirming.Load() {
				t.Fatalf("unready client was confirmed, error %v", err)
			}
			c.finish()
			c.wantRow(c.transcript, original, "failed before readiness")
			retry := c.resumed()
			retry.own(claim, 2, claudelaunch.NewSessionID())
			retry.confirming.Store(true)
			retry.rejected = k.stoppedTranscript()
			t.Cleanup(retry.close)
			if failure == "changed prefix" || failure == "swapped file" {
				if retry.rejected != nil || local(t, c.transcript) != before {
					t.Fatal("unproven local bytes were claimed")
				}
				return
			}
			if retry.rejected == nil {
				t.Fatal("the stopped candidate appended before readiness")
			}
			if failure == "later edit" {
				appendTo(t, c.transcript, saved)
				if err := retry.open(t.Context(), nil); err == nil || local(t, c.transcript) != before+saved {
					t.Fatal("an independent edit was replaced")
				}
				return
			}
			if err := retry.openForStart(t.Context(), nil, false); err != nil {
				t.Fatal(err)
			}
			if err := retry.open(t.Context(), retry.conn); err != nil {
				t.Fatal(err)
			}
			if err := retry.confirmResume(t.Context()); err != nil {
				t.Fatal(err)
			}
			preserved, err := filepath.Glob(filepath.Join(filepath.Dir(c.transcript), ".legion-rejected-*"))
			if err != nil || len(preserved) != 1 || local(t, preserved[0]) != before || local(t, c.transcript) != original+"\n" {
				t.Fatalf("recovery did not preserve exactly the failed bytes, error %v", err)
			}
		})
	}
}

func TestPreflightChecksOnlyTheSourceListThatWillBeReplaced(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("directory write restrictions require an unprivileged user")
	}
	_, dsn := testdb.DSNFile(t, "legion_claude_confirm_resume")
	const saved = `{"type":"user","sessionId":"` + claudeSession + `","message":{"role":"user","content":"original"}}` + "\n"
	const first = `{"source":"first"}` + "\n"
	const second = `{"source":"other"}` + "\n"
	for _, tc := range []struct {
		name, list       string
		writable, refuse bool
	}{
		{"unchanged", first, false, false},
		{"divergent", second, false, true},
		{"can merge", second, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := keeperRigWithFence(t, dsn, false)
			c.seed(c.transcript, saved)
			c.seed(c.sources, first)
			write(t, c.transcript, saved, time.Now())
			write(t, c.sources, tc.list, time.Now())
			if err := writeMarker(c.transcript); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(c.sources)
			if !tc.writable {
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			}
			next := c.resumed()
			next.own(claudelaunch.NewSessionID(), 2, claudelaunch.NewSessionID())
			next.confirming.Store(true)
			t.Cleanup(next.close)
			err := next.openForStart(t.Context(), nil, false)
			if (err != nil) != tc.refuse || err != nil && !errors.Is(err, syscall.EACCES) {
				t.Fatalf("source list preflight returned %v", err)
			}
			if local(t, c.sources) != tc.list || local(t, c.transcript) != saved {
				t.Fatal("preflight wrote local files")
			}
			c.wantRow(c.sources, first, "preflight")
			if tc.writable {
				if err := next.open(t.Context(), next.conn); err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(local(t, c.sources), first+second) {
					t.Fatal("restore lost an entry from the divergent lists")
				}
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
			c := keeperRigWithFence(t, dsn, false)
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
				retry := keeperRigWithFence(t, dsn, false)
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
	c := keeperRigWithFence(t, dsn, false)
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
	if err := writeRestored(other, []byte(original), nil, true); err == nil {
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
			c := keeperRigWithFence(t, dsn, false)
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
	return keeperRigWithFence(t, dsnFile, owned)
}

func keeperRigWithFence(t *testing.T, dsnFile string, fenced bool) *keeperRig {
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
	if fenced {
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
