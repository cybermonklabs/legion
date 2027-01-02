package ompsessions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const keeperRecords = "/claude/envoy-host-records-session.ndjson"

var keeperFiles = KeeperFiles{Transcript: claudeTranscript, Phase: claudeRecord, Records: keeperRecords}

func anyFiles(KeeperFiles) error { return nil }

func opening(generation uint64, owner string) KeeperFence {
	return KeeperFence{Claim: "claim", Session: "session", Generation: generation, Owner: owner}
}

func acquire(t *testing.T, conn *Conn, fence KeeperFence, files KeeperFiles) KeeperState {
	t.Helper()
	opening, err := AcquireKeeper(context.Background(), conn, fence, files, nil, nil, anyFiles)
	if err != nil {
		t.Fatalf("acquire generation %d: %v", fence.Generation, err)
	}
	return opening.KeeperState
}

func wantMoved(t *testing.T, what string, err error) {
	t.Helper()
	var moved *MovedError
	if !errors.As(err, &moved) {
		t.Errorf("%s = %v, want it refused because the row moved", what, err)
	}
}

func TestKeeperAcquisitionFencesEveryOldWritableRowBeforeRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	first := "{\"n\":1}\n"
	if err := Replace(ctx, conn, claudeTranscript, Absent, []byte(first), time.Now()); err != nil {
		t.Fatal(err)
	}
	owner := opening(2, "opening-a")
	if state := acquire(t, conn, owner, keeperFiles); state.TranscriptBytes != 9 || state.Unfenced != nil {
		t.Fatalf("the first acquisition of an unfenced session = %+v, want 9 transcript bytes and no unfenced write", state)
	}
	wantMoved(t, "an old binary's append at the length it last saved", Append(ctx, conn, claudeTranscript, 8, []byte("{\"old\":2}\n"), time.Now()))
	for _, path := range []string{claudeRecord, keeperRecords} {
		wantMoved(t, "an old binary's first write of "+path, Replace(ctx, conn, path, Absent, []byte(`{"count":2}`), time.Now()))
	}
	for _, other := range []KeeperFence{opening(1, "lower"), opening(2, "another opener")} {
		if _, err := AcquireKeeper(ctx, conn, other, keeperFiles, nil, nil, anyFiles); !errors.Is(err, ErrStaleKeeper) {
			t.Errorf("acquire by generation %d of %s = %v, want ErrStaleKeeper", other.Generation, other.Owner, err)
		}
	}
	acquire(t, conn, owner, keeperFiles)
	if body, _, err := ReadKeeper(ctx, conn, owner, claudeTranscript); err != nil || string(body) != first+"\n" {
		t.Fatalf("the transcript after the same opening acquired twice = %q, %v; want one line of padding", body, err)
	}

	acquire(t, conn, opening(3, "opening-b"), keeperFiles)
	if _, _, err := ReadKeeper(ctx, conn, owner, claudeTranscript); !errors.Is(err, ErrStaleKeeper) {
		t.Errorf("the old keeper's read = %v, want ErrStaleKeeper", err)
	}
	if _, err := WriteKeeper(ctx, conn, owner, claudeTranscript, 9, Absent, []byte(first), time.Now(), false); !errors.Is(err, ErrStaleKeeper) {
		t.Errorf("the old keeper's write = %v, want ErrStaleKeeper", err)
	}
	moved := keeperFiles
	moved.Transcript = "/elsewhere/projects/p/session.jsonl"
	if _, err := AcquireKeeper(ctx, conn, opening(4, "opening-c"), moved, nil, nil, anyFiles); !errors.Is(err, ErrKeeperFiles) {
		t.Errorf("acquire naming another transcript = %v, want ErrKeeperFiles", err)
	}
}

func TestKeeperOwnsSourcesAndKeepsItsIncompleteWitness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	files := keeperFiles
	files.Sources = "/claude/projects/p/session.envoy-sources.ndjson"
	const source = "{\"session\":\"source\",\"complete\":true,\"sources\":[]}\n"
	if err := Replace(ctx, conn, files.Sources, Absent, []byte(source), time.Now()); err != nil {
		t.Fatal(err)
	}
	old := opening(1, "first")
	acquire(t, conn, old, files)
	row, _, err := ReadKeeper(ctx, conn, old, files.Sources)
	if err != nil || strings.Trim(string(row), "\n") != strings.TrimSuffix(source, "\n") {
		t.Fatalf("the owned source list = %q, %v; want its original JSON entry", row, err)
	}
	before := int64(len(row))
	wantMoved(t, "an unfenced source append", Append(ctx, conn, files.Sources, int64(len(source)), []byte(source), time.Now()))
	mark := "{\"session\":\"session\",\"complete\":false,\"sources\":[]}\n"
	saved, err := WriteKeeper(ctx, conn, old, files.Sources, before, Absent, []byte(mark), time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteKeeper(ctx, conn, old, files.Sources, saved, Absent, []byte(source), time.Now(), false); err == nil {
		t.Fatal("a complete source rewrite erased the durable incomplete witness")
	}
	acquire(t, conn, opening(2, "second"), files)
	if _, err := WriteKeeper(ctx, conn, old, files.Sources, saved, Absent, []byte(source), time.Now(), true); !errors.Is(err, ErrStaleKeeper) {
		t.Fatalf("the displaced source writer = %v, want ErrStaleKeeper", err)
	}
	row, _, err = Read(ctx, conn, files.Sources)
	if err != nil || !bytes.Contains(row, []byte(mark)) {
		t.Fatalf("the incomplete witness after takeover = %q, %v", row, err)
	}
}

