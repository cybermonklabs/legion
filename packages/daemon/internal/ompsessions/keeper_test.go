package ompsessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const keeperRecords = "/claude/envoy-host-records-session.ndjson"

var keeperFiles = KeeperFiles{Transcript: claudeTranscript, Phase: claudeRecord, Records: keeperRecords}

func opening(generation uint64, owner string) KeeperFence {
	return KeeperFence{Claim: "claim", Session: "session", Generation: generation, Owner: owner}
}

func acquire(t *testing.T, conn *Conn, fence KeeperFence, files KeeperFiles) KeeperState {
	t.Helper()
	opening, err := AcquireKeeper(context.Background(), conn, fence, files, nil)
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
		if _, err := AcquireKeeper(ctx, conn, other, keeperFiles, nil); !errors.Is(err, ErrStaleKeeper) {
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
	if _, err := WriteKeeper(ctx, conn, owner, claudeTranscript, 9, []byte(first), time.Now(), false); !errors.Is(err, ErrStaleKeeper) {
		t.Errorf("the old keeper's write = %v, want ErrStaleKeeper", err)
	}
	moved := keeperFiles
	moved.Transcript = "/elsewhere/projects/p/session.jsonl"
	if _, err := AcquireKeeper(ctx, conn, opening(4, "opening-c"), moved, nil); !errors.Is(err, ErrKeeperFiles) {
		t.Errorf("acquire naming another transcript = %v, want ErrKeeperFiles", err)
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
		length, err := WriteKeeper(ctx, conn, fence, claudeRecord, saved, []byte(body), time.Now(), false)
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
		length, err := WriteKeeper(context.Background(), conn, fence, claudeTranscript, saved, []byte("{\"n\":1}\n"), time.Now(), appended)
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
		_, err := WriteKeeper(context.Background(), vanishing, fence, claudeTranscript, saved, []byte("{\"n\":1}\n"), time.Now(), true)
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
	if _, err := AcquireKeeper(ctx, next, opening(2, "next"), keeperFiles, nil); err != nil {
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
	saved, err := WriteKeeper(ctx, conn, opening(1, "new"), claudeTranscript, 1, []byte("{\"n\":1}\n"), time.Now(), false)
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
	if _, err := WriteKeeper(ctx, conn, fence, claudeTranscript, saved, []byte(line), time.Now(), true); err != nil {
		t.Fatal(err)
	}
	whole := "{\"é\":1}\n\n" + line
	for _, r := range []KeeperRange{{Start: 0, End: 9}, {Start: 3, End: 12}, {Start: 10 + partBytes, End: int64(len(whole))}} {
		r.Path = claudeTranscript
		got, err := ReadKeeperRanges(ctx, conn, fence, []KeeperRange{r})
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
		if got, err := ReadKeeperRanges(ctx, conn, fence, []KeeperRange{r}); err == nil {
			t.Errorf("%s = %q, want it refused", name, got)
		}
	}
	past := []KeeperRange{{Path: claudeTranscript, Start: 0, End: 9}, {Path: keeperRecords, Start: 0, End: 9}}
	if got, err := ReadKeeperRanges(ctx, conn, fence, past); err == nil {
		t.Errorf("a range past the shorter of two rows = %q, want it refused", got)
	}
	if _, err := fixture.Exec(ctx, "DELETE FROM omp_session_files_parts WHERE path = $1 AND start_offset = 9", claudeTranscript); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadKeeperRanges(ctx, conn, fence, []KeeperRange{{Path: claudeTranscript, Start: 0, End: 12}}); err == nil {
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
		length, err := WriteKeeper(ctx, conn, fence, claudeTranscript, saved, []byte(line), time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		ranges = append(ranges, KeeperRange{Path: claudeTranscript, Start: saved, End: length})
		whole, saved = whole+line, length
	}
	slices.Reverse(ranges)
	for _, rows := range []int{1, 32, 128} {
		trace.take()
		got, err := ReadKeeperRanges(ctx, conn, fence, ranges[:rows])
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
	got, err := ReadKeeperRanges(ctx, conn, fence, across)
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
		if got, err := ReadKeeperRanges(ctx, conn, fence, ranges[:128]); err == nil {
			t.Errorf("128 ranges over %s = %q, want them refused", damage.name, got)
		}
		if _, err := ReadKeeperRanges(ctx, conn, fence, beside); err != nil {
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
		if saved, err = WriteKeeper(ctx, conn, owner, claudeTranscript, saved, []byte(imageLine(write.blob)), time.Now(), write.appended); err != nil {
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
