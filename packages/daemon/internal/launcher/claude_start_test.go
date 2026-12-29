package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func (c *keeperRig) next(t *testing.T, dsnFile string, generation uint64) *keeperRig {
	t.Helper()
	return &keeperRig{t: t, k: keeperOnDisk(t, c, dsnFile, generation), conn: c.conn, log: c.log, transcript: c.transcript, sources: c.sources, record: c.record}
}

func (c *keeperRig) confirmOverSocketAndDie(t *testing.T, line string) {
	t.Helper()
	socket := filepath.Join(shortTempDir(t), claudeSaveSocketName)
	if err := c.k.startSocket(socket); err != nil {
		t.Fatal(err)
	}
	go c.k.run()
	start := int64(strings.Index(local(t, c.transcript), line))
	reply := askKeeper(t, socket, c.rowRequest(t, start, start+int64(len(line))))
	close(c.k.quit)
	<-c.k.done
	c.k.close()
	if reply.Kind != keeperCommitted {
		t.Fatalf("the save of %q = %+v, want it answered as saved", line, reply)
	}
}

func (c *keeperRig) wantBoth(t *testing.T, when string, want ...string) {
	t.Helper()
	c.wantConversation(when, want...)
	if got := semanticTranscript(local(t, c.transcript)); got != strings.Join(want, "\n") {
		t.Errorf("%s the local file holds %q, want the lines %q", when, got, want)
	}
}

func TestClaudeKeeperStartKeepsEveryLineThatWasAnsweredAsSaved(t *testing.T) {
	t.Parallel()
	const a, b, saved, next = "{\"n\":1}\n", "{\"n\":2}\n", "{\"n\":3}\n", "{\"n\":4}\n"
	ways := []struct {
		name string
		make func(t *testing.T, c *keeperRig, dsnFile string) *keeperRig
	}{
		{"no empty line in the row", func(t *testing.T, c *keeperRig, dsnFile string) *keeperRig {
			write(t, c.transcript, a+b, time.Now())
			c.save()
			return c
		}},
		{"an empty line of a start that found an unsaved line", func(t *testing.T, c *keeperRig, dsnFile string) *keeperRig {
			write(t, c.transcript, a, time.Now())
			c.save()
			appendTo(t, c.transcript, b)
			c.k.close()
			return c.next(t, dsnFile, 2)
		}},
		{"an empty line of a save after a shorter rewrite", func(t *testing.T, c *keeperRig, dsnFile string) *keeperRig {
			write(t, c.transcript, "{\"long\":\"a line that is longer than the two behind it\"}\n", time.Now())
			c.save()
			write(t, c.transcript, a+b, time.Now())
			c.save()
			return c
		}},
	}
	for _, way := range ways {
		for _, disk := range []struct{ name, file string }{
			{"an earlier length", a + b},
			{"the middle of the saved line", a + b + saved[:4]},
			{"its first line", a},
			{"no byte", ""},
		} {
			t.Run(way.name+", and the disk comes back with "+disk.name, func(t *testing.T) {
				t.Parallel()
				_, dsnFile := testdb.DSNFile(t, "legion_keeper_start")
				c := way.make(t, newKeeperRig(t, dsnFile), dsnFile)
				appendTo(t, c.transcript, saved)
				c.confirmOverSocketAndDie(t, saved)

				write(t, c.transcript, disk.file, time.Now())
				c = c.next(t, dsnFile, 3)
				c.wantBoth(t, "after the start", `{"n":1}`, `{"n":2}`, `{"n":3}`)
				appendTo(t, c.transcript, next)
				c.save()
				c.wantBoth(t, "after the next save", `{"n":1}`, `{"n":2}`, `{"n":3}`, `{"n":4}`)
			})
		}
	}
}

