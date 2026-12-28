package cistore

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listedRecordRead struct {
	name string
	own  string
	read func(ctx context.Context, reader *Reader, writer *Writer, h head) (string, error)
}

func heldAs(held bool) string {
	if held {
		return "held"
	}
	return ""
}

var listedRecordReads = []listedRecordRead{
	{"Reader.Head", "lint", func(ctx context.Context, reader *Reader, _ *Writer, h head) (string, error) {
		state, _, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
		return strings.Join(slices.Sorted(maps.Keys(state.Checks)), ","), err
	}},
	{"Writer.HasRecord", "held", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		exists, _, err := writer.HasRecord(ctx, h.owner, h.repo, h.number, h.sha)
		return heldAs(exists), err
	}},
	{"Writer.CarriesHead", "held", func(_ context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha)
		return heldAs(carriage.Carried), err
	}},
	{"Writer.recordOtherSpellings", "", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		return "", writer.recordOtherSpellings(ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), nil)
	}},
	{"Store.recordsOnLeader", "held", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		heads, err := writer.store.recordsOnLeader(ctx, h.owner, h.repo, h.sha)
		return heldAs(len(heads) != 0), err
	}},
}

// TestARecordTheLeaderCannotReadIsNeverMissing: the leader lists the record of another spelling, which
// holds the head's failed check, and finds no message there, as it does where it cannot open the block
// that holds the record. The control is the same record removed from the bucket after the listing. The
// repository's name holds a dot, which a key spells "=".
func TestARecordTheLeaderCannotReadIsNeverMissing(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example.repo", "74", "7777777777777777777777777777777777777774"}
	other := head{"Example-Org", h.repo, h.number, h.sha}
	subject := testnats.KVSubject(bus.CIStateBucket, other.key())
	for _, row := range []struct {
		name string
		two  bool
	}{
		{name: "one record"},
		{name: "two spellings", two: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, read := range listedRecordReads {
				t.Run(read.name, func(t *testing.T) {
					t.Parallel()
					direct, cleanup := connectNATS(t)
					t.Cleanup(cleanup)
					store := openStore(t, direct)
					if err := record(store, other.check("build", 908, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
						t.Fatalf("record %s: %v", other.key(), err)
					}
					if row.two {
						if err := record(store, h.check("lint", 909, "completed", "success", "2026-12-01T09:01:00Z")); err != nil {
							t.Fatalf("record %s: %v", h.key(), err)
						}
					}
					js, err := direct.JetStream(testnats.MaxWait(t))
					if err != nil {
						t.Fatalf("jetstream: %v", err)
					}
					unread := bustest.StartUnreadableKeys(t, serverURL(t), bus.CIStateBucket)
					conn := testnats.Connect(t, unread.URL())
					t.Cleanup(conn.Close)
					reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)

					unread.Fail(bustest.LastRead, subject, -1)
					if answer, err := read.read(ctx, reader, writer, h); !errors.Is(err, bus.ErrUnreadableSubject) || answer != "" {
						t.Fatalf("over a record the leader lists and does not read = %q (%v), want bus.ErrUnreadableSubject", answer, err)
					}

					unread.Heal()
					unread.Before(func(read bustest.StoredRead) {
						if read.Subject == subject {
							if err := js.PurgeStream("KV_"+bus.CIStateBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
								t.Errorf("remove %s before its read: %v", other.key(), err)
							}
						}
					})
					want := ""
					if row.two {
						want = read.own
					}
					if answer, err := read.read(ctx, reader, writer, h); err != nil || answer != want {
						t.Fatalf("over a record gone between the listing and its read = %q (%v), want %q", answer, err, want)
					}
				})
			}
		})
	}
}