func TestKeeperSourcesUpgradeAndRollbackNeverRestoreCompleteness(t *testing.T) {
	t.Parallel()
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback %t", rollback), func(t *testing.T) {
			ctx := context.Background()
			conn, _ := connectWithTables(t)
			files := keeperFiles
			files.Sources = "/claude/projects/p/session.envoy-sources.ndjson"
			const source = "{\"session\":\"source\",\"complete\":true,\"sources\":[]}\n"
			if err := Replace(ctx, conn, files.Sources, Absent, []byte(source), time.Now()); err != nil {
				t.Fatal(err)
			}
			initial := keeperFiles
			if rollback {
				initial = files
			}
			first := opening(1, "first")
			saved := acquire(t, conn, first, initial).TranscriptBytes
			sources := int64(Absent)
			if initial.Sources != "" {
				row, _, err := ReadKeeper(ctx, conn, first, files.Sources)
				if err != nil {
					t.Fatal(err)
				}
				sources = int64(len(row))
			}
			saved, err := WriteKeeper(ctx, conn, first, files.Transcript, saved, sources, []byte("{\"n\":1}\n"), time.Now(), false)
			if err != nil {
				t.Fatal(err)
			}
			if rollback {
				if err := Append(ctx, conn, files.Transcript, saved, []byte("{\"old\":2}\n"), time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			for generation := uint64(2); generation <= 3; generation++ {
				acquire(t, conn, opening(generation, fmt.Sprint(generation)), files)
				row, _, err := Read(ctx, conn, files.Sources)
				if err != nil || !bytes.Contains(row, []byte(`"complete":false`)) {
					t.Fatalf("generation %d forgot that the stored list did not cover the transcript: %q, %v", generation, row, err)
				}
			}
		})
	}
}

func TestKeeperBindsSourcesBeforeTheTranscriptInOneTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	files := keeperFiles
	files.Transcript = ""
	fence := opening(1, "first")
	acquire(t, conn, fence, files)
	source := KeeperSourcesPath(claudeTranscript)
	if err := BindKeeperTranscript(ctx, conn, fence, claudeTranscript); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{source, claudeTranscript} {
		row, ok, err := ReadKeeper(ctx, conn, fence, path)
		if err != nil || !ok || string(row) != "\n" {
			t.Fatalf("bound file %s = %q, %t, %v; want its reserved row", path, row, ok, err)
		}
		wantMoved(t, "an unfenced first write of "+path, Replace(ctx, conn, path, Absent, []byte("{}\n"), time.Now()))
	}
}

func TestKeeperOwnsTheWritersFileAlsoAfterTheClaimOfAnOlderLauncher(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	files := keeperFiles
	files.Writers = "/claude/legion-writers-session.ndjson"
	const line = "{\"delivery\":\"m-1\",\"actor\":\"user:ana\"}\n"
	acquire(t, conn, opening(1, "older launcher"), keeperFiles)
	second := opening(2, "second")
	if state := acquire(t, conn, second, files); state.Files.Writers != files.Writers {
		t.Fatalf("the opening after the claim of an older launcher keeps the files %+v, want the writers' file %s", state.Files, files.Writers)
	}
	row, ok, err := ReadKeeper(ctx, conn, second, files.Writers)
	if err != nil || !ok || string(row) != "\n" {
		t.Fatalf("the writers' file after its first claim = %q, %t, %v; want its reserved row", row, ok, err)
	}
	if _, err := WriteKeeper(ctx, conn, second, files.Writers, 1, Absent, []byte(line), time.Now(), true); err != nil {
		t.Fatalf("the save of the writers' file = %v", err)
	}
	wantMoved(t, "an unfenced write of the writers' file", Replace(ctx, conn, files.Writers, Absent, []byte(line), time.Now()))
	if state := acquire(t, conn, opening(3, "third"), keeperFiles); state.Files.Writers != files.Writers {
		t.Errorf("an opening that names no writers' file keeps the files %+v, want the held %s", state.Files, files.Writers)
	}
	other := files
	other.Writers = "/claude/legion-writers-other.ndjson"
	if _, err := AcquireKeeper(ctx, conn, opening(4, "fourth"), other, nil, nil, anyFiles); !errors.Is(err, ErrKeeperFiles) {
		t.Errorf("an opening with another writers' file = %v, want ErrKeeperFiles", err)
	}
	if row, _, err := Read(ctx, conn, files.Writers); err != nil || !bytes.Contains(row, []byte(line)) {
		t.Errorf("the writers' file after two more openings = %q, %v; want the saved line %q", row, err, line)
	}
}