func TestClaudeKeeperStartSavesTheWholeLinesThatTheRowLacks(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_start_unsaved")
	savedAt := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	writtenAt := savedAt.Add(time.Hour)
	for _, tc := range []struct{ name, unsaved, saved, kept string }{
		{name: "a whole line", unsaved: "{\"n\":2}\n", saved: "{\"n\":2}\n"},
		{name: "a line without its end", unsaved: "{\"n\":2}", kept: "{\"n\":2}"},
		{name: "a whole line and half of one", unsaved: "{\"n\":2}\n{\"n\"", saved: "{\"n\":2}\n", kept: "{\"n\""},
		{name: "a line that no text column takes", unsaved: "{\"n\":\"\x00\"}\n", kept: "{\"n\":\"\x00\"}\n"},
		{name: "a line that is not UTF-8", unsaved: "{\"n\":\"\xff\"}\n", kept: "{\"n\":\"\xff\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.transcript, "{\"n\":1}\n", savedAt)
			c.save()
			before := c.k.transcript.saved
			appendTo(t, c.transcript, tc.unsaved)
			if err := os.Chtimes(c.transcript, writtenAt, writtenAt); err != nil {
				t.Fatal(err)
			}
			c.k.close()

			c = c.next(t, dsnFile, 2)
			row, _, err := ompsessions.Read(context.Background(), c.conn, c.transcript)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := semanticTranscript(string(row)), semanticTranscript("{\"n\":1}\n"+tc.saved); got != want {
				t.Errorf("the start left the row %q, want the lines %q", row, want)
			}
			if got, want := local(t, c.transcript), string(row)+tc.kept; got != want {
				t.Errorf("the start left the file %q, want the row and then the rest, %q", got, want)
			}
			if at, _, err := ompsessions.Written(context.Background(), c.conn, c.transcript); err != nil || !at.Equal(writtenAt) {
				t.Errorf("the start left the row's time at %v (%v), want %v, when the file that it took the place of was written", at, err, writtenAt)
			}
			if int64(len(row)) <= before {
				t.Errorf("the start left the row at %d bytes, want more than the %d that an older launcher saved last", len(row), before)
			}
		})
	}
}

func TestClaudeKeeperTakeoverSavesSourcesBeforeUnsavedTranscriptLines(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_start_sources")
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	for _, tc := range []struct {
		name, local string
		complete    bool
	}{
		{"an extended list", first + second, true},
		{"a list shortened beside unsaved bytes", first[:len(first)-1], false},
		{"a missing list beside unsaved bytes", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.transcript, "{\"n\":2}\n")
			if tc.local == "" {
				if err := os.Remove(c.sources); err != nil {
					t.Fatal(err)
				}
			} else {
				write(t, c.sources, tc.local, time.Now())
			}
			old := c.k
			c = c.next(t, dsnFile, 2)
			c.wantConversation("immediately after acquisition, before a periodic save", `{"n":1}`, `{"n":2}`)
			list, ok, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || !ok {
				t.Fatalf("read the acquired source list: %t, %v", ok, err)
			}
			if tc.complete {
				if semanticTranscript(string(list)) != semanticTranscript(first+second) {
					t.Fatalf("the acquired transcript lacks its source evidence: %q", list)
				}
			} else if !strings.Contains(string(list), `"complete":false`) {
				t.Fatalf("the acquired transcript has a list that still claims completeness: %q", list)
			}
			old.save(context.Background())
			if reply := old.answer(context.Background(), keeperRequest{RequestID: "old", SessionID: old.session, Operation: keeperCapability}); reply.Kind != keeperStaleOwner {
				t.Fatalf("the displaced keeper can still confirm its ownership: %+v", reply)
			}
			if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
				t.Fatal(err)
			}
			c = c.next(t, dsnFile, 3)
			c.wantBoth(t, "on a new disk after the next takeover", `{"n":1}`, `{"n":2}`)
			if !tc.complete && !strings.Contains(local(t, c.sources), `"complete":false`) {
				t.Fatalf("the incomplete witness did not survive a second takeover: %q", local(t, c.sources))
			}
		})
	}
}

