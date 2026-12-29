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
	configDir := t.TempDir()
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

func TestAClaudeSessionKeepsItsListOfSources(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	first, second := `{"session":"a","complete":true,"sources":[]}`+"\n", `{"session":"b","complete":false,"sources":[]}`+"\n"
	generation := uint64(0)
	resumed := func(want string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(c.configDir, "projects")); err != nil {
			t.Fatal(err)
		}
		generation++
		told := filepath.Join(t.TempDir(), "seen")
		c.launch(generation, seeing(c.sources, told), true)
		if got := seen(t, told); semanticTranscript(got) != semanticTranscript(want) {
			t.Errorf("generation %d finds the list %q at its start, want %q", generation, got, want)
		}
	}
	c.seed(c.transcript, "{\"n\":1}\n", time.Now())
	resumed("missing")
	write(t, c.sources, first, time.Now())
	c.stopSaving(generation)
	resumed(first)
	appendTo(t, c.sources, second)
	c.stopSaving(generation)
	resumed(first + second)
	c.stopSaving(generation)
}

func sourceLine(n int) string { return fmt.Sprintf("{\"session\":\"%d\"}\n", n) }

func transcriptRow(n int) string { return fmt.Sprintf("{\"n\":%d}\n", n) }

func TestAClaudeSaveKeepsNoRowBeforeItsLineInTheListOfSources(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	line, row := sourceLine, transcriptRow
	begin := func(t *testing.T) *keeperRig {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, line(1), time.Now())
		write(t, c.transcript, row(1), time.Now())
		return c
	}

	for name, fault := range map[string]rowFault{"that failed": connectionLost, "whose answer was lost": answerLost} {
		t.Run("a save of the list "+name, func(t *testing.T) {
			c := begin(t)
			c.fault = fault
			c.save()
			c.wantNoRow(c.transcript, "beside a list whose save nobody confirmed")
			c.save()
			c.wantRow(c.sources, line(1), "after the next save")
			c.wantRow(c.transcript, row(1), "after the next save")
		})
	}

	t.Run("a line and a row that arrive while the list is saved", func(t *testing.T) {
		c := begin(t)
		written := 1
		arriving := func(write rowWrite) rowWrite {
			return func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error {
				if path == c.sources {
					written++
					appendTo(t, c.sources, line(written))
					appendTo(t, c.transcript, row(written))
				}
				return write(ctx, conn, path, saved, content, mtime)
			}
		}
		c.k.appendRow, c.k.replaceRow = arriving(ompsessions.Append), arriving(ompsessions.Replace)
		lines, rows := "", ""
		for pass := 1; pass <= 3; pass++ {
			c.save()
			lines, rows = lines+line(pass), rows+row(pass)
			c.wantRow(c.sources, lines, fmt.Sprintf("after save %d", pass))
			c.wantRow(c.transcript, rows, fmt.Sprintf("after save %d", pass))
		}
	})
}