func TestKeeperTakeoverKeepsKnownSourcesBeforeACutOrInvalidEntry(t *testing.T) {
	t.Parallel()
	const known = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"known-source\"]}\n"
	for _, ending := range []string{"{\"session\":", "not-json\n"} {
		t.Run(fmt.Sprintf("%q", ending), func(t *testing.T) {
			ctx := context.Background()
			conn, _ := connectWithTables(t)
			files := keeperFiles
			files.Sources = "/claude/projects/p/session.envoy-sources.ndjson"
			if err := Replace(ctx, conn, files.Sources, Absent, []byte(known), time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := Append(ctx, conn, files.Sources, int64(len(known)), []byte(ending), time.Now()); err != nil {
				t.Fatal(err)
			}
			for generation := uint64(1); generation <= 2; generation++ {
				acquire(t, conn, opening(generation, fmt.Sprint(generation)), files)
				row, _, err := Read(ctx, conn, files.Sources)
				if err != nil || !bytes.HasPrefix(row, []byte(known)) || !bytes.Contains(row, []byte(`"complete":false`)) {
					t.Fatalf("generation %d lost known sources before the broken entry: %q, %v", generation, row, err)
				}
			}
		})
	}
}

func TestKeeperEveryWriteLeavesTheRowLonger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	fence := opening(1, "opening")
	acquire(t, conn, fence, keeperFiles)
	saved := int64(len("{}"))
	for _, body := range []string{`{"count":2}`, `{"count":3}`, `{}`} {
		length, err := WriteKeeper(ctx, conn, fence, claudeRecord, saved, Absent, []byte(body), time.Now(), false)
		if err != nil || length <= saved {
			t.Fatalf("the write of %s over %d bytes = %d, %v; want a longer row", body, saved, length, err)
		}
		row, _, err := Read(ctx, conn, claudeRecord)
		if err != nil || int64(len(row)) != length || strings.TrimRight(string(row), "\n") != body {
			t.Fatalf("the saved phase state after writing %s = %q, %v; stored length %d, receipt %d", body, row, err, len(row), length)
		}
		wantMoved(t, "a delayed old write at the row's length before "+body, Replace(ctx, conn, claudeRecord, saved, []byte(`{"old":1}`), time.Now()))
		saved = length
	}
}

func TestKeeperChecksItsOwnerInTheTransactionOfTheWrite(t *testing.T) {
	t.Parallel()
	_, dsn := connectWithTables(t)
	trace := &tracer{}
	conn := tracedConn(t, dsn, trace)
	fence := opening(1, "opening")
	saved := acquire(t, conn, fence, keeperFiles).TranscriptBytes
	for _, appended := range []bool{true, false} {
		trace.take()
		length, err := WriteKeeper(context.Background(), conn, fence, claudeTranscript, saved, Absent, []byte("{\"n\":1}\n"), time.Now(), appended)
		if err != nil {
			t.Fatal(err)
		}
		saved = length
		if sent, _ := trace.take(); len(openings(sent)) != 1 {
			t.Errorf("the write (append %t) and its check of the owner took %d transactions, want one: %q", appended, len(openings(sent)), texts(sent))
		}
	}
}

func TestKeeperTakesASessionWhoseKeeperVanishedInsideASave(t *testing.T) {
	t.Parallel()
	_, dsn := connectWithTables(t)
	trace := &tracer{}
	vanishing := tracedConn(t, dsn, trace)
	fence := opening(1, "vanishes")
	saved := acquire(t, vanishing, fence, keeperFiles).TranscriptBytes
	inside, back := make(chan struct{}), make(chan struct{})
	var once sync.Once
	trace.mu.Lock()
	trace.before = func(_ *pgx.Conn, sql string) {
		if strings.HasPrefix(sql, "INSERT INTO public.omp_session_files_parts") {
			once.Do(func() {
				close(inside)
				<-back
			})
		}
	}
	trace.mu.Unlock()
	ended := make(chan error, 1)
	go func() {
		_, err := WriteKeeper(context.Background(), vanishing, fence, claudeTranscript, saved, Absent, []byte("{\"n\":1}\n"), time.Now(), true)
		ended <- err
	}()
	<-inside

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	next, err := ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Close(context.Background()) })
	if _, err := AcquireKeeper(ctx, next, opening(2, "next"), keeperFiles, nil, nil, anyFiles); err != nil {
		t.Errorf("the next start waited for a keeper that vanished with the row locked: %v", err)
	}
	close(back)
	if err := <-ended; !errors.Is(err, ErrStaleKeeper) {
		t.Errorf("the save of the keeper that came back = %v, want ErrStaleKeeper", err)
	}
}