// TestAnUnreadableRecordOfAnotherRepositoryFailsNoRead: a repository of the same owner and a fork hold
// a pull request at the asked commit, and the leader lists the record of each and finds no message
// there. No read of the asked repository's records depends on them, nor does the note of one of its
// jobs.
func TestAnUnreadableRecordOfAnotherRepositoryFailsNoRead(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "75", "7777777777777777777777777777777777777775"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, direct)
	unread := bustest.StartUnreadableKeys(t, serverURL(t), bus.CIStateBucket)
	for _, elsewhere := range []head{{h.owner, "another-repo", h.number, h.sha}, {"another-org", h.repo, h.number, h.sha}} {
		if err := record(store, elsewhere.check("build", 910, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", elsewhere.key(), err)
		}
		unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, elsewhere.key()), -1)
	}
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)
	for _, read := range listedRecordReads {
		if answer, err := read.read(ctx, reader, writer, h); err != nil || answer != "" {
			t.Errorf("%s = %q (%v), want no record", read.name, answer, err)
		}
	}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 911, Attempt: 2}
	if err := openStore(t, conn).NoteJobAttempt(ctx, job); err != nil {
		t.Errorf("the note of a job's second attempt = %v, want it kept", err)
	}
}

func readOnlyThroughTheLeader(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	info.Config.AllowDirect = false
	testnats.UpdateStream(t, js, info.Config)
}