func TestAClaudeSaveSaysThatAListOfAnotherWriterIsIncomplete(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	fixture, err := os.ReadFile("../../../contracts/fixtures/claude-pane/moved-sources.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	lines, row := strings.SplitAfter(string(fixture), "\n"), transcriptRow
	own, other, mark := lines[0], lines[1], lines[2]
	source := strings.Replace(other, "3f1d6a52", "9b27c4e1", 1)
	begin := func(t *testing.T) *keeperRig {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, own, time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.save()
		return c
	}
	move := func(c *keeperRig, path, held, added string) {
		c.t.Helper()
		if err := ompsessions.Append(context.Background(), c.conn, path, int64(len(held)), []byte(added), time.Now()); err != nil {
			c.t.Fatal(err)
		}
	}

	t.Run("on a new disk", func(t *testing.T) {
		c := begin(t)
		move(c, c.sources, own, other)
		appendTo(t, c.sources, source)
		appendTo(t, c.transcript, row(2))
		c.save()
		if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
			t.Fatal(err)
		}
		c.open(c.resumed())
		if transcript, list := local(t, c.transcript), local(t, c.sources); transcript != row(1)+row(2) || list != string(fixture) {
			t.Errorf("a new disk got the transcript %q beside the list %q, want both rows beside %q", transcript, list, fixture)
		}
	})

	for _, tc := range []struct {
		name    string
		marking func(*keeperRig) error
		want    string
	}{
		{"at once", nil, own + other + mark},
		{"after a read that failed", func(*keeperRig) error { return io.ErrUnexpectedEOF }, own + other + mark},
		{"after a save that failed", func(c *keeperRig) error { c.fault = connectionLost; return nil }, own + other + mark},
		{"after a save whose answer was lost", func(c *keeperRig) error { c.fault = answerLost; return nil }, own + other + mark},
		{"after the list moved once more", func(c *keeperRig) error { move(c, c.sources, own+other, other); return nil }, own + other + other + mark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := begin(t)
			move(c, c.sources, own, other)
			appendTo(t, c.sources, source)
			appendTo(t, c.transcript, row(2))
			if tc.marking != nil {
				readRow := c.k.loadRow
				c.k.loadRow = func(ctx context.Context, conn *ompsessions.Conn, path string) ([]byte, bool, error) {
					content, ok, err := readRow(ctx, conn, path)
					return content, ok, errors.Join(err, tc.marking(c))
				}
				c.save()
				c.k.loadRow = readRow
				c.wantRow(c.transcript, row(1), "before the line was confirmed")
			}
			c.save()
			c.wantRow(c.sources, tc.want, "in the save that stopped the list")
			c.wantRow(c.transcript, row(1)+row(2), "in the save that stopped the list")
			if err := os.Remove(c.sources); err != nil {
				t.Fatal(err)
			}
			appendTo(t, c.transcript, row(3))
			c.save()
			c.wantRow(c.sources, tc.want, "after the list was stopped")
			c.wantRow(c.transcript, row(1)+row(2)+row(3), "after the list was stopped")
		})
	}

	for name, change := range map[string]func(*testing.T, string){
		"grew": func(t *testing.T, path string) { write(t, path, own+other+other, time.Now()) },
		"is gone": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run("for good where the other launcher's list "+name, func(t *testing.T) {
			c := begin(t)
			first := c.k
			c.open(c.resumed())
			second := c.k
			write(t, c.sources, own+other, time.Now())
			c.save()
			c.wantRow(c.sources, own+other, "after the other launcher's save")
			c.k = first
			write(t, c.sources, own+source, time.Now())
			appendTo(t, c.transcript, row(2))
			c.save()
			c.k = second
			change(t, c.sources)
			c.save()
			c.wantRow(c.sources, own+other+mark, "after both launchers' saves")
			c.wantRow(c.transcript, row(1)+row(2), "after both launchers' saves")
		})
	}

	t.Run("while the other writer's row is empty", func(t *testing.T) {
		c := begin(t)
		if err := ompsessions.Replace(context.Background(), c.conn, c.sources, int64(len(own)), nil, time.Now()); err != nil {
			t.Fatal(err)
		}
		appendTo(t, c.sources, source)
		appendTo(t, c.transcript, row(2))
		c.save()
		c.wantRow(c.sources, mark, "beside the new row")
		c.wantRow(c.transcript, row(1)+row(2), "beside the marked list")
		var moved *ompsessions.MovedError
		if err := ompsessions.Append(context.Background(), c.conn, c.sources, 0, []byte(own+other), time.Now()); !errors.As(err, &moved) {
			t.Errorf("the other writer saved its whole list again (%v), which lacks the source of a saved row", err)
		}
	})

	t.Run("not where the other writer saves the transcript too", func(t *testing.T) {
		c := begin(t)
		move(c, c.transcript, row(1), row(9))
		appendTo(t, c.transcript, row(2))
		c.save()
		move(c, c.sources, own, other)
		appendTo(t, c.sources, source)
		appendTo(t, c.transcript, row(3))
		c.save()
		c.wantRow(c.sources, own+other, "beside a transcript without a row of this launcher's")
		c.wantRow(c.transcript, row(1)+row(9), "after the transcript was stopped")
	})
}