func TestKeeperKeepsAnUnfencedWriteUntilItsCheckpointIsAcknowledged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	acquire(t, conn, opening(1, "new"), keeperFiles)
	saved, err := WriteKeeper(ctx, conn, opening(1, "new"), claudeTranscript, 1, Absent, []byte("{\"n\":1}\n"), time.Now(), false)
	if err != nil || saved != 8 {
		t.Fatalf("the first transcript write = %d, %v; want 8 bytes", saved, err)
	}
	old := func(at int64) {
		t.Helper()
		if err := Append(ctx, conn, claudeTranscript, at, []byte("{\"old\":2}\n"), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	want := func(state KeeperState, unfenced UnfencedWrite) {
		t.Helper()
		if state.Unfenced == nil || *state.Unfenced != unfenced {
			t.Fatalf("generation %d reports the unfenced write %+v, want %+v", state.Fence.Generation, state.Unfenced, unfenced)
		}
	}
	old(8)
	want(acquire(t, conn, opening(3, "re-upgrade"), keeperFiles), UnfencedWrite{ID: "re-upgrade", PreviousByteLen: 8, CurrentByteLen: 18})
	want(acquire(t, conn, opening(4, "after a crash"), keeperFiles), UnfencedWrite{ID: "re-upgrade", PreviousByteLen: 8, CurrentByteLen: 18})
	old(20)
	again := opening(6, "after a second rollback")
	want(acquire(t, conn, again, keeperFiles), UnfencedWrite{ID: again.Owner, PreviousByteLen: 8, CurrentByteLen: 30})
	if err := AcknowledgeKeeperTakeover(ctx, conn, again, "re-upgrade"); err == nil {
		t.Fatal("the acknowledgement of the first interval consumed the second")
	}
	for range 2 {
		if err := AcknowledgeKeeperTakeover(ctx, conn, again, again.Owner); err != nil {
			t.Fatalf("acknowledge the takeover: %v", err)
		}
	}
	if state := acquire(t, conn, opening(7, "later"), keeperFiles); state.Unfenced != nil {
		t.Fatalf("an acknowledged unfenced write came back: %+v", state.Unfenced)
	}
	if body, _, err := Read(ctx, conn, claudeTranscript); err != nil || strings.Count(string(body), `{"old":2}`) != 2 {
		t.Fatalf("the transcript lost an old image's rows: %q, %v", body, err)
	}
}

func TestKeeperReportsALauncherThatKeptTheFenceAndNoRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	files := keeperFiles
	files.Sources = KeeperSourcesPath(files.Transcript)
	const listed = "{\"session\":\"source\",\"complete\":true,\"sources\":[]}\n"
	sources := func(KeeperFiles, KeeperRow) KeeperSourceEvidence {
		return KeeperSourceEvidence{KeeperRow: KeeperRow{Content: []byte(listed)}, Comparison: KeeperTranscriptCovered}
	}
	open := func(generation uint64, owner string) KeeperOpening {
		t.Helper()
		opened, err := AcquireKeeper(ctx, conn, opening(generation, owner), files, nil, sources, anyFiles)
		if err != nil {
			t.Fatalf("acquire generation %d: %v", generation, err)
		}
		return opened
	}
	for generation := range uint64(3) {
		if state := open(generation+1, "new"); state.Unfenced != nil {
			t.Fatalf("start %d of a launcher that keeps records reports the unfenced write %+v, want none", generation+1, state.Unfenced)
		}
	}
	old := open(4, "old").KeeperState
	old.KeepsRecords = false
	if err := keeperTransaction(ctx, conn, func(p pinned) error { return storeKeeper(ctx, p, old) }); err != nil {
		t.Fatal(err)
	}
	want := UnfencedWrite{ID: "return", PreviousByteLen: old.TranscriptBytes, CurrentByteLen: old.TranscriptBytes}
	if state := open(5, "return"); state.Unfenced == nil || *state.Unfenced != want {
		t.Fatalf("the return reports the unfenced write %+v, want %+v", state.Unfenced, want)
	}
	again := open(6, "after a crash")
	if again.Unfenced == nil || *again.Unfenced != want {
		t.Fatalf("after a crash the unfenced write is %+v, want %+v", again.Unfenced, want)
	}
	if list, whole := KeeperSourceLines(again.Rows[files.Sources].Content); !whole || string(list) != listed {
		t.Fatalf("a return that wrote no unfenced byte left the source list %q, want %q", list, listed)
	}
	if err := AcknowledgeKeeperTakeover(ctx, conn, again.Fence, want.ID); err != nil {
		t.Fatal(err)
	}
	if state := open(7, "later"); state.Unfenced != nil {
		t.Fatalf("an acknowledged return came back: %+v", state.Unfenced)
	}
}