// TestAHeadsOwnRecordTheLeaderCannotReadIsNeverMissing: the reads of one key alone list nothing first,
// so the leader's answer to a listing is what tells its unread record from a missing one.
func TestAHeadsOwnRecordTheLeaderCannotReadIsNeverMissing(t *testing.T) {
	t.Parallel()
	h, missing := head{"example-org", "example-repo", "78", "7777777777777777777777777777777777777779"}, head{"example-org", "example-repo", "79", "777777777777777777777777777777777777777a"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, direct)
	if err := record(store, h.check("build", 915, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, serverURL(t), bus.CIStateBucket)
	conn := testnats.Connect(t, unread.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	reader, err := OpenReader(conn, js)
	if err != nil {
		t.Fatalf("open the reader: %v", err)
	}
	writer, ctx := dispatchWriter(t, conn), testwait.Context(t)
	for _, row := range []struct {
		name string
		read func(h head) (bool, error)
	}{
		{"Reader.Head with no settler's lookup", func(h head) (bool, error) {
			_, present, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
			return present, err
		}},
		{"Writer.ReadHead", func(h head) (bool, error) {
			read, err := writer.ReadHead(h.owner, h.repo, h.number, h.sha)
			return read.Found, err
		}},
		{"Writer.ReadHeadFromLeader", func(h head) (bool, error) {
			read, err := writer.ReadHeadFromLeader(h.owner, h.repo, h.number, h.sha)
			return read.Found, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if held, err := row.read(missing); err != nil || held {
				t.Fatalf("over a key the leader does not list = %t (%v), want none held", held, err)
			}
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
			if held, err := row.read(h); !errors.Is(err, bus.ErrUnreadableSubject) || held {
				t.Fatalf("over a key the leader lists and does not read = %t (%v), want bus.ErrUnreadableSubject", held, err)
			}
			unread.Heal()
			if held, err := row.read(h); err != nil || !held {
				t.Fatalf("over a key the leader reads = %t (%v), want it held", held, err)
			}
		})
	}
}

// TestANoteOntoAHeldRecordTheLeaderCannotReadIsAnError: the store's copy holds the record of the job's
// commit, and the leader lists it and finds no message there. The note is refused at once, not dropped,
// and the same note is on the record once the leader reads it.
func TestANoteOntoAHeldRecordTheLeaderCannotReadIsAnError(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "76", "7777777777777777777777777777777777777776"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	if err := record(kept, h.check("build", 912, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, serverURL(t), bus.CIStateBucket)
	store, ctx := openStore(t, testnats.Connect(t, unread.URL())), testwait.Context(t)
	if err := store.watcher.WaitReady(ctx); err != nil {
		t.Fatalf("wait for the store's copy: %v", err)
	}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 913, Attempt: 2}
	attempt := func() int {
		entry, err := kept.kv().GetFromLeader(ctx, h.key())
		if err != nil {
			t.Fatalf("read %s: %v", h.key(), err)
		}
		st, _, err := DecodeState(kvwatch.Entry{Key: h.key(), Value: entry.Value()})
		if err != nil {
			t.Fatalf("decode %s: %v", h.key(), err)
		}
		return st.JobAttempts[checkRunID(job.JobID)]
	}

	var reads atomic.Int64
	unread.Before(func(bustest.StoredRead) { reads.Add(1) })
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	if err := store.NoteJobAttempt(ctx, job); !errors.Is(err, bus.ErrUnreadableSubject) || reads.Load() > 3 {
		t.Errorf("the note of a job onto a record the leader lists and does not read = %v, want bus.ErrUnreadableSubject at the write's own read and two of a listed key, not %d reads", err, reads.Load())
	}
	unread.Heal()
	if got := attempt(); got != 0 {
		t.Fatalf("after the refused note %s names attempt %d of the job, want none", h.key(), got)
	}
	if err := store.NoteJobAttempt(ctx, job); err != nil {
		t.Fatalf("the note of a job onto a record the leader reads again: %v", err)
	}
	if got := attempt(); got != job.Attempt {
		t.Errorf("%s names attempt %d of the job, want %d", h.key(), got, job.Attempt)
	}
}

// TestANoteGoesPastARecordThatDoesNotDecode: the value of a record of the job's commit, under another
// spelling of its repository, is no record. A WARN names its key, the note is kept, and the commit's
// next record takes it.
func TestANoteGoesPastARecordThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "77", "7777777777777777777777777777777777777778"}
	broken := head{"Example-Org", h.repo, h.number, h.sha}
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	var logged logtest.Buffer
	store, ctx := openStoreLogging(t, conn, logging.NewWithWriter("test", &logged)), testwait.Context(t)
	if _, err := store.kv().PutWithin(ctx, broken.key(), []byte(`{"owner":`)); err != nil {
		t.Fatalf("put %s: %v", broken.key(), err)
	}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 917, Attempt: 2}
	if err := store.NoteJobAttempt(ctx, job); err != nil {
		t.Fatalf("the note of a job beside a record that does not decode: %v", err)
	}
	if err := record(store, h.check("build", 914, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	entry, err := store.kv().GetFromLeader(ctx, h.key())
	if err != nil {
		t.Fatalf("read %s: %v", h.key(), err)
	}
	if st, _, err := DecodeState(kvwatch.Entry{Key: h.key(), Value: entry.Value()}); err != nil || st.JobAttempts[checkRunID(job.JobID)] != job.Attempt {
		t.Fatalf("%s names attempt %d of the job (%v), want %d", h.key(), st.JobAttempts[checkRunID(job.JobID)], err, job.Attempt)
	}
	if heads, err := store.recordsOnLeader(ctx, h.owner, h.repo, h.sha); err != nil || len(heads) != 1 || heads[0].Owner != h.owner {
		t.Fatalf("the records of the commit = %+v (%v), want %s alone", heads, err, h.key())
	}
	lines := logtest.JSONLines(t, logged.String())
	if got := slices.DeleteFunc(lines, func(line map[string]any) bool {
		return line["key"] != broken.key() || line["msg"] != "ci record of a job's commit does not decode, so the job's attempt is not noted on it"
	}); len(got) != 2 {
		t.Fatalf("%d lines name %s, want one for each of the two readings: %q", len(got), broken.key(), logged.String())
	}
}

// TestTheMarksOfAnUnreadableRecordAreAnError: the watch of the first scan ends before the one record,
// and the leader lists that record and finds no message there.
func TestTheMarksOfAnUnreadableRecordAreAnError(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "76", "7777777777777777777777777777777777777776"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	if err := record(openStore(t, direct), h.check("build", 912, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	unread := kvwatchtest.StartUnreadKeys(t, kvwatchtest.StartEndedWatches(t, serverURL(t), bus.CIStateBucket), bus.CIStateBucket)
	unread.Miss(h.key(), -1)
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	now := time.Now()
	marks, err := dispatchWriter(t, conn).ReadMarks(testwait.Context(t), now, now.Add(-time.Hour), MarksCursor{})
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("ReadMarks = %+v (%v), want bus.ErrUnreadableSubject", marks, err)
	}
}