func TestClaudeKeeperOwnedSourceListSurvivesTwoTakeovers(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_source_takeovers")
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("named source %t", named), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			first := "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			if named {
				first = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"source\"]}\n"
			}
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			for generation := uint64(2); generation <= 3; generation++ {
				if err := os.RemoveAll(filepath.Dir(c.transcript)); err != nil {
					t.Fatal(err)
				}
				c = c.next(t, dsnFile, generation)
				next := fmt.Sprintf("{\"session\":\"resume-%d\",\"complete\":true,\"sources\":[]}\n", generation)
				appendTo(t, c.sources, next)
				first += next
				c.save()
				saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
				if err != nil || semanticTranscript(string(saved)) != semanticTranscript(first) {
					t.Fatalf("generation %d changed the list through fencing and append: %q, %v; want %q", generation, saved, err, first)
				}
			}
		})
	}
}

func TestClaudeKeeperOwnedSaveWaitsForSourceEvidence(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_sources_before_rows")
	for _, fault := range []rowFault{connectionLost, answerLost} {
		t.Run(fmt.Sprint(fault), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.sources, second)
			appendTo(t, c.transcript, "{\"n\":2}\n")
			c.fault = fault
			c.save()
			c.wantConversation("while the source save has no confirmed answer", `{"n":1}`)
			if reply := c.k.answer(context.Background(), c.rowRequest(t, 8, 16)); reply.Kind != keeperUnavailable {
				t.Fatalf("the unsaved transcript suffix got a receipt: %+v", reply)
			}
			c.save()
			c.wantConversation("after the source save is confirmed", `{"n":1}`, `{"n":2}`)
			saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || semanticTranscript(string(saved)) != semanticTranscript(first+second) {
				t.Fatalf("the saved transcript suffix lacks its sources: %q, %v", saved, err)
			}
		})
	}
}

func TestClaudeKeeperOwnedSaveMarksLostSourcesBeforeAdvancing(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_owned_source_loss")
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	for _, bad := range []struct{ name, list string }{
		{"empty", ""},
		{"shortened and continued on another line", first + "{\"session\":\"other\",\"complete\":true,\"sources\":[]}\n"},
		{"cut inside a line", first + second[:len(second)-2]},
		{"a different list", second},
		{"a malformed entry", first + second + "bad\n"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.sources, first+second, time.Now())
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			write(t, c.sources, bad.list, time.Now())
			appendTo(t, c.transcript, "{\"n\":2}\n")
			c.fault = answerLost
			c.save()
			c.wantConversation("before an incomplete witness is confirmed", `{"n":1}`)
			c.save()
			c.wantConversation("after the incomplete witness is confirmed", `{"n":1}`, `{"n":2}`)
			saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
			if err != nil || !strings.Contains(string(saved), `"complete":false`) {
				t.Fatalf("the advanced transcript has no durable incomplete witness: %q, %v", saved, err)
			}
			write(t, c.sources, first+second, time.Now())
			c.save()
			c = c.next(t, dsnFile, 2)
			if !strings.Contains(local(t, c.sources), `"complete":false`) {
				t.Fatalf("a complete local list erased the loss through takeover: %q", local(t, c.sources))
			}
		})
	}
}

func TestClaudeKeeperOwnedSaveKeepsAWholeLinePrefixUntilItDiverges(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_owned_source_prefix")
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, first+second, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	write(t, c.sources, first, time.Now())
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.save()
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || semanticTranscript(string(saved)) != semanticTranscript(first+second) {
		t.Fatalf("a whole-line prefix discarded known source evidence: %q, %v", saved, err)
	}
	appendTo(t, c.sources, "{\"session\":\"other\",\"complete\":true,\"sources\":[]}\n")
	c.save()
	saved, _, err = ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !strings.Contains(string(saved), `"complete":false`) {
		t.Fatalf("continuing the shortened list erased a known source without marking loss: %q, %v", saved, err)
	}
}