func TestKeeperReportsAnOldImagesRowOfATranscriptItNeverBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	unbound := keeperFiles
	unbound.Transcript = ""
	acquire(t, conn, opening(1, "new"), unbound)
	if err := Replace(ctx, conn, claudeTranscript, Absent, []byte("{\"old\":1}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	state := acquire(t, conn, opening(3, "re-upgrade"), keeperFiles)
	if want := (UnfencedWrite{ID: "re-upgrade", CurrentByteLen: 10}); state.Unfenced == nil || *state.Unfenced != want {
		t.Fatalf("the unfenced write = %+v, want %+v", state.Unfenced, want)
	}
}

type slowConn struct {
	net.Conn
	perSecond int
	limits    *atomic.Int64
}

func (c slowConn) Write(b []byte) (int, error) {
	const limit, shorter = "idle_in_transaction_session_timeout = '10s'", "idle_in_transaction_session_timeout = ' 1s'"
	c.limits.Add(int64(bytes.Count(b, []byte(limit))))
	b = bytes.ReplaceAll(b, []byte(limit), []byte(shorter))
	sent := 0
	for piece := range slices.Chunk(b, 64<<10) {
		n, err := c.Conn.Write(piece)
		if sent += n; err != nil {
			return sent, err
		}
		if len(piece) == 64<<10 {
			time.Sleep(time.Duration(len(piece)) * time.Second / time.Duration(c.perSecond))
		}
	}
	return sent, nil
}

func TestKeeperClaimOutlastsTheIdleLimitOnASlowConnection(t *testing.T) {
	t.Parallel()
	_, dsn := connectWithTables(t)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dial, limits := config.DialFunc, new(atomic.Int64)
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		return slowConn{Conn: c, perSecond: 4 * partBytes, limits: limits}, err
	}
	c, err := pg.DialSessionStore(context.Background(), config, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := &Conn{c: c}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	added := []byte(strings.Repeat("{\"line\":\"it has 32 bytes, all\"}\n", 8*partBytes/32))
	began := time.Now()
	opened, err := AcquireKeeper(context.Background(), conn, opening(1, "opening"), keeperFiles, func(path string, _ []byte) ([]byte, time.Time) {
		if path != claudeTranscript {
			return nil, time.Time{}
		}
		return added, time.Now()
	}, nil, anyFiles)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("the claim of %d bytes ended after %s: %v", len(added), took, err)
	}
	if got := len(opened.Rows[claudeTranscript].Content); got != len(added)+1 || limits.Load() == 0 || took < time.Second {
		t.Errorf("the claim left %d bytes in %s and set %d limits, want %d bytes, longer than the limit of 1 s that this test sets", got, took, limits.Load(), len(added)+1)
	}
}

func TestKeeperClaimThatIsCutInTheMiddle(t *testing.T) {
	t.Parallel()
	const saved = "{\"n\":1}\n"
	added := []byte(strings.Repeat("{\"line\":\"it has 32 bytes, all\"}\n", 3*partBytes/32))
	claim := func(t *testing.T, cut func(killer *pgx.Conn, claiming *pgx.Conn, die context.CancelFunc)) (row string, calls int, err error) {
		t.Helper()
		ctx := context.Background()
		plain, dsn := connectWithTables(t)
		if err := Replace(ctx, plain, claudeTranscript, Absent, []byte(saved), time.Now()); err != nil {
			t.Fatal(err)
		}
		trace, killer, parts := &tracer{}, connectFor(t, dsn), 0
		conn := tracedConn(t, dsn, trace)
		claiming, die := context.WithCancel(ctx)
		defer die()
		trace.mu.Lock()
		trace.before = func(c *pgx.Conn, sql string) {
			if strings.HasPrefix(sql, "INSERT INTO public.omp_session_files_parts") {
				if parts++; parts == 2 {
					cut(killer, c, die)
				}
			}
		}
		trace.mu.Unlock()
		_, err = AcquireKeeper(claiming, conn, opening(1, "opening"), keeperFiles, func(path string, _ []byte) ([]byte, time.Time) {
			if path != claudeTranscript {
				return nil, time.Time{}
			}
			calls++
			return added, time.Now()
		}, nil, anyFiles)
		content, _, readErr := Read(ctx, plain, claudeTranscript)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return string(content), calls, err
	}
	t.Run("a connection that ends adds the lines once", func(t *testing.T) {
		row, calls, err := claim(t, func(killer, claiming *pgx.Conn, _ context.CancelFunc) { endBackend(t, killer, claiming.PgConn().PID()) })
		if want := saved + "\n" + string(added); err != nil || row != want || calls != 2 {
			t.Errorf("the claim ended with %v after %d tries and left %d bytes, want 2 tries and the %d bytes of one", err, calls, len(row), len(want))
		}
	})
	t.Run("a start that dies leaves the row as it was", func(t *testing.T) {
		row, _, err := claim(t, func(_, _ *pgx.Conn, die context.CancelFunc) { die() })
		if err == nil || row != saved {
			t.Errorf("the claim that was cut = %v and left %d bytes, want an error and the row %q", err, len(row), saved)
		}
	})
}