func TestAClaudeSaveKeepsNoOlderListOfSourcesAsAWholeOne(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	line, row := sourceLine, transcriptRow
	both, three := line(1)+line(2), line(1)+line(2)+line(3)
	change := func(content string) func(*testing.T, string) {
		return func(t *testing.T, path string) { write(t, path, content, time.Now()) }
	}
	remove := func(t *testing.T, path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name              string
		change            func(*testing.T, string)
		want, back, added string
	}{
		{"gone", remove, "", "", ""},
		{"cut to nothing", change(""), "", "", ""},
		{"cut inside a line", change(both[:len(both)-3]), "", "", ""},
		{"cut before its last newline", change(both[:len(both)-1]), "", "", ""},
		{"another one", change(line(1) + line(3)), "", "", ""},
		{"with a zero byte", change(both + "{\"session\":\"\x00\"}\n"), "", "", ""},
		{"with broken UTF-8", change(both + "{\"session\":\"\xff\"}\n"), "", "", ""},
		{"with a line that is no JSON", change(both + "session 3\n"), "", "", ""},
		{"with a line half written, which is finished later", change(three[:len(three)-3]), "", "", three},
		{"with a line that lacks only its newline", change(three[:len(three)-1]), "", "", three},
		{"a fifo for a while", func(t *testing.T, path string) {
			remove(t, path)
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "", both, three},
		{"cut at the end of a line", change(line(1)), both, both, three},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newUnfencedKeeperRig(t, dsnFile)
			write(t, c.sources, both, time.Now())
			write(t, c.transcript, row(1), time.Now())
			c.save()
			c.wantRow(c.sources, both, "after the first save")
			tc.change(t, c.sources)
			appendTo(t, c.transcript, row(2))
			if tc.want == "" {
				c.fault = answerLost
				c.save()
				c.wantRow(c.transcript, row(1), "beside a list whose save nobody confirmed")
			}
			c.save()
			c.wantRow(c.sources, tc.want, "in the save after the change")
			c.wantRow(c.transcript, row(1)+row(2), "in the save after the change")
			write(t, c.sources, both, time.Now())
			c.save()
			c.wantRow(c.sources, tc.back, "once the saved list was back")
			appendTo(t, c.sources, line(3))
			appendTo(t, c.transcript, row(3))
			c.save()
			c.wantRow(c.sources, tc.added, "once the hook added a line")
			c.wantRow(c.transcript, row(1)+row(2)+row(3), "once the hook added a line")
		})
	}

	t.Run("cut at the end of a line, and then continued", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, both, time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.save()
		write(t, c.sources, line(1), time.Now())
		c.save()
		c.wantRow(c.sources, both, "while the disk has only its first line")
		appendTo(t, c.sources, line(3))
		appendTo(t, c.transcript, row(2))
		c.save()
		c.wantRow(c.sources, "", "once the hook added a line to the first")
		c.wantRow(c.transcript, row(1)+row(2), "once the hook added a line to the first")
		c.save()
		c.wantRow(c.sources, "", "in the save after that")
	})

	t.Run("not finished at the first save", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, both[:len(both)-3], time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.save()
		c.wantNoRow(c.sources, "of which the table never got a whole one")
		c.wantRow(c.transcript, row(1), "beside no list")
		write(t, c.sources, both, time.Now())
		c.save()
		c.wantRow(c.sources, both, "once the line was finished")
	})

	t.Run("shorter than the one whose save failed", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, line(1), time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.save()
		appendTo(t, c.sources, line(2))
		c.fault = connectionLost
		c.save()
		write(t, c.sources, line(1), time.Now())
		appendTo(t, c.transcript, row(2))
		c.save()
		c.wantRow(c.sources, both, "with the line that the disk lost before it was saved")
		c.wantRow(c.transcript, row(1)+row(2), "beside that list")
	})

	t.Run("gone after a first save without an answer", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, line(1), time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.fault = answerLost
		c.save()
		c.wantRow(c.sources, line(1), "after the save that committed unanswered")
		remove(t, c.sources)
		c.save()
		c.wantRow(c.sources, "", "once the list was gone")
		c.wantRow(c.transcript, row(1), "beside the emptied list")
	})

	t.Run("readable again after an emptying save without an answer", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, both, time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.save()
		remove(t, c.sources)
		if err := syscall.Mkfifo(c.sources, 0o600); err != nil {
			t.Fatal(err)
		}
		c.fault = answerLost
		c.save()
		c.wantRow(c.sources, "", "after the emptying save that committed unanswered")
		write(t, c.sources, both, time.Now())
		c.save()
		c.wantRow(c.sources, both, "once the same list could be read again")
		appendTo(t, c.sources, line(3))
		c.save()
		c.wantRow(c.sources, three, "once the hook added a line")
	})
}