func TestClaudeKeeperAcquisitionWaitsForSourcesWithoutSavingTranscriptBytes(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_acquire_source_order")
	ctx := context.Background()
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	appendTo(t, c.sources, second)
	appendTo(t, c.transcript, "{\"n\":2}\n")
	locker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(ctx) })
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT FROM public.omp_session_files WHERE path = $1 FOR UPDATE", c.sources); err != nil {
		t.Fatal(err)
	}
	k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
	if err != nil {
		t.Fatal(err)
	}
	k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
	t.Cleanup(k.close)
	starting, cancel := context.WithCancel(ctx)
	defer cancel()
	opened := make(chan error, 1)
	go func() { opened <- k.open(starting, nil) }()
	testwait.Eventually(t, "the acquisition to wait for its source row", func() bool {
		var waiting bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_locks WHERE NOT granted AND "+
			"pg_catalog.pg_backend_pid() = ANY (pg_catalog.pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	c.wantConversation("while the acquisition cannot save its source evidence", `{"n":1}`)
	cancel()
	if err := testwait.Receive(t, "the cancelled acquisition", opened); err == nil {
		t.Fatal("the acquisition succeeded without saving its source evidence")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	c.wantConversation("after the acquisition was cancelled", `{"n":1}`)
	c = c.next(t, dsnFile, 2)
	c.wantConversation("after the acquisition can save both files", `{"n":1}`, `{"n":2}`)
}

func TestClaudeKeeperStartTakesTheNewerOfAFileAndARowThatDiffer(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_start_differs")
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const saved, other = "{\"n\":1}\n{\"n\":2}\n", "{\"n\":1}\n{\"n\":\"other\"}\n"
	for _, tc := range []struct {
		name    string
		written time.Time
		untimed bool
		want    string
	}{
		{name: "the file is newer", written: at.Add(time.Millisecond), want: other},
		{name: "the file is older", written: at.Add(-time.Millisecond), want: saved},
		{name: "both have the same time", written: at, want: other},
		{name: "the row has no time", written: at.Add(-time.Hour), untimed: true, want: other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.transcript, saved, at)
			c.save()
			c.k.close()
			if tc.untimed {
				if _, err := admin.Exec(ctx, "UPDATE public.omp_session_files SET mtime_ms = 0 WHERE path = $1", c.transcript); err != nil {
					t.Fatal(err)
				}
			}
			write(t, c.transcript, other, tc.written)

			c = c.next(t, dsnFile, 2)
			if got := local(t, c.transcript); semanticTranscript(got) != semanticTranscript(tc.want) {
				t.Errorf("the start left the file %q, want the lines of %q", got, tc.want)
			}
			row, taken := "2026-12-28T12:00:00.000Z", map[bool]string{true: "saved row", false: "local file"}[tc.want == saved]
			if tc.untimed {
				row = "1970-01-01T00:00:00.000Z"
			}
			for _, words := range []string{strconv.Itoa(len(other)) + " bytes, written " + tc.written.Format("2006-01-02T15:04:05.000Z"),
				strconv.Itoa(len(saved)+1) + " bytes, written " + row, "the " + taken + " is taken"} {
				if !strings.Contains(c.log.String(), words) {
					t.Errorf("the keeper logged %q, want it to say %q", c.log.String(), words)
				}
			}
			c.k.close()
			c = c.next(t, dsnFile, 3)
			if got := local(t, c.transcript); semanticTranscript(got) != semanticTranscript(tc.want) {
				t.Errorf("a second start before any save left the file %q, want the lines of %q again", got, tc.want)
			}
			c.save()
			c.wantBoth(t, "after the first save", strings.Split(strings.TrimSpace(tc.want), "\n")...)
		})
	}
}

func TestClaudeKeeperStartMakesNoPhaseFileForASessionWithoutOne(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_start_phase")
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	for generation := uint64(2); generation < 4; generation++ {
		if _, err := os.Stat(c.record); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("before generation %d the phase file is there (%v), and no plugin has written one", generation, err)
		}
		c = c.next(t, dsnFile, generation)
	}
	write(t, c.record, `{"count":1}`, time.Now())
	c.save()
	if err := os.Remove(c.record); err != nil {
		t.Fatal(err)
	}
	c = c.next(t, dsnFile, 4)
	if got := strings.TrimSpace(local(t, c.record)); got != `{"count":1}` {
		t.Errorf("the start left the phase file %q, want the saved one", got)
	}
}