func TestKeeperClaimSendsItsLinesInParts(t *testing.T) {
	t.Parallel()
	conn, dsn := connectWithTables(t)
	added := []byte(strings.Repeat("{\"é\":\"—界\"}\n", 3*partBytes/16))
	opened, err := AcquireKeeper(context.Background(), conn, opening(1, "opening"), keeperFiles, func(path string, _ []byte) ([]byte, time.Time) {
		if path != claudeTranscript {
			return nil, time.Time{}
		}
		return added, time.Now()
	}, nil, anyFiles)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(opened.Rows[claudeTranscript].Content); got != "\n"+string(added) {
		t.Fatalf("the claim left %d bytes, want the empty line and the %d bytes added", len(got), len(added))
	}
	if row, _, err := ReadKeeper(context.Background(), conn, opening(1, "opening"), claudeTranscript); err != nil || string(row) != "\n"+string(added) {
		t.Fatalf("the table holds %d bytes (%v), want the empty line and the %d bytes added", len(row), err, len(added))
	}
	parts := partsOf(t, connectFor(t, dsn), claudeTranscript)
	for start, part := range parts {
		if len(part) > partBytes {
			t.Errorf("the part at byte %d has %d bytes, want at most %d in one statement", start, len(part), partBytes)
		}
	}
	if len(parts) < 3 {
		t.Errorf("the claim wrote %d parts for %d bytes, want one for each %d", len(parts), len(added), partBytes)
	}
}

func TestKeeperBindsOneTranscriptAndReservesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	fence := opening(1, "opening")
	unbound := keeperFiles
	unbound.Transcript = ""
	acquire(t, conn, fence, unbound)
	for range 2 {
		if err := BindKeeperTranscript(ctx, conn, fence, claudeTranscript); err != nil {
			t.Fatal(err)
		}
	}
	if row, ok, err := Read(ctx, conn, claudeTranscript); err != nil || !ok || string(row) != "\n" {
		t.Fatalf("the bound transcript's row = %q, %t, %v; want one reserved line", row, ok, err)
	}
	wantMoved(t, "an old binary's first write of the bound transcript", Replace(ctx, conn, claudeTranscript, Absent, []byte("{}\n"), time.Now()))
	if err := BindKeeperTranscript(ctx, conn, fence, claudeTranscript+".jsonl"); !errors.Is(err, ErrKeeperFiles) {
		t.Errorf("a second transcript = %v, want ErrKeeperFiles", err)
	}
}