func TestAClaudeSaveThatWaitsForItsListHoldsNoOtherSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	line, row := sourceLine, transcriptRow
	held, other := newUnfencedKeeperRig(t, dsnFile), newUnfencedKeeperRig(t, dsnFile)
	for _, c := range []*keeperRig{held, other} {
		write(t, c.sources, line(1), time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.save()
		appendTo(t, c.sources, line(2))
		appendTo(t, c.transcript, row(2))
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
	if _, err := tx.Exec(ctx, "SELECT FROM public.omp_session_files WHERE path = $1 FOR UPDATE", held.sources); err != nil {
		t.Fatal(err)
	}
	saved := make(chan struct{})
	go func() {
		defer close(saved)
		held.save()
	}()
	testwait.Eventually(t, "the save of the list to wait on the test's lock", func() bool {
		var waiting bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	other.save()
	other.wantRow(other.sources, line(1)+line(2), "while another session's list waits")
	other.wantRow(other.transcript, row(1)+row(2), "while another session's list waits")
	select {
	case <-saved:
		t.Fatal("the save that waited for its list ended before the other session's")
	default:
	}
	held.wantRow(held.transcript, row(1), "while its list waits")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the save that waited for its list", saved)
	held.wantRow(held.transcript, row(1)+row(2), "once its list was saved")
}

func TestAClaudeResumeRestoresNoListOfSourcesThatIsOlderThanTheTranscript(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_claude_test")
	line, row := sourceLine, transcriptRow
	begin := func(t *testing.T, list string) *keeperRig {
		c := newUnfencedKeeperRig(t, dsnFile)
		c.seed(c.sources, list)
		c.seed(c.transcript, row(1))
		return c
	}

	t.Run("while another pod saves", func(t *testing.T) {
		c := begin(t, line(1))
		k := c.resumed()
		reads := 0
		k.loadRow = func(ctx context.Context, conn *ompsessions.Conn, path string) ([]byte, bool, error) {
			content, ok, err := ompsessions.Read(ctx, conn, path)
			if reads++; reads == 1 {
				for path, added := range map[string]string{c.sources: line(2), c.transcript: row(2)} {
					held, _, err := ompsessions.Read(ctx, c.conn, path)
					if err != nil {
						t.Fatal(err)
					}
					if err := ompsessions.Append(ctx, c.conn, path, int64(len(held)), []byte(added), time.Now()); err != nil {
						t.Fatal(err)
					}
				}
			}
			return content, ok, err
		}
		c.open(k)
		if transcript, list := local(t, c.transcript), local(t, c.sources); transcript != row(1) || list != line(1)+line(2) {
			t.Errorf("the disk got the transcript %q beside the list %q, want the later list beside the earlier transcript", transcript, list)
		}
	})

	gone := func(t *testing.T, c *keeperRig) {
		t.Helper()
		if _, err := os.Lstat(c.sources); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the restore left the list %q (%v), want none", local(t, c.sources), err)
		}
	}

	t.Run("beside another list on a kept volume", func(t *testing.T) {
		c := begin(t, line(1)+line(2))
		c.seed(c.record, `{"count":1}`)
		write(t, c.sources, line(1)+line(3), time.Now())
		write(t, c.record, `{"count":2}`, time.Now())
		c.open(c.resumed())
		gone(t, c)
		if got := local(t, c.transcript); got != row(1) {
			t.Errorf("the restore left the transcript %q, want %q", got, row(1))
		}
		if got := local(t, c.record); got != `{"count":2}` {
			t.Errorf("the restore left the record %q, want the disk's own", got)
		}
		write(t, c.sources, line(1)+line(2), time.Now())
		c.save()
		c.wantRow(c.sources, "", "though the saved list came back")
	})

	both := line(1) + line(2)
	for _, tc := range []struct {
		name, transcript string
		onDisk           bool
		list             string
	}{
		{"gone beside a longer transcript", row(1) + row(2), false, ""},
		{"cut to nothing beside a longer transcript", row(1) + row(2), true, ""},
		{"cut inside a line beside a longer transcript", row(1) + row(2), true, both[:len(both)-3]},
		{"cut at the end of a line beside a longer transcript", row(1) + row(2), true, line(1)},
		{"gone beside another transcript", row(3), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := begin(t, both)
			write(t, c.transcript, tc.transcript, time.Now())
			if tc.onDisk {
				write(t, c.sources, tc.list, time.Now())
			}
			restart := func(when string) {
				t.Helper()
				c.open(c.resumed())
				gone(t, c)
				if got := local(t, c.transcript); got != tc.transcript {
					t.Errorf("%s the restore left the transcript %q, want %q", when, got, tc.transcript)
				}
			}
			restart("at first")
			write(t, c.sources, line(3), time.Now())
			restart("once the hook wrote a list")
			restart("again, before any save,")
			write(t, c.sources, both+line(3), time.Now())
			c.fault = connectionLost
			c.save()
			c.wantRow(c.transcript, row(1), "beside a saved list that the failed save did not empty")
			c.save()
			c.wantRow(c.sources, "", "though the saved list came back")
			c.wantRow(c.transcript, tc.transcript, "beside the emptied list")
			if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
				t.Fatal(err)
			}
			restart("on a new disk")
			write(t, c.sources, both, time.Now())
			c.save()
			c.wantRow(c.sources, "", "in the pod after that")
		})
	}

	for _, tc := range []struct{ name, transcript, list, want string }{
		{"whole beside a longer transcript", row(1) + row(2), both, both},
		{"longer beside a longer transcript", row(1) + row(2), both + line(3), both + line(3)},
		{"cut at the end of a line beside the saved transcript", row(1), line(1), both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := begin(t, both)
			write(t, c.transcript, tc.transcript, time.Now())
			write(t, c.sources, tc.list, time.Now())
			c.open(c.resumed())
			if got := local(t, c.sources); got != tc.want {
				t.Errorf("the restore left the list %q, want %q", got, tc.want)
			}
			c.save()
			c.wantRow(c.sources, tc.want, "in the save after the restore")
			c.wantRow(c.transcript, tc.transcript, "in the save after the restore")
		})
	}

	t.Run("beside an emptied one", func(t *testing.T) {
		c := begin(t, "")
		write(t, c.sources, line(1), time.Now())
		c.open(c.resumed())
		gone(t, c)
		write(t, c.sources, line(1), time.Now())
		appendTo(t, c.transcript, row(2))
		c.save()
		c.wantRow(c.sources, "", "though the hook wrote a list")
		c.wantRow(c.transcript, row(1)+row(2), "beside the emptied list")
	})

	t.Run("beside an emptied one, on a new disk", func(t *testing.T) {
		c := begin(t, "")
		c.open(c.resumed())
		write(t, c.sources, line(1), time.Now())
		c.save()
		c.wantRow(c.sources, "", "though the hook wrote a list")
	})

	t.Run("without a saved one, on a kept volume", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		c.seed(c.transcript, row(1)+row(2))
		write(t, c.sources, line(1), time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.open(c.resumed())
		gone(t, c)
		if got := local(t, c.transcript); got != row(1)+row(2) {
			t.Errorf("the restore left the transcript %q, want the table's %q", got, row(1)+row(2))
		}
		write(t, c.sources, line(1), time.Now())
		appendTo(t, c.transcript, row(3))
		c.save()
		c.wantNoRow(c.sources, "though the leftover list came back")
		c.wantRow(c.transcript, row(1)+row(2)+row(3), "beside no list")
	})

	t.Run("of a session that never had one", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		c.seed(c.transcript, row(1))
		c.open(c.resumed())
		appendTo(t, c.transcript, row(2))
		c.save()
		c.wantNoRow(c.sources, "of a session without a list")
		c.wantRow(c.transcript, row(1)+row(2), "beside no list")
		write(t, c.sources, line(1), time.Now())
		c.save()
		c.wantRow(c.sources, line(1), "once the hook wrote the first list")
	})

	t.Run("of a session of which nothing was saved", func(t *testing.T) {
		c := newUnfencedKeeperRig(t, dsnFile)
		write(t, c.sources, line(1), time.Now())
		write(t, c.transcript, row(1), time.Now())
		c.open(c.resumed())
		c.save()
		c.wantRow(c.sources, line(1), "beside the disk's own transcript")
		c.wantRow(c.transcript, row(1), "beside the disk's own list")
	})

	t.Run("longer than a window", func(t *testing.T) {
		long := ""
		for n := 0; len(long) <= tailWindow; n++ {
			long += line(n)
		}
		c := begin(t, long)
		c.open(c.resumed())
		appendTo(t, c.sources, line(-1))
		c.fault = answerLost
		c.save()
		appendTo(t, c.sources, line(-2))
		c.save()
		c.wantRow(c.sources, long+line(-1)+line(-2), "after two saves of a longer list")
	})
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
	c.seed(c.transcript, "{\"n\":1}\n", time.Now())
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

func newUnfencedKeeperRig(t *testing.T, dsnFile string) *keeperRig {
	t.Helper()
	c := keeperRigWithOwnership(t, dsnFile, false)
	c.k.loadRow = ompsessions.Read
	return c
}

func keeperRigWithOwnership(t *testing.T, dsnFile string, owned bool) *keeperRig {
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
	k.loadRow = ompsessions.Read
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
		loadRow: ompsessions.Read, appendRow: ompsessions.Append, replaceRow: ompsessions.Replace}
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
		refusesFifo(t, f.path, "the save", func() error { return k.saveChanges(ctx, f, wholeFile) })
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

func semanticTranscript(body string) string {
	return strings.Join(strings.FieldsFunc(body, func(r rune) bool { return r == '\n' }), "\n")
}