func TestClaudeKeeperStartReadsTheLocalFileBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_start_reads")
	ctx := context.Background()
	c := newKeeperRig(t, dsnFile)
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.k.close()
	locker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(ctx) })
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SELECT FROM public.omp_session_files WHERE path LIKE $1 FOR UPDATE", ompsessions.KeeperMetadataPrefix+"%"); err != nil {
		t.Fatal(err)
	}
	k, err := newClaudeKeeper([]string{"CLAUDE_CONFIG_DIR=" + c.k.configDir, claudelaunch.SessionVariable + "=" + c.k.session,
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}, c.transcript, "", c.log)
	if err != nil {
		t.Fatal(err)
	}
	k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
	t.Cleanup(k.close)
	opened := make(chan error, 1)
	go func() { opened <- k.open(ctx, nil) }()
	testwait.Eventually(t, "the start to wait on the test's lock", func() bool {
		var waiting bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_locks WHERE NOT granted AND "+
			"pg_catalog.pg_backend_pid() = ANY (pg_catalog.pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := os.Remove(c.transcript); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the start", opened); err != nil {
		t.Fatal(err)
	}
	c.wantBoth(t, "after a start whose file went away while its transaction waited", `{"n":1}`, `{"n":2}`)
}

func TestClaudeKeeperStartTakesARowWhoseStoredLengthIsWrong(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_start_length")
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	for _, length := range []int64{1 << 62, 3} {
		t.Run(strconv.FormatInt(length, 10), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			if _, err := admin.Exec(ctx, "UPDATE public.omp_session_files SET byte_len = $2 WHERE path = $1", c.transcript, length); err != nil {
				t.Fatal(err)
			}
			if _, _, err := ompsessions.ReadKeeper(ctx, c.conn, *c.k.fence, c.transcript); length > 8 && err == nil {
				t.Error("a read of more bytes than the parts hold found no fault")
			}
			c.k.close()

			c = c.next(t, dsnFile, 2)
			appendTo(t, c.transcript, "{\"n\":2}\n")
			start := int64(strings.Index(local(t, c.transcript), `{"n":2}`))
			c.k.saveRequested(ctx)
			if reply := c.k.answer(ctx, c.rowRequest(t, start, start+8)); reply.Kind != keeperCommitted {
				t.Errorf("the save after the start = %+v; the keeper logged %q", reply, c.log.String())
			}
			c.wantBoth(t, "after the save", `{"n":1}`, `{"n":2}`)
		})
	}
}

func TestAClaudeResumeWhoseRowIsEmptyGoesOnFromTheLocalFile(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	const conversation = "{\"n\":1}\n{\"n\":2}\n"
	write(t, c.transcript, conversation, time.Now())
	told := filepath.Join(t.TempDir(), "seen")
	c.launch(1, seeing(c.transcript, told), true)
	if got := seen(t, told); semanticTranscript(got) != semanticTranscript(conversation) {
		t.Errorf("the child found the transcript %q at its start, want %q", got, conversation)
	}
	if got, _ := c.row(c.transcript); semanticTranscript(got) != semanticTranscript(conversation) {
		t.Errorf("the start left the row %q, want the lines of %q", got, conversation)
	}
	c.stopSaving(1)
}

func TestClaudeKeeperStartNeverMakesARowLookOlder(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_start_time")
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const between = "{\"n\":\"between\"}\n"
	for _, tc := range []struct {
		name, saved, first string
		savedAt, firstAt   time.Duration
		want               []string
	}{
		{name: "the first file is a later one, cut inside its only line", saved: "{\"n\":1}\n", first: "{\"n\"", firstAt: 2 * time.Second, want: []string{"{\"n\":1}"}},
		{name: "the first file is an earlier one with a line more", saved: "{\"n\":1}\n", first: "{\"n\":1}\n{\"n\":2}\n{\"n\"", savedAt: 2 * time.Second, want: []string{"{\"n\":1}", "{\"n\":2}"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.transcript, tc.saved, at.Add(tc.savedAt))
			c.save()
			c.k.close()
			write(t, c.transcript, tc.first, at.Add(tc.firstAt))
			c = c.next(t, dsnFile, 2)
			c.wantConversation("after the first start", tc.want...)
			c.k.close()
			write(t, c.transcript, between, at.Add(time.Second))
			c = c.next(t, dsnFile, 3)
			c.wantBoth(t, "with no save between the two starts, after the second one on a file from between the two times", tc.want...)
		})
	}
}