func TestKeeperReadsAByteRangeAcrossPartsAndRefusesAGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, dsn := connectWithTables(t)
	fixture := connectFor(t, dsn)
	if _, err := Import(ctx, conn, claudeTranscript, []byte("{\"é\":1}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	fence := opening(1, "opening")
	saved := acquire(t, conn, fence, keeperFiles).TranscriptBytes
	line := strings.Repeat("a", partBytes) + "—界\n"
	if _, err := WriteKeeper(ctx, conn, fence, claudeTranscript, saved, Absent, []byte(line), time.Now(), true); err != nil {
		t.Fatal(err)
	}
	whole := "{\"é\":1}\n\n" + line
	for _, r := range []KeeperRange{{Start: 0, End: 9}, {Start: 3, End: 12}, {Start: 10 + partBytes, End: int64(len(whole))}} {
		r.Path = claudeTranscript
		got, err := ReadKeeperRanges(ctx, conn, fence, Absent, []KeeperRange{r})
		if err != nil || len(got) != 1 || string(got[0]) != whole[r.Start:r.End] {
			t.Errorf("bytes %d to %d = %.40q, %v; want %.40q", r.Start, r.End, got, err, whole[r.Start:r.End])
		}
	}
	for name, r := range map[string]KeeperRange{
		"a range past the row":   {Path: claudeTranscript, Start: 0, End: int64(len(whole)) + 1},
		"an empty range":         {Path: claudeTranscript, Start: 4, End: 4},
		"a file of no keeper":    {Path: sessionPath, Start: 0, End: 1},
		"the ownership row":      {Path: fence.path(), Start: 0, End: 1},
		"a range from below 0":   {Path: claudeTranscript, Start: -1, End: 1},
		"a range that runs back": {Path: claudeTranscript, Start: 5, End: 2},
	} {
		if got, err := ReadKeeperRanges(ctx, conn, fence, Absent, []KeeperRange{r}); err == nil {
			t.Errorf("%s = %q, want it refused", name, got)
		}
	}
	past := []KeeperRange{{Path: claudeTranscript, Start: 0, End: 9}, {Path: keeperRecords, Start: 0, End: 9}}
	if got, err := ReadKeeperRanges(ctx, conn, fence, Absent, past); err == nil {
		t.Errorf("a range past the shorter of two rows = %q, want it refused", got)
	}
	if _, err := fixture.Exec(ctx, "DELETE FROM omp_session_files_parts WHERE path = $1 AND start_offset = 9", claudeTranscript); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadKeeperRanges(ctx, conn, fence, Absent, []KeeperRange{{Path: claudeTranscript, Start: 0, End: 12}}); err == nil {
		t.Errorf("a range over a missing part = %q, want it refused", got)
	}
}

func TestKeeperReadsManyRangesInAsManyQueriesAsOneAndChecksEachByItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, dsn := connectWithTables(t)
	fixture := connectFor(t, dsn)
	trace := &tracer{}
	conn := tracedConn(t, dsn, trace)
	fence := opening(1, "opening")
	saved := acquire(t, conn, fence, keeperFiles).TranscriptBytes
	whole := "\n"
	var ranges []KeeperRange
	for i := range 128 {
		line := fmt.Sprintf("{\"é\":%d}\n", i)
		length, err := WriteKeeper(ctx, conn, fence, claudeTranscript, saved, Absent, []byte(line), time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		ranges = append(ranges, KeeperRange{Path: claudeTranscript, Start: saved, End: length})
		whole, saved = whole+line, length
	}
	slices.Reverse(ranges)
	for _, rows := range []int{1, 32, 128} {
		trace.take()
		got, err := ReadKeeperRanges(ctx, conn, fence, Absent, ranges[:rows])
		if err != nil {
			t.Fatalf("read %d ranges: %v", rows, err)
		}
		for i, r := range ranges[:rows] {
			if string(got[i]) != whole[r.Start:r.End] {
				t.Errorf("of %d ranges, bytes %d to %d = %q, want %q", rows, r.Start, r.End, got[i], whole[r.Start:r.End])
			}
		}
		sent, _ := trace.take()
		work := slices.DeleteFunc(texts(sent), func(sql string) bool { return !isWork(sql) })
		if len(work) != 4 {
			t.Errorf("%d ranges took %d statements, want 4: the idle limit, the owner, the stored length and the parts: %q", rows, len(work), work)
		}
	}

	across := []KeeperRange{{Path: claudeTranscript, Start: 1, End: saved}, ranges[64], {Path: claudeTranscript, Start: ranges[64].Start + 2, End: saved - 2}}
	got, err := ReadKeeperRanges(ctx, conn, fence, Absent, across)
	if err != nil {
		t.Fatalf("read ranges that cover each other: %v", err)
	}
	for i, r := range across {
		if string(got[i]) != whole[r.Start:r.End] {
			t.Errorf("of ranges that cover each other, bytes %d to %d = %q, want %q", r.Start, r.End, got[i], whole[r.Start:r.End])
		}
	}

	beside := []KeeperRange{ranges[63], ranges[65]}
	for _, damage := range []struct{ name, sql string }{
		{"a missing part", "DELETE FROM omp_session_files_parts WHERE path = $1 AND start_offset = $2"},
		{"a part inside another", "INSERT INTO omp_session_files_parts (path, start_offset, content) VALUES ($1::text, $2::bigint, repeat('x', 10)), ($1::text, $2::bigint + 4, 'x')"},
	} {
		if _, err := fixture.Exec(ctx, damage.sql, claudeTranscript, ranges[64].Start); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadKeeperRanges(ctx, conn, fence, Absent, ranges[:128]); err == nil {
			t.Errorf("128 ranges over %s = %q, want them refused", damage.name, got)
		}
		if _, err := ReadKeeperRanges(ctx, conn, fence, Absent, beside); err != nil {
			t.Errorf("the ranges beside %s: %v, want them read", damage.name, err)
		}
	}
}

func TestKeeperOwnershipIsNoListedSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	acquire(t, conn, opening(1, "opening"), keeperFiles)
	listed, err := List(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range listed {
		if strings.HasPrefix(session.Path, KeeperMetadataPrefix) {
			t.Errorf("the keeper's ownership is listed as the session %+v", session)
		}
	}
}

func TestKeeperWritesHoldTheReferencesOfTheBlobsThatTheyName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, fixture := connectWithKeys(t, idTable, refTables)
	first, second := blobHash("first"), blobHash("second")
	putBlobs(t, fixture, first, second)
	owner := opening(1, "opening")
	saved := acquire(t, conn, owner, keeperFiles).TranscriptBytes
	for _, write := range []struct {
		name, blob string
		appended   bool
	}{
		{"an append", first, true},
		{"a whole write", second, false},
	} {
		var err error
		if saved, err = WriteKeeper(ctx, conn, owner, claudeTranscript, saved, Absent, []byte(imageLine(write.blob)), time.Now(), write.appended); err != nil {
			t.Fatal(err)
		}
		if refs := refsOf(t, fixture, claudeTranscript); !slices.Equal(refs, []string{write.blob}) {
			t.Errorf("%s that names the blob %s leaves the references %q", write.name, write.blob, refs)
		}
	}
}