func TestAClaudeResumeIsToldOfANewWorkspaceUntilTheConversationIsWrittenAgain(t *testing.T) {
	t.Parallel()
	c := newClaudeRig(t, Config{})
	saved := time.Now().Add(-2 * time.Hour)
	c.seed(c.transcript, "{\"n\":1}\n", saved)
	dir := newWorkspace(t)
	if err := workspace.RecordCreated(dir, saved.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	env := "LEGION_WORKSPACE=" + dir
	for generation := range uint64(2) {
		command := c.command(generation+1, "", true, env)
		command.Argv = []string{filepath.Join(t.TempDir(), "missing")}
		if got := c.start(command); got.OK {
			t.Fatalf("start of generation %d = %#v, want it to fail at its missing program", generation+1, got)
		}
		if got := semanticTranscript(local(t, c.transcript)); got != "{\"n\":1}" {
			t.Fatalf("the start of generation %d failed with the file %q, want it to have put the conversation back first", generation+1, got)
		}
	}
	told := func(generation uint64) string {
		file := filepath.Join(t.TempDir(), "told")
		c.launch(generation, fmt.Sprintf(`printf '%%s' "$%s" > %q.tmp && mv %q.tmp %q; exec sleep 600`, WorkspaceRecreatedVariable, file, file, file), true, env)
		return seen(t, file)
	}
	if got := told(3); got != "true" {
		t.Errorf("after two starts that failed the agent was told %q, want true", got)
	}
	renewed := time.Now()
	if err := os.Chtimes(c.transcript, renewed, renewed); err != nil {
		t.Fatal(err)
	}
	c.stopSaving(3)
	if got := told(4); got != "true" {
		t.Errorf("after a generation that renewed the file's time and wrote no line the agent was told %q, want true", got)
	}
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.stopSaving(4)
	if got := told(5); got != "false" {
		t.Errorf("after a line that was written in the new workspace the agent was told %q, want false", got)
	}
	c.stopSaving(5)
}

func TestClaudeKeeperStartSavesTheLinesBeforeOneThatTheTableCannotTake(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_start_bad_line")
	for _, tc := range []struct{ name, bad string }{
		{name: "not valid UTF-8", bad: "{\"n\":\"\xff\"}\n"},
		{name: "a zero byte", bad: "{\"n\":\"\x00\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			write(t, c.transcript, "{\"n\":1}\n", time.Now())
			c.save()
			appendTo(t, c.transcript, "{\"n\":2}\n"+tc.bad+"{\"n\":4}\n")
			c.k.close()

			c = c.next(t, dsnFile, 2)
			c.wantConversation("after the start", "{\"n\":1}", "{\"n\":2}")
			if got, want := local(t, c.transcript), tc.bad+"{\"n\":4}\n"; !strings.HasSuffix(got, "{\"n\":2}\n"+want) {
				t.Errorf("the start left the file %q, want the bad line and the one behind it still in it", got)
			}
			appendTo(t, c.transcript, "{\"n\":5}\n")
			c.save()
			c.wantConversation("after a save behind the bad line", "{\"n\":1}", "{\"n\":2}")
			if !strings.Contains(c.log.String(), "could not save "+c.transcript) {
				t.Errorf("the keeper logged %q, want it to say that the save was refused", c.log.String())
			}
		})
	}
}

func TestClaudeKeeperPendingSourcesAcceptTheFirstWholeList(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_pending_sources")
	c := newKeeperRig(t, dsnFile)
	const list = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	write(t, c.sources, list[:len(list)-2], time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !blank(saved) {
		t.Fatalf("the pending list became evidence before its first whole line: %q, %v", saved, err)
	}
	write(t, c.sources, list, time.Now())
	c.save()
	saved, _, err = ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || semanticTranscript(string(saved)) != semanticTranscript(list) {
		t.Fatalf("the completed first list did not replace its reservation: %q, %v", saved, err)
	}
}