func TestKeeperOldBinaryCannotSaveBetweenRestoreReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	for _, path := range []string{claudeTranscript, claudeRecord} {
		body := "{\"n\":1}\n"
		if path == claudeRecord {
			body = `{"count":2}`
		}
		if err := Replace(ctx, conn, path, Absent, []byte(body), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for _, generation := range []uint64{2, 4} {
		owner := opening(generation, strings.Repeat("a", int(generation)))
		acquire(t, conn, owner, keeperFiles)
		transcript, _, err := ReadKeeper(ctx, conn, owner, claudeTranscript)
		if err != nil {
			t.Fatal(err)
		}
		phase, _, err := Read(ctx, conn, claudeRecord)
		if err != nil {
			t.Fatal(err)
		}
		wantMoved(t, "old transcript save between restores", Append(ctx, conn, claudeTranscript, int64(len(transcript)-1), []byte("{}\n"), time.Now()))
		wantMoved(t, "old phase save between restores", Replace(ctx, conn, claudeRecord, int64(len(phase)-1), []byte(`{"count":3}`), time.Now()))
		if restored, _, err := ReadKeeper(ctx, conn, owner, claudeRecord); err != nil || string(restored) != string(phase) {
			t.Fatalf("phase restore after delayed old saves = %q, %v; want %q", restored, err, phase)
		}
		if err := Append(ctx, conn, claudeTranscript, int64(len(transcript)), []byte("{\"old\":2}\n"), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKeeperTranscriptWritesAndReceiptsRequireTheConfirmedSourceLength(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	files := keeperFiles
	files.Sources = KeeperSourcesPath(files.Transcript)
	fence := opening(1, "source-fence")
	opened, err := AcquireKeeper(ctx, conn, fence, files, nil, nil, anyFiles)
	if err != nil {
		t.Fatal(err)
	}
	transcript := opened.TranscriptBytes
	sources := int64(len(opened.Rows[files.Sources].Content))
	line := []byte("{\"session\":\"source\",\"complete\":true,\"sources\":[]}\n")
	next, err := WriteKeeper(ctx, conn, fence, files.Sources, sources, sources, line, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, appended := range []bool{true, false} {
		if _, err := WriteKeeper(ctx, conn, fence, files.Transcript, transcript, sources, []byte("{\"n\":1}\n"), time.Now(), appended); err == nil {
			t.Fatal("a transcript write took an unconfirmed source-row length")
		}
	}
	if row, _, err := Read(ctx, conn, files.Transcript); err != nil || string(row) != "\n" {
		t.Fatalf("a refused source fence changed the transcript: %q, %v", row, err)
	}
	transcript, err = WriteKeeper(ctx, conn, fence, files.Transcript, transcript, next, []byte("{\"n\":1}\n"), time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	ranges := []KeeperRange{{Path: files.Transcript, End: transcript}}
	if _, err := ReadKeeperRanges(ctx, conn, fence, sources, ranges); err == nil {
		t.Fatal("a receipt took an unconfirmed source-row length")
	}
	if _, err := ReadKeeperRanges(ctx, conn, fence, next, ranges); err != nil {
		t.Fatalf("the confirmed source-row length refused its transcript: %v", err)
	}
	if err := Replace(ctx, conn, files.Sources, next, []byte("\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteKeeper(ctx, conn, fence, files.Transcript, transcript, next, []byte("{\"n\":2}\n"), time.Now(), true); err == nil {
		t.Fatal("a restored shorter source row allowed a transcript write")
	}
}

func TestKeeperSourceRepairDropsOnlyTheInvalidTailAndKeepsItsLossEntrySeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, _ := connectWithTables(t)
	files := keeperFiles
	files.Sources = KeeperSourcesPath(files.Transcript)
	fence := opening(1, "source-repair")
	opened, err := AcquireKeeper(ctx, conn, fence, files, nil, nil, anyFiles)
	if err != nil {
		t.Fatal(err)
	}
	const known = "{\"session\":\"known\",\"complete\":true,\"sources\":[\"source\"]}\n"
	saved, err := WriteKeeper(ctx, conn, fence, files.Sources, int64(len(opened.Rows[files.Sources].Content)), Absent, []byte(known), time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(ctx, conn, files.Sources, saved, []byte("{\"cut\":"), time.Now()); err != nil {
		t.Fatal(err)
	}
	saved += int64(len("{\"cut\":"))
	repaired := append([]byte(known), KeeperIncompleteSources(fence.Session)...)
	if _, err := WriteKeeper(ctx, conn, fence, files.Sources, saved, Absent, repaired, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	row, _, err := Read(ctx, conn, files.Sources)
	if err != nil || !bytes.HasPrefix(row, repaired) {
		t.Fatalf("the repaired list lost its known prefix or glued the loss entry to a cut line: %q, %v", row, err)
	}
	if _, valid := KeeperSourceLines(row); !valid {
		t.Fatalf("the repaired list still holds an invalid source entry: %q", row)
	}
}
